package kubevirt

import (
	"context"
	"reflect"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func policyRoute(priority int64, match string) map[string]any {
	return map[string]any{"priority": priority, "match": match, "action": "reroute", "nextHopIP": "10.0.0.9"}
}

// Routes of priorities this version does not use stay; its own are replaced.
func TestPatchVPCRoutesKeepsRoutesOfOtherVersions(t *testing.T) {
	const newer = int64(12345)
	vpc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kubeovn.io/v1", "kind": "Vpc",
		"metadata": map[string]any{"name": "vpc-x", "finalizers": []any{"kube-ovn"}},
		"spec": map[string]any{"policyRoutes": []any{
			policyRoute(egressPolicyPriority, "ip4.src == 10.0.0.0/24"),
			policyRoute(newer, "ip4.dst == 1.2.3.4"),
			policyRoute(floatingIPPolicyPriority, "ip4.src == 10.0.0.5"),
		}},
	}}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{ovnVPCs: "VpcList"}, vpc)
	conflicts := 1
	client.PrependReactor("patch", "vpcs", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts--; conflicts >= 0 {
			return true, nil, apierrors.NewConflict(ovnVPCs.GroupResource(), "vpc-x", nil)
		}
		return false, nil, nil
	})
	a := &DynamicApplier{client: client}
	matches := func() []string {
		t.Helper()
		got, err := client.Resource(ovnVPCs).Get(context.Background(), "vpc-x", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.GetFinalizers()) != 1 {
			t.Errorf("finalizers %v", got.GetFinalizers())
		}
		list, _, _ := unstructured.NestedSlice(got.Object, "spec", "policyRoutes")
		out := []string{}
		for _, r := range list {
			out = append(out, r.(map[string]any)["match"].(string))
		}
		return out
	}

	if err := a.PatchVPCRoutes(context.Background(), BuildVPCEgressRoutePatch("vpc-x", "10.0.0.254", []string{"10.0.1.0/24"})); err != nil {
		t.Fatal(err)
	}
	if got, want := matches(), []string{"ip4.src == 10.0.1.0/24", "ip4.dst == 1.2.3.4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("routes %v, want %v", got, want)
	}
	if err := a.PatchVPCRoutes(context.Background(), BuildVPCEgressRoutePatch("vpc-x", "", nil)); err != nil {
		t.Fatal(err)
	}
	if got, want := matches(), []string{"ip4.dst == 1.2.3.4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after clearing: routes %v, want %v", got, want)
	}
	// Deleting a subnet of a Vpc that is gone relies on this error.
	if err := a.PatchVPCRoutes(context.Background(), BuildVPCEgressRoutePatch("gone", "", nil)); !apierrors.IsNotFound(err) {
		t.Errorf("missing vpc: %v", err)
	}
}
