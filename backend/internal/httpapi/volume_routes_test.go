package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// The fake store's volume methods follow the Postgres store's rules.

func (s *fakeCatalogStore) findVolume(projectID, id string) int {
	for i, v := range s.volumes {
		if v.ProjectID == projectID && v.ID == id {
			return i
		}
	}
	return -1
}

func (s *fakeCatalogStore) CreateVolume(_ context.Context, projectID string, in domain.CreateVolumeInput) (domain.Volume, error) {
	if err := storepkg.ValidateVolumeInput(in); err != nil {
		return domain.Volume{}, err
	}
	for _, v := range s.volumes {
		if v.ProjectID == projectID && v.Name == in.Name {
			return domain.Volume{}, storepkg.ErrVolumeNameTaken
		}
	}
	v := domain.Volume{ID: projectID + "-" + in.Name + "-x", ProjectID: projectID, Name: in.Name, SizeBytes: int64(in.SizeGiB) << 30}
	s.volumes = append(s.volumes, v)
	return v, nil
}

func (s *fakeCatalogStore) ListVolumes(_ context.Context, projectID string) ([]domain.Volume, error) {
	out := []domain.Volume{}
	for _, v := range s.volumes {
		if v.ProjectID == projectID {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *fakeCatalogStore) GetVolume(_ context.Context, projectID string, id string) (domain.Volume, error) {
	if i := s.findVolume(projectID, id); i >= 0 {
		return s.volumes[i], nil
	}
	return domain.Volume{}, storepkg.ErrVolumeNotFound
}

func (s *fakeCatalogStore) DeleteVolume(_ context.Context, projectID string, id string, clusterDelete func(domain.Volume) error) error {
	i := s.findVolume(projectID, id)
	if i < 0 {
		return storepkg.ErrVolumeNotFound
	}
	if s.volumes[i].VMID != "" {
		return storepkg.ErrVolumeAttached
	}
	if err := clusterDelete(s.volumes[i]); err != nil {
		return err
	}
	s.volumes = append(s.volumes[:i], s.volumes[i+1:]...)
	return nil
}

func (s *fakeCatalogStore) AttachVolume(_ context.Context, projectID string, volumeID string, vmID string) error {
	found := false
	for _, vm := range s.vms {
		found = found || (vm.ProjectID == projectID && vm.ID == vmID)
	}
	if !found {
		return storepkg.ErrNotFound
	}
	i := s.findVolume(projectID, volumeID)
	if i < 0 {
		return storepkg.ErrVolumeNotFound
	}
	switch s.volumes[i].VMID {
	case vmID:
		return nil
	case "":
	default:
		return storepkg.ErrVolumeOtherVM
	}
	n := 0
	for _, v := range s.volumes {
		if v.VMID == vmID {
			n++
		}
	}
	if n >= domain.MaxVolumesPerVM {
		return storepkg.ErrVolumeLimitReached
	}
	s.volumes[i].VMID = vmID
	return nil
}

func (s *fakeCatalogStore) DetachVolume(_ context.Context, projectID string, volumeID string) error {
	i := s.findVolume(projectID, volumeID)
	if i < 0 {
		return storepkg.ErrVolumeNotFound
	}
	s.volumes[i].VMID = ""
	return nil
}

type volumeCalls struct {
	created, deleted     []string
	attached, detached   []string // "vmID/volumeID"
	order                []string // "attach" and "detach", in the order the cluster saw them
	createErr, attachErr error
	// When set, AttachVolume reports on attachStarted and then waits for attachGate.
	attachStarted, attachGate chan struct{}
}

func (p *recordingProvisioner) CreateVolume(_ context.Context, v domain.Volume) error {
	p.creating()
	p.volumes.created = append(p.volumes.created, v.ID)
	return p.volumes.createErr
}

func (p *recordingProvisioner) DeleteVolume(_ context.Context, v domain.Volume) error {
	p.volumes.deleted = append(p.volumes.deleted, v.ID)
	return p.deleteErr
}

func (p *recordingProvisioner) AttachVolume(_ context.Context, vmID string, v domain.Volume) error {
	if p.volumes.attachGate != nil {
		p.volumes.attachStarted <- struct{}{}
		<-p.volumes.attachGate
	}
	p.volumes.attached = append(p.volumes.attached, vmID+"/"+v.ID)
	p.volumes.order = append(p.volumes.order, "attach")
	return p.volumes.attachErr
}

func (p *recordingProvisioner) DetachVolume(_ context.Context, vmID string, volumeID string) error {
	p.volumes.detached = append(p.volumes.detached, vmID+"/"+volumeID)
	p.volumes.order = append(p.volumes.order, "detach")
	return nil
}

type fakeVolumeStates map[string]kubevirt.VolumeState

func (f fakeVolumeStates) VolumeStates(_ context.Context, volumes []domain.Volume) (map[string]kubevirt.VolumeState, error) {
	out := map[string]kubevirt.VolumeState{}
	for _, v := range volumes {
		if st, ok := f[v.ID]; ok {
			out[v.ID] = st
		}
	}
	return out, nil
}

type volumeEnv struct {
	store  *fakeCatalogStore
	prov   *recordingProvisioner
	states fakeVolumeStates
	router http.Handler
}

func newVolumeEnv() *volumeEnv {
	e := &volumeEnv{
		store:  &fakeCatalogStore{vms: []domain.VirtualMachine{{ID: "platform-web-01", ProjectID: "platform", Name: "web-01"}}},
		prov:   &recordingProvisioner{},
		states: fakeVolumeStates{},
	}
	e.router = NewRouterWithDependencies(Dependencies{Version: "test", Store: e.store, Provisioner: e.prov, VolumeStateReader: e.states})
	return e
}

func (e *volumeEnv) do(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/projects/platform"+path, bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func errCode(body map[string]any) string {
	if e, ok := body["error"].(map[string]any); ok {
		code, _ := e["code"].(string)
		return code
	}
	return ""
}

func TestVolumeRoutesHappyPath(t *testing.T) {
	e := newVolumeEnv()
	code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"data-01","sizeGiB":20}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, body)
	}
	id := body["data"].(map[string]any)["id"].(string)
	if len(e.prov.volumes.created) != 1 {
		t.Fatalf("cluster create calls %v", e.prov.volumes.created)
	}
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	if code, body := e.do(t, http.MethodPost, "/volumes/"+id+"/attach", `{"vmId":"platform-web-01"}`); code != http.StatusNoContent {
		t.Fatalf("attach: %d %v", code, body)
	}
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeInUse}
	code, body = e.do(t, http.MethodGet, "/volumes/"+id, "")
	v := body["data"].(map[string]any)
	if code != http.StatusOK || v["vmId"] != "platform-web-01" || v["status"] != "InUse" || v["devicePath"] != kubevirt.VolumeDevicePath(id) {
		t.Fatalf("get: %d %v", code, body)
	}
	if code, body := e.do(t, http.MethodDelete, "/volumes/"+id, ""); code != http.StatusConflict || errCode(body) != "VOLUME_ATTACHED" {
		t.Fatalf("delete attached: %d %v", code, body)
	}
	if code, _ := e.do(t, http.MethodPost, "/volumes/"+id+"/detach", ""); code != http.StatusNoContent {
		t.Fatalf("detach: %d", code)
	}
	if code, _ := e.do(t, http.MethodPost, "/volumes/"+id+"/detach", ""); code != http.StatusNoContent {
		t.Fatalf("detach again: %d", code)
	}
	if len(e.prov.volumes.detached) != 1 {
		t.Fatalf("detaching a detached volume must not touch the cluster: %v", e.prov.volumes.detached)
	}
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable} // the VMI let go of it
	if code, _ := e.do(t, http.MethodDelete, "/volumes/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if len(e.prov.volumes.deleted) != 1 {
		t.Fatalf("cluster delete calls %v", e.prov.volumes.deleted)
	}
	code, body = e.do(t, http.MethodGet, "/volumes", "")
	if code != http.StatusOK || len(body["data"].([]any)) != 0 {
		t.Fatalf("list after delete: %d %v", code, body)
	}
}

