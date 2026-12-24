package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func noSnapshotCluster(domain.Snapshot) error { return nil }

func TestSnapshotNameRules(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "snapsrc-"+sfx)
	for _, name := range []string{"", "Upper", "under_score", "-lead", "trail-"} {
		if _, err := db.CreateSnapshot(ctx, "platform", name, v); !errors.Is(err, ErrSnapshotNameInvalid) {
			t.Fatalf("name %q: expected ErrSnapshotNameInvalid, got %v", name, err)
		}
	}
	s, err := db.CreateSnapshot(ctx, "platform", " snap-"+sfx+" ", v)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if s.Name != "snap-"+sfx || !strings.HasPrefix(s.ID, "platform-snap-"+sfx+"-") || s.VolumeID != v.ID ||
		s.VolumeName != v.Name || s.SizeBytes != v.SizeBytes || s.ReadyAt != nil || s.CreatedAt.IsZero() {
		t.Fatalf("unexpected snapshot %+v", s)
	}
	if _, err := db.CreateSnapshot(ctx, "platform", "snap-"+sfx, v); !errors.Is(err, ErrSnapshotNameTaken) {
		t.Fatalf("expected ErrSnapshotNameTaken, got %v", err)
	}
	// The same name in another project is fine.
	other := createTestVolume(t, db, ctx, "data", "snapsrc-"+sfx)
	if _, err := db.CreateSnapshot(ctx, "data", "snap-"+sfx, other); err != nil {
		t.Fatalf("same name in another project: %v", err)
	}
	if _, err := db.GetSnapshot(ctx, "data", s.ID); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("other project's snapshot: expected ErrSnapshotNotFound, got %v", err)
	}
}

func TestSnapshotOutlivesVolume(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "gone-"+sfx)
	s, err := db.CreateSnapshot(ctx, "platform", "keep-"+sfx, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteVolume(ctx, "platform", v.ID, noCluster); err != nil {
		t.Fatalf("delete volume: %v", err)
	}
	got, err := db.GetSnapshot(ctx, "platform", s.ID)
	if err != nil {
		t.Fatalf("snapshot after its volume went: %v", err)
	}
	if got.VolumeID != v.ID || got.VolumeName != "gone-"+sfx || got.SizeBytes != 1<<30 {
		t.Fatalf("unexpected snapshot %+v", got)
	}
	list, err := db.ListSnapshots(ctx, "platform")
	if err != nil || !containsSnapshot(list, s.ID) {
		t.Fatalf("list: %v %+v", err, list)
	}
	if err := db.DeleteSnapshot(ctx, "platform", s.ID, noSnapshotCluster); err != nil {
		t.Fatalf("delete snapshot: %v", err)
	}
	if _, err := db.GetSnapshot(ctx, "platform", s.ID); !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("expected ErrSnapshotNotFound after delete, got %v", err)
	}
}

func TestDeleteSnapshotKeepsRowWhenClusterFails(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "dsrc-"+sfx)
	s, err := db.CreateSnapshot(ctx, "platform", "dsnap-"+sfx, v)
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("cluster says no")
	if err := db.DeleteSnapshot(ctx, "platform", s.ID, func(domain.Snapshot) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("expected cluster error, got %v", err)
	}
	if _, err := db.GetSnapshot(ctx, "platform", s.ID); err != nil {
		t.Fatalf("row should stay: %v", err)
	}
}

func TestMarkSnapshotReadyKeepsFirstTime(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	v := createTestVolume(t, db, ctx, "platform", "rsrc-"+sfx)
	s, err := db.CreateSnapshot(ctx, "platform", "rsnap-"+sfx, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MarkSnapshotReady(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	first, err := db.GetSnapshot(ctx, "platform", s.ID)
	if err != nil || first.ReadyAt == nil {
		t.Fatalf("ready_at not set: %v %+v", err, first)
	}
	time.Sleep(10 * time.Millisecond)
	if err := db.MarkSnapshotReady(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	second, _ := db.GetSnapshot(ctx, "platform", s.ID)
	if second.ReadyAt == nil || !second.ReadyAt.Equal(*first.ReadyAt) {
		t.Fatalf("ready_at changed: %v -> %v", first.ReadyAt, second.ReadyAt)
	}
}

func TestListUnreadySnapshotsOfVolumes(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	a := createTestVolume(t, db, ctx, "platform", "ua-"+sfx)
	b := createTestVolume(t, db, ctx, "platform", "ub-"+sfx)
	c := createTestVolume(t, db, ctx, "platform", "uc-"+sfx)
	sa, _ := db.CreateSnapshot(ctx, "platform", "usa-"+sfx, a)
	sb, _ := db.CreateSnapshot(ctx, "platform", "usb-"+sfx, b)
	if _, err := db.CreateSnapshot(ctx, "platform", "usc-"+sfx, c); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkSnapshotReady(ctx, sb.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.ListUnreadySnapshotsOfVolumes(ctx, "platform", []string{a.ID, b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != sa.ID {
		t.Fatalf("expected only %s, got %+v", sa.ID, got)
	}
	none, err := db.ListUnreadySnapshotsOfVolumes(ctx, "platform", nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("no volumes: %v %+v", err, none)
	}
	ofA, err := db.ListSnapshotsOfVolume(ctx, "platform", a.ID)
	if err != nil || len(ofA) != 1 || ofA[0].ID != sa.ID {
		t.Fatalf("snapshots of a: %v %+v", err, ofA)
	}
}

func TestCreateVolumeFromSnapshot(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	src, err := db.CreateVolume(ctx, "platform", domain.CreateVolumeInput{Name: "fsrc-" + sfx, SizeGiB: 3})
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.CreateSnapshot(ctx, "platform", "fsnap-"+sfx, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateVolumeFromSnapshot(ctx, "platform", "Bad_Name", s); !errors.Is(err, ErrVolumeNameInvalid) {
		t.Fatalf("expected ErrVolumeNameInvalid, got %v", err)
	}
	v, err := db.CreateVolumeFromSnapshot(ctx, "platform", "restored-"+sfx, s)
	if err != nil {
		t.Fatal(err)
	}
	if v.SizeBytes != 3<<30 || v.SourceSnapshotID != s.ID || v.VMID != "" {
		t.Fatalf("unexpected volume %+v", v)
	}
	got, err := db.GetVolume(ctx, "platform", v.ID)
	if err != nil || got.SourceSnapshotID != s.ID {
		t.Fatalf("get: %v %+v", err, got)
	}
	if _, err := db.CreateVolumeFromSnapshot(ctx, "platform", "restored-"+sfx, s); !errors.Is(err, ErrVolumeNameTaken) {
		t.Fatalf("expected ErrVolumeNameTaken, got %v", err)
	}
	from, err := db.ListVolumesFromSnapshot(ctx, "platform", s.ID)
	if err != nil || len(from) != 1 || from[0].ID != v.ID {
		t.Fatalf("volumes from snapshot: %v %+v", err, from)
	}
}

func containsSnapshot(list []domain.Snapshot, id string) bool {
	for _, s := range list {
		if s.ID == id {
			return true
		}
	}
	return false
}
