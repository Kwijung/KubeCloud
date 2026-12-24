package kubevirt

import (
	"context"
	"strings"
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
		// e reverted onto disk 2; disk 0 and a refused attempt's disk 3 were left behind.
		dvNamed("e-volume", "e", "Succeeded"), dvNamed("e-volume-r2", "e", "Succeeded"), dvNamed("e-volume-r3", "e", "Pending"),
		// f is copying onto disk 1 and CDI says why it waits.
		dvNamed("f-volume", "f", "Succeeded"), dvNamed("f-volume-r1", "f", "SnapshotForSmartCloneInProgress"),
	}
	r := &StatusReader{client: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, lists, objs...), namespace: "kloudia-vms"}
	vols := []domain.Volume{
		{ID: "a", RevertingTo: "s", RevertDisk: 1},
		{ID: "b", DiskGeneration: 1, RevertingTo: "s", RevertDisk: 2},
		{ID: "c", RevertingTo: "s", RevertDisk: 1},
		{ID: "d", RevertingTo: "s", RevertDisk: 1}, // the new disk is not listed yet
		{ID: "e", DiskGeneration: 2, RevertDisk: 3},
		{ID: "f", RevertingTo: "s", RevertDisk: 1},
	}
	states, err := r.VolumeStates(context.Background(), vols)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]VolumeState{
		"a": {Status: VolumeReverting, Message: "no space"},
		"b": {Status: VolumeReverting, Revert: RevertSucceeded},
		"c": {Status: VolumeReverting, Revert: RevertFailed, Message: "no space"},
		"d": {Status: VolumeReverting},
		"f": {Status: VolumeReverting, Message: "no space"},
	}
	for id, w := range want {
		got := states[id]
		got.StaleDisks = nil
		if got.Status != w.Status || got.Revert != w.Revert || got.Message != w.Message {
			t.Errorf("%s: got %+v, want %+v", id, states[id], w)
		}
	}
	// Disks neither in use nor being made are reported for removal.
	if got := states["e"]; got.Status != VolumeAvailable || len(got.StaleDisks) != 2 || got.StaleDisks[0] != 0 || got.StaleDisks[1] != 3 {
		t.Fatalf("e: %+v", got)
	}
	for _, id := range []string{"a", "b", "c", "d", "f"} {
		if len(states[id].StaleDisks) != 0 {
			t.Errorf("%s: unexpected stale disks %v", id, states[id].StaleDisks)
		}
	}
}

func deletedNames(applier *recordingApplier) []string {
	var names []string
	for _, r := range applier.deletedResources {
		names = append(names, r["kind"].(string)+"/"+r["metadata"].(map[string]any)["name"].(string))
	}
	return names
}

// Deleting a volume removes every disk it ever had, so none outlives it.
func TestDeleteVolumeRemovesEveryDisk(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	v := testVolume("platform-data-01", 1)
	v.DiskGeneration, v.RevertDisk = 1, 2
	if err := p.DeleteVolume(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(deletedNames(applier), ",")
	for _, name := range []string{"platform-data-01-volume", "platform-data-01-volume-r1", "platform-data-01-volume-r2"} {
		if !strings.Contains(got, "DataVolume/"+name+",") && !strings.HasSuffix(got, "DataVolume/"+name) || !strings.Contains(got, "PersistentVolumeClaim/"+name) {
			t.Fatalf("%s not deleted: %s", name, got)
		}
	}
}

func TestDeleteVolumeDiskRemovesOneDisk(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	v := testVolume("platform-data-01", 1)
	v.DiskGeneration = 2
	if err := p.DeleteVolumeDisk(context.Background(), v, 1); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(deletedNames(applier), ","); got != "DataVolume/platform-data-01-volume-r1,PersistentVolumeClaim/platform-data-01-volume-r1" {
		t.Fatalf("deleted %s", got)
	}
}
