package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

var (
	// ErrSnapshotNameInvalid is returned for a name that is not a lowercase DNS label.
	ErrSnapshotNameInvalid = errors.New("snapshot name must be lowercase letters, digits and hyphens, starting and ending with a letter or digit")
	// ErrSnapshotNameTaken is returned when the project already has a snapshot with that name.
	ErrSnapshotNameTaken = errors.New("a snapshot with this name already exists in the project")
	// ErrSnapshotNotFound is returned when the snapshot does not exist in the project.
	ErrSnapshotNotFound = errors.New("snapshot not found")
)

const snapshotSelectColumns = `id, project_id, name, source, volume_id, volume_name, COALESCE(vm_id, ''), vm_name, size_bytes, ready_at, created_at`

func scanSnapshot(row pgx.Row) (domain.Snapshot, error) {
	var s domain.Snapshot
	err := row.Scan(&s.ID, &s.ProjectID, &s.Name, &s.Source, &s.VolumeID, &s.VolumeName, &s.VMID, &s.VMName, &s.SizeBytes, &s.ReadyAt, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Snapshot{}, ErrSnapshotNotFound
	}
	return s, err
}

// CreateSnapshot records a snapshot of a volume, keeping the volume's name and size.
func (p *Postgres) CreateSnapshot(ctx context.Context, projectID string, name string, v domain.Volume) (domain.Snapshot, error) {
	name = strings.TrimSpace(name)
	if !volumeName.MatchString(name) {
		return domain.Snapshot{}, ErrSnapshotNameInvalid
	}
	s, err := scanSnapshot(p.pool.QueryRow(ctx, `
INSERT INTO snapshots (id, project_id, name, volume_id, volume_name, size_bytes)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING `+snapshotSelectColumns, newVolumeID(projectID, name), projectID, name, v.ID, v.Name, v.SizeBytes))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.Snapshot{}, ErrSnapshotNameTaken
	}
	s.VolumeDiskGeneration = v.DiskGeneration
	return s, err
}

// CreateRootDiskSnapshot records a snapshot of a VM's root disk, keeping the VM's name and the disk's size.
func (p *Postgres) CreateRootDiskSnapshot(ctx context.Context, projectID string, name string, vm domain.VirtualMachine) (domain.Snapshot, error) {
	name = strings.TrimSpace(name)
	if !volumeName.MatchString(name) {
		return domain.Snapshot{}, ErrSnapshotNameInvalid
	}
	s, err := scanSnapshot(p.pool.QueryRow(ctx, `
INSERT INTO snapshots (id, project_id, name, source, volume_id, volume_name, vm_id, vm_name, size_bytes)
VALUES ($1, $2, $3, 'rootdisk', '', '', $4, $5, $6)
RETURNING `+snapshotSelectColumns, newVolumeID(projectID, name), projectID, name, vm.ID, vm.Name, vm.RootDiskBytes))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.Snapshot{}, ErrSnapshotNameTaken
	}
	s.VMDiskGeneration = vm.RootDiskGeneration
	return s, err
}

// ListSnapshotsOfVM returns the snapshots taken of a VM's root disk, oldest first.
func (p *Postgres) ListSnapshotsOfVM(ctx context.Context, projectID string, vmID string) ([]domain.Snapshot, error) {
	return p.listSnapshots(ctx, `WHERE project_id = $1 AND vm_id = $2 ORDER BY created_at, id`, projectID, vmID)
}

// ListUnreadySnapshotsOfVM returns the root disk snapshots of a VM never seen ready.
func (p *Postgres) ListUnreadySnapshotsOfVM(ctx context.Context, projectID string, vmID string) ([]domain.Snapshot, error) {
	return p.listSnapshots(ctx, `WHERE project_id = $1 AND vm_id = $2 AND ready_at IS NULL ORDER BY created_at, id`, projectID, vmID)
}

