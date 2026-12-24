package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// The fake store's root disk snapshot and VM revert methods follow the Postgres store's rules.

func (s *fakeCatalogStore) CreateRootDiskSnapshot(_ context.Context, projectID string, name string, vm domain.VirtualMachine) (domain.Snapshot, error) {
	name = strings.TrimSpace(name)
	if storepkg.ValidateVolumeInput(domain.CreateVolumeInput{Name: name, SizeGiB: 1}) != nil {
		return domain.Snapshot{}, storepkg.ErrSnapshotNameInvalid
	}
	for _, sn := range s.snapshots {
		if sn.ProjectID == projectID && sn.Name == name {
			return domain.Snapshot{}, storepkg.ErrSnapshotNameTaken
		}
	}
	sn := domain.Snapshot{ID: projectID + "-" + name + "-s", ProjectID: projectID, Name: name, Source: domain.SnapshotSourceRootDisk,
		VMID: vm.ID, VMName: vm.Name, SizeBytes: vm.RootDiskBytes, CreatedAt: time.Now()}
	s.snapshots = append(s.snapshots, sn)
	sn.VMDiskGeneration = vm.RootDiskGeneration
	return sn, nil
}

func (s *fakeCatalogStore) ListSnapshotsOfVM(_ context.Context, projectID string, vmID string) ([]domain.Snapshot, error) {
	return s.listSnapshots(func(sn domain.Snapshot) bool { return sn.ProjectID == projectID && sn.VMID == vmID }), nil
}

func (s *fakeCatalogStore) ListUnreadySnapshotsOfVM(_ context.Context, projectID string, vmID string) ([]domain.Snapshot, error) {
	return s.listSnapshots(func(sn domain.Snapshot) bool {
		return sn.ProjectID == projectID && sn.VMID == vmID && sn.ReadyAt == nil
	}), nil
}

func (s *fakeCatalogStore) findVM(projectID, vmID string) int {
	for i, vm := range s.vms {
		if vm.ProjectID == projectID && vm.ID == vmID {
			return i
		}
	}
	return -1
}

func (s *fakeCatalogStore) StartVMRevert(_ context.Context, projectID string, vmID string, snapshotID string, clusterCreate func(domain.VirtualMachine) error) (domain.VirtualMachine, error) {
	i := s.findVM(projectID, vmID)
	if i < 0 {
		return domain.VirtualMachine{}, storepkg.ErrNotFound
	}
	if s.vms[i].RevertingTo != "" {
		return domain.VirtualMachine{}, storepkg.ErrVMReverting
	}
	s.vms[i].RevertDisk = max(s.vms[i].RevertDisk, s.vms[i].RootDiskGeneration) + 1
	vm := s.vms[i]
	vm.RevertingTo, vm.RevertError = snapshotID, ""
	if err := clusterCreate(vm); err != nil {
		return domain.VirtualMachine{}, err
	}
	s.vms[i] = vm
	return vm, nil
}

func (s *fakeCatalogStore) FinishVMRevert(_ context.Context, projectID string, vmID string, disk int) (domain.VirtualMachine, error) {
	i := s.findVM(projectID, vmID)
	if i < 0 {
		return domain.VirtualMachine{}, storepkg.ErrNotFound
	}
	old := s.vms[i]
	if old.RevertingTo == "" || old.RevertDisk != disk {
		return domain.VirtualMachine{}, storepkg.ErrVMRevertChanged
	}
	s.vms[i].RootDiskGeneration = old.RevertDisk
	s.vms[i].RevertingTo, s.vms[i].RevertError = "", ""
	return old, nil
}

func (s *fakeCatalogStore) EndVMRevert(_ context.Context, projectID string, vmID string, disk int, message string) error {
	i := s.findVM(projectID, vmID)
	if i < 0 || s.vms[i].RevertingTo == "" || s.vms[i].RevertDisk != disk {
		return storepkg.ErrVMRevertChanged
	}
	s.vms[i].RevertingTo, s.vms[i].RevertError = "", message
	return nil
}

