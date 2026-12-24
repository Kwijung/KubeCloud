package kubevirt

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func attachedIP(name, address, privateIP string) domain.FloatingIP {
	return domain.FloatingIP{ID: "fip-" + name, ProjectID: "platform", Address: address,
		Target: &domain.FloatingIPTarget{Type: "vm", ID: "vm-" + name, PrivateIP: privateIP, OVNName: "kloudia-fip-" + name}}
}

func names(resources []map[string]any) []string {
	out := []string{}
	for _, r := range resources {
		out = append(out, kindOf(r)+"/"+r["metadata"].(map[string]any)["name"].(string))
	}
	return out
}

// routes returns each policy route of a Vpc patch as "match -> next hop @priority".
func routes(t *testing.T, patch map[string]any) map[string]any {
	t.Helper()
	out := map[string]any{}
	list, _ := patch["spec"].(map[string]any)["policyRoutes"].([]any)
	for _, item := range list {
		r := item.(map[string]any)
		out[r["match"].(string)] = []any{r["nextHopIP"], r["priority"]}
	}
	return out
}

func TestFloatingIPInNodeEgressMode(t *testing.T) {
	ctx := context.Background()
	applier := &recordingApplier{}
	p := NewNetworkProvisioner("kloudia-vms", "external", applier)
	p.UseNodeEgress("image", nil, nil)
	f := attachedIP("a", "172.31.50.243", "10.0.0.5")
	inDB := []domain.FloatingIP{f}
	p.UseFloatingIPs(func(_ context.Context, vpc string) ([]domain.FloatingIP, error) {
		if vpc != "kloudia-vpc-x" {
			t.Errorf("looked up %s", vpc)
		}
		return inDB, nil
	})
	public := []domain.Subnet{publicSubnet("a", "10.0.0.0/24", 0)}
	public[0].Gateway = "10.0.0.1"
	gateway := floatingIPGatewayName("kloudia-vpc-x")

	if err := p.AttachFloatingIP(ctx, "kloudia-vpc-x", f, public); err != nil {
		t.Fatal(err)
	}
	if got, want := names(applier.ensured), []string{"VpcNatGateway/" + gateway, "IptablesEIP/kloudia-fip-a", "IptablesFIPRule/kloudia-fip-a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("made %v, want %v", got, want)
	}
	if lan := applier.ensured[0]["spec"].(map[string]any)["lanIp"]; lan != "10.0.0.253" {
		t.Errorf("gateway lan ip %v", lan)
	}
	if spec := applier.ensured[1]["spec"]; !reflect.DeepEqual(spec, map[string]any{"natGwDp": gateway, "externalSubnet": "external", "v4ip": "172.31.50.243"}) {
		t.Errorf("eip %v", spec)
	}
	if spec := applier.ensured[2]["spec"]; !reflect.DeepEqual(spec, map[string]any{"eip": "kloudia-fip-a", "internalIp": "10.0.0.5"}) {
		t.Errorf("rule %v", spec)
	}
	both := map[string]any{
		"ip4.src == 10.0.0.0/24": []any{"10.0.0.254", egressPolicyPriority},
		"ip4.src == 10.0.0.5":    []any{"10.0.0.253", floatingIPPolicyPriority},
	}
	if want := []string{public[0].OVNSubnetName + " 10.0.0.254", public[0].OVNSubnetName + " 10.0.0.253"}; !reflect.DeepEqual(applier.reservedIPs, want) {
		t.Errorf("reserved %v, want %v", applier.reservedIPs, want)
	}
	if got := routes(t, applier.patchedResources[0]); !reflect.DeepEqual(got, both) {
		t.Errorf("routes %v", got)
	}

	// A new public subnet rewrites the VPC's routes and must keep the floating IP's.
	second := publicSubnet("b", "10.0.1.0/24", 1)
	if err := p.CreateSubnet(ctx, "kloudia-vpc-x", second, append(public, second)); err != nil {
		t.Fatal(err)
	}
	if got := routes(t, applier.patchedResources[1]); got["ip4.src == 10.0.0.5"] == nil || len(got) != 3 {
		t.Errorf("routes after adding a subnet %v", got)
	}

	other := attachedIP("b", "172.31.50.244", "10.0.0.6")
	inDB = []domain.FloatingIP{f, other} // the database still has the one being detached
	applier.deleteErr = errors.New("still there")
	if err := p.DetachFloatingIP(ctx, "kloudia-vpc-x", f, public); err == nil || len(applier.patchedResources) != 2 {
		t.Errorf("a rule that did not go must fail the detach: %v", err)
	}
	applier.deleteErr = nil
	if err := p.DetachFloatingIP(ctx, "kloudia-vpc-x", f, public); err != nil {
		t.Fatal(err)
	}
	if got := routes(t, applier.patchedResources[2]); got["ip4.src == 10.0.0.5"] != nil || got["ip4.src == 10.0.0.6"] == nil {
		t.Errorf("routes after detaching one of two %v", got)
	}
	if got, want := names(applier.deletedResources), []string{"IptablesFIPRule/kloudia-fip-a", "IptablesEIP/kloudia-fip-a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("deleted %v, want %v", got, want)
	}
	applier.deletedResources = nil
	inDB = []domain.FloatingIP{other}
	if err := p.DetachFloatingIP(ctx, "kloudia-vpc-x", other, public); err != nil {
		t.Fatal(err)
	}
	if got := names(applier.deletedResources); len(got) != 3 || got[2] != "VpcNatGateway/"+gateway {
		t.Errorf("the gateway must go with the last floating ip: %v", got)
	}
	if got := routes(t, applier.patchedResources[3]); len(got) != 1 {
		t.Errorf("routes after the last detach %v", got)
	}
}

