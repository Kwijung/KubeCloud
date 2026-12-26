package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// VolumeStateReader works out volumes' status from the cluster, keyed by volume ID.
type VolumeStateReader interface {
	VolumeStates(ctx context.Context, volumes []domain.Volume) (map[string]kubevirt.VolumeState, error)
}

// withVolumeState fills in status and the guest device path. Without a reader, or when the cluster cannot be
// read, an attached volume is in use and a detached one available.
func withVolumeState(ctx context.Context, reader VolumeStateReader, volumes []domain.Volume) []domain.Volume {
	var states map[string]kubevirt.VolumeState
	if reader != nil {
		var err error
		if states, err = reader.VolumeStates(ctx, volumes); err != nil {
			log.Printf("read volume states: %v", err)
		}
	}
	return applyVolumeStates(volumes, states)
}

// applyVolumeStates fills in volumes' statuses from states already read; volumes missing from states get
// the status the store alone implies.
func applyVolumeStates(volumes []domain.Volume, states map[string]kubevirt.VolumeState) []domain.Volume {
	for i := range volumes {
		v := &volumes[i]
		if st, ok := states[v.ID]; ok {
			v.Status, v.StatusMessage = st.Status, st.Message
		} else if v.RevertingTo != "" {
			v.Status = kubevirt.VolumeReverting
		} else if v.VMID != "" {
			v.Status = kubevirt.VolumeInUse
		} else {
			v.Status = kubevirt.VolumeAvailable
		}
		if v.VMID != "" {
			v.DevicePath = kubevirt.VolumeDevicePath(v.ID)
		}
	}
	return volumes
}

// checkNewVolumes vets the volumes a VM create request asks for before anything is made.
func checkNewVolumes(volumes []domain.CreateVolumeInput) error {
	if len(volumes) > domain.MaxVolumesPerVM {
		return fmt.Errorf("at most %d volumes", domain.MaxVolumesPerVM)
	}
	seen := map[string]bool{}
	for _, v := range volumes {
		if err := storepkg.ValidateVolumeInput(v); err != nil {
			return fmt.Errorf("volume %q: %w", v.Name, err)
		}
		if v.SnapshotID != "" {
			return fmt.Errorf("volume %q: a new virtual machine's volumes start blank; make volumes from snapshots on their own", v.Name)
		}
		name := strings.TrimSpace(v.Name)
		if seen[name] {
			return fmt.Errorf("volume %q is listed twice", name)
		}
		seen[name] = true
	}
	return nil
}

// newKey is held from before a volume or snapshot is recorded until it is in the cluster, and to delete one: deleting
// it in between would remove nothing from the cluster, and then the disk comes. Its ID is not known yet, so the key is
// its name. Nothing else is locked while holding it.
func newKey(kind, projectID, name string) string {
	return "new-" + kind + "/" + projectID + "/" + strings.TrimSpace(name)
}

// removeFailed undoes a volume or snapshot the cluster refused, or may have made without saying so. The record stays
// when the cluster cannot be asked to delete it.
func removeFailed(ctx context.Context, what string, remove func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if err := remove(ctx); err != nil {
		log.Printf("roll back %s: %v", what, err)
	}
}

func removeFailedVolume(ctx context.Context, store Store, provisioner Provisioner, v domain.Volume) {
	removeFailed(ctx, "volume "+v.ID, func(ctx context.Context) error {
		return store.DeleteVolume(ctx, v.ProjectID, v.ID, func(v domain.Volume) error { return provisioner.DeleteVolume(ctx, v) })
	})
}

func removeFailedSnapshot(ctx context.Context, store Store, provisioner Provisioner, s domain.Snapshot) {
	removeFailed(ctx, "snapshot "+s.ID, func(ctx context.Context) error {
		return store.DeleteSnapshot(ctx, s.ProjectID, s.ID, func(s domain.Snapshot) error { return provisioner.DeleteSnapshot(ctx, s) })
	})
}

// createVolume records a volume and creates it in the cluster, removing the record if the cluster refuses.
// The int is the HTTP status for the error.
func createVolume(ctx context.Context, store Store, provisioner Provisioner, locks *vpcLocks, projectID string, in domain.CreateVolumeInput) (domain.Volume, int, error) {
	unlock, err := locks.lock(ctx, newKey("volume", projectID, in.Name))
	if err != nil {
		return domain.Volume{}, 0, err
	}
	defer unlock()
	v, err := store.CreateVolume(ctx, projectID, in)
	if err != nil {
		return domain.Volume{}, 0, err
	}
	if err := provisioner.CreateVolume(ctx, v); err != nil {
		log.Printf("provision volume %s: %v", v.ID, err)
		removeFailedVolume(ctx, store, provisioner, v)
		return domain.Volume{}, http.StatusBadGateway, errVolumeProvision
	}
	return v, 0, nil
}

