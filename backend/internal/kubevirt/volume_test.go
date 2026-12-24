package kubevirt

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func testVolume(id string, gib int64) domain.Volume {
	return domain.Volume{ID: id, ProjectID: "platform", Name: strings.TrimPrefix(id, "platform-"), SizeBytes: gib << 30}
}

func testVMSpec() map[string]any {
	return BuildResources("kloudia-vms", "kvirt", domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", CPU: 1, MemoryBytes: 1 << 30, RootDiskBytes: 2 << 30},
		Image:          domain.Image{SourceURL: "https://example.invalid/img"},
		CloudInit:      &domain.CloudInitConfig{Username: "dev", Password: "pw"},
	}).VirtualMachine
}

func specLists(vm map[string]any) ([]any, []any) {
	spec := vm["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	return spec["domain"].(map[string]any)["devices"].(map[string]any)["disks"].([]any), spec["volumes"].([]any)
}

func namesOf(items []any) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.(map[string]any)["name"].(string))
	}
	return out
}

func TestBuildVolumeDataVolumeIsBlank(t *testing.T) {
	dv := BuildVolumeDataVolume("kloudia-vms", "kvirt", "", testVolume("platform-data-01", 20))
	meta := dv["metadata"].(map[string]any)
	if meta["name"] != "platform-data-01-volume" || meta["namespace"] != "kloudia-vms" {
		t.Fatalf("metadata %#v", meta)
	}
	if _, ok := meta["ownerReferences"]; ok {
		t.Fatal("a volume DataVolume must not be owned by anything")
	}
	if l := meta["labels"].(map[string]any); l["kloudia.io/project"] != "platform" || l["kloudia.io/volume"] != volumeHash("platform-data-01") {
		t.Fatalf("labels %#v", l)
	}
	spec := dv["spec"].(map[string]any)
	if !reflect.DeepEqual(spec["source"], map[string]any{"blank": map[string]any{}}) {
		t.Fatalf("source %#v", spec["source"])
	}
	if _, ok := spec["pvc"]; ok {
		t.Fatal("size must be requested with spec.storage so the guest sees the full size")
	}
	storage := spec["storage"].(map[string]any)
	if storage["storageClassName"] != "kvirt" || !reflect.DeepEqual(storage["accessModes"], []any{"ReadWriteOnce"}) {
		t.Fatalf("storage %#v", storage)
	}
	if got := storage["resources"].(map[string]any)["requests"].(map[string]any)["storage"]; got != "20Gi" {
		t.Fatalf("size %v", got)
	}
	rwx := BuildVolumeDataVolume("kloudia-vms", "kvirt", "ReadWriteMany", testVolume("platform-data-01", 20))
	if m := rwx["spec"].(map[string]any)["storage"].(map[string]any)["accessModes"]; !reflect.DeepEqual(m, []any{"ReadWriteMany"}) {
		t.Fatalf("access mode %#v", m)
	}
}

func TestVolumeSerialIsShortAndStable(t *testing.T) {
	a, b := volumeSerial("platform-data-01"), volumeSerial("platform-data-01")
	if a != b || len(a) != 15 || !strings.HasPrefix(a, "kv-") {
		t.Fatalf("serial %q %q", a, b)
	}
	if a == volumeSerial("platform-data-02") {
		t.Fatal("different volumes got the same serial")
	}
	if VolumeDevicePath("platform-data-01") != "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_"+a {
		t.Fatalf("device path %q", VolumeDevicePath("platform-data-01"))
	}
}

func TestAttachVolumeToSpecAddsHotpluggablePair(t *testing.T) {
	vm := testVMSpec()
	v := testVolume("platform-data-01", 20)
	if !AttachVolumeToSpec(vm, v) {
		t.Fatal("first attach should change the spec")
	}
	if AttachVolumeToSpec(vm, v) {
		t.Fatal("second attach should not change the spec")
	}
	disks, volumes := specLists(vm)
	name := volumeDiskName(v.ID)
	if len(disks) != 3 || len(volumes) != 3 {
		t.Fatalf("expected rootdisk, cloudinitdisk and one volume, got %v %v", namesOf(disks), namesOf(volumes))
	}
	disk := disks[2].(map[string]any)
	if disk["name"] != name || disk["serial"] != volumeSerial(v.ID) || !reflect.DeepEqual(disk["disk"], map[string]any{"bus": "scsi"}) {
		t.Fatalf("disk %#v", disk)
	}
	vol := volumes[2].(map[string]any)
	if vol["name"] != name || !reflect.DeepEqual(vol["dataVolume"], map[string]any{"name": "platform-data-01-volume", "hotpluggable": true}) {
		t.Fatalf("volume %#v", vol)
	}
}

func TestDetachVolumeIsIdempotent(t *testing.T) {
	vm := testVMSpec()
	AttachVolumeToSpec(vm, testVolume("platform-data-01", 20))
	AttachVolumeToSpec(vm, testVolume("platform-data-02", 5))
	if !DetachVolumeFromSpec(vm, "platform-data-01") {
		t.Fatal("detach should change the spec")
	}
	if DetachVolumeFromSpec(vm, "platform-data-01") {
		t.Fatal("second detach should not change the spec")
	}
	disks, volumes := specLists(vm)
	want := []string{"rootdisk", "cloudinitdisk", volumeDiskName("platform-data-02")}
	if !reflect.DeepEqual(namesOf(disks), want) || !reflect.DeepEqual(namesOf(volumes), want) {
		t.Fatalf("after detach disks %v volumes %v, want %v", namesOf(disks), namesOf(volumes), want)
	}
}

