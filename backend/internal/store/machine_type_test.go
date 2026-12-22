package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func openStoreTestDB(t *testing.T) (*Postgres, string) {
	t.Helper()
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	t.Cleanup(db.Close)
	return db, databaseURL
}

// A database from before the glossary has a flavors table and virtual_machines.flavor_id. Applying the
// schema renames them in place and gives existing VMs the size of their machine type.
func TestPostgresRenamesFlavorsToMachineTypes(t *testing.T) {
	admin, databaseURL := openStoreTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	schema := fmt.Sprintf("legacy_%d", time.Now().UnixNano())
	if _, err := admin.pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() { _, _ = admin.pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })

	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := NewPostgres(u.String())
	if err != nil {
		t.Fatalf("open legacy schema: %v", err)
	}
	defer db.Close()

	if _, err := db.pool.Exec(ctx, `
CREATE TABLE projects (id text PRIMARY KEY, name text NOT NULL, description text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE flavors (id text PRIMARY KEY, name text NOT NULL, cpu integer NOT NULL CHECK (cpu > 0),
  memory_bytes bigint NOT NULL CHECK (memory_bytes > 0), root_disk_bytes bigint NOT NULL CHECK (root_disk_bytes > 0),
  enabled boolean NOT NULL DEFAULT true);
CREATE UNIQUE INDEX flavors_name_lower ON flavors (lower(name));
CREATE TABLE images (id text PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name text NOT NULL, os_type text NOT NULL, source_url text NOT NULL, status text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE virtual_machines (id text PRIMARY KEY, project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  name text NOT NULL, image_id text NOT NULL REFERENCES images(id), flavor_id text NOT NULL REFERENCES flavors(id),
  status text NOT NULL, created_at timestamptz NOT NULL DEFAULT now());
INSERT INTO projects (id, name) VALUES ('platform', 'Platform');
INSERT INTO flavors VALUES ('legacy', 'Legacy', 3, 3221225472, 32212254720, true);
INSERT INTO images (id, project_id, name, os_type, source_url, status) VALUES ('img', 'platform', 'Img', 'linux', 'http://x/img', 'Ready');
INSERT INTO virtual_machines (id, project_id, name, image_id, flavor_id, status) VALUES ('platform-old', 'platform', 'old', 'img', 'legacy', 'Running');
`); err != nil {
		t.Fatalf("create legacy tables: %v", err)
	}

	for i := 0; i < 2; i++ { // the second run is a restart and must change nothing
		if err := db.ApplySchema(ctx); err != nil {
			t.Fatalf("apply schema (run %d): %v", i+1, err)
		}
	}
	vm, err := db.GetVirtualMachine(ctx, "platform", "platform-old")
	if err != nil {
		t.Fatalf("get legacy vm: %v", err)
	}
	if vm.MachineTypeID != "legacy" || vm.CPU != 3 || vm.MemoryBytes != 3<<30 || vm.RootDiskBytes != 30<<30 {
		t.Fatalf("legacy vm lost its machine type or size: %+v", vm)
	}
	all, err := db.ListAllMachineTypes(ctx)
	if err != nil {
		t.Fatalf("list machine types: %v", err)
	}
	if len(all) != 1 || all[0].ID != "legacy" || all[0].VMCount == nil || *all[0].VMCount != 1 {
		t.Fatalf("expected only the legacy machine type, used by one VM; got %+v", all)
	}
	// The unique name index came along with the table.
	if _, err := db.CreateMachineType(ctx, domain.MachineTypeInput{Name: "LEGACY", CPU: 1, MemoryBytes: 1 << 30, RootDiskBytes: 2 << 30}); !errors.Is(err, ErrMachineTypeNameTaken) {
		t.Fatalf("expected ErrMachineTypeNameTaken, got %v", err)
	}
}

func TestPostgresCustomMachineTypeSize(t *testing.T) {
	db, _ := openStoreTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	original, err := db.GetCustomMachineTypeSettings(ctx)
	if err != nil {
		t.Fatalf("get settings: %v", err)
	}
	t.Cleanup(func() { _, _ = db.UpdateCustomMachineTypeSettings(context.Background(), original) })
	t.Cleanup(func() { _ = db.DeleteVirtualMachine(context.Background(), "platform", "platform-custom-01") })

	off := original
	off.Enabled = false
	if _, err := db.UpdateCustomMachineTypeSettings(ctx, off); err != nil {
		t.Fatalf("disable: %v", err)
	}
	create := func(size domain.MachineSize) (domain.VirtualMachineProvisioningPlan, error) {
		return db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "custom-01", ImageID: "platform-cirros", Custom: &size})
	}
	fits := domain.MachineSize{CPU: 2, MemoryBytes: 2 << 30, RootDiskBytes: 10 << 30}
	if _, err := create(fits); !errors.Is(err, ErrCustomMachineTypeDisabled) {
		t.Fatalf("expected ErrCustomMachineTypeDisabled, got %v", err)
	}

	if _, err := db.UpdateCustomMachineTypeSettings(ctx, domain.CustomMachineTypeSettings{Enabled: true, MaxCPU: 0, MaxMemoryBytes: 1 << 30, MaxRootDiskBytes: 10 << 30}); !errors.Is(err, ErrMachineTypeInvalid) {
		t.Fatalf("expected ErrMachineTypeInvalid for a zero vCPU limit, got %v", err)
	}
	limits := domain.CustomMachineTypeSettings{Enabled: true, MaxCPU: 4, MaxMemoryBytes: 8 << 30, MaxRootDiskBytes: 50 << 30}
	if got, err := db.UpdateCustomMachineTypeSettings(ctx, limits); err != nil || got != limits {
		t.Fatalf("update settings: %+v %v", got, err)
	}
	for _, size := range []domain.MachineSize{
		{CPU: 8, MemoryBytes: 2 << 30, RootDiskBytes: 10 << 30},  // above the vCPU limit
		{CPU: 2, MemoryBytes: 16 << 30, RootDiskBytes: 10 << 30}, // above the memory limit
		{CPU: 2, MemoryBytes: 2 << 30, RootDiskBytes: 100 << 30}, // above the disk limit
		{CPU: 2, MemoryBytes: 64 << 20, RootDiskBytes: 10 << 30}, // below what a VM can boot with
	} {
		if _, err := create(size); !errors.Is(err, ErrCustomMachineTypeOutOfRange) {
			t.Fatalf("%+v: expected ErrCustomMachineTypeOutOfRange, got %v", size, err)
		}
	}
	plan, err := create(fits)
	if err != nil {
		t.Fatalf("create within limits: %v", err)
	}
	vm := plan.VirtualMachine
	if vm.MachineTypeID != "" || vm.CPU != 2 || vm.MemoryBytes != 2<<30 || vm.RootDiskBytes != 10<<30 {
		t.Fatalf("unexpected custom VM: %+v", vm)
	}
	stored, err := db.GetVirtualMachine(ctx, "platform", vm.ID)
	if err != nil || stored.MachineTypeID != "" || stored.CPU != 2 {
		t.Fatalf("stored custom VM: %+v %v", stored, err)
	}
	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "custom-02", ImageID: "platform-cirros", MachineTypeID: "small", Custom: &fits}); err == nil {
		t.Fatal("expected an error for a machine type and a custom size together")
	}
}