func (p *Postgres) ListSnapshots(ctx context.Context, projectID string) ([]domain.Snapshot, error) {
	return p.listSnapshots(ctx, `WHERE project_id = $1 ORDER BY created_at, id`, projectID)
}

// ListSnapshotsOfVolume returns the snapshots taken of a volume, oldest first.
func (p *Postgres) ListSnapshotsOfVolume(ctx context.Context, projectID string, volumeID string) ([]domain.Snapshot, error) {
	return p.listSnapshots(ctx, `WHERE project_id = $1 AND volume_id = $2 ORDER BY created_at, id`, projectID, volumeID)
}

// ListUnreadySnapshotsOfVolumes returns the snapshots of these volumes never yet seen ready.
func (p *Postgres) ListUnreadySnapshotsOfVolumes(ctx context.Context, projectID string, volumeIDs []string) ([]domain.Snapshot, error) {
	if len(volumeIDs) == 0 {
		return []domain.Snapshot{}, nil
	}
	return p.listSnapshots(ctx, `WHERE project_id = $1 AND volume_id = ANY($2) AND ready_at IS NULL ORDER BY created_at, id`, projectID, volumeIDs)
}

func (p *Postgres) listSnapshots(ctx context.Context, where string, args ...any) ([]domain.Snapshot, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+snapshotSelectColumns+` FROM snapshots `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	snapshots := []domain.Snapshot{}
	for rows.Next() {
		s, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, s)
	}
	return snapshots, rows.Err()
}

func (p *Postgres) GetSnapshot(ctx context.Context, projectID string, id string) (domain.Snapshot, error) {
	return scanSnapshot(p.pool.QueryRow(ctx, `SELECT `+snapshotSelectColumns+` FROM snapshots WHERE project_id = $1 AND id = $2`, projectID, id))
}

// MarkSnapshotReady records the first time a snapshot was seen ready; later calls keep that time.
func (p *Postgres) MarkSnapshotReady(ctx context.Context, id string) error {
	_, err := p.pool.Exec(ctx, `UPDATE snapshots SET ready_at = now() WHERE id = $1 AND ready_at IS NULL`, id)
	return err
}

// DeleteSnapshot deletes a snapshot. clusterDelete removes it from the cluster while the row stays locked;
// the row goes only if clusterDelete succeeds.
func (p *Postgres) DeleteSnapshot(ctx context.Context, projectID string, id string, clusterDelete func(domain.Snapshot) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	s, err := scanSnapshot(tx.QueryRow(ctx, `SELECT `+snapshotSelectColumns+` FROM snapshots WHERE project_id = $1 AND id = $2 FOR UPDATE`, projectID, id))
	if err != nil {
		return err
	}
	if err := clusterDelete(s); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM snapshots WHERE id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CreateVolumeFromSnapshot records a volume made from a snapshot, the size of the snapshot's volume.
func (p *Postgres) CreateVolumeFromSnapshot(ctx context.Context, projectID string, name string, s domain.Snapshot) (domain.Volume, error) {
	name = strings.TrimSpace(name)
	if !volumeName.MatchString(name) {
		return domain.Volume{}, ErrVolumeNameInvalid
	}
	v, err := scanVolume(p.pool.QueryRow(ctx, `
INSERT INTO volumes (id, project_id, name, size_bytes, source_snapshot_id)
VALUES ($1, $2, $3, $4, $5)
RETURNING `+volumeSelectColumns, newVolumeID(projectID, name), projectID, name, s.SizeBytes, s.ID))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return domain.Volume{}, ErrVolumeNameTaken
	}
	return v, err
}

// ListVolumesFromSnapshot returns the volumes made from a snapshot.
func (p *Postgres) ListVolumesFromSnapshot(ctx context.Context, projectID string, snapshotID string) ([]domain.Volume, error) {
	return p.listVolumes(ctx, `WHERE project_id = $1 AND source_snapshot_id = $2 ORDER BY created_at, id`, projectID, snapshotID)
}
