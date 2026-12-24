package kubevirt

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func TestCanBeVMAddress(t *testing.T) {
	subnet := publicSubnet("a", "10.0.0.0/24", 0)
	subnet.Gateway = "10.0.0.1"
	private := subnet
	private.Type = "private"
	for ip, want := range map[string][2]bool{ // public, private
		"10.0.0.7": {true, true}, "10.0.0.1": {}, "10.0.0.0": {}, "10.0.0.255": {}, "10.0.1.7": {},
		"10.0.0.254": {false, true}, "10.0.0.253": {false, true}, // gateways of public subnets
	} {
		addr := netip.MustParseAddr(ip)
		if got := [2]bool{CanBeVMAddress(subnet, addr), CanBeVMAddress(private, addr)}; got != want {
			t.Errorf("%s: %v, want %v", ip, got, want)
		}
	}
}

func TestChosenAddressInVMTemplate(t *testing.T) {
	subnet := domain.Subnet{NADName: "kloudia-subnet-a", OVNSubnetName: "kloudia-subnet-a"}
	plan := domain.VirtualMachineProvisioningPlan{VirtualMachine: domain.VirtualMachine{ID: "p-web"}, Subnet: &subnet, PrivateIP: "10.0.0.7",
		SecurityGroups: []domain.SecurityGroupRef{{OVNName: "sg-1"}}}
	annotations := func() map[string]any {
		vm := BuildResources("vms", "sc", plan).VirtualMachine
		a, _, _ := unstructured.NestedMap(vm, "spec", "template", "metadata", "annotations")
		return a
	}
	prefix := nadProvider("vms", subnet) + ".kubernetes.io/"
	if a := annotations(); a[prefix+"ip_address"] != "10.0.0.7" || a[prefix+"security_groups"] != "sg-1" {
		t.Errorf("annotations %v", a)
	}
	plan.PrivateIP = ""
	if _, ok := annotations()[prefix+"ip_address"]; ok {
		t.Error("an address nobody chose")
	}
}

func TestInIPRanges(t *testing.T) {
	const ranges = "10.0.0.2,10.0.0.5-10.0.0.9,10.0.0.100-10.0.0.200"
	for ip, want := range map[string]bool{"10.0.0.2": true, "10.0.0.3": false, "10.0.0.5": true, "10.0.0.9": true, "10.0.0.10": false, "10.0.0.20": false, "10.0.0.150": true} {
		if got := inIPRanges(ranges, ip); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
	if inIPRanges("", "10.0.0.2") {
		t.Error("in no range")
	}
}

func TestReserveWaitsForKubeOVN(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		after map[string]any // the status once kube-ovn has taken the reservation in
		want  error
	}{
		{"free", map[string]any{"v4availableIPrange": "10.0.0.8-10.0.0.254"}, nil},
		{"a pod got it first", map[string]any{"v4availableIPrange": "10.0.0.8-10.0.0.254", "v4usingIPrange": "10.0.0.7"}, ErrAddressInUse},
	} {
		client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{ovnSubnets: "SubnetList"}, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "kubeovn.io/v1", "kind": "Subnet", "metadata": map[string]any{"name": "s"},
				"status": map[string]any{"v4availableIPrange": "10.0.0.2-10.0.0.254"},
			}})
		done := make(chan error, 1)
		go func() {
			done <- NewNetworkProvisioner("vms", "external", &DynamicApplier{client: client}).ReserveAddress(ctx, domain.Subnet{OVNSubnetName: "s"}, "10.0.0.7")
		}()
		select {
		case err := <-done:
			t.Fatalf("%s: returned before kube-ovn knew: %v", c.name, err)
		case <-time.After(2 * reservePollInterval):
		}
		subnet, err := client.Resource(ovnSubnets).Get(ctx, "s", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		subnet.Object["status"] = c.after
		if _, err := client.Resource(ovnSubnets).Update(ctx, subnet, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestReserveAndReleaseSubnetIP(t *testing.T) {
	ctx := context.Background()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{ovnSubnets: "SubnetList"}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kubeovn.io/v1", "kind": "Subnet", "metadata": map[string]any{"name": "s"},
			"spec": map[string]any{"excludeIps": []any{"10.0.0.1"}},
		}})
	p := NewNetworkProvisioner("vms", "external", &DynamicApplier{client: client})
	subnet := domain.Subnet{OVNSubnetName: "s"}
	check := func(want ...string) {
		t.Helper()
		got, err := client.Resource(ovnSubnets).Get(ctx, "s", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if ips, _, _ := unstructured.NestedStringSlice(got.Object, "spec", "excludeIps"); !slices.Equal(ips, want) {
			t.Errorf("excluded %v, want %v", ips, want)
		}
	}
	if err := p.ReserveAddress(ctx, subnet, "10.0.0.7"); err != nil {
		t.Fatal(err)
	}
	check("10.0.0.1", "10.0.0.7")
	if err := p.ReleaseAddress(ctx, subnet, "10.0.0.7"); err != nil {
		t.Fatal(err)
	}
	check("10.0.0.1")
	if err := p.ReleaseAddress(ctx, domain.Subnet{OVNSubnetName: "gone"}, "10.0.0.7"); err != nil {
		t.Errorf("subnet gone: %v", err)
	}
}