func TestCreateVolumeValidatesAndRollsBack(t *testing.T) {
	e := newVolumeEnv()
	if code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"Bad_Name","sizeGiB":1}`); code != http.StatusBadRequest || errCode(body) != "INVALID_VOLUME_NAME" {
		t.Fatalf("bad name: %d %v", code, body)
	}
	if code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"big","sizeGiB":2000}`); code != http.StatusBadRequest || errCode(body) != "VOLUME_SIZE_OUT_OF_RANGE" {
		t.Fatalf("too big: %d %v", code, body)
	}
	e.do(t, http.MethodPost, "/volumes", `{"name":"dup","sizeGiB":1}`)
	if code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"dup","sizeGiB":1}`); code != http.StatusConflict || errCode(body) != "VOLUME_NAME_TAKEN" {
		t.Fatalf("dup: %d %v", code, body)
	}
	e.prov.volumes.createErr = errors.New("cluster down")
	if code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"lost","sizeGiB":1}`); code != http.StatusBadGateway || errCode(body) != "VOLUME_PROVISION_FAILED" {
		t.Fatalf("cluster failure: %d %v", code, body)
	}
	for _, v := range e.store.volumes {
		if v.Name == "lost" {
			t.Fatal("a volume the cluster could not create must not stay in the store")
		}
	}
}

