package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// SnapshotStateReader reads snapshots from the cluster, and what a snapshot needs to know about the VM its
// volume is attached to.
type SnapshotStateReader interface {
	SnapshotStates(ctx context.Context, snapshots []domain.Snapshot) (map[string]kubevirt.SnapshotState, error)
	// VirtualMachineHalted says whether the VM is stopped by its user, so its disks are not being written.
	VirtualMachineHalted(ctx context.Context, vmID string) (bool, error)
	// SnapshotsSupported says whether the cluster serves volume snapshots at all.
	SnapshotsSupported(ctx context.Context) (bool, error)
	// VirtualMachineExists says whether the VM's object is in the cluster.
	VirtualMachineExists(ctx context.Context, vmID string) (bool, error)
	// RootDiskStates says, per VM, whether its root disk is ready and how a revert of it is going.
	RootDiskStates(ctx context.Context, vms []domain.VirtualMachine) (map[string]kubevirt.RootDiskState, error)
}

func snapshotsAvailable(ctx context.Context, reader SnapshotStateReader) bool {
	if reader == nil {
		return false
	}
	ok, err := reader.SnapshotsSupported(ctx)
	if err != nil {
		log.Printf("check snapshot support: %v", err)
	}
	return ok
}

// withSnapshotState fills in status from the cluster and records the first time a snapshot is seen ready.
// When the cluster cannot be read, a snapshot once seen ready is Ready and any other is Creating.
func withSnapshotState(ctx context.Context, store Store, reader SnapshotStateReader, snapshots []domain.Snapshot) []domain.Snapshot {
	states, err := reader.SnapshotStates(ctx, snapshots)
	if err != nil {
		log.Printf("read snapshot states: %v", err)
	}
	for i := range snapshots {
		s := &snapshots[i]
		st, ok := states[s.ID]
		switch {
		case ok:
			s.Status, s.StatusMessage, s.StoredBytes = st.Status, st.Message, st.StoredBytes
			if st.Status == kubevirt.SnapshotReady && s.ReadyAt == nil {
				if err := store.MarkSnapshotReady(ctx, s.ID); err != nil {
					log.Printf("mark snapshot %s ready: %v", s.ID, err)
				}
			}
		case s.ReadyAt != nil:
			s.Status = kubevirt.SnapshotReady
		default:
			s.Status = kubevirt.SnapshotCreating
		}
	}
	return snapshots
}

// snapshotHold says whether a snapshot of any of these volumes holds them: SnapshotCreating while one is
// copying, SnapshotFailed when one failed, or "" when none holds them. A failed snapshot holds the volume
// until it is deleted, as the driver's archive may still be running and a retry can turn it ready. Only
// snapshots never seen ready are looked up in the cluster, so volumes whose snapshots are done do not depend
// on reading it; a failed read of a pending one is an error, so the caller refuses rather than guesses.
func snapshotHold(ctx context.Context, store Store, reader SnapshotStateReader, projectID string, volumeIDs []string) (string, error) {
	if reader == nil || len(volumeIDs) == 0 {
		return "", nil
	}
	pending, err := store.ListUnreadySnapshotsOfVolumes(ctx, projectID, volumeIDs)
	if err != nil {
		return "", err
	}
	return pendingSnapshotHold(ctx, store, reader, pending)
}

// pendingSnapshotHold is snapshotHold for snapshots never seen ready.
func pendingSnapshotHold(ctx context.Context, store Store, reader SnapshotStateReader, pending []domain.Snapshot) (string, error) {
	if len(pending) == 0 {
		return "", nil
	}
	states, err := reader.SnapshotStates(ctx, pending)
	if err != nil {
		return "", err
	}
	hold := ""
	for _, s := range pending {
		switch states[s.ID].Status {
		case kubevirt.SnapshotReady:
			if err := store.MarkSnapshotReady(ctx, s.ID); err != nil {
				log.Printf("mark snapshot %s ready: %v", s.ID, err)
			}
		case kubevirt.SnapshotCreating:
			hold = kubevirt.SnapshotCreating
		case kubevirt.SnapshotFailed:
			if hold == "" {
				hold = kubevirt.SnapshotFailed
			}
		}
	}
	return hold, nil
}

