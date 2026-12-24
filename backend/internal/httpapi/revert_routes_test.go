package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// The fake store's revert methods follow the Postgres store's rules.

func (s *fakeCatalogStore) StartRevert(_ context.Context, projectID string, volumeID string, snapshotID string, clusterCreate func(domain.Volume) error) (domain.Volume, error) {
	i := s.findVolume(projectID, volumeID)
	if i < 0 {
		return domain.Volume{}, storepkg.ErrVolumeNotFound
	}
	v := s.volumes[i]
	if v.VMID != "" {
		return domain.Volume{}, storepkg.ErrVolumeAttached
	}
	if v.RevertingTo != "" {
		return domain.Volume{}, storepkg.ErrVolumeReverting
	}
	v.RevertingTo, v.RevertError = snapshotID, ""
	if s.lastDisk == nil {
		s.lastDisk = map[string]int{}
	}
	s.lastDisk[v.ID] = max(s.lastDisk[v.ID], v.DiskGeneration) + 1
	v.RevertDisk = s.lastDisk[v.ID]
	s.volumes[i].RevertDisk = v.RevertDisk
	if err := clusterCreate(v); err != nil {
		return domain.Volume{}, err
	}
	s.volumes[i] = v
	return v, nil
}

func (s *fakeCatalogStore) FinishRevert(_ context.Context, projectID string, volumeID string, disk int) (domain.Volume, error) {
	i := s.findVolume(projectID, volumeID)
	if i < 0 {
		return domain.Volume{}, storepkg.ErrVolumeNotFound
	}
	old := s.volumes[i]
	if old.RevertingTo == "" || old.RevertDisk != disk {
		return domain.Volume{}, storepkg.ErrRevertChanged
	}
	s.volumes[i].DiskGeneration = old.RevertDisk
	s.volumes[i].RevertingTo, s.volumes[i].RevertError = "", ""
	return old, nil
}

func (s *fakeCatalogStore) EndRevert(_ context.Context, projectID string, volumeID string, disk int, message string) error {
	i := s.findVolume(projectID, volumeID)
	if i < 0 || s.volumes[i].RevertingTo == "" || s.volumes[i].RevertDisk != disk {
		return storepkg.ErrRevertChanged
	}
	s.volumes[i].RevertingTo, s.volumes[i].RevertError = "", message
	return nil
}

func (s *fakeCatalogStore) ListVolumesRevertingTo(_ context.Context, projectID string, snapshotID string) ([]domain.Volume, error) {
	out := []domain.Volume{}
	for _, v := range s.volumes {
		if v.ProjectID == projectID && v.RevertingTo == snapshotID {
			out = append(out, v)
		}
	}
	return out, nil
}

type revertCalls struct {
	created, deleted []string // volumeID@generation of the disk
	disksDeleted     []string // volumeID@generation, by DeleteVolumeDisk
	createErr        error
}

func (p *recordingProvisioner) DeleteVolumeDisk(_ context.Context, v domain.Volume, generation int) error {
	p.reverts.disksDeleted = append(p.reverts.disksDeleted, diskRef(v, generation))
	return nil
}

func diskRef(v domain.Volume, generation int) string {
	return v.ID + "@" + string(rune('0'+generation))
}

func (p *recordingProvisioner) CreateRevertDisk(_ context.Context, v domain.Volume) error {
	p.reverts.created = append(p.reverts.created, diskRef(v, v.RevertDisk))
	return p.reverts.createErr
}

func (p *recordingProvisioner) DeleteRevertDisk(_ context.Context, v domain.Volume) error {
	p.reverts.deleted = append(p.reverts.deleted, diskRef(v, v.RevertDisk))
	return nil
}

// readySnapshot makes a volume and a ready snapshot of it.
func (e *snapEnv) readySnapshot(t *testing.T, volumeName string) (string, string) {
	t.Helper()
	vol := e.volume(t, volumeName)
	snap := e.snapshot(t, volumeName+"-s", vol)
	e.ready(snap)
	return vol, snap
}

func (e *snapEnv) revert(t *testing.T, vol, snap string) (int, map[string]any) {
	t.Helper()
	return e.do(t, http.MethodPost, "/volumes/"+vol+"/revert", `{"snapshotId":"`+snap+`"}`)
}

