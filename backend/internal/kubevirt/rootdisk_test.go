package kubevirt

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func TestRootDiskNames(t *testing.T) {
	if got := RootDiskName("platform-web-01", 0); got != "platform-web-01-rootdisk" {
		t.Fatalf("generation 0: %s", got)
	}
	if got := RootDiskName("platform-web-01", 2); got != "platform-web-01-rootdisk-r2" {
		t.Fatalf("generation 2: %s", got)
	}
	for name, want := range map[string]int{"platform-web-01-rootdisk": 0, "platform-web-01-rootdisk-r7": 7} {
		if got, ok := rootDiskGeneration("platform-web-01", name); !ok || got != want {
			t.Fatalf("%s: %d %v", name, got, ok)
		}
	}
	// Another VM's disks, and names that only look alike, are not this VM's.
	for _, name := range []string{"platform-web-01-rootdisk-rootdisk", "platform-web-01-rootdisk-r0", "platform-web-01-rootdisk-r01", "platform-web-01-volume", "platform-web-012-rootdisk"} {
		if _, ok := rootDiskGeneration("platform-web-01", name); ok {
			t.Fatalf("%s taken as web-01's disk", name)
		}
	}
}

func rootPlan(generation int) domain.VirtualMachineProvisioningPlan {
	return domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", CPU: 1, MemoryBytes: 1 << 30, RootDiskBytes: 10 << 30, RootDiskGeneration: generation},
		Image:          domain.Image{SourceURL: "http://example/cirros.img"},
	}
}

func rootVolumeOf(vm map[string]any) map[string]any {
	for _, v := range templateSpec(vm)["volumes"].([]any) {
		if m := v.(map[string]any); m["name"] == "rootdisk" {
			return m
		}
	}
	return nil
}

func TestBuildResourcesUsesGeneration(t *testing.T) {
	res := BuildResources("kloudia-vms", "kvirt", rootPlan(1))
	if name := res.DataVolume["metadata"].(map[string]any)["name"]; name != "platform-web-01-rootdisk-r1" {
		t.Fatalf("data volume %v", name)
	}
	if name := rootVolumeOf(res.VirtualMachine)["dataVolume"].(map[string]any)["name"]; name != "platform-web-01-rootdisk-r1" {
		t.Fatalf("vm volume %v", name)
	}
}

func TestRootSnapshotSourceFollowsGeneration(t *testing.T) {
	s := domain.Snapshot{ID: "platform-s1-abc", ProjectID: "platform", Source: domain.SnapshotSourceRootDisk, VMID: "platform-web-01", VMDiskGeneration: 2}
	src := BuildVolumeSnapshot("kloudia-vms", "", s)["spec"].(map[string]any)["source"].(map[string]any)["persistentVolumeClaimName"]
	if src != "platform-web-01-rootdisk-r2" {
		t.Fatalf("source %v", src)
	}
}

func TestBuildRootRevertDataVolume(t *testing.T) {
	vm := domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", RootDiskBytes: 10 << 30, RootDiskGeneration: 1, RevertDisk: 3, RevertingTo: "platform-s1-abc"}
	dv := BuildRootRevertDataVolume("kloudia-vms", "kvirt", "", vm)
	if name := dv["metadata"].(map[string]any)["name"]; name != "platform-web-01-rootdisk-r3" {
		t.Fatalf("name %v", name)
	}
	spec := dv["spec"].(map[string]any)
	if !reflect.DeepEqual(spec["source"], map[string]any{"snapshot": map[string]any{"namespace": "kloudia-vms", "name": "platform-s1-abc-snapshot"}}) {
		t.Fatalf("source %v", spec["source"])
	}
	if size := spec["pvc"].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)["storage"]; size != "10Gi" {
		t.Fatalf("size %v", size)
	}
}

func TestDeleteVirtualMachineRemovesEveryRootDisk(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	vm := domain.VirtualMachine{ID: "platform-web-01", RootDiskGeneration: 1, RevertDisk: 2}
	if err := p.DeleteVirtualMachine(context.Background(), vm); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(deletedNames(applier), ",")
	if !strings.HasPrefix(got, "VirtualMachine/platform-web-01,") {
		t.Fatalf("the VM goes first: %s", got)
	}
	for _, name := range []string{"platform-web-01-rootdisk", "platform-web-01-rootdisk-r1", "platform-web-01-rootdisk-r2"} {
		if !strings.Contains(got, "DataVolume/"+name+",") || !strings.Contains(got, "PersistentVolumeClaim/"+name) {
			t.Fatalf("%s not deleted: %s", name, got)
		}
	}
}