// refuseWhileSnapshotting answers the request and returns false when a snapshot of one of these volumes is
// still being taken, or that cannot be known.
func refuseWhileSnapshotting(w http.ResponseWriter, r *http.Request, store Store, reader SnapshotStateReader, projectID string, volumeIDs []string) bool {
	hold, err := snapshotHold(r.Context(), store, reader, projectID, volumeIDs)
	if err != nil {
		log.Printf("check snapshots of %v: %v", volumeIDs, err)
		writeError(w, http.StatusServiceUnavailable, "SNAPSHOT_STATE_UNKNOWN", "could not tell whether a snapshot is still being taken; try again")
		return false
	}
	switch hold {
	case kubevirt.SnapshotCreating:
		writeError(w, http.StatusConflict, "SNAPSHOT_IN_PROGRESS", "a snapshot of the volume is still being taken; try again once it is ready")
		return false
	case kubevirt.SnapshotFailed:
		writeError(w, http.StatusConflict, "SNAPSHOT_FAILED", "a snapshot of the volume failed and may still be copying it; delete that snapshot first")
		return false
	}
	return true
}

// lockKey takes one of the locks, or answers the request and returns false when the client went away while
// waiting. Locks are taken VM first, then volume, then snapshot.
func lockKey(w http.ResponseWriter, r *http.Request, locks *vpcLocks, key string) (func(), bool) {
	unlock, err := locks.lock(r.Context(), key)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "REQUEST_CANCELLED", "the request ended while waiting for another change to finish")
		return nil, false
	}
	return unlock, true
}

func writeSnapshotError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storepkg.ErrSnapshotNameInvalid):
		writeError(w, http.StatusBadRequest, "INVALID_SNAPSHOT_NAME", err.Error())
	case errors.Is(err, storepkg.ErrSnapshotNameTaken):
		writeError(w, http.StatusConflict, "SNAPSHOT_NAME_TAKEN", err.Error())
	case errors.Is(err, storepkg.ErrSnapshotNotFound):
		writeError(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "snapshot was not found")
	case errors.Is(err, storepkg.ErrVolumeNotFound):
		writeError(w, http.StatusNotFound, "VOLUME_NOT_FOUND", "volume was not found")
	default:
		log.Printf("snapshot request: %v", err)
		writeError(w, http.StatusInternalServerError, "SNAPSHOT_REQUEST_FAILED", "failed to handle the snapshot request")
	}
}

// snapshotReady says whether a snapshot can be restored from. It always reads the cluster: a snapshot once
// ready may have been deleted there since, and a volume restored from it would never finish.
func snapshotReady(ctx context.Context, store Store, reader SnapshotStateReader, s domain.Snapshot) (bool, error) {
	states, err := reader.SnapshotStates(ctx, []domain.Snapshot{s})
	if err != nil {
		return false, err
	}
	if states[s.ID].Status != kubevirt.SnapshotReady {
		return false, nil
	}
	if s.ReadyAt == nil {
		if err := store.MarkSnapshotReady(ctx, s.ID); err != nil {
			log.Printf("mark snapshot %s ready: %v", s.ID, err)
		}
	}
	return true, nil
}

// createVolumeFromSnapshot makes a volume from a ready snapshot while holding the snapshot's lock, so the
// snapshot cannot be deleted before the cluster starts copying it.
func createVolumeFromSnapshot(w http.ResponseWriter, r *http.Request, store Store, provisioner Provisioner, reader SnapshotStateReader, locks *vpcLocks, projectID string, in domain.CreateVolumeInput) (domain.Volume, bool) {
	if reader == nil {
		writeError(w, http.StatusServiceUnavailable, "SNAPSHOTS_UNAVAILABLE", "this cluster does not support snapshots")
		return domain.Volume{}, false
	}
	unlock, ok := lockKey(w, r, locks, "snapshot/"+in.SnapshotID)
	if !ok {
		return domain.Volume{}, false
	}
	defer unlock()
	s, err := store.GetSnapshot(r.Context(), projectID, in.SnapshotID)
	if err != nil {
		writeSnapshotError(w, err)
		return domain.Volume{}, false
	}
	if in.SizeGiB != 0 && int64(in.SizeGiB)<<30 != s.SizeBytes {
		writeError(w, http.StatusBadRequest, "SNAPSHOT_SIZE_FIXED", "a volume made from a snapshot has the size of the snapshot's volume")
		return domain.Volume{}, false
	}
	ready, err := snapshotReady(r.Context(), store, reader, s)
	if err != nil {
		log.Printf("read snapshot %s: %v", s.ID, err)
		writeError(w, http.StatusServiceUnavailable, "SNAPSHOT_STATE_UNKNOWN", "could not tell whether the snapshot is ready; try again")
		return domain.Volume{}, false
	}
	if !ready {
		writeError(w, http.StatusConflict, "SNAPSHOT_NOT_READY", "the snapshot is not ready yet")
		return domain.Volume{}, false
	}
	unlockNew, ok := lockKey(w, r, locks, newKey("volume", projectID, in.Name))
	if !ok {
		return domain.Volume{}, false
	}
	defer unlockNew()
	v, err := store.CreateVolumeFromSnapshot(r.Context(), projectID, in.Name, s)
	if err != nil {
		writeVolumeError(w, 0, err)
		return domain.Volume{}, false
	}
	if err := provisioner.CreateVolume(r.Context(), v); err != nil {
		log.Printf("provision volume %s from snapshot %s: %v", v.ID, s.ID, err)
		removeFailedVolume(r.Context(), store, provisioner, v)
		writeVolumeError(w, http.StatusBadGateway, errVolumeProvision)
		return domain.Volume{}, false
	}
	return v, true
}

