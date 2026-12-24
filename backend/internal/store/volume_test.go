package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func openVolumeTestDB(t *testing.T) (*Postgres, context.Context, string) {
	t.Helper()
	db, _ := openStoreTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	return db, ctx, fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
}

func createTestVM(t *testing.T, db *Postgres, ctx context.Context, projectID, name string) domain.VirtualMachine {
	t.Helper()
	plan, err := db.CreateVirtualMachine(ctx, projectID, domain.CreateVirtualMachineInput{Name: name, ImageID: "platform-cirros", MachineTypeID: "small"})
	if err != nil {
		t.Fatalf("create vm %s: %v", name, err)
	}
	return plan.VirtualMachine
}

func createTestVolume(t *testing.T, db *Postgres, ctx context.Context, projectID, name string) domain.Volume {
	t.Helper()
	v, err := db.CreateVolume(ctx, projectID, domain.CreateVolumeInput{Name: name, SizeGiB: 1})
	if err != nil {
		t.Fatalf("create volume %s: %v", name, err)
	}
	return v
}

func TestCreateVolumeChecksNameAndSize(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	for _, size := range []int{0, 1025} {
		if _, err := db.CreateVolume(ctx, "platform", domain.CreateVolumeInput{Name: "sz-" + sfx, SizeGiB: size}); !errors.Is(err, ErrVolumeSizeOutOfRange) {
			t.Fatalf("size %d: expected ErrVolumeSizeOutOfRange, got %v", size, err)
		}
	}
	for _, name := range []string{"", "Upper", "under_score", "-lead", "trail-"} {
		if _, err := db.CreateVolume(ctx, "platform", domain.CreateVolumeInput{Name: name, SizeGiB: 1}); !errors.Is(err, ErrVolumeNameInvalid) {
			t.Fatalf("name %q: expected ErrVolumeNameInvalid, got %v", name, err)
		}
	}
	v, err := db.CreateVolume(ctx, "platform", domain.CreateVolumeInput{Name: "data-" + sfx, SizeGiB: 20})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if v.SizeBytes != 20<<30 || !strings.HasPrefix(v.ID, "platform-data-"+sfx+"-") || v.ProjectID != "platform" || v.VMID != "" || v.CreatedAt.IsZero() {
		t.Fatalf("unexpected volume %+v", v)
	}
	if _, err := db.CreateVolume(ctx, "platform", domain.CreateVolumeInput{Name: "data-" + sfx, SizeGiB: 5}); !errors.Is(err, ErrVolumeNameTaken) {
		t.Fatalf("expected ErrVolumeNameTaken, got %v", err)
	}
	// Another project may use the same name.
	if _, err := db.CreateVolume(ctx, "data", domain.CreateVolumeInput{Name: "data-" + sfx, SizeGiB: 5}); err != nil {
		t.Fatalf("same name in another project: %v", err)
	}
	got, err := db.GetVolume(ctx, "platform", v.ID)
	if err != nil || got.ID != v.ID || got.SizeBytes != v.SizeBytes {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := db.GetVolume(ctx, "data", v.ID); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("get from other project: expected ErrVolumeNotFound, got %v", err)
	}
	list, err := db.ListVolumes(ctx, "platform")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, x := range list {
		if x.ProjectID != "platform" {
			t.Fatalf("list leaked another project's volume %+v", x)
		}
		found = found || x.ID == v.ID
	}
	if !found {
		t.Fatalf("created volume missing from list")
	}
}