func TestRevertFinishesWhenTheNewDiskIsReady(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	code, body := e.revert(t, vol, snap)
	if code != http.StatusAccepted || body["data"].(map[string]any)["status"] != "Reverting" || body["data"].(map[string]any)["revertingTo"] != snap {
		t.Fatalf("revert: %d %v", code, body)
	}
	if len(e.prov.reverts.created) != 1 || e.prov.reverts.created[0] != vol+"@1" {
		t.Fatalf("cluster calls %+v", e.prov.reverts)
	}
	// Still copying: the volume reads as reverting and stays on its old disk.
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeReverting}
	if code, body = e.do(t, http.MethodGet, "/volumes/"+vol, ""); body["data"].(map[string]any)["status"] != "Reverting" {
		t.Fatalf("while copying: %d %v", code, body)
	}
	// The new disk is ready: reading the volume moves it there and removes the old disk.
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeReverting, Revert: kubevirt.RevertSucceeded}
	e.do(t, http.MethodGet, "/volumes", "")
	got, _ := e.store.GetVolume(context.Background(), "platform", vol)
	if got.DiskGeneration != 1 || got.RevertingTo != "" {
		t.Fatalf("after the new disk is ready %+v", got)
	}
	if len(e.prov.reverts.disksDeleted) != 1 || e.prov.reverts.disksDeleted[0] != vol+"@0" || len(e.prov.volumes.deleted) != 0 {
		t.Fatalf("old disk not removed: %+v %+v", e.prov.reverts, e.prov.volumes)
	}
	// A second revert moves on to disk 2 and removes disk 1.
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	snap2 := e.snapshot(t, "data-01-s2", vol)
	e.ready(snap2)
	if code, body := e.revert(t, vol, snap2); code != http.StatusAccepted {
		t.Fatalf("second revert: %d %v", code, body)
	}
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeReverting, Revert: kubevirt.RevertSucceeded}
	e.do(t, http.MethodGet, "/volumes/"+vol, "")
	if got, _ := e.store.GetVolume(context.Background(), "platform", vol); got.DiskGeneration != 2 || e.prov.reverts.disksDeleted[1] != vol+"@1" {
		t.Fatalf("second revert: %+v %+v", got, e.prov.reverts)
	}
}

// A snapshot still being taken, or failed and maybe still copying, holds the volume: the revert would remove
// the disk it copies.
func TestRevertWaitsForSnapshotsOfTheVolume(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	busy := e.snapshot(t, "data-01-safety", vol)
	if code, body := e.revert(t, vol, snap); code != http.StatusConflict || errCode(body) != "SNAPSHOT_IN_PROGRESS" {
		t.Fatalf("revert while a snapshot is taken: %d %v", code, body)
	}
	e.snaps.states[busy] = kubevirt.SnapshotState{Status: kubevirt.SnapshotFailed}
	if code, body := e.revert(t, vol, snap); code != http.StatusConflict || errCode(body) != "SNAPSHOT_FAILED" {
		t.Fatalf("revert with a failed snapshot: %d %v", code, body)
	}
	if len(e.prov.reverts.created) != 0 {
		t.Fatalf("nothing should be made: %+v", e.prov.reverts)
	}
}

// Disks left behind (an old disk whose removal failed, a refused attempt's disk) are removed when the
// volume is read.
func TestStaleDisksAreRemovedOnRead(t *testing.T) {
	e := newSnapEnv()
	vol := e.volume(t, "data-01")
	e.store.volumes[e.store.findVolume("platform", vol)].DiskGeneration = 1
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable, StaleDisks: []int{0, 3}}
	e.do(t, http.MethodGet, "/volumes", "")
	if len(e.prov.reverts.disksDeleted) != 2 || e.prov.reverts.disksDeleted[0] != vol+"@0" || e.prov.reverts.disksDeleted[1] != vol+"@3" {
		t.Fatalf("stale disks: %+v", e.prov.reverts)
	}
	// The disk in use is never removed, whatever the reader says.
	e.prov.reverts.disksDeleted = nil
	i := e.store.findVolume("platform", vol)
	e.store.volumes[i].DiskGeneration = 3
	e.do(t, http.MethodGet, "/volumes/"+vol, "")
	if len(e.prov.reverts.disksDeleted) != 1 || e.prov.reverts.disksDeleted[0] != vol+"@0" {
		t.Fatalf("current disk must stay: %+v", e.prov.reverts)
	}
}

func TestRevertFailureKeepsTheVolume(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	if code, body := e.revert(t, vol, snap); code != http.StatusAccepted {
		t.Fatalf("revert: %d %v", code, body)
	}
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeReverting, Revert: kubevirt.RevertFailed, Message: "no space"}
	e.do(t, http.MethodGet, "/volumes/"+vol, "")
	got, _ := e.store.GetVolume(context.Background(), "platform", vol)
	if got.DiskGeneration != 0 || got.RevertingTo != "" || got.RevertError != "no space" {
		t.Fatalf("after a failed revert %+v", got)
	}
	if len(e.prov.reverts.deleted) != 1 || e.prov.reverts.deleted[0] != vol+"@1" || len(e.prov.volumes.deleted) != 0 {
		t.Fatalf("cluster calls %+v %+v", e.prov.reverts, e.prov.volumes)
	}
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	if _, body := e.do(t, http.MethodGet, "/volumes/"+vol, ""); body["data"].(map[string]any)["revertError"] != "no space" {
		t.Fatalf("the failure should show: %v", body)
	}
}