func TestAttachRefusesVolumeNotAvailable(t *testing.T) {
	e := newVolumeEnv()
	_, body := e.do(t, http.MethodPost, "/volumes", `{"name":"busy","sizeGiB":1}`)
	id := body["data"].(map[string]any)["id"].(string)
	for _, st := range []string{kubevirt.VolumeCreating, kubevirt.VolumeDetaching, kubevirt.VolumeMissing, kubevirt.VolumeFailed} {
		e.states[id] = kubevirt.VolumeState{Status: st}
		if code, body := e.do(t, http.MethodPost, "/volumes/"+id+"/attach", `{"vmId":"platform-web-01"}`); code != http.StatusConflict || errCode(body) != "VOLUME_NOT_AVAILABLE" {
			t.Fatalf("%s: %d %v", st, code, body)
		}
	}
	if len(e.prov.volumes.attached) != 0 || e.store.volumes[0].VMID != "" {
		t.Fatal("a refused attach must change nothing")
	}
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	if code, body := e.do(t, http.MethodPost, "/volumes/"+id+"/attach", `{"vmId":"platform-nope"}`); code != http.StatusNotFound || errCode(body) != "VM_NOT_FOUND" {
		t.Fatalf("missing vm: %d %v", code, body)
	}
}

func TestAttachRollsBackOnClusterFailure(t *testing.T) {
	e := newVolumeEnv()
	_, body := e.do(t, http.MethodPost, "/volumes", `{"name":"flaky","sizeGiB":1}`)
	id := body["data"].(map[string]any)["id"].(string)
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	e.prov.volumes.attachErr = errors.New("conflict storm")
	if code, body := e.do(t, http.MethodPost, "/volumes/"+id+"/attach", `{"vmId":"platform-web-01"}`); code != http.StatusBadGateway || errCode(body) != "VOLUME_ATTACH_FAILED" {
		t.Fatalf("attach: %d %v", code, body)
	}
	if e.store.volumes[0].VMID != "" {
		t.Fatal("the store must show the volume detached after a failed cluster attach")
	}
}

func TestDeleteMissingVolume(t *testing.T) {
	e := newVolumeEnv()
	_, body := e.do(t, http.MethodPost, "/volumes", `{"name":"ghost","sizeGiB":1}`)
	id := body["data"].(map[string]any)["id"].(string)
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeMissing}
	_, body = e.do(t, http.MethodGet, "/volumes", "")
	if body["data"].([]any)[0].(map[string]any)["status"] != "Missing" {
		t.Fatalf("list %v", body)
	}
	if code, _ := e.do(t, http.MethodDelete, "/volumes/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("delete missing: %d", code)
	}
}

