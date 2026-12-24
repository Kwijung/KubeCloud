package store

import (
	"errors"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestRevertSwapsDiskOnFinish(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "rv-"+sfx)
	if v.DiskGeneration != 0 || v.RevertingTo != "" {
		t.Fatalf("new volume %+v", v)
	}
	var seen domain.Volume
	got, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(cur domain.Volume) error { seen = cur; return nil })
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if got.RevertingTo != "snap-a" || seen.RevertingTo != "snap-a" || got.DiskGeneration != 0 || got.RevertDisk != 1 || seen.RevertDisk != 1 {
		t.Fatalf("after start %+v (cluster saw %+v)", got, seen)
	}
	if _, err := db.StartRevert(ctx, "platform", v.ID, "snap-b", func(domain.Volume) error { return nil }); !errors.Is(err, ErrVolumeReverting) {
		t.Fatalf("second revert: %v", err)
	}
	vm := createTestVM(t, db, ctx, "platform", "rvvm-"+sfx)
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); !errors.Is(err, ErrVolumeReverting) {
		t.Fatalf("attach while reverting: %v", err)
	}
	if err := db.DeleteVolume(ctx, "platform", v.ID, noCluster); !errors.Is(err, ErrVolumeReverting) {
		t.Fatalf("delete while reverting: %v", err)
	}
	if list, err := db.ListVolumesRevertingTo(ctx, "platform", "snap-a"); err != nil || !containsVolume(list, v.ID) {
		t.Fatalf("reverting to snap-a: %v %+v", err, list)
	}
	// Finishing another attempt's disk (a cancel and a new revert raced it) changes nothing.
	if _, err := db.FinishRevert(ctx, "platform", v.ID, got.RevertDisk+1); !errors.Is(err, ErrRevertChanged) {
		t.Fatalf("finish another attempt: %v", err)
	}
	old, err := db.FinishRevert(ctx, "platform", v.ID, got.RevertDisk)
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	if old.DiskGeneration != 0 {
		t.Fatalf("old disk %+v", old)
	}
	after, _ := db.GetVolume(ctx, "platform", v.ID)
	if after.DiskGeneration != 1 || after.RevertingTo != "" || after.RevertError != "" {
		t.Fatalf("after finish %+v", after)
	}
}

func TestRevertKeepsVolumeWhenClusterRefuses(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "rvx-"+sfx)
	boom := errors.New("refused")
	if _, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(domain.Volume) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("start: %v", err)
	}
	after, _ := db.GetVolume(ctx, "platform", v.ID)
	if after.RevertingTo != "" || after.DiskGeneration != 0 {
		t.Fatalf("after refused start %+v", after)
	}
	// The refused attempt's number stays taken: the cluster may have made that disk before it failed.
	if after.RevertDisk != 1 {
		t.Fatalf("a refused attempt should keep its disk number, got %d", after.RevertDisk)
	}
	next, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(domain.Volume) error { return nil })
	if err != nil || next.RevertDisk != 2 {
		t.Fatalf("next attempt: %v %+v", err, next)
	}
}

func TestRevertFailsOrCancels(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "rvf-"+sfx)
	first, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(domain.Volume) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EndRevert(ctx, "platform", v.ID, first.RevertDisk, "no space left"); err != nil {
		t.Fatalf("fail: %v", err)
	}
	after, _ := db.GetVolume(ctx, "platform", v.ID)
	if after.RevertingTo != "" || after.RevertError != "no space left" || after.DiskGeneration != 0 {
		t.Fatalf("after failure %+v", after)
	}
	// A new revert clears the old error; cancelling leaves none.
	second, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(cur domain.Volume) error {
		if cur.RevertError != "" {
			t.Errorf("error kept into the new revert: %+v", cur)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EndRevert(ctx, "platform", v.ID, first.RevertDisk, "late failure of the first"); !errors.Is(err, ErrRevertChanged) {
		t.Fatalf("ending an earlier attempt: %v", err)
	}
	if err := db.EndRevert(ctx, "platform", v.ID, second.RevertDisk, ""); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	// A revert after a cancelled one makes a disk of its own: the cancelled disk may still be going away.
	again, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(domain.Volume) error { return nil })
	if err != nil || again.RevertDisk != 3 {
		t.Fatalf("revert after cancel: %v %+v", err, again)
	}
	if _, err := db.FinishRevert(ctx, "platform", v.ID, again.RevertDisk); err != nil {
		t.Fatal(err)
	}
	if fin, _ := db.GetVolume(ctx, "platform", v.ID); fin.DiskGeneration != 3 {
		t.Fatalf("finished onto disk %d, want 3", fin.DiskGeneration)
	}
	if err := db.EndRevert(ctx, "platform", v.ID, again.RevertDisk, ""); !errors.Is(err, ErrRevertChanged) {
		t.Fatalf("cancel when none is under way: %v", err)
	}
}

func TestRevertRefusesAttachedVolume(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "rva-"+sfx)
	vm := createTestVM(t, db, ctx, "platform", "rvavm-"+sfx)
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.StartRevert(ctx, "platform", v.ID, "snap-a", func(domain.Volume) error { return nil }); !errors.Is(err, ErrVolumeAttached) {
		t.Fatalf("attached: %v", err)
	}
}

// A snapshot taken after a revert copies the volume's current disk.
func TestSnapshotCarriesDiskGeneration(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "rvg-"+sfx)
	v.DiskGeneration = 2
	s, err := db.CreateSnapshot(ctx, "platform", "g-"+sfx, v)
	if err != nil || s.VolumeDiskGeneration != 2 {
		t.Fatalf("%v %+v", err, s)
	}
}

func containsVolume(list []domain.Volume, id string) bool {
	for _, v := range list {
		if v.ID == id {
			return true
		}
	}
	return false
}
