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

func gatewayObjects(networkID string, deploymentStatus map[string]any, waitingReason string) []runtime.Object {
	labels := map[string]any{"app.kubernetes.io/component": "egress-gateway", "kloudia.io/network-id": networkID}
	deployment := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": networkID + "-egress", "namespace": "kloudia-vms", "labels": labels},
		"status":   deploymentStatus,
	}}
	objects := []runtime.Object{deployment}
	if waitingReason != "" {
		objects = append(objects, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]any{"name": networkID + "-egress-x", "namespace": "kloudia-vms", "labels": labels},
			"status": map[string]any{"containerStatuses": []any{map[string]any{
				"name": "gateway", "state": map[string]any{"waiting": map[string]any{"reason": waitingReason, "message": "back-off"}},
			}}},
		}})
	}
	return objects
}

func TestPublicSubnetStatusFollowsEgressGateway(t *testing.T) {
	ready := map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	cases := []struct {
		name        string
		objects     []runtime.Object
		subnetType  string
		wantStatus  string
		wantMessage string
	}{
		{"private ignores gateways", gatewayObjects("n1", nil, "CrashLoopBackOff"), "private", "Ready", ""},
		{"no gateway (eip mode)", nil, "public", "Ready", ""},
		{"gateway available", gatewayObjects("n1", map[string]any{"availableReplicas": int64(1), "updatedReplicas": int64(1)}, ""), "public", "Ready", ""},
		{"gateway starting", gatewayObjects("n1", map[string]any{}, ""), "public", "Provisioning", ""},
		{"gateway crash-looping", gatewayObjects("n1", map[string]any{}, "CrashLoopBackOff"), "public", "Failed", "egress gateway: CrashLoopBackOff back-off"},
		{"gateway refused", gatewayObjects("n1", map[string]any{"conditions": []any{
			map[string]any{"type": "ReplicaFailure", "status": "True", "message": "pods are forbidden: violates PodSecurity"},
		}}, ""), "public", "Failed", "egress gateway: pods are forbidden: violates PodSecurity"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objects := append([]runtime.Object{ovnObject("Subnet", "sub", ready)}, tc.objects...)
			client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
				ovnVPCs: "VpcList", ovnSubnets: "SubnetList", deployments: "DeploymentList", corePods: "PodList",
			}, objects...)
			reader := NewStatusReader("kloudia-vms", "", client)
			got, message, err := reader.GetSubnetStatus(context.Background(), domain.Subnet{OVNSubnetName: "sub", NetworkID: "n1", Type: tc.subnetType})
			if err != nil || got != tc.wantStatus || message != tc.wantMessage {
				t.Fatalf("got %q %q %v, want %q %q", got, message, err, tc.wantStatus, tc.wantMessage)
			}
		})
	}
}