func TestCreateVMWithVolumes(t *testing.T) {
	e := newVolumeEnv()
	code, body := e.do(t, http.MethodPost, "/vms", `{"name":"db-01","imageId":"platform-cirros","machineTypeId":"small","volumes":[{"name":"db-data","sizeGiB":50},{"name":"db-wal","sizeGiB":10}]}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, body)
	}
	plan := e.prov.plans[len(e.prov.plans)-1]
	if len(plan.Volumes) != 2 || plan.Volumes[0].VMID != "platform-db-01" {
		t.Fatalf("plan volumes %+v", plan.Volumes)
	}
	if len(e.prov.volumes.created) != 2 || len(e.store.volumes) != 2 || e.store.volumes[1].VMID != "platform-db-01" {
		t.Fatalf("created %v store %+v", e.prov.volumes.created, e.store.volumes)
	}
}

func TestCreateVMWithVolumesRollsBackOnProvisionFailure(t *testing.T) {
	e := newVolumeEnv()
	e.prov.createErr = errors.New("cluster down")
	code, _ := e.do(t, http.MethodPost, "/vms", `{"name":"db-01","imageId":"platform-cirros","machineTypeId":"small","volumes":[{"name":"db-data","sizeGiB":50}]}`)
	if code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", code)
	}
	if len(e.store.volumes) != 0 || len(e.prov.volumes.deleted) != 1 {
		t.Fatalf("volumes left behind: store %+v, cluster deletes %v", e.store.volumes, e.prov.volumes.deleted)
	}
	e.prov.createErr = nil
	code, _ = e.do(t, http.MethodPost, "/vms", `{"name":"db-02","imageId":"missing","machineTypeId":"small","volumes":[{"name":"db2-data","sizeGiB":5}]}`)
	if code != http.StatusBadRequest || len(e.store.volumes) != 0 {
		t.Fatalf("store refusal: %d, volumes %+v", code, e.store.volumes)
	}
}

func TestCreateVMRejectsBadVolumeList(t *testing.T) {
	e := newVolumeEnv()
	nine := `[`
	for i := 0; i < 9; i++ {
		if i > 0 {
			nine += ","
		}
		nine += `{"name":"v` + string(rune('a'+i)) + `","sizeGiB":1}`
	}
	nine += `]`
	for name, vols := range map[string]string{
		"nine":     nine,
		"dup":      `[{"name":"a","sizeGiB":1},{"name":"a","sizeGiB":2}]`,
		"bad name": `[{"name":"A","sizeGiB":1}]`,
		"bad size": `[{"name":"a","sizeGiB":0}]`,
		// A new VM's volumes start blank: a snapshot source here would be dropped without a word.
		"snapshot": `[{"name":"a","sizeGiB":1,"snapshotId":"platform-snap-01-s"}]`,
	} {
		code, body := e.do(t, http.MethodPost, "/vms", `{"name":"x","imageId":"platform-cirros","machineTypeId":"small","volumes":`+vols+`}`)
		if code != http.StatusBadRequest || errCode(body) != "INVALID_VOLUME_REQUEST" {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	if len(e.store.volumes) != 0 || len(e.prov.plans) != 0 || len(e.store.createInputs) != 0 {
		t.Fatal("a refused request must create nothing")
	}
}

// Two tabs: a detach sent while an attach to the same VM is still writing the VM spec must wait for it, or
// the store would say detached while the VM spec still holds the volume.
func TestAttachAndDetachOnOneVMRunInOrder(t *testing.T) {
	e := newVolumeEnv()
	_, body := e.do(t, http.MethodPost, "/volumes", `{"name":"race","sizeGiB":1}`)
	id := body["data"].(map[string]any)["id"].(string)
	e.states[id] = kubevirt.VolumeState{Status: kubevirt.VolumeAvailable}
	e.prov.volumes.attachStarted = make(chan struct{}, 1)
	e.prov.volumes.attachGate = make(chan struct{})

	attachDone := make(chan int, 1)
	go func() {
		code, _ := e.do(t, http.MethodPost, "/volumes/"+id+"/attach", `{"vmId":"platform-web-01"}`)
		attachDone <- code
	}()
	<-e.prov.volumes.attachStarted
	detachDone := make(chan int, 1)
	go func() {
		code, _ := e.do(t, http.MethodPost, "/volumes/"+id+"/detach", "")
		detachDone <- code
	}()
	select {
	case code := <-detachDone:
		t.Fatalf("detach finished (%d) while the attach was still in the cluster", code)
	case <-time.After(100 * time.Millisecond):
	}
	close(e.prov.volumes.attachGate)
	if code := <-attachDone; code != http.StatusNoContent {
		t.Fatalf("attach: %d", code)
	}
	if code := <-detachDone; code != http.StatusNoContent {
		t.Fatalf("detach: %d", code)
	}
	if got := strings.Join(e.prov.volumes.order, ","); got != "attach,detach" {
		t.Fatalf("cluster saw %s", got)
	}
	if e.store.volumes[0].VMID != "" {
		t.Fatal("the volume must end detached")
	}
}

// A volume that a VM still holds or that is being reverted cannot be deleted. One that is never finished can.
func TestDeleteRefusesBusyVolume(t *testing.T) {
	e := newVolumeEnv()
	_, body := e.do(t, http.MethodPost, "/volumes", `{"name":"busy","sizeGiB":1}`)
	id := body["data"].(map[string]any)["id"].(string)
	for _, st := range []string{kubevirt.VolumeInUse, kubevirt.VolumeDetaching} {
		e.states[id] = kubevirt.VolumeState{Status: st}
		if code, body := e.do(t, http.MethodDelete, "/volumes/"+id, ""); code != http.StatusConflict || errCode(body) != "VOLUME_BUSY" {
			t.Fatalf("%s: %d %v", st, code, body)
		}
	}
	if len(e.prov.volumes.deleted) != 0 {
		t.Fatal("a refused delete must not touch the cluster")
	}
	for _, st := range []string{kubevirt.VolumeFailed, kubevirt.VolumeCreating} {
		_, body := e.do(t, http.MethodPost, "/volumes", `{"name":"`+strings.ToLower(st)+`","sizeGiB":1}`)
		id := body["data"].(map[string]any)["id"].(string)
		e.states[id] = kubevirt.VolumeState{Status: st}
		if code, _ := e.do(t, http.MethodDelete, "/volumes/"+id, ""); code != http.StatusNoContent {
			t.Fatalf("delete %s volume: %d", st, code)
		}
	}
}
