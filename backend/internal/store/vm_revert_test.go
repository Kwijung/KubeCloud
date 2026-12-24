package store

import (
	"errors"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestRootDiskSnapshotRecordsVM(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "rs-"+sfx)
	vm.RootDiskGeneration = 2 // as after two reverts; the snapshot reads that disk
	s, err := db.CreateRootDiskSnapshot(ctx, "platform", "rs-snap-"+sfx, vm)
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != domain.SnapshotSourceRootDisk || s.VMID != vm.ID || s.VMName != vm.Name || s.VolumeID != "" ||
		s.SizeBytes != vm.RootDiskBytes || s.VMDiskGeneration != 2 {
		t.Fatalf("snapshot %+v of %+v", s, vm)
	}
	got, err := db.GetSnapshot(ctx, "platform", s.ID)
	if err != nil || got.Source != domain.SnapshotSourceRootDisk || got.VMID != vm.ID || got.VMName != vm.Name {
		t.Fatalf("read back %v %+v", err, got)
	}
	if list, err := db.ListSnapshotsOfVM(ctx, "platform", vm.ID); err != nil || len(list) != 1 || list[0].ID != s.ID {
		t.Fatalf("of vm: %v %+v", err, list)
	}
	if list, err := db.ListUnreadySnapshotsOfVM(ctx, "platform", vm.ID); err != nil || len(list) != 1 {
		t.Fatalf("unready: %v %+v", err, list)
	}
	if err := db.MarkSnapshotReady(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.ListUnreadySnapshotsOfVM(ctx, "platform", vm.ID); len(list) != 0 {
		t.Fatalf("ready snapshot still unready: %+v", list)
	}
	// Volume snapshots say where they come from too.
	v := createTestVolume(t, db, ctx, "platform", "rsv-"+sfx)
	vs, err := db.CreateSnapshot(ctx, "platform", "rsv-snap-"+sfx, v)
	if err != nil || vs.Source != domain.SnapshotSourceVolume || vs.VMID != "" {
		t.Fatalf("volume snapshot %v %+v", err, vs)
	}
}

// The VM ID is made of the project and the name alone, so a VM created again under the same name must not
// take over the snapshots of the one deleted.
func TestDeletingVMUnlinksItsSnapshots(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "ru-"+sfx)
	s, err := db.CreateRootDiskSnapshot(ctx, "platform", "ru-snap-"+sfx, vm)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", vm.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetSnapshot(ctx, "platform", s.ID)
	if err != nil || got.VMID != "" || got.VMName != vm.Name || got.Source != domain.SnapshotSourceRootDisk {
		t.Fatalf("after delete %v %+v", err, got)
	}
	again := createTestVM(t, db, ctx, "platform", "ru-"+sfx)
	if again.ID != vm.ID {
		t.Fatalf("expected the same ID, got %s and %s", vm.ID, again.ID)
	}
	if list, err := db.ListSnapshotsOfVM(ctx, "platform", again.ID); err != nil || len(list) != 0 {
		t.Fatalf("new VM sees old snapshots: %v %+v", err, list)
	}
}

func TestVMRevertSwapsDiskOnFinish(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "vr-"+sfx)
	var seen domain.VirtualMachine
	got, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-a", func(cur domain.VirtualMachine) error { seen = cur; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.RevertingTo != "snap-a" || got.RevertDisk != 1 || seen.RevertDisk != 1 || seen.RevertingTo != "snap-a" || got.RootDiskGeneration != 0 {
		t.Fatalf("start %+v (cluster saw %+v)", got, seen)
	}
	if _, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-b", func(domain.VirtualMachine) error { return nil }); !errors.Is(err, ErrVMReverting) {
		t.Fatalf("second: %v", err)
	}
	if list, err := db.ListVMsRevertingTo(ctx, "platform", "snap-a"); err != nil || len(list) == 0 {
		t.Fatalf("reverting to: %v %+v", err, list)
	}
	if _, err := db.FinishVMRevert(ctx, "platform", vm.ID, 2); !errors.Is(err, ErrVMRevertChanged) {
		t.Fatalf("finish other attempt: %v", err)
	}
	old, err := db.FinishVMRevert(ctx, "platform", vm.ID, 1)
	if err != nil || old.RootDiskGeneration != 0 {
		t.Fatalf("finish: %v %+v", err, old)
	}
	after, _ := db.GetVirtualMachine(ctx, "platform", vm.ID)
	if after.RootDiskGeneration != 1 || after.RevertingTo != "" || after.RevertDisk != 1 {
		t.Fatalf("after %+v", after)
	}
	next, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-a", func(domain.VirtualMachine) error { return nil })
	if err != nil || next.RevertDisk != 2 {
		t.Fatalf("next %v %+v", err, next)
	}
}

func TestVMRevertKeepsNumberWhenClusterRefuses(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "vk-"+sfx)
	boom := errors.New("refused")
	if _, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-a", func(domain.VirtualMachine) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("start: %v", err)
	}
	after, _ := db.GetVirtualMachine(ctx, "platform", vm.ID)
	if after.RevertingTo != "" || after.RevertDisk != 1 || after.RootDiskGeneration != 0 {
		t.Fatalf("after refusal %+v", after)
	}
	next, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-a", func(domain.VirtualMachine) error { return nil })
	if err != nil || next.RevertDisk != 2 {
		t.Fatalf("next %v %+v", err, next)
	}
}

func TestVMRevertEndAndRetry(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "ve-"+sfx)
	if _, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-a", func(domain.VirtualMachine) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := db.EndVMRevert(ctx, "platform", vm.ID, 0, "stale"); !errors.Is(err, ErrVMRevertChanged) {
		t.Fatalf("stale end: %v", err)
	}
	if err := db.EndVMRevert(ctx, "platform", vm.ID, 1, "no space"); err != nil {
		t.Fatal(err)
	}
	after, _ := db.GetVirtualMachine(ctx, "platform", vm.ID)
	if after.RevertingTo != "" || after.RevertError != "no space" || after.RootDiskGeneration != 0 {
		t.Fatalf("after end %+v", after)
	}
	next, err := db.StartVMRevert(ctx, "platform", vm.ID, "snap-a", func(domain.VirtualMachine) error { return nil })
	if err != nil || next.RevertDisk != 2 || next.RevertError != "" {
		t.Fatalf("retry %v %+v", err, next)
	}
	if err := db.EndVMRevert(ctx, "platform", vm.ID, 2, ""); err != nil {
		t.Fatal(err)
	}
	if again, _ := db.GetVirtualMachine(ctx, "platform", vm.ID); again.RevertError != "" || again.RevertingTo != "" {
		t.Fatalf("cancel %+v", again)
	}
}