func TestFloatingIPInEIPMode(t *testing.T) {
	applier := &recordingApplier{}
	p := NewNetworkProvisioner("kloudia-vms", "external", applier)
	f := attachedIP("a", "172.31.50.243", "10.0.0.5")
	public := []domain.Subnet{publicSubnet("a", "10.0.0.0/24", 0)}
	if err := p.AttachFloatingIP(context.Background(), "kloudia-vpc-x", f, public); err != nil {
		t.Fatal(err)
	}
	if len(applier.ensured) != 2 || applier.ensured[0]["spec"].(map[string]any)["natGwDp"] != "kloudia-vpc-x-natgw" {
		t.Errorf("made %v", applier.ensured)
	}
	if err := p.DetachFloatingIP(context.Background(), "kloudia-vpc-x", f, public); err != nil {
		t.Fatal(err)
	}
	if got := names(applier.deletedResources); len(got) != 2 {
		t.Errorf("the vpc's shared gateway must stay: %v", got)
	}
	if err := p.AttachFloatingIP(context.Background(), "kloudia-vpc-x", f, nil); err == nil {
		t.Error("attached in a vpc without a public subnet")
	}
}

func TestFloatingIPGatewayLanIPSkipsTheSubnetGateway(t *testing.T) {
	for gateway, want := range map[string]string{"10.0.0.1": "10.0.0.253", "10.0.0.254": "10.0.0.252", "10.0.0.253": "10.0.0.252"} {
		got, err := floatingIPGatewayLanIP(domain.Subnet{CIDR: "10.0.0.0/24", Gateway: gateway})
		if err != nil || got != want {
			t.Errorf("gateway %s: %s %v, want %s", gateway, got, err, want)
		}
	}
}

