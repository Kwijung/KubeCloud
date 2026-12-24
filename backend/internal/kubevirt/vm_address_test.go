package kubevirt

import (
	"context"
	"net/netip"
	"slices"
	"testing"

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