func (s *fakeCatalogStore) ListVMsRevertingTo(_ context.Context, projectID string, snapshotID string) ([]domain.VirtualMachine, error) {
	out := []domain.VirtualMachine{}
	for _, vm := range s.vms {
		if vm.ProjectID == projectID && vm.RevertingTo == snapshotID {
			out = append(out, vm)
		}
	}
	return out, nil
}

type rootCalls struct {
	created, deleted, used []string // vmID@generation
	createErr, useErr      error
}

func rootRef(vm domain.VirtualMachine, generation int) string {
	return vm.ID + "@" + strconv.Itoa(generation)
}

func (p *recordingProvisioner) CreateRootRevertDisk(_ context.Context, vm domain.VirtualMachine) error {
	p.roots.created = append(p.roots.created, rootRef(vm, vm.RevertDisk))
	return p.roots.createErr
}

func (p *recordingProvisioner) DeleteRootDisk(_ context.Context, vm domain.VirtualMachine, generation int) error {
	p.roots.deleted = append(p.roots.deleted, rootRef(vm, generation))
	return nil
}

func (p *recordingProvisioner) UseRootDisk(_ context.Context, vm domain.VirtualMachine, generation int) error {
	p.roots.used = append(p.roots.used, rootRef(vm, generation))
	return p.roots.useErr
}

func (f *fakeSnapshotReader) VirtualMachineExists(_ context.Context, vmID string) (bool, error) {
	return !f.missing[vmID], nil
}

func (f *fakeSnapshotReader) RootDiskStates(_ context.Context, vms []domain.VirtualMachine) (map[string]kubevirt.RootDiskState, error) {
	out := map[string]kubevirt.RootDiskState{}
	for _, vm := range vms {
		st, ok := f.roots[vm.ID]
		if !ok {
			st = kubevirt.RootDiskState{Ready: true}
		}
		out[vm.ID] = st
	}
	return out, nil
}

const testVM = "platform-web-01"

// stoppedVM makes the env's VM stopped by its user, with a 10 GiB root disk that is ready.
func (e *snapEnv) stoppedVM() {
	e.store.vms[e.store.findVM("platform", testVM)].RootDiskBytes = 10 << 30
	e.snaps.halted[testVM] = true
}

func (e *snapEnv) rootSnapshot(t *testing.T, name string) string {
	t.Helper()
	code, body := e.do(t, http.MethodPost, "/snapshots", `{"name":"`+name+`","vmId":"`+testVM+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("root snapshot: %d %v", code, body)
	}
	return body["data"].(map[string]any)["id"].(string)
}

func (e *snapEnv) vmRevert(t *testing.T, snap string) (int, map[string]any) {
	t.Helper()
	return e.do(t, http.MethodPost, "/vms/"+testVM+"/revert", `{"snapshotId":"`+snap+`"}`)
}

func (e *snapEnv) vm() domain.VirtualMachine {
	vm, _ := e.store.GetVirtualMachine(context.Background(), "platform", testVM)
	return vm
}

