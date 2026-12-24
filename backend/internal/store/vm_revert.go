package store

import (
	"context"
	"errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

var (
	// ErrVMReverting is returned for a change a VM cannot take while its root disk is being reverted.
	ErrVMReverting = errors.New("the virtual machine's root disk is being reverted to a snapshot")
	// ErrVMRevertChanged is returned when the revert a caller meant to finish or end is no longer the one under way.
	ErrVMRevertChanged = errors.New("the virtual machine's revert changed meanwhile")
)

const vmByIDForUpdate = `SELECT ` + vmSelectColumns + ` FROM virtual_machines WHERE project_id = $1 AND id = $2 FOR UPDATE`

// StartVMRevert records that a VM's root disk is being reverted to one of its snapshots. clusterCreate makes
// the new disk while the row stays locked. If it fails, the VM is not left reverting, but the attempt keeps
// its disk number: the cluster may have made that disk before failing, and the next attempt must not land
// on it. The caller checks that the VM is stopped.
func (p *Postgres) StartVMRevert(ctx context.Context, projectID string, vmID string, snapshotID string, clusterCreate func(domain.VirtualMachine) error) (domain.VirtualMachine, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.VirtualMachine{}, err
	}
	defer tx.Rollback(ctx)
	vm, err := scanVirtualMachine(tx.QueryRow(ctx, vmByIDForUpdate, projectID, vmID))
	if err != nil {
		return domain.VirtualMachine{}, err
	}
	if vm.RevertingTo != "" {
		return domain.VirtualMachine{}, ErrVMReverting
	}
	if err := tx.QueryRow(ctx, `UPDATE virtual_machines SET reverting_to = $2, revert_error = NULL,
  revert_disk = GREATEST(revert_disk, root_disk_generation) + 1
WHERE id = $1 RETURNING revert_disk`, vmID, snapshotID).Scan(&vm.RevertDisk); err != nil {
		return domain.VirtualMachine{}, err
	}
	vm.RevertingTo, vm.RevertError = snapshotID, ""
	if err := clusterCreate(vm); err != nil {
		if _, uerr := tx.Exec(ctx, `UPDATE virtual_machines SET reverting_to = NULL WHERE id = $1`, vmID); uerr != nil {
			return domain.VirtualMachine{}, errors.Join(err, uerr)
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return domain.VirtualMachine{}, errors.Join(err, cerr)
		}
		return domain.VirtualMachine{}, err
	}
	return vm, tx.Commit(ctx)
}

// FinishVMRevert moves a VM onto the root disk a revert made, named by its number so a late answer about an
// earlier, cancelled attempt cannot finish a later one. It returns the VM as it was, on its old disk, for
// the caller to remove that disk.
func (p *Postgres) FinishVMRevert(ctx context.Context, projectID string, vmID string, disk int) (domain.VirtualMachine, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.VirtualMachine{}, err
	}
	defer tx.Rollback(ctx)
	vm, err := scanVirtualMachine(tx.QueryRow(ctx, vmByIDForUpdate, projectID, vmID))
	if err != nil {
		return domain.VirtualMachine{}, err
	}
	if vm.RevertingTo == "" || vm.RevertDisk != disk {
		return domain.VirtualMachine{}, ErrVMRevertChanged
	}
	if _, err := tx.Exec(ctx, `UPDATE virtual_machines SET root_disk_generation = revert_disk, reverting_to = NULL, revert_error = NULL WHERE id = $1`, vmID); err != nil {
		return domain.VirtualMachine{}, err
	}
	return vm, tx.Commit(ctx)
}

// EndVMRevert stops the revert making disk without moving the VM: message says why it failed, or is empty
// when the user cancelled it.
func (p *Postgres) EndVMRevert(ctx context.Context, projectID string, vmID string, disk int, message string) error {
	tag, err := p.pool.Exec(ctx, `UPDATE virtual_machines SET reverting_to = NULL, revert_error = NULLIF($4, '')
WHERE project_id = $1 AND id = $2 AND reverting_to IS NOT NULL AND revert_disk = $3`, projectID, vmID, disk, message)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrVMRevertChanged
	}
	return nil
}

// ListVMsRevertingTo lists the VMs whose root disk is being reverted to a snapshot.
func (p *Postgres) ListVMsRevertingTo(ctx context.Context, projectID string, snapshotID string) ([]domain.VirtualMachine, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+vmSelectColumns+` FROM virtual_machines WHERE project_id = $1 AND reverting_to = $2 ORDER BY created_at, id`, projectID, snapshotID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var vms []domain.VirtualMachine
	for rows.Next() {
		vm, err := scanVirtualMachine(rows)
		if err != nil {
			return nil, err
		}
		vms = append(vms, vm)
	}
	return vms, rows.Err()
}