func TestSyncFloatingIPs(t *testing.T) {
	applier := &recordingApplier{floatingIPs: []string{"kloudia-fip-a", "kloudia-fip-gone"}}
	p := NewNetworkProvisioner("kloudia-vms", "external", applier)
	err := p.SyncFloatingIPs(context.Background(), func(context.Context) ([]domain.FloatingIPNetwork, error) {
		return []domain.FloatingIPNetwork{{
			Network:       domain.Network{OVNVPCName: "kloudia-vpc-x"},
			PublicSubnets: []domain.Subnet{publicSubnet("a", "10.0.0.0/24", 0)},
			FloatingIPs:   []domain.FloatingIP{attachedIP("a", "172.31.50.243", "10.0.0.5")},
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(applier.ensured); len(got) != 2 {
		t.Errorf("made %v", got)
	}
	if got, want := names(applier.deletedResources), []string{"IptablesFIPRule/kloudia-fip-gone", "IptablesEIP/kloudia-fip-gone"}; !reflect.DeepEqual(got, want) {
		t.Errorf("deleted %v, want %v", got, want)
	}
}

func TestDynamicFloatingIPs(t *testing.T) {
	object := func(kind, name string, ready bool) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kubeovn.io/v1", "kind": kind,
			"metadata": map[string]any{"name": name, "finalizers": []any{"kubeovn.io/kube-ovn-controller"}}, "status": map[string]any{"ready": ready}}}
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		ovnIptablesEIPs: "IptablesEIPList", ovnIptablesFIPRules: "IptablesFIPRuleList",
	})
	ctx := context.Background()
	add := func(gvr schema.GroupVersionResource, o *unstructured.Unstructured) {
		if err := client.Tracker().Create(gvr, o, ""); err != nil {
			t.Fatal(err)
		}
	}
	add(ovnIptablesEIPs, object("IptablesEIP", "kloudia-fip-a", true))
	add(ovnIptablesEIPs, object("IptablesEIP", "kloudia-fip-c", true))
	add(ovnIptablesEIPs, object("IptablesEIP", "kloudia-subnet-x-eip", true)) // a public subnet's
	add(ovnIptablesFIPRules, object("IptablesFIPRule", "kloudia-fip-a", true))
	add(ovnIptablesFIPRules, object("IptablesFIPRule", "kloudia-fip-b", false))
	applier := &DynamicApplier{client: client}
	if got, err := applier.ListFloatingIPs(ctx); err != nil || !reflect.DeepEqual(got, []string{"kloudia-fip-a", "kloudia-fip-c", "kloudia-fip-b"}) {
		t.Errorf("list %v %v", got, err)
	}
	reader := &StatusReader{client: client}
	if got, err := reader.ReadyFloatingIPs(ctx); err != nil || !reflect.DeepEqual(got, map[string]bool{"kloudia-fip-a": true}) {
		t.Errorf("ready %v %v", got, err)
	}

	// Ensure must not strip what kube-ovn wrote on an existing object.
	eip, _ := BuildFloatingIPResources("gw", "external", attachedIP("a", "172.31.50.243", "10.0.0.5"))
	elsewhere := object("IptablesEIP", "kloudia-fip-a", false).Object
	elsewhere["spec"] = map[string]any{"natGwDp": "another"}
	if err := applier.Ensure(ctx, elsewhere); err == nil {
		t.Error("an eip on another gateway must not count as there")
	}
	existing := object("IptablesEIP", "kloudia-fip-a", true)
	existing.Object["spec"] = eip["spec"]
	if err := client.Tracker().Update(ovnIptablesEIPs, existing, ""); err != nil {
		t.Fatal(err)
	}
	if err := applier.Ensure(ctx, eip); err != nil {
		t.Fatal(err)
	}
	if err := applier.DeleteAndWait(ctx, eip, 0); err != nil { // the fake drops it at once
		t.Fatal(err)
	}
	if err := applier.DeleteAndWait(ctx, eip, time.Minute); err != nil {
		t.Errorf("deleting what is gone: %v", err)
	}
	add(ovnIptablesEIPs, object("IptablesEIP", "kloudia-fip-a", true))

	// One that stays: the wait ends with ctx, and by then the controller was nudged.
	client.PrependReactor("delete", "iptables-eips", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, nil })
	short, cancel := context.WithTimeout(ctx, deleteNudgeInterval+2*deletePollInterval)
	defer cancel()
	if err := applier.DeleteAndWait(short, eip, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("an object that stays: %v", err)
	}
	stuck, err := client.Tracker().Get(ovnIptablesEIPs, "", "kloudia-fip-a")
	if err != nil || stuck.(*unstructured.Unstructured).GetAnnotations()["kloudia.io/delete-retry"] == "" {
		t.Errorf("not nudged: %v %v", stuck, err)
	}
	now := metav1.Now()
	stuck.(*unstructured.Unstructured).SetDeletionTimestamp(&now)
	if err := client.Tracker().Update(ovnIptablesEIPs, stuck, ""); err != nil {
		t.Fatal(err)
	}
	if err := applier.Ensure(ctx, eip); err == nil {
		t.Error("an object being deleted must not count as there")
	}
	got, err := client.Tracker().Get(ovnIptablesEIPs, "", "kloudia-fip-a")
	if err != nil || len(got.(*unstructured.Unstructured).GetFinalizers()) != 1 {
		t.Errorf("finalizers gone: %v %v", got, err)
	}
}