func TestRevertCancel(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	if code, body := e.do(t, http.MethodDelete, "/volumes/"+vol+"/revert", ""); code != http.StatusConflict || errCode(body) != "VOLUME_NOT_REVERTING" {
		t.Fatalf("cancel with nothing under way: %d %v", code, body)
	}
	e.revert(t, vol, snap)
	if code, body := e.do(t, http.MethodDelete, "/volumes/"+vol+"/revert", ""); code != http.StatusNoContent {
		t.Fatalf("cancel: %d %v", code, body)
	}
	got, _ := e.store.GetVolume(context.Background(), "platform", vol)
	if got.RevertingTo != "" || got.RevertError != "" || len(e.prov.reverts.deleted) != 1 {
		t.Fatalf("after cancel %+v %+v", got, e.prov.reverts)
	}
}

func TestRevertRefusals(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	other, otherSnap := e.readySnapshot(t, "data-02")
	_ = other
	if code, body := e.revert(t, vol, otherSnap); code != http.StatusBadRequest || errCode(body) != "SNAPSHOT_OF_OTHER_VOLUME" {
		t.Fatalf("other volume's snapshot: %d %v", code, body)
	}
	if code, body := e.revert(t, vol, "nope"); code != http.StatusNotFound || errCode(body) != "SNAPSHOT_NOT_FOUND" {
		t.Fatalf("unknown snapshot: %d %v", code, body)
	}
	if code, body := e.do(t, http.MethodPost, "/volumes/nope/revert", `{"snapshotId":"`+snap+`"}`); code != http.StatusNotFound || errCode(body) != "VOLUME_NOT_FOUND" {
		t.Fatalf("unknown volume: %d %v", code, body)
	}
	e.snaps.states[snap] = kubevirt.SnapshotState{Status: kubevirt.SnapshotMissing}
	if code, body := e.revert(t, vol, snap); code != http.StatusConflict || errCode(body) != "SNAPSHOT_NOT_READY" {
		t.Fatalf("missing snapshot: %d %v", code, body)
	}
	e.ready(snap)
	e.snaps.err = errors.New("down")
	if code, body := e.revert(t, vol, snap); code != http.StatusServiceUnavailable || errCode(body) != "SNAPSHOT_STATE_UNKNOWN" {
		t.Fatalf("cluster down: %d %v", code, body)
	}
	e.snaps.err = nil
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeDetaching}
	if code, body := e.revert(t, vol, snap); code != http.StatusConflict || errCode(body) != "VOLUME_NOT_AVAILABLE" {
		t.Fatalf("detaching: %d %v", code, body)
	}
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	if code, _ := e.do(t, http.MethodPost, "/volumes/"+vol+"/attach", `{"vmId":"platform-web-01"}`); code != http.StatusNoContent {
		t.Fatal("attach")
	}
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeInUse}
	if code, body := e.revert(t, vol, snap); code != http.StatusConflict || errCode(body) != "VOLUME_ATTACHED" {
		t.Fatalf("attached: %d %v", code, body)
	}
	if len(e.prov.reverts.created) != 0 {
		t.Fatalf("a refused revert must make nothing: %+v", e.prov.reverts)
	}
}

func TestRevertClusterRefusal(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	e.prov.reverts.createErr = errors.New("refused")
	if code, body := e.revert(t, vol, snap); code != http.StatusBadGateway || errCode(body) != "REVERT_FAILED" {
		t.Fatalf("cluster refuses: %d %v", code, body)
	}
	if got, _ := e.store.GetVolume(context.Background(), "platform", vol); got.RevertingTo != "" {
		t.Fatalf("a refused revert must not stay recorded: %+v", got)
	}
}

func TestRevertHoldsVolumeAndSnapshot(t *testing.T) {
	e := newSnapEnv()
	vol, snap := e.readySnapshot(t, "data-01")
	e.revert(t, vol, snap)
	e.states[vol] = kubevirt.VolumeState{Status: kubevirt.VolumeReverting}
	if code, body := e.do(t, http.MethodDelete, "/snapshots/"+snap, ""); code != http.StatusConflict || errCode(body) != "SNAPSHOT_IN_USE" {
		t.Fatalf("delete the snapshot being reverted to: %d %v", code, body)
	}
	if code, body := e.do(t, http.MethodDelete, "/volumes/"+vol, ""); code != http.StatusConflict {
		t.Fatalf("delete while reverting: %d %v", code, body)
	}
	if code, body := e.do(t, http.MethodPost, "/volumes/"+vol+"/attach", `{"vmId":"platform-web-01"}`); code != http.StatusConflict {
		t.Fatalf("attach while reverting: %d %v", code, body)
	}
	if code, body := e.do(t, http.MethodPost, "/snapshots", `{"name":"again","volumeId":"`+vol+`"}`); code != http.StatusConflict {
		t.Fatalf("snapshot while reverting: %d %v", code, body)
	}
	if code, body := e.revert(t, vol, snap); code != http.StatusConflict {
		t.Fatalf("second revert: %d %v", code, body)
	}
	// Without a state reader the volume still reads as reverting.
	plain := NewRouterWithDependencies(Dependencies{Version: "test", Store: e.store, Provisioner: e.prov})
	_ = plain
	vs := withVolumeState(context.Background(), nil, []domain.Volume{{ID: vol, RevertingTo: snap}})
	if vs[0].Status != kubevirt.VolumeReverting {
		t.Fatalf("fallback status %q", vs[0].Status)
	}
}