func TestBuildResourcesAttachesPlanVolumes(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", CPU: 1, MemoryBytes: 1 << 30, RootDiskBytes: 2 << 30},
		Image:          domain.Image{SourceURL: "https://example.invalid/img"},
		Volumes:        []domain.Volume{testVolume("platform-a", 1), testVolume("platform-b", 2)},
	}
	disks, volumes := specLists(BuildResources("kloudia-vms", "kvirt", plan).VirtualMachine)
	want := []string{"rootdisk", volumeDiskName("platform-a"), volumeDiskName("platform-b")}
	if !reflect.DeepEqual(namesOf(disks), want) || !reflect.DeepEqual(namesOf(volumes), want) {
		t.Fatalf("disks %v volumes %v, want %v", namesOf(disks), namesOf(volumes), want)
	}
}

func TestProvisionerVolumeLifecycle(t *testing.T) {
	applier := &recordingApplier{vm: testVMSpec()}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	v := testVolume("platform-data-01", 20)
	ctx := context.Background()
	if err := p.CreateVolume(ctx, v); err != nil {
		t.Fatal(err)
	}
	if len(applier.resources) != 1 || applier.resources[0]["kind"] != "DataVolume" {
		t.Fatalf("applied %#v", applier.resources)
	}
	if err := p.AttachVolume(ctx, "platform-web-01", v); err != nil {
		t.Fatal(err)
	}
	if _, vols := specLists(applier.vm); len(vols) != 3 {
		t.Fatalf("expected volume attached, got %v", namesOf(vols))
	}
	if err := p.DetachVolume(ctx, "platform-web-01", v.ID); err != nil {
		t.Fatal(err)
	}
	if _, vols := specLists(applier.vm); len(vols) != 2 {
		t.Fatalf("expected volume detached, got %v", namesOf(vols))
	}
	if err := p.DeleteVolume(ctx, v); err != nil {
		t.Fatal(err)
	}
	if len(applier.deletedResources) != 2 || applier.deletedResources[0]["metadata"].(map[string]any)["name"] != "platform-data-01-volume" {
		t.Fatalf("deleted %#v", applier.deletedResources)
	}
}

func TestDetachVolumeFromMissingVM(t *testing.T) {
	p := NewProvisioner("kloudia-vms", "kvirt", &recordingApplier{})
	if err := p.DetachVolume(context.Background(), "platform-gone", "platform-data-01"); err != nil {
		t.Fatalf("detach from a missing VM should succeed, got %v", err)
	}
	err := p.AttachVolume(context.Background(), "platform-gone", testVolume("platform-data-01", 1))
	if !errors.Is(err, ErrVirtualMachineNotFound) {
		t.Fatalf("attach to a missing VM: expected ErrVirtualMachineNotFound, got %v", err)
	}
}

func TestDeleteVirtualMachineLeavesVolumes(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	if err := p.DeleteVirtualMachine(context.Background(), domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform"}); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range applier.deletedResources {
		names = append(names, r["metadata"].(map[string]any)["name"].(string))
	}
	if !reflect.DeepEqual(names, []string{"platform-web-01", "platform-web-01-rootdisk", "platform-web-01-rootdisk"}) {
		t.Fatalf("deleted %v; volumes must not be deleted with the VM", names)
	}
}

// Label values are capped at 63 characters; a long volume ID must not end up in one.
func TestVolumeDataVolumeLabelsFitLongIDs(t *testing.T) {
	v := testVolume("platform-"+strings.Repeat("a", 63)+"-1a2b3c", 1)
	dv := BuildVolumeDataVolume("kloudia-vms", "kvirt", "", v)
	meta := dv["metadata"].(map[string]any)
	for k, val := range meta["labels"].(map[string]any) {
		if len(val.(string)) > 63 {
			t.Fatalf("label %s is %d characters", k, len(val.(string)))
		}
	}
	if meta["annotations"].(map[string]any)["kloudia.io/volume-id"] != v.ID {
		t.Fatalf("annotations %#v", meta["annotations"])
	}
}

// A finished DataVolume may already be gone, leaving its PVC without an owner; delete both.
func TestDeleteVolumeRemovesDataVolumeAndPVC(t *testing.T) {
	applier := &recordingApplier{}
	p := NewProvisioner("kloudia-vms", "kvirt", applier)
	if err := p.DeleteVolume(context.Background(), testVolume("platform-data-01", 1)); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, r := range applier.deletedResources {
		kinds = append(kinds, r["kind"].(string)+"/"+r["metadata"].(map[string]any)["name"].(string))
	}
	want := []string{"DataVolume/platform-data-01-volume", "PersistentVolumeClaim/platform-data-01-volume"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("deleted %v, want %v", kinds, want)
	}
}