var errVolumeProvision = errors.New("failed to create the volume in the cluster")

// createVolumes creates several volumes, removing the ones already made if one fails.
func createVolumes(ctx context.Context, store Store, provisioner Provisioner, locks *vpcLocks, projectID string, inputs []domain.CreateVolumeInput) ([]domain.Volume, int, error) {
	var made []domain.Volume
	for _, in := range inputs {
		v, code, err := createVolume(ctx, store, provisioner, locks, projectID, in)
		if err != nil {
			removeVolumes(ctx, store, provisioner, made)
			return nil, code, err
		}
		made = append(made, v)
	}
	return made, 0, nil
}

// removeVolumes undoes volumes made for a request that failed: detached, then deleted from the cluster and
// the store.
func removeVolumes(ctx context.Context, store Store, provisioner Provisioner, volumes []domain.Volume) {
	for _, v := range volumes {
		if err := store.DetachVolume(ctx, v.ProjectID, v.ID); err != nil {
			log.Printf("roll back volume %s: detach: %v", v.ID, err)
		}
		if err := store.DeleteVolume(ctx, v.ProjectID, v.ID, func(v domain.Volume) error { return provisioner.DeleteVolume(ctx, v) }); err != nil {
			log.Printf("roll back volume %s: %v", v.ID, err)
		}
	}
}