func TestAttachVolumeLimitAndProject(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "att-"+sfx)
	other := createTestVM(t, db, ctx, "platform", "att2-"+sfx)
	dataVM := createTestVM(t, db, ctx, "data", "att3-"+sfx)

	v := createTestVolume(t, db, ctx, "platform", "a0-"+sfx)
	if err := db.AttachVolume(ctx, "platform", v.ID, dataVM.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("attach to another project's VM: expected ErrNotFound, got %v", err)
	}
	if err := db.AttachVolume(ctx, "data", v.ID, dataVM.ID); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("attach another project's volume: expected ErrVolumeNotFound, got %v", err)
	}
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); err != nil {
		t.Fatalf("attach again to the same VM should succeed, got %v", err)
	}
	if err := db.AttachVolume(ctx, "platform", v.ID, other.ID); !errors.Is(err, ErrVolumeOtherVM) {
		t.Fatalf("expected ErrVolumeOtherVM, got %v", err)
	}
	for i := 1; i < domain.MaxVolumesPerVM; i++ {
		w := createTestVolume(t, db, ctx, "platform", fmt.Sprintf("a%d-%s", i, sfx))
		if err := db.AttachVolume(ctx, "platform", w.ID, vm.ID); err != nil {
			t.Fatalf("attach #%d: %v", i+1, err)
		}
	}
	ninth := createTestVolume(t, db, ctx, "platform", "a9-"+sfx)
	if err := db.AttachVolume(ctx, "platform", ninth.ID, vm.ID); !errors.Is(err, ErrVolumeLimitReached) {
		t.Fatalf("9th attach: expected ErrVolumeLimitReached, got %v", err)
	}
	attached, err := db.ListVolumesOfVM(ctx, "platform", vm.ID)
	if err != nil || len(attached) != domain.MaxVolumesPerVM {
		t.Fatalf("expected %d attached volumes, got %d (%v)", domain.MaxVolumesPerVM, len(attached), err)
	}
}

func TestDeleteAttachedVolumeIsRefused(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "del-"+sfx)
	v := createTestVolume(t, db, ctx, "platform", "del-"+sfx)
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if err := db.DeleteVolume(ctx, "platform", v.ID, noCluster); !errors.Is(err, ErrVolumeAttached) {
		t.Fatalf("expected ErrVolumeAttached, got %v", err)
	}
	if err := db.DetachVolume(ctx, "platform", v.ID); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if err := db.DetachVolume(ctx, "platform", v.ID); err != nil {
		t.Fatalf("detach again should succeed, got %v", err)
	}
	if err := db.DeleteVolume(ctx, "platform", v.ID, noCluster); err != nil {
		t.Fatalf("delete detached: %v", err)
	}
	if err := db.DeleteVolume(ctx, "platform", v.ID, noCluster); !errors.Is(err, ErrVolumeNotFound) {
		t.Fatalf("delete twice: expected ErrVolumeNotFound, got %v", err)
	}
}

func TestDeletingVMDetachesItsVolumes(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "gone-"+sfx)
	v := createTestVolume(t, db, ctx, "platform", "keep-"+sfx)
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", vm.ID); err != nil {
		t.Fatalf("delete vm: %v", err)
	}
	got, err := db.GetVolume(ctx, "platform", v.ID)
	if err != nil {
		t.Fatalf("volume should remain after VM delete: %v", err)
	}
	if got.VMID != "" {
		t.Fatalf("expected volume detached after VM delete, got vm %q", got.VMID)
	}
}

func noCluster(domain.Volume) error { return nil }

// A name deleted and created again must get a new ID, so the new volume never lands on the old one's
// DataVolume while the cluster is still removing it.
func TestRecreatedVolumeGetsNewID(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	first := createTestVolume(t, db, ctx, "platform", "again-"+sfx)
	if err := db.DeleteVolume(ctx, "platform", first.ID, noCluster); err != nil {
		t.Fatal(err)
	}
	second := createTestVolume(t, db, ctx, "platform", "again-"+sfx)
	if second.ID == first.ID {
		t.Fatalf("recreated volume reused ID %q", first.ID)
	}
}

// The cluster delete runs while the row is locked; if it fails the row stays, and an attached volume never
// reaches it.
func TestDeleteVolumeRunsClusterDeleteUnderLock(t *testing.T) {
	db, ctx, sfx := openVolumeTestDB(t)
	vm := createTestVM(t, db, ctx, "platform", "lock-"+sfx)
	v := createTestVolume(t, db, ctx, "platform", "lock-"+sfx)
	boom := errors.New("cluster down")
	if err := db.DeleteVolume(ctx, "platform", v.ID, func(domain.Volume) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("expected cluster error, got %v", err)
	}
	if _, err := db.GetVolume(ctx, "platform", v.ID); err != nil {
		t.Fatalf("row must stay when the cluster delete fails: %v", err)
	}
	if err := db.AttachVolume(ctx, "platform", v.ID, vm.ID); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := db.DeleteVolume(ctx, "platform", v.ID, func(domain.Volume) error { called = true; return nil }); !errors.Is(err, ErrVolumeAttached) || called {
		t.Fatalf("attached: err %v, cluster delete called %v", err, called)
	}
}