func TestRootSnapshotNeedsAStoppedVM(t *testing.T) {
	e := newSnapEnv()
	e.store.vms[0].RootDiskBytes = 10 << 30
	// Running, or strategy Always with the VMI briefly gone: VirtualMachineHalted says no either way.
	code, body := e.do(t, http.MethodPost, "/snapshots", `{"name":"root-1","vmId":"`+testVM+`"}`)
	if code != http.StatusConflict || errCode(body) != "VM_RUNNING" {
		t.Fatalf("running: %d %v", code, body)
	}
	e.snaps.halted[testVM] = true
	e.snaps.roots = map[string]kubevirt.RootDiskState{testVM: {}}
	if code, body = e.do(t, http.MethodPost, "/snapshots", `{"name":"root-1","vmId":"`+testVM+`"}`); code != http.StatusConflict || errCode(body) != "VM_DISK_NOT_READY" {
		t.Fatalf("disk not ready: %d %v", code, body)
	}
	e.snaps.roots = nil
	code, body = e.do(t, http.MethodPost, "/snapshots", `{"name":"root-1","vmId":"`+testVM+`"}`)
	snap := body["data"].(map[string]any)
	if code != http.StatusCreated || snap["source"] != "rootdisk" || snap["vmId"] != testVM || snap["vmName"] != "web-01" || snap["sizeBytes"] != float64(10<<30) {
		t.Fatalf("stopped: %d %v", code, body)
	}
	if len(e.prov.snaps.created) != 1 {
		t.Fatalf("cluster calls %+v", e.prov.snaps)
	}
	if code, body = e.do(t, http.MethodPost, "/snapshots", `{"name":"root-2","vmId":"`+testVM+`","volumeId":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("both sources: %d %v", code, body)
	}
}

// A snapshot still copying the root disk, or failed and maybe still copying, holds the VM.
func TestRootSnapshotHoldsTheVM(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	busy := e.rootSnapshot(t, "root-busy")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/vms/" + testVM + "/start", ""},
		{http.MethodDelete, "/vms/" + testVM, ""},
	} {
		if code, body := e.do(t, c.method, c.path, c.body); code != http.StatusConflict || errCode(body) != "SNAPSHOT_IN_PROGRESS" {
			t.Fatalf("%s %s while copying: %d %v", c.method, c.path, code, body)
		}
	}
	e.snaps.states[busy] = kubevirt.SnapshotState{Status: kubevirt.SnapshotFailed}
	if code, body := e.do(t, http.MethodPost, "/vms/"+testVM+"/start", ""); code != http.StatusConflict || errCode(body) != "SNAPSHOT_FAILED" {
		t.Fatalf("start with a failed snapshot: %d %v", code, body)
	}
	if len(e.prov.startedVMs) != 0 || len(e.prov.deletedVMs) != 0 {
		t.Fatalf("the VM must stay as it is: %+v", e.prov)
	}
}

func TestVMRevertFinishesOnRead(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	code, body := e.vmRevert(t, snap)
	if code != http.StatusAccepted || body["data"].(map[string]any)["status"] != "Reverting" || body["data"].(map[string]any)["revertingTo"] != snap {
		t.Fatalf("revert: %d %v", code, body)
	}
	if strings.Join(e.prov.roots.created, ",") != testVM+"@1" {
		t.Fatalf("cluster calls %+v", e.prov.roots)
	}
	// Still copying.
	if _, body = e.do(t, http.MethodGet, "/vms/"+testVM, ""); body["data"].(map[string]any)["runtimeStatus"] != "Reverting" {
		t.Fatalf("while copying %v", body)
	}
	// Ready: the VM is moved onto disk 1, then disk 0 goes.
	e.snaps.roots = map[string]kubevirt.RootDiskState{testVM: {Ready: true, Revert: kubevirt.RevertSucceeded}}
	if _, body = e.do(t, http.MethodGet, "/vms", ""); body["data"].([]any)[0].(map[string]any)["status"] == "Reverting" {
		t.Fatalf("still reverting after the disk is ready: %v", body)
	}
	if vm := e.vm(); vm.RootDiskGeneration != 1 || vm.RevertingTo != "" {
		t.Fatalf("after %+v", vm)
	}
	if strings.Join(e.prov.roots.used, ",") != testVM+"@1" || strings.Join(e.prov.roots.deleted, ",") != testVM+"@0" {
		t.Fatalf("swap %+v", e.prov.roots)
	}
	// A second revert moves on to disk 2 and removes disk 1.
	e.snaps.roots = nil
	if code, body = e.vmRevert(t, snap); code != http.StatusAccepted {
		t.Fatalf("second: %d %v", code, body)
	}
	e.snaps.roots = map[string]kubevirt.RootDiskState{testVM: {Ready: true, Revert: kubevirt.RevertSucceeded}}
	e.do(t, http.MethodGet, "/vms/"+testVM, "")
	if vm := e.vm(); vm.RootDiskGeneration != 2 || e.prov.roots.deleted[1] != testVM+"@1" {
		t.Fatalf("second %+v %+v", vm, e.prov.roots)
	}
}

// The VM is changed before the record, and a failed change leaves both for the next read to finish.
func TestVMRevertRetriesWhenSwapFails(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	e.vmRevert(t, snap)
	e.snaps.roots = map[string]kubevirt.RootDiskState{testVM: {Ready: true, Revert: kubevirt.RevertSucceeded}}
	e.prov.roots.useErr = errors.New("conflict")
	e.do(t, http.MethodGet, "/vms/"+testVM, "")
	if vm := e.vm(); vm.RootDiskGeneration != 0 || vm.RevertingTo != snap || len(e.prov.roots.deleted) != 0 {
		t.Fatalf("after a failed swap %+v %+v", vm, e.prov.roots)
	}
	e.prov.roots.useErr = nil
	e.do(t, http.MethodGet, "/vms/"+testVM, "")
	if vm := e.vm(); vm.RootDiskGeneration != 1 || vm.RevertingTo != "" || strings.Join(e.prov.roots.deleted, ",") != testVM+"@0" {
		t.Fatalf("after retry %+v %+v", vm, e.prov.roots)
	}
}

func TestVMRevertFailureKeepsDisk(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	e.vmRevert(t, snap)
	e.snaps.roots = map[string]kubevirt.RootDiskState{testVM: {Ready: true, Revert: kubevirt.RevertFailed, Message: "no space"}}
	_, body := e.do(t, http.MethodGet, "/vms/"+testVM, "")
	data := body["data"].(map[string]any)["virtualMachine"].(map[string]any)
	if data["revertError"] != "no space" || data["status"] == "Reverting" {
		t.Fatalf("failed revert %v", data)
	}
	if vm := e.vm(); vm.RootDiskGeneration != 0 || strings.Join(e.prov.roots.deleted, ",") != testVM+"@1" || len(e.prov.roots.used) != 0 {
		t.Fatalf("after failure %+v %+v", vm, e.prov.roots)
	}
}

func TestVMRevertCancel(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	if code, body := e.do(t, http.MethodDelete, "/vms/"+testVM+"/revert", ""); code != http.StatusConflict || errCode(body) != "VM_NOT_REVERTING" {
		t.Fatalf("cancel nothing: %d %v", code, body)
	}
	e.vmRevert(t, snap)
	if code, body := e.do(t, http.MethodDelete, "/vms/"+testVM+"/revert", ""); code != http.StatusNoContent {
		t.Fatalf("cancel: %d %v", code, body)
	}
	if vm := e.vm(); vm.RevertingTo != "" || vm.RevertError != "" || strings.Join(e.prov.roots.deleted, ",") != testVM+"@1" {
		t.Fatalf("after cancel %+v %+v", vm, e.prov.roots)
	}
}

func TestVMRevertRefusals(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	e.store.vms = append(e.store.vms, domain.VirtualMachine{ID: "platform-db-01", ProjectID: "platform", Name: "db-01", RootDiskBytes: 10 << 30})
	e.snaps.halted["platform-db-01"] = true
	own := e.rootSnapshot(t, "root-1")
	e.ready(own)
	code, body := e.do(t, http.MethodPost, "/snapshots", `{"name":"db-root","vmId":"platform-db-01"}`)
	other := body["data"].(map[string]any)["id"].(string)
	e.ready(other)
	_, volSnap := e.readySnapshot(t, "data-01")
	for name, snap := range map[string]string{"other VM": other, "volume": volSnap} {
		if code, body = e.vmRevert(t, snap); code != http.StatusBadRequest || errCode(body) != "SNAPSHOT_OF_OTHER_VM" {
			t.Fatalf("%s snapshot: %d %v", name, code, body)
		}
	}
	// Seen ready once, so it holds nothing, but gone from the cluster since.
	notReady := e.rootSnapshot(t, "root-2")
	e.store.snapshots[len(e.store.snapshots)-1].ReadyAt = ptrTime(time.Now())
	e.snaps.states[notReady] = kubevirt.SnapshotState{Status: kubevirt.SnapshotCreating}
	if code, body = e.vmRevert(t, notReady); code != http.StatusConflict || errCode(body) != "SNAPSHOT_NOT_READY" {
		t.Fatalf("not ready: %d %v", code, body)
	}
	e.snaps.halted[testVM] = false
	if code, body = e.vmRevert(t, own); code != http.StatusConflict || errCode(body) != "VM_RUNNING" {
		t.Fatalf("running: %d %v", code, body)
	}
	e.snaps.halted[testVM] = true
	if code, _ = e.vmRevert(t, own); code != http.StatusAccepted {
		t.Fatalf("revert: %d", code)
	}
	if code, body = e.vmRevert(t, own); code != http.StatusConflict || errCode(body) != "VM_REVERTING" {
		t.Fatalf("twice: %d %v", code, body)
	}
	// The VM's own snapshot taken during a revert would copy the old disk.
	if code, body = e.do(t, http.MethodPost, "/snapshots", `{"name":"root-3","vmId":"`+testVM+`"}`); code != http.StatusConflict || errCode(body) != "VM_REVERTING" {
		t.Fatalf("snapshot while reverting: %d %v", code, body)
	}
	// A deleted VM's snapshots belong to no VM, so a VM made again under its name cannot revert to them.
	e.do(t, http.MethodDelete, "/vms/platform-db-01", "")
	e.store.vms = append(e.store.vms, domain.VirtualMachine{ID: "platform-db-01", ProjectID: "platform", Name: "db-01", RootDiskBytes: 10 << 30})
	if code, body = e.do(t, http.MethodPost, "/vms/platform-db-01/revert", `{"snapshotId":"`+other+`"}`); code != http.StatusBadRequest || errCode(body) != "SNAPSHOT_OF_OTHER_VM" {
		t.Fatalf("recreated VM: %d %v", code, body)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestStartAndDeleteRefusedWhileReverting(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	e.vmRevert(t, snap)
	for _, c := range []struct{ method, path string }{{http.MethodPost, "/vms/" + testVM + "/start"}, {http.MethodDelete, "/vms/" + testVM}} {
		if code, body := e.do(t, c.method, c.path, ""); code != http.StatusConflict || errCode(body) != "VM_REVERTING" {
			t.Fatalf("%s %s: %d %v", c.method, c.path, code, body)
		}
	}
	if code, body := e.do(t, http.MethodDelete, "/snapshots/"+snap, ""); code != http.StatusConflict || errCode(body) != "SNAPSHOT_IN_USE" {
		t.Fatalf("delete the snapshot: %d %v", code, body)
	}
}

func TestVolumeFromRootSnapshot(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"rescue","snapshotId":"`+snap+`"}`)
	if code != http.StatusCreated || body["data"].(map[string]any)["sizeBytes"] != float64(10<<30) {
		t.Fatalf("volume from root snapshot: %d %v", code, body)
	}
}

