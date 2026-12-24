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

func TestVolumeClaimNameByGeneration(t *testing.T) {
	if got := VolumeClaimName("platform-data-01", 0); got != "platform-data-01-volume" {
		t.Fatalf("generation 0: %s", got)
	}
	if got := VolumeClaimName("platform-data-01", 3); got != "platform-data-01-volume-r3" {
		t.Fatalf("generation 3: %s", got)
	}
}

// Everything that names a volume's disk follows its generation; what the guest sees does not change.
func TestDiskGenerationNamesTheDisk(t *testing.T) {
	v := testVolume("platform-data-01", 20)
	v.DiskGeneration = 2
	if dv := BuildVolumeDataVolume("kloudia-vms", "kvirt", "", v); dv["metadata"].(map[string]any)["name"] != "platform-data-01-volume-r2" {
		t.Fatalf("data volume %v", dv["metadata"])
	}
	vm := testVMSpec()
	AttachVolumeToSpec(vm, v)
	spec := templateSpec(vm)
	vols := spec["volumes"].([]any)
	last := vols[len(vols)-1].(map[string]any)
	if last["dataVolume"].(map[string]any)["name"] != "platform-data-01-volume-r2" || last["name"] != volumeDiskName(v.ID) {
		t.Fatalf("attached %v", last)
	}
	s := domain.Snapshot{ID: "platform-s-1", ProjectID: "platform", VolumeID: v.ID, VolumeDiskGeneration: 2}
	src := BuildVolumeSnapshot("kloudia-vms", "", s)["spec"].(map[string]any)["source"].(map[string]any)
	if src["persistentVolumeClaimName"] != "platform-data-01-volume-r2" {
		t.Fatalf("snapshot source %v", src)
	}
}

func TestBuildRevertDataVolume(t *testing.T) {
	v := testVolume("platform-data-01", 20)
	v.DiskGeneration = 1
	v.RevertDisk = 4 // earlier attempts were cancelled
	v.RevertingTo = "platform-s-1"
	dv := BuildRevertDataVolume("kloudia-vms", "kvirt", "", v)
	if dv["metadata"].(map[string]any)["name"] != "platform-data-01-volume-r4" {
		t.Fatalf("name %v", dv["metadata"])
	}
	src := dv["spec"].(map[string]any)["source"].(map[string]any)["snapshot"].(map[string]any)
	if src["name"] != SnapshotName("platform-s-1") || src["namespace"] != "kloudia-vms" {
		t.Fatalf("source %v", src)
	}
}

func dvNamed(name, volumeID, phase string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cdi.kubevirt.io/v1beta1", "kind": "DataVolume",
		"metadata": map[string]any{"name": name, "namespace": "kloudia-vms",
			"labels": map[string]any{"kloudia.io/volume": volumeHash(volumeID)}},
		"status": map[string]any{"phase": phase, "conditions": []any{map[string]any{"type": "Running", "status": "False", "message": "no space"}}},
	}}
}

func TestVolumeStatesWhileReverting(t *testing.T) {
	scheme := runtime.NewScheme()
	lists := map[schema.GroupVersionResource]string{
		{Group: "cdi.kubevirt.io", Version: "v1beta1", Resource: "datavolumes"}:    "DataVolumeList",
		{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}: "VirtualMachineInstanceList",
	}
	objs := []runtime.Object{
		dvNamed("a-volume", "a", "Succeeded"), dvNamed("a-volume-r1", "a", "ImportInProgress"),
		dvNamed("b-volume-r1", "b", "Succeeded"), dvNamed("b-volume-r2", "b", "Succeeded"),
		dvNamed("c-volume", "c", "Succeeded"), dvNamed("c-volume-r1", "c", "Failed"),
		dvNamed("d-volume", "d", "Succeeded"),
	}
	r := &StatusReader{client: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, lists, objs...), namespace: "kloudia-vms"}
	vols := []domain.Volume{
		{ID: "a", RevertingTo: "s", RevertDisk: 1},
		{ID: "b", DiskGeneration: 1, RevertingTo: "s", RevertDisk: 2},
		{ID: "c", RevertingTo: "s", RevertDisk: 1},
		{ID: "d", RevertingTo: "s", RevertDisk: 1}, // the new disk is not listed yet
	}
	states, err := r.VolumeStates(context.Background(), vols)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]VolumeState{
		"a": {Status: VolumeReverting},
		"b": {Status: VolumeReverting, Revert: RevertSucceeded},
		"c": {Status: VolumeReverting, Revert: RevertFailed, Message: "no space"},
		"d": {Status: VolumeReverting},
	}
	for id, w := range want {
		if states[id] != w {
			t.Errorf("%s: got %+v, want %+v", id, states[id], w)
		}
	}
}
