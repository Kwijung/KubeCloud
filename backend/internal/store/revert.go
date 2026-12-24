package store

import (
	"context"
	"errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// StartRevert records that a detached volume is being reverted to one of its snapshots. clusterCreate makes
// the new disk while the row stays locked. If it fails, the volume is not left reverting, but the attempt
// keeps its disk number: the cluster may have made that disk before failing, and the next attempt must not
// land on it.
func (p *Postgres) StartRevert(ctx context.Context, projectID string, volumeID string, snapshotID string, clusterCreate func(domain.Volume) error) (domain.Volume, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.Volume{}, err
	}
	defer tx.Rollback(ctx)
	v, err := scanVolume(tx.QueryRow(ctx, `SELECT `+volumeSelectColumns+` FROM volumes WHERE project_id = $1 AND id = $2 FOR UPDATE`, projectID, volumeID))
	if err != nil {
		return domain.Volume{}, err
	}
	if v.VMID != "" {
		return domain.Volume{}, ErrVolumeAttached
	}
	if v.RevertingTo != "" {
		return domain.Volume{}, ErrVolumeReverting
	}
	if err := tx.QueryRow(ctx, `UPDATE volumes SET reverting_to = $2, revert_error = NULL,
  revert_disk = GREATEST(revert_disk, disk_generation) + 1
WHERE id = $1 RETURNING revert_disk`, volumeID, snapshotID).Scan(&v.RevertDisk); err != nil {
		return domain.Volume{}, err
	}
	v.RevertingTo, v.RevertError = snapshotID, ""
	if err := clusterCreate(v); err != nil {
		if _, uerr := tx.Exec(ctx, `UPDATE volumes SET reverting_to = NULL WHERE id = $1`, volumeID); uerr != nil {
			return domain.Volume{}, errors.Join(err, uerr)
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return domain.Volume{}, errors.Join(err, cerr)
		}
		return domain.Volume{}, err
	}
	return v, tx.Commit(ctx)
}

// FinishRevert moves a volume onto the disk a revert made, named by its generation so a late answer about
// an earlier, cancelled attempt cannot finish a later one. It returns the volume as it was, on its old
// disk, for the caller to remove that disk.
func (p *Postgres) FinishRevert(ctx context.Context, projectID string, volumeID string, disk int) (domain.Volume, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.Volume{}, err
	}
	defer tx.Rollback(ctx)
	v, err := scanVolume(tx.QueryRow(ctx, `SELECT `+volumeSelectColumns+` FROM volumes WHERE project_id = $1 AND id = $2 FOR UPDATE`, projectID, volumeID))
	if err != nil {
		return domain.Volume{}, err
	}
	if v.RevertingTo == "" || v.RevertDisk != disk {
		return domain.Volume{}, ErrRevertChanged
	}
	if _, err := tx.Exec(ctx, `UPDATE volumes SET disk_generation = revert_disk, reverting_to = NULL, revert_error = NULL WHERE id = $1`, volumeID); err != nil {
		return domain.Volume{}, err
	}
	return v, tx.Commit(ctx)
}

// EndRevert stops the revert making disk without moving the volume: message says why it failed, or is empty
// when the user cancelled it.
func (p *Postgres) EndRevert(ctx context.Context, projectID string, volumeID string, disk int, message string) error {
	tag, err := p.pool.Exec(ctx, `UPDATE volumes SET reverting_to = NULL, revert_error = NULLIF($4, '')
WHERE project_id = $1 AND id = $2 AND reverting_to IS NOT NULL AND revert_disk = $3`, projectID, volumeID, disk, message)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrRevertChanged
	}
	return nil
}

// ListVolumesRevertingTo lists the volumes being reverted to a snapshot.
func (p *Postgres) ListVolumesRevertingTo(ctx context.Context, projectID string, snapshotID string) ([]domain.Volume, error) {
	return p.listVolumes(ctx, `WHERE project_id = $1 AND reverting_to = $2 ORDER BY created_at, id`, projectID, snapshotID)
}