// registerSnapshotRoutes serves snapshots. Taking one holds the locks of the volume's VM (if attached) and
// of the volume, so the VM cannot start and the volume cannot move while it is checked and recorded.
func registerSnapshotRoutes(router chi.Router, store Store, provisioner Provisioner, reader SnapshotStateReader, volumes VolumeStateReader, locks *vpcLocks) {
	const base = "/api/v1/projects/{projectID}/snapshots"
	served := func(w http.ResponseWriter) bool {
		if reader == nil {
			writeError(w, http.StatusServiceUnavailable, "SNAPSHOTS_UNAVAILABLE", "this cluster does not support snapshots")
			return false
		}
		return true
	}

	router.Get(base, func(w http.ResponseWriter, r *http.Request) {
		if !served(w) {
			return
		}
		snapshots, err := store.ListSnapshots(r.Context(), chi.URLParam(r, "projectID"))
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": withSnapshotState(r.Context(), store, reader, snapshots)})
	})

	router.Get(base+"/{snapshotID}", func(w http.ResponseWriter, r *http.Request) {
		if !served(w) {
			return
		}
		s, err := store.GetSnapshot(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "snapshotID"))
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": withSnapshotState(r.Context(), store, reader, []domain.Snapshot{s})[0]})
	})

	router.Post(base, func(w http.ResponseWriter, r *http.Request) {
		if !served(w) {
			return
		}
		if !snapshotsAvailable(r.Context(), reader) {
			writeError(w, http.StatusServiceUnavailable, "SNAPSHOTS_UNAVAILABLE", "this cluster does not support snapshots")
			return
		}
		var request struct {
			Name     string `json:"name"`
			VolumeID string `json:"volumeId"`
			VMID     string `json:"vmId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if request.VMID != "" {
			if request.VolumeID != "" {
				writeError(w, http.StatusBadRequest, "INVALID_SNAPSHOT_SOURCE", "name either a volume or a virtual machine, not both")
				return
			}
			createRootDiskSnapshot(w, r, store, provisioner, reader, locks, projectID, request.Name, request.VMID)
			return
		}
		v, err := store.GetVolume(r.Context(), projectID, request.VolumeID)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		lockedVM := v.VMID
		if lockedVM != "" {
			unlockVM, ok := lockKey(w, r, locks, "vm/"+lockedVM)
			if !ok {
				return
			}
			defer unlockVM()
		}
		unlockVolume, ok := lockKey(w, r, locks, "volume/"+v.ID)
		if !ok {
			return
		}
		defer unlockVolume()
		// Read it again under the locks: it may have been attached, detached or deleted meanwhile.
		if v, err = store.GetVolume(r.Context(), projectID, v.ID); err != nil {
			writeSnapshotError(w, err)
			return
		}
		if v.VMID != lockedVM {
			writeError(w, http.StatusConflict, "VOLUME_BUSY", "the volume changed while the request waited; try again")
			return
		}
		state := withVolumeState(r.Context(), volumes, []domain.Volume{v})[0].Status
		switch {
		case v.VMID == "" && state == kubevirt.VolumeAvailable:
		case v.VMID != "" && state == kubevirt.VolumeInUse:
			halted, err := reader.VirtualMachineHalted(r.Context(), v.VMID)
			if err != nil {
				log.Printf("snapshot of %s: read VM %s: %v", v.ID, v.VMID, err)
				writeError(w, http.StatusServiceUnavailable, "VM_STATUS_UNAVAILABLE", "could not tell whether the virtual machine is stopped; try again")
				return
			}
			if !halted {
				writeError(w, http.StatusConflict, "VOLUME_IN_USE", "the volume is attached to a running virtual machine; stop the virtual machine or detach the volume first")
				return
			}
		default:
			writeError(w, http.StatusConflict, "VOLUME_IN_USE", "a snapshot can be taken only of an available volume or one attached to a stopped virtual machine; it is "+state)
			return
		}
		unlockNew, ok := lockKey(w, r, locks, newKey("snapshot", projectID, request.Name))
		if !ok {
			return
		}
		defer unlockNew()
		s, err := store.CreateSnapshot(r.Context(), projectID, request.Name, v)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		if err := provisioner.CreateSnapshot(r.Context(), s); err != nil {
			log.Printf("provision snapshot %s: %v", s.ID, err)
			removeFailedSnapshot(r.Context(), store, provisioner, s)
			writeError(w, http.StatusBadGateway, "SNAPSHOT_PROVISION_FAILED", "failed to create the snapshot in the cluster")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"data": withSnapshotState(r.Context(), store, reader, []domain.Snapshot{s})[0]})
	})

	router.Delete(base+"/{snapshotID}", func(w http.ResponseWriter, r *http.Request) {
		if !served(w) {
			return
		}
		projectID, id := chi.URLParam(r, "projectID"), chi.URLParam(r, "snapshotID")
		unlock, ok := lockKey(w, r, locks, "snapshot/"+id)
		if !ok {
			return
		}
		defer unlock()
		reverting, err := store.ListVolumesRevertingTo(r.Context(), projectID, id)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		if len(reverting) > 0 {
			writeError(w, http.StatusConflict, "SNAPSHOT_IN_USE", "volume "+reverting[0].Name+" is being reverted to this snapshot")
			return
		}
		revertingVMs, err := store.ListVMsRevertingTo(r.Context(), projectID, id)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		if len(revertingVMs) > 0 {
			writeError(w, http.StatusConflict, "SNAPSHOT_IN_USE", "virtual machine "+revertingVMs[0].Name+" is being reverted to this snapshot")
			return
		}
		filling, err := store.ListImagesFillingFrom(r.Context(), projectID, id)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		if len(filling) > 0 {
			writeError(w, http.StatusConflict, "SNAPSHOT_IN_USE", "image "+filling[0].Name+" is still being made from this snapshot")
			return
		}
		made, err := store.ListVolumesFromSnapshot(r.Context(), projectID, id)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		if len(made) > 0 && volumes != nil {
			states, err := volumes.VolumeStates(r.Context(), made)
			if err != nil {
				log.Printf("delete snapshot %s: read volumes made from it: %v", id, err)
				writeError(w, http.StatusServiceUnavailable, "SNAPSHOT_STATE_UNKNOWN", "could not tell whether a volume is still being made from the snapshot; try again")
				return
			}
			for _, v := range made {
				if states[v.ID].Status == kubevirt.VolumeCreating {
					writeError(w, http.StatusConflict, "SNAPSHOT_IN_USE", "volume "+v.Name+" is still being made from this snapshot")
					return
				}
			}
		}
		s, err := store.GetSnapshot(r.Context(), projectID, id)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		unlockNew, ok := lockKey(w, r, locks, newKey("snapshot", projectID, s.Name))
		if !ok {
			return
		}
		defer unlockNew()
		err = store.DeleteSnapshot(r.Context(), projectID, id, func(s domain.Snapshot) error {
			return provisioner.DeleteSnapshot(r.Context(), s)
		})
		if err != nil {
			if errors.Is(err, storepkg.ErrSnapshotNotFound) {
				writeSnapshotError(w, err)
				return
			}
			log.Printf("delete snapshot %s: %v", id, err)
			writeError(w, http.StatusBadGateway, "SNAPSHOT_DELETE_FAILED", "failed to delete the snapshot in the cluster")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