// writeVolumeError answers a volume store error, or err with status code when code is set.
func writeVolumeError(w http.ResponseWriter, code int, err error) {
	switch {
	case code != 0:
		writeError(w, code, "VOLUME_PROVISION_FAILED", err.Error())
	case errors.Is(err, storepkg.ErrVolumeNameInvalid):
		writeError(w, http.StatusBadRequest, "INVALID_VOLUME_NAME", err.Error())
	case errors.Is(err, storepkg.ErrVolumeSizeOutOfRange):
		writeError(w, http.StatusBadRequest, "VOLUME_SIZE_OUT_OF_RANGE", err.Error())
	case errors.Is(err, storepkg.ErrVolumeNameTaken):
		writeError(w, http.StatusConflict, "VOLUME_NAME_TAKEN", err.Error())
	case errors.Is(err, storepkg.ErrVolumeNotFound):
		writeError(w, http.StatusNotFound, "VOLUME_NOT_FOUND", "volume was not found")
	case errors.Is(err, storepkg.ErrNotFound):
		writeError(w, http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found")
	case errors.Is(err, storepkg.ErrVolumeAttached):
		writeError(w, http.StatusConflict, "VOLUME_ATTACHED", "detach the volume before deleting it")
	case errors.Is(err, storepkg.ErrVolumeReverting):
		writeError(w, http.StatusConflict, "VOLUME_REVERTING", "the volume is being reverted to a snapshot")
	case errors.Is(err, storepkg.ErrVolumeOtherVM):
		writeError(w, http.StatusConflict, "VOLUME_ATTACHED_ELSEWHERE", err.Error())
	case errors.Is(err, storepkg.ErrVolumeLimitReached):
		writeError(w, http.StatusConflict, "VOLUME_LIMIT_REACHED", err.Error())
	default:
		log.Printf("volume request: %v", err)
		writeError(w, http.StatusInternalServerError, "VOLUME_REQUEST_FAILED", "failed to handle the volume request")
	}
}

// attachVolume attaches a volume that is available, in the store and then the cluster; if the cluster
// refuses, the store goes back to detached.
func attachVolume(ctx context.Context, w http.ResponseWriter, store Store, provisioner Provisioner, reader VolumeStateReader, v domain.Volume, vmID string) bool {
	if v.VMID == vmID {
		return true
	}
	if state := withVolumeState(ctx, reader, []domain.Volume{v})[0]; v.VMID == "" && state.Status != kubevirt.VolumeAvailable {
		writeError(w, http.StatusConflict, "VOLUME_NOT_AVAILABLE", "only an available volume can be attached; it is "+state.Status)
		return false
	}
	if err := store.AttachVolume(ctx, v.ProjectID, v.ID, vmID); err != nil {
		writeVolumeError(w, 0, err)
		return false
	}
	if err := provisioner.AttachVolume(ctx, vmID, v); err != nil {
		log.Printf("attach volume %s to %s: %v", v.ID, vmID, err)
		if derr := store.DetachVolume(ctx, v.ProjectID, v.ID); derr != nil {
			log.Printf("roll back attach of %s: %v", v.ID, derr)
		}
		writeError(w, http.StatusBadGateway, "VOLUME_ATTACH_FAILED", "failed to attach the volume in the cluster")
		return false
	}
	return true
}

// lockVM takes the VM's lock for a volume change, or answers the request and returns false when the client
// went away while waiting.
func lockVM(w http.ResponseWriter, r *http.Request, vmLocks *vpcLocks, vmID string) (func(), bool) {
	return lockKey(w, r, vmLocks, "vm/"+vmID)
}

// registerVolumeRoutes serves volumes. Attach, detach and VM delete hold the VM's lock across their store
// and cluster steps, so two requests for one VM cannot interleave and leave the store and the VM spec
// disagreeing about which volumes are attached.
func registerVolumeRoutes(router chi.Router, store Store, provisioner Provisioner, reader VolumeStateReader, snapshots SnapshotStateReader, vmLocks *vpcLocks) {
	const base = "/api/v1/projects/{projectID}/volumes"

	router.Get(base, func(w http.ResponseWriter, r *http.Request) {
		projectID := chi.URLParam(r, "projectID")
		volumes, err := store.ListVolumes(r.Context(), projectID)
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		states, changed := settleReverts(r.Context(), store, provisioner, reader, vmLocks, projectID, volumes)
		if changed {
			if volumes, err = store.ListVolumes(r.Context(), projectID); err != nil {
				writeVolumeError(w, 0, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"data": withVolumeState(r.Context(), reader, volumes)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": applyVolumeStates(volumes, states)})
	})

	router.Get(base+"/{volumeID}", func(w http.ResponseWriter, r *http.Request) {
		projectID := chi.URLParam(r, "projectID")
		v, err := store.GetVolume(r.Context(), projectID, chi.URLParam(r, "volumeID"))
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		states, changed := settleReverts(r.Context(), store, provisioner, reader, vmLocks, projectID, []domain.Volume{v})
		if changed {
			if v, err = store.GetVolume(r.Context(), projectID, v.ID); err != nil {
				writeVolumeError(w, 0, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"data": withVolumeState(r.Context(), reader, []domain.Volume{v})[0]})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": applyVolumeStates([]domain.Volume{v}, states)[0]})
	})

	router.Post(base, func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			domain.CreateVolumeInput
			VMID string `json:"vmId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if request.VMID != "" {
			if _, err := store.GetVirtualMachine(r.Context(), projectID, request.VMID); err != nil {
				writeError(w, http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found")
				return
			}
		}
		var v domain.Volume
		if request.SnapshotID != "" {
			var ok bool
			if v, ok = createVolumeFromSnapshot(w, r, store, provisioner, snapshots, vmLocks, projectID, request.CreateVolumeInput); !ok {
				return
			}
		} else {
			var code int
			var err error
			if v, code, err = createVolume(r.Context(), store, provisioner, vmLocks, projectID, request.CreateVolumeInput); err != nil {
				writeVolumeError(w, code, err)
				return
			}
		}
		// A new volume is still being created, so it is attached without waiting for it to be available.
		if request.VMID != "" {
			unlock, ok := lockVM(w, r, vmLocks, request.VMID)
			if !ok {
				return
			}
			defer unlock()
			if err := store.AttachVolume(r.Context(), projectID, v.ID, request.VMID); err != nil {
				writeVolumeError(w, 0, err)
				return
			}
			if err := provisioner.AttachVolume(r.Context(), request.VMID, v); err != nil {
				log.Printf("attach new volume %s to %s: %v", v.ID, request.VMID, err)
				_ = store.DetachVolume(r.Context(), projectID, v.ID)
				writeError(w, http.StatusBadGateway, "VOLUME_ATTACH_FAILED", "the volume was created but could not be attached")
				return
			}
			v.VMID = request.VMID
		}
		writeJSON(w, http.StatusCreated, map[string]any{"data": withVolumeState(r.Context(), reader, []domain.Volume{v})[0]})
	})

	router.Delete(base+"/{volumeID}", func(w http.ResponseWriter, r *http.Request) {
		unlockVolume, ok := lockKey(w, r, vmLocks, "volume/"+chi.URLParam(r, "volumeID"))
		if !ok {
			return
		}
		defer unlockVolume()
		v, err := store.GetVolume(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "volumeID"))
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		if !refuseWhileSnapshotting(w, r, store, snapshots, v.ProjectID, []string{v.ID}) {
			return
		}
		unlockNew, ok := lockKey(w, r, vmLocks, newKey("volume", v.ProjectID, v.Name))
		if !ok {
			return
		}
		defer unlockNew()
		// An attached volume is refused by the store below; a detached one only when the cluster is done with it.
		if state := withVolumeState(r.Context(), reader, []domain.Volume{v})[0]; v.VMID == "" && !deletable(state.Status) {
			writeError(w, http.StatusConflict, "VOLUME_BUSY", "the volume is "+state.Status+"; delete it once it is available")
			return
		}
		err = store.DeleteVolume(r.Context(), v.ProjectID, v.ID, func(v domain.Volume) error {
			return provisioner.DeleteVolume(r.Context(), v)
		})
		if err != nil {
			if !isStoreVolumeError(err) {
				log.Printf("delete volume %s: %v", chi.URLParam(r, "volumeID"), err)
				writeError(w, http.StatusBadGateway, "VOLUME_DELETE_FAILED", "failed to delete the volume in the cluster")
				return
			}
			writeVolumeError(w, 0, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	router.Post(base+"/{volumeID}/attach", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			VMID string `json:"vmId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.VMID == "" {
			writeError(w, http.StatusBadRequest, "INVALID_ATTACH_REQUEST", "vmId is required")
			return
		}
		projectID := chi.URLParam(r, "projectID")
		unlock, ok := lockVM(w, r, vmLocks, request.VMID)
		if !ok {
			return
		}
		defer unlock()
		unlockVolume, ok := lockKey(w, r, vmLocks, "volume/"+chi.URLParam(r, "volumeID"))
		if !ok {
			return
		}
		defer unlockVolume()
		v, err := store.GetVolume(r.Context(), projectID, chi.URLParam(r, "volumeID"))
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		if v.VMID != request.VMID && !refuseWhileSnapshotting(w, r, store, snapshots, projectID, []string{v.ID}) {
			return
		}
		if _, err := store.GetVirtualMachine(r.Context(), projectID, request.VMID); err != nil {
			writeError(w, http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found")
			return
		}
		if v.VMID != "" && v.VMID != request.VMID {
			writeVolumeError(w, 0, storepkg.ErrVolumeOtherVM)
			return
		}
		if attachVolume(r.Context(), w, store, provisioner, reader, v, request.VMID) {
			w.WriteHeader(http.StatusNoContent)
		}
	})

	router.Post(base+"/{volumeID}/detach", func(w http.ResponseWriter, r *http.Request) {
		projectID := chi.URLParam(r, "projectID")
		v, err := store.GetVolume(r.Context(), projectID, chi.URLParam(r, "volumeID"))
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		if v.VMID == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		unlock, ok := lockVM(w, r, vmLocks, v.VMID)
		if !ok {
			return
		}
		defer unlock()
		unlockVolume, ok := lockKey(w, r, vmLocks, "volume/"+v.ID)
		if !ok {
			return
		}
		defer unlockVolume()
		// Read it again under the lock: a change that held the lock may have detached or moved it.
		lockedVM := v.VMID
		if v, err = store.GetVolume(r.Context(), projectID, v.ID); err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		if v.VMID == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if v.VMID != lockedVM {
			writeError(w, http.StatusConflict, "VOLUME_BUSY", "the volume changed while the request waited; try again")
			return
		}
		if err := provisioner.DetachVolume(r.Context(), v.VMID, v.ID); err != nil {
			log.Printf("detach volume %s from %s: %v", v.ID, v.VMID, err)
			writeError(w, http.StatusBadGateway, "VOLUME_DETACH_FAILED", "failed to detach the volume in the cluster")
			return
		}
		if err := store.DetachVolume(r.Context(), projectID, v.ID); err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// deletable says whether a detached volume in this state can be deleted: not while a VM still holds it. One being
// created can be, because the cluster may never finish it.
func deletable(status string) bool {
	return status == kubevirt.VolumeAvailable || status == kubevirt.VolumeCreating || status == kubevirt.VolumeFailed || status == kubevirt.VolumeMissing
}

// isStoreVolumeError says whether err is one of the store's own refusals rather than a cluster failure
// passed back from the delete callback.
func isStoreVolumeError(err error) bool {
	for _, known := range []error{storepkg.ErrVolumeNotFound, storepkg.ErrVolumeAttached, storepkg.ErrVolumeReverting} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}
