package httpapi

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/kloudia/kloudia/backend/internal/domain"
	"github.com/kloudia/kloudia/backend/internal/kubevirt"
)

// registerRevertRoutes serves reverting a detached volume to one of its snapshots. The revert makes a new
// disk from the snapshot beside the old one; reading the volume later moves it onto the new disk once that
// is ready, or ends the revert and keeps the old disk if it failed. Revert takes the volume's lock and then
// the snapshot's, after any VM lock, like the other volume routes.
func registerRevertRoutes(router chi.Router, store Store, provisioner Provisioner, volumes VolumeStateReader, snapshots SnapshotStateReader, locks *vpcLocks) {
	const base = "/api/v1/projects/{projectID}/volumes/{volumeID}/revert"

	router.Post(base, func(w http.ResponseWriter, r *http.Request) {
		if snapshots == nil {
			writeError(w, http.StatusServiceUnavailable, "SNAPSHOTS_UNAVAILABLE", "this cluster does not support snapshots")
			return
		}
		var request struct {
			SnapshotID string `json:"snapshotId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.SnapshotID == "" {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must name the snapshot to revert to")
			return
		}
		projectID, volumeID := chi.URLParam(r, "projectID"), chi.URLParam(r, "volumeID")
		unlock, ok := lockKey(w, r, locks, "volume/"+volumeID)
		if !ok {
			return
		}
		defer unlock()
		v, err := store.GetVolume(r.Context(), projectID, volumeID)
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		unlockSnap, ok := lockKey(w, r, locks, "snapshot/"+request.SnapshotID)
		if !ok {
			return
		}
		defer unlockSnap()
		s, err := store.GetSnapshot(r.Context(), projectID, request.SnapshotID)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		if s.VolumeID != v.ID {
			writeError(w, http.StatusBadRequest, "SNAPSHOT_OF_OTHER_VOLUME", "a volume reverts only to its own snapshots")
			return
		}
		if v.VMID != "" {
			writeError(w, http.StatusConflict, "VOLUME_ATTACHED", "detach the volume before reverting it")
			return
		}
		if v.RevertingTo != "" {
			writeError(w, http.StatusConflict, "VOLUME_REVERTING", "the volume is being reverted to a snapshot")
			return
		}
		if st := withVolumeState(r.Context(), volumes, []domain.Volume{v})[0].Status; st != kubevirt.VolumeAvailable {
			writeError(w, http.StatusConflict, "VOLUME_BUSY", "the volume is "+st+"; revert it once it is available")
			return
		}
		ready, err := snapshotReady(r.Context(), store, snapshots, s)
		if err != nil {
			log.Printf("read snapshot %s: %v", s.ID, err)
			writeError(w, http.StatusServiceUnavailable, "SNAPSHOT_STATE_UNKNOWN", "could not tell whether the snapshot is ready; try again")
			return
		}
		if !ready {
			writeError(w, http.StatusConflict, "SNAPSHOT_NOT_READY", "the snapshot is not ready")
			return
		}
		clusterErr := error(nil)
		v, err = store.StartRevert(r.Context(), projectID, volumeID, s.ID, func(cur domain.Volume) error {
			clusterErr = provisioner.CreateRevertDisk(r.Context(), cur)
			return clusterErr
		})
		if err != nil {
			if clusterErr != nil {
				log.Printf("revert volume %s to %s: %v", volumeID, s.ID, err)
				writeError(w, http.StatusBadGateway, "REVERT_FAILED", "the cluster could not start making the volume's new disk")
				return
			}
			writeVolumeError(w, 0, err)
			return
		}
		v.Status = kubevirt.VolumeReverting
		writeJSON(w, http.StatusAccepted, map[string]any{"data": v})
	})

	router.Delete(base, func(w http.ResponseWriter, r *http.Request) {
		projectID, volumeID := chi.URLParam(r, "projectID"), chi.URLParam(r, "volumeID")
		unlock, ok := lockKey(w, r, locks, "volume/"+volumeID)
		if !ok {
			return
		}
		defer unlock()
		v, err := store.GetVolume(r.Context(), projectID, volumeID)
		if err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		if v.RevertingTo == "" {
			writeError(w, http.StatusConflict, "VOLUME_NOT_REVERTING", "the volume is not being reverted")
			return
		}
		if err := provisioner.DeleteRevertDisk(r.Context(), v); err != nil {
			log.Printf("cancel revert of %s: %v", volumeID, err)
			writeError(w, http.StatusBadGateway, "REVERT_CANCEL_FAILED", "the cluster could not remove the new disk; try again")
			return
		}
		if err := store.EndRevert(r.Context(), projectID, volumeID, v.RevertDisk, ""); err != nil {
			writeVolumeError(w, 0, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// settleReverts finishes the reverts among these volumes whose new disk is ready, and ends the ones whose new
// disk failed. It reports whether it changed any, so the caller reads the volumes again.
func settleReverts(ctx context.Context, store Store, provisioner Provisioner, reader VolumeStateReader, locks *vpcLocks, projectID string, volumes []domain.Volume) bool {
	var reverting []domain.Volume
	for _, v := range volumes {
		if v.RevertingTo != "" {
			reverting = append(reverting, v)
		}
	}
	if len(reverting) == 0 || reader == nil {
		return false
	}
	states, err := reader.VolumeStates(ctx, reverting)
	if err != nil {
		log.Printf("read reverting volumes: %v", err)
		return false
	}
	changed := false
	for _, v := range reverting {
		st := states[v.ID]
		if st.Revert != kubevirt.RevertSucceeded && st.Revert != kubevirt.RevertFailed {
			continue
		}
		if settleRevert(ctx, store, provisioner, locks, projectID, v, st) {
			changed = true
		}
	}
	return changed
}

func settleRevert(ctx context.Context, store Store, provisioner Provisioner, locks *vpcLocks, projectID string, v domain.Volume, st kubevirt.VolumeState) bool {
	unlock, err := locks.lock(ctx, "volume/"+v.ID)
	if err != nil {
		return false
	}
	defer unlock()
	if st.Revert == kubevirt.RevertSucceeded {
		old, err := store.FinishRevert(ctx, projectID, v.ID, v.RevertDisk)
		if err != nil {
			log.Printf("finish revert of %s: %v", v.ID, err)
			return false
		}
		// The volume is on its new disk now; a failure here only leaves the old one taking space.
		if err := provisioner.DeleteVolume(ctx, old); err != nil {
			log.Printf("remove volume %s's old disk %d: %v", v.ID, old.DiskGeneration, err)
		}
		return true
	}
	message := st.Message
	if message == "" {
		message = "the cluster could not make the new disk"
	}
	if err := store.EndRevert(ctx, projectID, v.ID, v.RevertDisk, message); err != nil {
		log.Printf("end failed revert of %s: %v", v.ID, err)
		return false
	}
	if err := provisioner.DeleteRevertDisk(ctx, v); err != nil {
		log.Printf("remove failed revert disk of %s: %v", v.ID, err)
	}
	return true
}
