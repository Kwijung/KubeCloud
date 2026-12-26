package httpapi

import (
	"context"
	"errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// imageSnapshotSource tells the image cache about the snapshot an image is filled from, reading it the way the
// snapshot pages do.
type imageSnapshotSource struct {
	store  Store
	reader SnapshotStateReader
}

// NewImageSnapshotSource answers the image cache from the store and the cluster.
func NewImageSnapshotSource(store Store, reader SnapshotStateReader) kubevirt.ImageSnapshotSource {
	return imageSnapshotSource{store: store, reader: reader}
}

func (s imageSnapshotSource) SnapshotState(ctx context.Context, projectID, snapshotID string) (bool, bool, bool, error) {
	snapshot, err := s.store.GetSnapshot(ctx, projectID, snapshotID)
	if errors.Is(err, storepkg.ErrSnapshotNotFound) {
		return false, false, false, nil
	}
	if err != nil {
		return false, false, false, err
	}
	snapshot = withSnapshotState(ctx, s.store, s.reader, []domain.Snapshot{snapshot})[0]
	if snapshot.Status == kubevirt.SnapshotMissing {
		// Gone from the cluster: it will never turn ready.
		return false, false, false, nil
	}
	return true, snapshot.Status == kubevirt.SnapshotReady, snapshot.Status == kubevirt.SnapshotFailed, nil
}
