package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

var (
	// ErrMachineTypeInvalid is returned for a machine type whose size is out of range or whose name is empty.
	ErrMachineTypeInvalid = errors.New("machine type is invalid")
	// ErrMachineTypeNameTaken is returned when another machine type already has the name.
	ErrMachineTypeNameTaken = errors.New("a machine type with this name already exists")
	// ErrMachineTypeInUse is returned when resizing or deleting a machine type that VMs use.
	ErrMachineTypeInUse = errors.New("machine type is used by virtual machines")
)

const gib = int64(1) << 30

// validateMachineTypeSize checks a machine type's size against what a KubeVirt VM can sensibly use.
func validateMachineTypeSize(cpu int, memoryBytes, rootDiskBytes int64) error {
	switch {
	case cpu < 1 || cpu > 64:
		return fmt.Errorf("cpu %d must be 1-64: %w", cpu, ErrMachineTypeInvalid)
	case memoryBytes < 128<<20 || memoryBytes > 512*gib:
		return fmt.Errorf("memory %d bytes must be 128MiB-512GiB: %w", memoryBytes, ErrMachineTypeInvalid)
	case rootDiskBytes < gib || rootDiskBytes > 4096*gib:
		return fmt.Errorf("root disk %d bytes must be 1GiB-4TiB: %w", rootDiskBytes, ErrMachineTypeInvalid)
	}
	return nil
}

const machineTypeSelectColumns = "id, name, cpu, memory_bytes, root_disk_bytes, enabled"

func machineTypeColumns(f *domain.MachineType) []any {
	return []any{&f.ID, &f.Name, &f.CPU, &f.MemoryBytes, &f.RootDiskBytes, &f.Enabled}
}

