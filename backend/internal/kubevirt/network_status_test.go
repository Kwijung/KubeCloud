package kubevirt

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func ovnObject(kind, name string, status map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kubeovn.io/v1", "kind": kind, "metadata": map[string]any{"name": name}}}
	if status != nil {
		obj.Object["status"] = status
	}
	return obj
}

func TestNetworkAndSubnetStatus(t *testing.T) {
	objects := []runtime.Object{
		ovnObject("Vpc", "vpc-ready", map[string]any{"standby": true}),
		ovnObject("Vpc", "vpc-new", nil),
		ovnObject("Subnet", "sub-ready", map[string]any{"conditions": []any{
			map[string]any{"type": "Validated", "status": "True"},
			map[string]any{"type": "Ready", "status": "True", "reason": "SetPrivateLogicalSwitchSuccess"},
		}}),
		ovnObject("Subnet", "sub-failed", map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "CreateLogicalSwitchFailed", "message": "cidr conflict"},
		}}),
		ovnObject("Subnet", "sub-waiting", map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "NoReadyGateway"},
		}}),
		ovnObject("Subnet", "sub-new", nil),
		ovnObject("Subnet", "sub-unobserved", map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "Unknown", "message": "Not Observed"},
		}}),
	}
	scheme := runtime.NewScheme()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		ovnVPCs: "VpcList", ovnSubnets: "SubnetList",
	}, objects...)
	reader := NewStatusReader("kloudia-vms", "", client)
	ctx := context.Background()

	if ok, err := reader.HasExternalNetwork(ctx, "sub-ready"); !ok || err != nil {
		t.Errorf("external network present: %v %v", ok, err)
	}
	if ok, err := reader.HasExternalNetwork(ctx, "ovn-vpc-external-network"); ok || err != nil {
		t.Errorf("external network absent: %v %v", ok, err)
	}
	for name, want := range map[string]string{"vpc-ready": "Ready", "vpc-new": "Provisioning", "vpc-gone": "Missing"} {
		got, _, err := reader.GetNetworkStatus(ctx, domain.Network{OVNVPCName: name})
		if err != nil || got != want {
			t.Errorf("vpc %s: %q %v, want %q", name, got, err, want)
		}
	}
	for name, want := range map[string][2]string{
		"sub-ready":      {"Ready", ""},
		"sub-failed":     {"Failed", "cidr conflict"},
		"sub-waiting":    {"Provisioning", ""},
		"sub-new":        {"Provisioning", ""},
		"sub-unobserved": {"Provisioning", ""},
		"sub-gone":       {"Missing", ""},
	} {
		got, message, err := reader.GetSubnetStatus(ctx, domain.Subnet{OVNSubnetName: name})
		if err != nil || got != want[0] || message != want[1] {
			t.Errorf("subnet %s: %q %q %v, want %v", name, got, message, err, want)
		}
	}
}