func TestUseRootDiskSwapsVolume(t *testing.T) {
	vm := BuildResources("kloudia-vms", "kvirt", rootPlan(0)).VirtualMachine
	AttachVolumeToSpec(vm, testVolume("platform-data-01", 1))
	applier := &recordingApplier{vm: vm}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	if err := p.UseRootDisk(context.Background(), domain.VirtualMachine{ID: "platform-web-01"}, 2); err != nil {
		t.Fatal(err)
	}
	if name := rootVolumeOf(vm)["dataVolume"].(map[string]any)["name"]; name != "platform-web-01-rootdisk-r2" {
		t.Fatalf("root volume %v", name)
	}
	volumes := templateSpec(vm)["volumes"].([]any)
	if !hasNamed(volumes, volumeDiskName("platform-data-01")) || len(volumes) != 2 {
		t.Fatalf("other volumes changed: %v", volumes)
	}
	if err := p.UseRootDisk(context.Background(), domain.VirtualMachine{ID: "platform-web-01"}, 2); err != nil {
		t.Fatalf("again: %v", err)
	}
	missing := NewProvisioner("kloudia-vms", "kvirt", &recordingApplier{})
	if err := missing.UseRootDisk(context.Background(), domain.VirtualMachine{ID: "platform-web-01"}, 2); err == nil {
		t.Fatal("a missing VM must be an error")
	}
}

func rootDV(name, phase string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cdi.kubevirt.io/v1beta1", "kind": "DataVolume",
		"metadata": map[string]any{"name": name, "namespace": "kloudia-vms"},
		"status":   map[string]any{"phase": phase, "conditions": []any{map[string]any{"type": "Running", "status": "False", "message": "waiting for snapshot"}}},
	}}
}

func TestRootDiskStates(t *testing.T) {
	scheme := runtime.NewScheme()
	lists := map[schema.GroupVersionResource]string{{Group: "cdi.kubevirt.io", Version: "v1beta1", Resource: "datavolumes"}: "DataVolumeList"}
	objs := []runtime.Object{
		rootDV("p-a-rootdisk", "Succeeded"),
		rootDV("p-b-rootdisk", "ImportInProgress"),
		rootDV("p-c-rootdisk", "Succeeded"), rootDV("p-c-rootdisk-r1", "Succeeded"),
		rootDV("p-d-rootdisk", "Succeeded"), rootDV("p-d-rootdisk-r1", "Failed"),
		rootDV("p-e-rootdisk", "Succeeded"), rootDV("p-e-rootdisk-r1", "SnapshotForSmartCloneInProgress"),
		// f is on disk 2; disk 0 and a refused attempt's disk 3 were left behind.
		rootDV("p-f-rootdisk", "Succeeded"), rootDV("p-f-rootdisk-r2", "Succeeded"), rootDV("p-f-rootdisk-r3", "Pending"),
		rootDV("p-x-volume", "Succeeded"),
	}
	r := &StatusReader{client: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, lists, objs...), namespace: "kloudia-vms"}
	vms := []domain.VirtualMachine{
		{ID: "p-a"}, {ID: "p-b"},
		{ID: "p-c", RevertingTo: "s", RevertDisk: 1},
		{ID: "p-d", RevertingTo: "s", RevertDisk: 1},
		{ID: "p-e", RevertingTo: "s", RevertDisk: 1},
		{ID: "p-f", RootDiskGeneration: 2, RevertDisk: 3},
		{ID: "p-g", RevertingTo: "s", RevertDisk: 1}, // nothing listed yet
	}
	states, err := r.RootDiskStates(context.Background(), vms)
	if err != nil {
		t.Fatal(err)
	}
	check := func(id string, want RootDiskState) {
		t.Helper()
		got := states[id]
		if got.Ready != want.Ready || got.Revert != want.Revert || got.Message != want.Message || !reflect.DeepEqual(got.StaleDisks, want.StaleDisks) {
			t.Errorf("%s: got %+v, want %+v", id, got, want)
		}
	}
	check("p-a", RootDiskState{Ready: true})
	check("p-b", RootDiskState{})
	check("p-c", RootDiskState{Ready: true, Revert: RevertSucceeded})
	check("p-d", RootDiskState{Ready: true, Revert: RevertFailed, Message: "waiting for snapshot"})
	check("p-e", RootDiskState{Ready: true, Message: "waiting for snapshot"})
	check("p-f", RootDiskState{Ready: true, StaleDisks: []int{0, 3}})
	check("p-g", RootDiskState{})
}

// A reverted root disk keeps the access mode root disks are made with, so the VM can still live-migrate.
func TestRootRevertDiskKeepsAccessMode(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	p.SetDiskAccessMode("ReadWriteMany")
	vm := domain.VirtualMachine{ID: "platform-web-01", RootDiskBytes: 10 << 30, RevertDisk: 1, RevertingTo: "platform-s1-abc"}
	if err := p.CreateRootRevertDisk(context.Background(), vm); err != nil {
		t.Fatal(err)
	}
	modes := applier.resources[0]["spec"].(map[string]any)["pvc"].(map[string]any)["accessModes"]
	if !reflect.DeepEqual(modes, []any{"ReadWriteMany"}) {
		t.Fatalf("access modes %v", modes)
	}
}