// kube-ovn can make an EIP again right after a detach; attaching the address again must get past it.
func TestAttachReplacesLeftoverEIP(t *testing.T) {
	ctx := context.Background()
	f := domain.FloatingIP{ID: "f", Address: "172.31.50.104", Target: &domain.FloatingIPTarget{OVNName: "kloudia-fip-a", PrivateIP: "10.0.0.2"}}
	eip, rule := BuildFloatingIPResources("gw", "external", f)
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{ovnIptablesEIPs: "IptablesEIPList", ovnIptablesFIPRules: "IptablesFIPRuleList"},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kubeovn.io/v1", "kind": "IptablesEIP",
			"metadata": map[string]any{"name": "kloudia-fip-a", "finalizers": []any{"kubeovn.io/kube-ovn-controller"}},
			"spec":     map[string]any{"natGwDp": "gw", "v4ip": f.Address},
		}})
	if err := NewNetworkProvisioner("vms", "external", &DynamicApplier{client: client}).ensureAll(ctx, eip, rule); err != nil {
		t.Fatal(err)
	}
	got, err := client.Resource(ovnIptablesEIPs).Get(ctx, "kloudia-fip-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if network, _, _ := unstructured.NestedString(got.Object, "spec", "externalSubnet"); network != "external" {
		t.Errorf("the earlier eip is still there: %v", got.Object)
	}
	if _, err := client.Resource(ovnIptablesFIPRules).Get(ctx, "kloudia-fip-a", metav1.GetOptions{}); err != nil {
		t.Error(err)
	}
}

func TestReservingSubnetIPsKeepsTheOthers(t *testing.T) {
	ctx := context.Background()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{ovnSubnets: "SubnetList"},
		&unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "kubeovn.io/v1", "kind": "Subnet", "metadata": map[string]any{"name": "s"},
			"spec": map[string]any{"excludeIps": []any{"10.0.0.1", "10.0.0.254", "10.0.0.200"}},
		}})
	applier := &DynamicApplier{client: client}
	for range 2 { // the second time there is nothing to add
		if err := applier.ReserveSubnetIPs(ctx, "s", []string{"10.0.0.254", "10.0.0.253"}); err != nil {
			t.Fatal(err)
		}
	}
	subnet, err := client.Resource(ovnSubnets).Get(ctx, "s", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := unstructured.NestedStringSlice(subnet.Object, "spec", "excludeIps")
	if want := []string{"10.0.0.1", "10.0.0.254", "10.0.0.200", "10.0.0.253"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reserved %v, want %v", got, want)
	}
	updates := 0
	for _, action := range client.Actions() {
		if action.GetVerb() == "update" {
			updates++
		}
	}
	if updates != 1 {
		t.Errorf("%d updates, want 1", updates)
	}
	if err := applier.ReserveSubnetIPs(ctx, "gone", []string{"10.0.0.254"}); err == nil {
		t.Error("no error for a missing subnet")
	}
}