// ListAllMachineTypes returns every machine type, disabled ones included, with how many VMs use each.
func (p *Postgres) ListAllMachineTypes(ctx context.Context) ([]domain.MachineType, error) {
	rows, err := p.pool.Query(ctx, `
SELECT `+machineTypeSelectColumns+`, (SELECT count(*) FROM virtual_machines v WHERE v.machine_type_id = machine_types.id)
FROM machine_types
ORDER BY cpu, memory_bytes, root_disk_bytes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var machineTypes []domain.MachineType
	for rows.Next() {
		var f domain.MachineType
		var vmCount int
		if err := rows.Scan(append(machineTypeColumns(&f), &vmCount)...); err != nil {
			return nil, err
		}
		f.VMCount = &vmCount
		machineTypes = append(machineTypes, f)
	}
	return machineTypes, rows.Err()
}

// CreateMachineType adds an enabled machine type. Its ID is derived from the name.
func (p *Postgres) CreateMachineType(ctx context.Context, input domain.MachineTypeInput) (domain.MachineType, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return domain.MachineType{}, fmt.Errorf("name is required: %w", ErrMachineTypeInvalid)
	}
	if err := validateMachineTypeSize(input.CPU, input.MemoryBytes, input.RootDiskBytes); err != nil {
		return domain.MachineType{}, err
	}
	// The ID is random rather than derived from the name: names may be non-ASCII or differ only in
	// punctuation, and a machine type can be renamed. The unique index on lower(name) keeps names distinct.
	id, err := newMachineTypeID()
	if err != nil {
		return domain.MachineType{}, err
	}
	var f domain.MachineType
	err = p.pool.QueryRow(ctx, `
INSERT INTO machine_types (id, name, cpu, memory_bytes, root_disk_bytes, enabled)
VALUES ($1, $2, $3, $4, $5, true)
RETURNING `+machineTypeSelectColumns, id, name, input.CPU, input.MemoryBytes, input.RootDiskBytes).Scan(machineTypeColumns(&f)...)
	if isUniqueViolation(err) {
		return domain.MachineType{}, ErrMachineTypeNameTaken
	}
	return f, err
}

func newMachineTypeID() (string, error) {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return "mt-" + hex.EncodeToString(raw), nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// UpdateMachineType applies the set fields. Resizing is refused while a VM uses the machine type, because that VM was
// created with the old size and the catalog would no longer describe it.
func (p *Postgres) UpdateMachineType(ctx context.Context, id string, update domain.MachineTypeUpdate) (domain.MachineType, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return domain.MachineType{}, err
	}
	defer tx.Rollback(ctx)

	var f domain.MachineType
	if err := tx.QueryRow(ctx, `SELECT `+machineTypeSelectColumns+` FROM machine_types WHERE id = $1 FOR UPDATE`, id).Scan(machineTypeColumns(&f)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.MachineType{}, ErrMachineTypeNotFound
		}
		return domain.MachineType{}, err
	}
	// A field counts as a resize only when its value changes, so an edit form that sends every field can
	// still rename a machine type in use.
	resize := (update.CPU != nil && *update.CPU != f.CPU) ||
		(update.MemoryBytes != nil && *update.MemoryBytes != f.MemoryBytes) ||
		(update.RootDiskBytes != nil && *update.RootDiskBytes != f.RootDiskBytes)
	if resize {
		var inUse bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM virtual_machines WHERE machine_type_id = $1)`, id).Scan(&inUse); err != nil {
			return domain.MachineType{}, err
		}
		if inUse {
			return domain.MachineType{}, ErrMachineTypeInUse
		}
	}
	if update.Name != nil {
		f.Name = strings.TrimSpace(*update.Name)
		if f.Name == "" {
			return domain.MachineType{}, fmt.Errorf("name is required: %w", ErrMachineTypeInvalid)
		}
	}
	if update.CPU != nil {
		f.CPU = *update.CPU
	}
	if update.MemoryBytes != nil {
		f.MemoryBytes = *update.MemoryBytes
	}
	if update.RootDiskBytes != nil {
		f.RootDiskBytes = *update.RootDiskBytes
	}
	if update.Enabled != nil {
		f.Enabled = *update.Enabled
	}
	if err := validateMachineTypeSize(f.CPU, f.MemoryBytes, f.RootDiskBytes); err != nil {
		return domain.MachineType{}, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE machine_types SET name = $2, cpu = $3, memory_bytes = $4, root_disk_bytes = $5, enabled = $6 WHERE id = $1`,
		id, f.Name, f.CPU, f.MemoryBytes, f.RootDiskBytes, f.Enabled); err != nil {
		if isUniqueViolation(err) {
			return domain.MachineType{}, ErrMachineTypeNameTaken
		}
		return domain.MachineType{}, err
	}
	return f, tx.Commit(ctx)
}

// DeleteMachineType removes a machine type no VM uses. A machine type still in use can be disabled instead.
func (p *Postgres) DeleteMachineType(ctx context.Context, id string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Locking the row waits out VM creations holding it FOR SHARE, so the in-use check below is final.
	var locked string
	if err := tx.QueryRow(ctx, `SELECT id FROM machine_types WHERE id = $1 FOR UPDATE`, id).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMachineTypeNotFound
		}
		return err
	}
	var inUse bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM virtual_machines WHERE machine_type_id = $1)`, id).Scan(&inUse); err != nil {
		return err
	}
	if inUse {
		return ErrMachineTypeInUse
	}
	if _, err := tx.Exec(ctx, `DELETE FROM machine_types WHERE id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// resolveVirtualMachineSize returns the size of a new VM: that of the machine type, or the size the user
// entered when entering one is allowed and it is within the allowed range. Both rows are read FOR SHARE, so
// an admin cannot resize the machine type or tighten the limits until the VM is saved.
func resolveVirtualMachineSize(ctx context.Context, tx pgx.Tx, machineTypeID string, custom *domain.MachineSize) (domain.MachineSize, error) {
	if custom == nil {
		var size domain.MachineSize
		if err := tx.QueryRow(ctx, `
SELECT cpu, memory_bytes, root_disk_bytes
FROM machine_types
WHERE id = $1 AND enabled = true
FOR SHARE`, machineTypeID).Scan(&size.CPU, &size.MemoryBytes, &size.RootDiskBytes); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.MachineSize{}, ErrMachineTypeNotFound
			}
			return domain.MachineSize{}, err
		}
		return size, nil
	}
	settings, err := scanCustomMachineTypeSettings(tx.QueryRow(ctx, `SELECT `+customSettingsColumns+` FROM custom_machine_type_settings FOR SHARE`))
	if err != nil {
		return domain.MachineSize{}, err
	}
	if !settings.Enabled {
		return domain.MachineSize{}, ErrCustomMachineTypeDisabled
	}
	if err := validateMachineTypeSize(custom.CPU, custom.MemoryBytes, custom.RootDiskBytes); err != nil {
		return domain.MachineSize{}, fmt.Errorf("%v: %w", err, ErrCustomMachineTypeOutOfRange)
	}
	if custom.CPU > settings.MaxCPU || custom.MemoryBytes > settings.MaxMemoryBytes || custom.RootDiskBytes > settings.MaxRootDiskBytes {
		return domain.MachineSize{}, fmt.Errorf("size %d vCPU, %d bytes memory, %d bytes disk exceeds %d vCPU, %d bytes, %d bytes: %w",
			custom.CPU, custom.MemoryBytes, custom.RootDiskBytes, settings.MaxCPU, settings.MaxMemoryBytes, settings.MaxRootDiskBytes,
			ErrCustomMachineTypeOutOfRange)
	}
	return *custom, nil
}

const customSettingsColumns = "enabled, max_cpu, max_memory_bytes, max_root_disk_bytes"

func scanCustomMachineTypeSettings(row pgx.Row) (domain.CustomMachineTypeSettings, error) {
	var s domain.CustomMachineTypeSettings
	err := row.Scan(&s.Enabled, &s.MaxCPU, &s.MaxMemoryBytes, &s.MaxRootDiskBytes)
	return s, err
}

// GetCustomMachineTypeSettings returns whether users may enter a VM size and the largest size allowed.
func (p *Postgres) GetCustomMachineTypeSettings(ctx context.Context) (domain.CustomMachineTypeSettings, error) {
	return scanCustomMachineTypeSettings(p.pool.QueryRow(ctx, `SELECT `+customSettingsColumns+` FROM custom_machine_type_settings`))
}

// UpdateCustomMachineTypeSettings replaces the settings. The limits must themselves be sizes a VM can have.
// VMs created earlier keep their size even when it is now above the limits.
func (p *Postgres) UpdateCustomMachineTypeSettings(ctx context.Context, settings domain.CustomMachineTypeSettings) (domain.CustomMachineTypeSettings, error) {
	if err := validateMachineTypeSize(settings.MaxCPU, settings.MaxMemoryBytes, settings.MaxRootDiskBytes); err != nil {
		return domain.CustomMachineTypeSettings{}, err
	}
	return scanCustomMachineTypeSettings(p.pool.QueryRow(ctx, `
UPDATE custom_machine_type_settings
SET enabled = $1, max_cpu = $2, max_memory_bytes = $3, max_root_disk_bytes = $4
RETURNING `+customSettingsColumns, settings.Enabled, settings.MaxCPU, settings.MaxMemoryBytes, settings.MaxRootDiskBytes))
}