// A VM whose object is gone from the cluster could never be moved onto a reverted disk, so neither a
// snapshot nor a revert starts, and a revert already under way can still be cancelled.
func TestRootSnapshotNeedsTheVMInTheCluster(t *testing.T) {
	e := newSnapEnv()
	e.stoppedVM()
	snap := e.rootSnapshot(t, "root-1")
	e.ready(snap)
	e.snaps.missing = map[string]bool{testVM: true}
	if code, body := e.do(t, http.MethodPost, "/snapshots", `{"name":"root-2","vmId":"`+testVM+`"}`); code != http.StatusConflict || errCode(body) != "VM_DISK_NOT_READY" {
		t.Fatalf("snapshot: %d %v", code, body)
	}
	if code, body := e.vmRevert(t, snap); code != http.StatusConflict || errCode(body) != "VM_DISK_NOT_READY" {
		t.Fatalf("revert: %d %v", code, body)
	}
	e.snaps.missing = nil
	if code, _ := e.vmRevert(t, snap); code != http.StatusAccepted {
		t.Fatalf("revert: %d", code)
	}
	e.prov.roots.useErr = kubevirt.ErrVirtualMachineNotFound
	if code, body := e.do(t, http.MethodDelete, "/vms/"+testVM+"/revert", ""); code != http.StatusNoContent {
		t.Fatalf("cancel with the VM gone: %d %v", code, body)
	}
	if vm := e.vm(); vm.RevertingTo != "" {
		t.Fatalf("still reverting %+v", vm)
	}
}
