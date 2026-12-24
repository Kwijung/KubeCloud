package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func TestNewPostgresRejectsEmptyDatabaseURL(t *testing.T) {
	_, err := NewPostgres("")
	if err == nil {
		t.Fatal("expected error for empty database URL")
	}
}

func TestPostgresAppliesSchemaAndSeedsCatalog(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()

	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	projects, err := db.ListProjects(ctx)
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(projects) == 0 {
		t.Fatal("expected seeded projects")
	}
	var platformFound bool
	for _, project := range projects {
		if project.ID == "platform" {
			platformFound = true
			break
		}
	}
	if !platformFound {
		t.Fatalf("expected platform project in seed data, got %#v", projects)
	}
	machineTypes, err := db.ListMachineTypes(ctx)
	if err != nil {
		t.Fatalf("list machine types: %v", err)
	}
	if len(machineTypes) < 3 {
		t.Fatalf("expected at least three seeded machine types, got %d", len(machineTypes))
	}
	var small domain.MachineType
	for _, machineType := range machineTypes {
		if machineType.ID == "small" {
			small = machineType
			break
		}
	}
	if small.ID == "" {
		t.Fatalf("expected small machine type in seed data, got %#v", machineTypes)
	}
	if small.CPU != 1 || small.MemoryBytes != 512*1024*1024 || small.RootDiskBytes != 2*1024*1024*1024 {
		t.Fatalf("unexpected small machine type sizing: %#v", small)
	}
	images, err := db.ListImages(ctx, "platform")
	if err != nil {
		t.Fatalf("list images: %v", err)
	}
	if len(images) == 0 {
		t.Fatal("expected seeded images for platform project")
	}
}

func TestPostgresCreatesVirtualMachineProvisioningPlan(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	name := fmt.Sprintf("web-%d", time.Now().UnixNano())
	plan, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{
		Name:          name,
		ImageID:       "platform-cirros",
		MachineTypeID: "small",
	})
	if err != nil {
		t.Fatalf("create virtual machine: %v", err)
	}
	defer func() { _ = db.DeleteVirtualMachine(context.Background(), "platform", plan.VirtualMachine.ID) }()
	if plan.VirtualMachine.Status != "Provisioning" {
		t.Fatalf("expected Provisioning status, got %q", plan.VirtualMachine.Status)
	}
	if plan.Image.ID != "platform-cirros" {
		t.Fatalf("expected platform-cirros image, got %q", plan.Image.ID)
	}
	if vm := plan.VirtualMachine; vm.MachineTypeID != "small" || vm.CPU != 1 || vm.MemoryBytes != 512<<20 || vm.RootDiskBytes != 2<<30 {
		t.Fatalf("expected the small machine type's size, got %+v", vm)
	}
	vms, err := db.ListVirtualMachines(ctx, "platform")
	if err != nil {
		t.Fatalf("list virtual machines: %v", err)
	}
	var found bool
	for _, vm := range vms {
		if vm.Name == name {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %s in VM list, got %#v", name, vms)
	}
}

func TestPostgresDeletesVirtualMachineRecord(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	plan, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{
		Name:          "delete-me",
		ImageID:       "platform-cirros",
		MachineTypeID: "small",
	})
	if err != nil {
		t.Fatalf("create virtual machine: %v", err)
	}
	vm, err := db.GetVirtualMachine(ctx, "platform", plan.VirtualMachine.ID)
	if err != nil {
		t.Fatalf("get virtual machine: %v", err)
	}
	if vm.ID != plan.VirtualMachine.ID {
		t.Fatalf("expected vm %q, got %q", plan.VirtualMachine.ID, vm.ID)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", plan.VirtualMachine.ID); err != nil {
		t.Fatalf("delete virtual machine: %v", err)
	}
	_, err = db.GetVirtualMachine(ctx, "platform", plan.VirtualMachine.ID)
	if err == nil {
		t.Fatal("expected get deleted virtual machine to fail")
	}
}

func TestPostgresRejectsDeletingNATGatewayAnchorWhileOtherPublicSubnetsRemain(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	network, err := db.CreateNetwork(ctx, "platform", "natgw-anchor-"+time.Now().Format("150405.000000"), "10.0.0.0/16")
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	anchor, err := db.CreateSubnet(ctx, "platform", network.ID, "a", "10.0.0.0/24", "public", "")
	if err != nil {
		t.Fatalf("create anchor subnet: %v", err)
	}
	other, err := db.CreateSubnet(ctx, "platform", network.ID, "b", "10.0.1.0/24", "public", "")
	if err != nil {
		t.Fatalf("create second public subnet: %v", err)
	}

	if _, err := db.DeleteSubnet(ctx, "platform", anchor.ID); !errors.Is(err, ErrSubnetHostsNATGateway) {
		t.Fatalf("expected ErrSubnetHostsNATGateway, got %v", err)
	}
	if _, err := db.DeleteSubnet(ctx, "platform", other.ID); err != nil {
		t.Fatalf("delete non-anchor subnet: %v", err)
	}
	if _, err := db.DeleteSubnet(ctx, "platform", anchor.ID); err != nil {
		t.Fatalf("delete last public subnet: %v", err)
	}
	if _, err := db.DeleteNetwork(ctx, "platform", network.ID); err != nil {
		t.Fatalf("delete network: %v", err)
	}
}

func TestPostgresKeepsSubnetsInsideVPCCIDR(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	if _, err := db.CreateNetwork(ctx, "platform", "public-range", "8.8.0.0/16"); !errors.Is(err, ErrNetworkCIDRInvalid) {
		t.Fatalf("expected ErrNetworkCIDRInvalid for a public range, got %v", err)
	}
	network, err := db.CreateNetwork(ctx, "platform", "vpc-cidr-"+time.Now().Format("150405.000000"), "10.30.7.0/16")
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	if network.CIDR != "10.30.0.0/16" {
		t.Fatalf("expected masked vpc cidr 10.30.0.0/16, got %q", network.CIDR)
	}
	got, err := db.GetNetwork(ctx, "platform", network.ID)
	if err != nil || got.CIDR != "10.30.0.0/16" {
		t.Fatalf("expected stored vpc cidr, got %q (err %v)", got.CIDR, err)
	}

	if _, err := db.CreateSubnet(ctx, "platform", network.ID, "outside", "10.31.0.0/24", "private", ""); !errors.Is(err, ErrSubnetCIDROutsideNetwork) {
		t.Fatalf("expected ErrSubnetCIDROutsideNetwork, got %v", err)
	}
	inside, err := db.CreateSubnet(ctx, "platform", network.ID, "inside", "10.30.1.0/24", "private", "")
	if err != nil {
		t.Fatalf("create subnet inside vpc: %v", err)
	}
	if _, err := db.DeleteSubnet(ctx, "platform", inside.ID); err != nil {
		t.Fatalf("delete subnet: %v", err)
	}
	if _, err := db.DeleteNetwork(ctx, "platform", network.ID); err != nil {
		t.Fatalf("delete network: %v", err)
	}
}

func TestPostgresCreateVirtualMachineReturnsCatalogSentinels(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	// No registered image is ever left Importing, so the test adds one to check the rule.
	if _, err := db.pool.Exec(ctx, `
INSERT INTO images (id, project_id, name, os_type, source_url, status, scope)
VALUES ('data-importing-fixture', 'data', 'Importing fixture', 'linux', 'https://example.com/x.img', 'Importing', 'project')
ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatalf("insert importing fixture: %v", err)
	}
	defer func() { _, _ = db.pool.Exec(ctx, `DELETE FROM images WHERE id = 'data-importing-fixture'`) }()

	cases := []struct {
		name    string
		project string
		input   domain.CreateVirtualMachineInput
		want    error
	}{
		{"unknown image", "platform", domain.CreateVirtualMachineInput{Name: "x-1", ImageID: "nope", MachineTypeID: "small"}, ErrImageNotFound},
		{"image of another project", "platform", domain.CreateVirtualMachineInput{Name: "x-1", ImageID: "data-ubuntu-22", MachineTypeID: "small"}, ErrImageNotFound},
		{"importing image", "data", domain.CreateVirtualMachineInput{Name: "x-1", ImageID: "data-importing-fixture", MachineTypeID: "medium"}, ErrImageNotReady},
		{"unknown machine type", "platform", domain.CreateVirtualMachineInput{Name: "x-1", ImageID: "platform-cirros", MachineTypeID: "nope"}, ErrMachineTypeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.CreateVirtualMachine(ctx, tc.project, tc.input)
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}

func TestPostgresCreatesAndDeletesImages(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	input := domain.CreateImageInput{Name: "Debian 12", OSType: "linux", SourceURL: "https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-amd64.qcow2"}
	image, err := db.CreateImage(ctx, "platform", input)
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	if image.ID != "platform-debian-12" || image.Status != "Ready" || image.Name != "Debian 12" {
		t.Fatalf("unexpected image: %#v", image)
	}
	if _, err := db.CreateImage(ctx, "platform", input); !errors.Is(err, ErrImageNameTaken) {
		t.Fatalf("expected ErrImageNameTaken on duplicate, got %v", err)
	}
	if _, err := db.CreateImage(ctx, "platform", domain.CreateImageInput{Name: "bad", OSType: "linux", SourceURL: "file:///etc/passwd"}); !errors.Is(err, ErrImageSourceURLInvalid) {
		t.Fatalf("expected ErrImageSourceURLInvalid, got %v", err)
	}
	if _, err := db.CreateImage(ctx, "platform", domain.CreateImageInput{Name: "bad", OSType: "beos", SourceURL: "https://example.com/x.img"}); !errors.Is(err, ErrImageOSTypeInvalid) {
		t.Fatalf("expected ErrImageOSTypeInvalid, got %v", err)
	}

	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "img-user", ImageID: image.ID, MachineTypeID: "medium"}); err != nil {
		t.Fatalf("create vm on new image: %v", err)
	}
	if err := db.DeleteImage(ctx, "platform", image.ID); !errors.Is(err, ErrImageInUse) {
		t.Fatalf("expected ErrImageInUse, got %v", err)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", "platform-img-user"); err != nil {
		t.Fatalf("delete vm: %v", err)
	}
	if err := db.DeleteImage(ctx, "platform", image.ID); err != nil {
		t.Fatalf("delete image: %v", err)
	}
	if err := db.DeleteImage(ctx, "platform", image.ID); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("expected ErrImageNotFound after delete, got %v", err)
	}
	if err := db.DeleteImage(ctx, "data", "platform-cirros"); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("expected ErrImageNotFound for another project's image, got %v", err)
	}
}

func TestPostgresRejectsMachineTypeTooSmallForImage(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	size := int64(3758096384)
	image, err := db.CreateImage(ctx, "platform", domain.CreateImageInput{Name: "Noble Sized", OSType: "linux", SourceURL: "https://example.com/noble.img", VirtualSizeBytes: &size})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	if image.VirtualSizeBytes == nil || *image.VirtualSizeBytes != size || image.MinRootDiskBytes == nil {
		t.Fatalf("expected virtual and minimum root disk sizes, got %#v", image)
	}
	defer func() { _ = db.DeleteImage(ctx, "platform", image.ID) }()

	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "too-small", ImageID: image.ID, MachineTypeID: "small"}); !errors.Is(err, ErrMachineTypeDiskTooSmall) {
		t.Fatalf("expected ErrMachineTypeDiskTooSmall, got %v", err)
	}
	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "fits", ImageID: image.ID, MachineTypeID: "medium"}); err != nil {
		t.Fatalf("medium should fit: %v", err)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", "platform-fits"); err != nil {
		t.Fatalf("delete vm: %v", err)
	}

	unsized, err := db.CreateImage(ctx, "platform", domain.CreateImageInput{Name: "Unsized", OSType: "linux", SourceURL: "https://example.com/raw.img"})
	if err != nil {
		t.Fatalf("create unsized image: %v", err)
	}
	defer func() { _ = db.DeleteImage(ctx, "platform", unsized.ID) }()
	if err := db.SetImageVirtualSize(ctx, unsized.ID, size); err != nil {
		t.Fatalf("set virtual size: %v", err)
	}
	missing, err := db.ListImagesWithoutVirtualSize(ctx)
	if err != nil {
		t.Fatalf("list images without size: %v", err)
	}
	for _, m := range missing {
		if m.ID == unsized.ID {
			t.Fatalf("image %s should have a size now", unsized.ID)
		}
	}
}

func TestPostgresPublicImages(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	for i := 0; i < 2; i++ { // the schema must apply cleanly on an existing database too
		if err := db.ApplySchema(ctx); err != nil {
			t.Fatalf("apply schema (run %d): %v", i+1, err)
		}
	}

	findImage := func(images []domain.Image, id string) *domain.Image {
		for i := range images {
			if images[i].ID == id {
				return &images[i]
			}
		}
		return nil
	}

	// The seeded CirrOS image is public and keeps its ID, so existing VMs still reference it.
	dataImages, err := db.ListImages(ctx, "data")
	if err != nil {
		t.Fatalf("list data images: %v", err)
	}
	cirros := findImage(dataImages, "platform-cirros")
	if cirros == nil || cirros.Scope != "public" || cirros.ProjectID != "" {
		t.Fatalf("expected public platform-cirros in data's list, got %#v", cirros)
	}
	if own := findImage(dataImages, "data-ubuntu-22"); own == nil || own.Scope != "project" {
		t.Fatalf("expected data's own project image, got %#v", own)
	}
	platformImages, err := db.ListImages(ctx, "platform")
	if err != nil {
		t.Fatalf("list platform images: %v", err)
	}
	if findImage(platformImages, "data-ubuntu-22") != nil {
		t.Fatal("platform must not see data's project image")
	}

	public, err := db.CreatePublicImage(ctx, domain.CreateImageInput{Name: "Shared Debian", OSType: "linux", SourceURL: "https://example.com/debian.qcow2"})
	if err != nil {
		t.Fatalf("create public image: %v", err)
	}
	if public.ID != "public-shared-debian" || public.Scope != "public" || public.ProjectID != "" {
		t.Fatalf("unexpected public image: %#v", public)
	}
	if _, err := db.CreatePublicImage(ctx, domain.CreateImageInput{Name: "shared debian", OSType: "linux", SourceURL: "https://example.com/x.qcow2"}); !errors.Is(err, ErrImageNameTaken) {
		t.Fatalf("expected ErrImageNameTaken for a duplicate public name, got %v", err)
	}
	projectCopy, err := db.CreateImage(ctx, "platform", domain.CreateImageInput{Name: "Shared Debian", OSType: "linux", SourceURL: "https://example.com/debian.qcow2"})
	if err != nil {
		t.Fatalf("a project image may reuse a public image's name: %v", err)
	}
	defer func() { _ = db.DeleteImage(ctx, "platform", projectCopy.ID) }()

	if _, err := db.CreateVirtualMachine(ctx, "data", domain.CreateVirtualMachineInput{Name: "pub-img-vm", ImageID: public.ID, MachineTypeID: "small"}); err != nil {
		t.Fatalf("any project may use a public image: %v", err)
	}
	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "x-1", ImageID: "data-ubuntu-22", MachineTypeID: "medium"}); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("another project's image must stay hidden, got %v", err)
	}

	if err := db.DeleteImage(ctx, "data", public.ID); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("a project route must not delete a public image, got %v", err)
	}
	publicImages, err := db.ListPublicImages(ctx)
	if err != nil {
		t.Fatalf("list public images: %v", err)
	}
	listed := findImage(publicImages, public.ID)
	if listed == nil || listed.VMCount == nil || *listed.VMCount != 1 {
		t.Fatalf("expected the public image with 1 VM, got %#v", listed)
	}
	if findImage(publicImages, "data-ubuntu-22") != nil {
		t.Fatal("public list must not include project images")
	}
	if err := db.DeletePublicImage(ctx, public.ID); !errors.Is(err, ErrImageInUse) {
		t.Fatalf("expected ErrImageInUse, got %v", err)
	}
	if err := db.DeleteVirtualMachine(ctx, "data", "data-pub-img-vm"); err != nil {
		t.Fatalf("delete vm: %v", err)
	}
	if err := db.DeletePublicImage(ctx, public.ID); err != nil {
		t.Fatalf("delete public image: %v", err)
	}
	if err := db.DeletePublicImage(ctx, public.ID); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("expected ErrImageNotFound after delete, got %v", err)
	}
	if err := db.DeletePublicImage(ctx, "data-ubuntu-22"); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("the admin route must not delete a project image, got %v", err)
	}
}

func TestPostgresSeedImagesAreReady(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	// Simulate a database seeded before the fix: the Ubuntu seed image stuck in Importing.
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE images SET status = 'Importing' WHERE id = 'data-ubuntu-22'`); err != nil {
		t.Fatalf("simulate old seed: %v", err)
	}
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("re-apply schema: %v", err)
	}
	images, err := db.ListImages(ctx, "data")
	if err != nil {
		t.Fatalf("list images: %v", err)
	}
	found := false
	for _, image := range images {
		if image.ID == "data-ubuntu-22" {
			found = true
			if image.Status != "Ready" {
				t.Fatalf("seeded Ubuntu image must be Ready, got %q", image.Status)
			}
		}
	}
	if !found {
		t.Fatal("seeded Ubuntu image data-ubuntu-22 is missing")
	}
}

func TestPostgresMachineTypeAdmin(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	const gib = int64(1) << 30

	machineType, err := db.CreateMachineType(ctx, domain.MachineTypeInput{Name: "XLarge Test", CPU: 8, MemoryBytes: 8 * gib, RootDiskBytes: 40 * gib})
	if err != nil {
		t.Fatalf("create machine type: %v", err)
	}
	defer func() { _ = db.DeleteMachineType(ctx, machineType.ID) }()
	if !strings.HasPrefix(machineType.ID, "mt-") || machineType.Name != "XLarge Test" || !machineType.Enabled {
		t.Fatalf("unexpected machine type: %#v", machineType)
	}
	// Names that slug to the same thing, or to nothing, are still distinct machine types.
	for _, name := range []string{"XLarge Test+", "소형", "중형"} {
		other, err := db.CreateMachineType(ctx, domain.MachineTypeInput{Name: name, CPU: 1, MemoryBytes: gib, RootDiskBytes: gib})
		if err != nil {
			t.Fatalf("create machine type %q: %v", name, err)
		}
		defer func() { _ = db.DeleteMachineType(ctx, other.ID) }()
	}
	if _, err := db.CreateMachineType(ctx, domain.MachineTypeInput{Name: "xlarge test", CPU: 1, MemoryBytes: gib, RootDiskBytes: gib}); !errors.Is(err, ErrMachineTypeNameTaken) {
		t.Fatalf("expected ErrMachineTypeNameTaken, got %v", err)
	}
	if _, err := db.CreateMachineType(ctx, domain.MachineTypeInput{Name: "bad", CPU: 0, MemoryBytes: gib, RootDiskBytes: gib}); !errors.Is(err, ErrMachineTypeInvalid) {
		t.Fatalf("expected ErrMachineTypeInvalid for 0 vCPU, got %v", err)
	}

	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "machine-type-user", ImageID: "platform-cirros", MachineTypeID: machineType.ID}); err != nil {
		t.Fatalf("create vm: %v", err)
	}
	all, err := db.ListAllMachineTypes(ctx)
	if err != nil {
		t.Fatalf("list all machine types: %v", err)
	}
	var listed *domain.MachineType
	for i := range all {
		if all[i].ID == machineType.ID {
			listed = &all[i]
		}
	}
	if listed == nil || listed.VMCount == nil || *listed.VMCount != 1 {
		t.Fatalf("expected the machine type with 1 VM, got %#v", listed)
	}

	sameCPU, sameMemory, sameDisk, newName := 8, 8*gib, 40*gib, "XLarge Renamed"
	if _, err := db.UpdateMachineType(ctx, machineType.ID, domain.MachineTypeUpdate{Name: &newName, CPU: &sameCPU, MemoryBytes: &sameMemory, RootDiskBytes: &sameDisk}); err != nil {
		t.Fatalf("an edit that resends unchanged sizes must rename a machine type in use: %v", err)
	}
	cpu := 16
	if _, err := db.UpdateMachineType(ctx, machineType.ID, domain.MachineTypeUpdate{CPU: &cpu}); !errors.Is(err, ErrMachineTypeInUse) {
		t.Fatalf("resizing a machine type in use must fail, got %v", err)
	}
	if err := db.DeleteMachineType(ctx, machineType.ID); !errors.Is(err, ErrMachineTypeInUse) {
		t.Fatalf("deleting a machine type in use must fail, got %v", err)
	}
	name, disabled := "XLarge Old", false
	updated, err := db.UpdateMachineType(ctx, machineType.ID, domain.MachineTypeUpdate{Name: &name, Enabled: &disabled})
	if err != nil || updated.Name != name || updated.Enabled {
		t.Fatalf("renaming and disabling a machine type in use should work, got %#v (%v)", updated, err)
	}
	enabled, err := db.ListMachineTypes(ctx)
	if err != nil {
		t.Fatalf("list machine types: %v", err)
	}
	for _, f := range enabled {
		if f.ID == machineType.ID {
			t.Fatal("a disabled machine type must not be offered")
		}
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", "platform-machine-type-user"); err != nil {
		t.Fatalf("delete vm: %v", err)
	}
	if _, err := db.UpdateMachineType(ctx, machineType.ID, domain.MachineTypeUpdate{CPU: &cpu}); err != nil {
		t.Fatalf("resizing an unused machine type should work: %v", err)
	}
	if err := db.DeleteMachineType(ctx, machineType.ID); err != nil {
		t.Fatalf("delete machine type: %v", err)
	}
	if err := db.DeleteMachineType(ctx, machineType.ID); !errors.Is(err, ErrMachineTypeNotFound) {
		t.Fatalf("expected ErrMachineTypeNotFound after delete, got %v", err)
	}

	// Seeded machine types keep an admin's edits across restarts.
	original := "Small"
	renamed := "Small (edited)"
	if _, err := db.UpdateMachineType(ctx, "small", domain.MachineTypeUpdate{Name: &renamed}); err != nil {
		t.Fatalf("rename small: %v", err)
	}
	defer func() { _, _ = db.UpdateMachineType(ctx, "small", domain.MachineTypeUpdate{Name: &original}) }()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("re-apply schema: %v", err)
	}
	all, _ = db.ListAllMachineTypes(ctx)
	for _, f := range all {
		if f.ID == "small" && f.Name != renamed {
			t.Fatalf("restart reverted the admin's edit: %q", f.Name)
		}
	}
}

func TestPostgresDeletedSeedMachineTypeStaysDeleted(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	if err := db.DeleteMachineType(ctx, "large"); err != nil && !errors.Is(err, ErrMachineTypeNotFound) {
		t.Fatalf("delete large: %v", err)
	}
	defer func() {
		_, _ = db.pool.Exec(ctx, `INSERT INTO machine_types (id, name, cpu, memory_bytes, root_disk_bytes, enabled)
VALUES ('large', 'Large', 4, 4294967296, 21474836480, true) ON CONFLICT DO NOTHING`)
	}()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("re-apply schema: %v", err)
	}
	all, err := db.ListAllMachineTypes(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, f := range all {
		if f.ID == "large" {
			t.Fatal("a deleted default machine type came back after restart")
		}
	}
}

func TestPostgresImageCacheStates(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	size := int64(117440512)

	cached, err := db.CreatePublicImage(ctx, domain.CreateImageInput{Name: "Cached CirrOS", OSType: "linux", SourceURL: "https://example.com/c.img", VirtualSizeBytes: &size, Cache: true})
	if err != nil {
		t.Fatalf("create cached image: %v", err)
	}
	defer func() { _ = db.DeletePublicImage(ctx, cached.ID) }()
	if cached.Status != "Importing" || cached.CacheStatus != domain.ImageCachePending || cached.CacheVolume != "image-public-cached-cirros" {
		t.Fatalf("a cached image starts Importing with a pending cache, got %#v", cached)
	}
	unsized, err := db.CreatePublicImage(ctx, domain.CreateImageInput{Name: "Raw Image", OSType: "linux", SourceURL: "https://example.com/r.raw", Cache: true})
	if err != nil {
		t.Fatalf("create unsized image: %v", err)
	}
	defer func() { _ = db.DeletePublicImage(ctx, unsized.ID) }()
	if unsized.Status != "Ready" || unsized.CacheStatus != "" {
		t.Fatalf("an image of unknown size cannot be cached and is Ready at once, got %#v", unsized)
	}

	// A VM cannot use the image until its cache is ready.
	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "cache-early", ImageID: cached.ID, MachineTypeID: "small"}); !errors.Is(err, ErrImageNotReady) {
		t.Fatalf("expected ErrImageNotReady while importing, got %v", err)
	}

	needing, err := db.ListImagesWithCache(ctx)
	if err != nil {
		t.Fatalf("list images with cache: %v", err)
	}
	ids := map[string]bool{}
	for _, img := range needing {
		ids[img.ID] = true
	}
	if !ids[cached.ID] || ids[unsized.ID] {
		t.Fatalf("expected the cached image and not the unsized one, got %v", ids)
	}

	ready := domain.ImageCacheState{CacheVolume: cached.CacheVolume, CacheStatus: domain.ImageCacheReady, Status: "Ready"}
	if saved, err := db.SetImageCacheState(ctx, cached.ID, domain.ImageCacheImporting, ready); err != nil || saved {
		t.Fatalf("an update from a stale cache status must not apply, got saved=%v err=%v", saved, err)
	}
	if saved, err := db.SetImageCacheState(ctx, cached.ID, domain.ImageCachePending, ready); err != nil || !saved {
		t.Fatalf("set cache state: saved=%v err=%v", saved, err)
	}
	owned, err := db.ImageCacheVolumes(ctx)
	if err != nil || !owned[cached.CacheVolume] {
		t.Fatalf("the image owns its cache volume, got %v (%v)", owned, err)
	}
	plan, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "cache-user", ImageID: cached.ID, MachineTypeID: "small"})
	if err != nil {
		t.Fatalf("create vm from a ready image: %v", err)
	}
	defer func() { _ = db.DeleteVirtualMachine(ctx, "platform", "platform-cache-user") }()
	if plan.Image.CacheStatus != domain.ImageCacheReady || plan.Image.CacheVolume != "image-public-cached-cirros" {
		t.Fatalf("the provisioning plan must carry the cache, got %#v", plan.Image)
	}
	// A 1.1GiB image needs a ~1.17GiB disk, but its cache is 2GiB and a clone cannot be smaller than that.
	bigSize := int64(1181116006)
	big, err := db.CreatePublicImage(ctx, domain.CreateImageInput{Name: "Cache Size Test", OSType: "linux", SourceURL: "https://example.com/b.img", VirtualSizeBytes: &bigSize, Cache: true})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	defer func() { _ = db.DeletePublicImage(ctx, big.ID) }()
	mid, err := db.CreateMachineType(ctx, domain.MachineTypeInput{Name: "mid-cache-test", CPU: 1, MemoryBytes: 256 << 20, RootDiskBytes: 1536 << 20})
	if err != nil {
		t.Fatalf("create machine type: %v", err)
	}
	defer func() { _ = db.DeleteMachineType(ctx, mid.ID) }()
	if saved, err := db.SetImageCacheState(ctx, big.ID, domain.ImageCachePending, domain.ImageCacheState{CacheVolume: big.CacheVolume, CacheStatus: domain.ImageCacheReady, Status: "Ready"}); err != nil || !saved {
		t.Fatalf("set cache state: %v %v", saved, err)
	}
	if _, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{Name: "cache-mid", ImageID: big.ID, MachineTypeID: mid.ID}); !errors.Is(err, ErrMachineTypeDiskTooSmall) {
		t.Fatalf("a 1.5GiB disk cannot clone a 2GiB cache, got %v", err)
	}
}

// A newer version that was rolled back leaves its tables, whose rows may refer to a subnet.
func TestPostgresRefusesDeletingSubnetAnUnknownTableUses(t *testing.T) {
	databaseURL := os.Getenv("KLOUDIA_STORE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("KLOUDIA_STORE_TEST_DATABASE_URL is required for store integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := NewPostgres(databaseURL)
	if err != nil {
		t.Fatalf("new postgres: %v", err)
	}
	defer db.Close()
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	network, err := db.CreateNetwork(ctx, "platform", "newer-"+time.Now().Format("150405.000000"), "10.0.0.0/16")
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	subnet, err := db.CreateSubnet(ctx, "platform", network.ID, "a", "10.0.0.0/24", "private", "")
	if err != nil {
		t.Fatalf("create subnet: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `CREATE TABLE newer_version (subnet_id text REFERENCES subnets(id))`); err != nil {
		t.Fatal(err)
	}
	dropped := false
	drop := func() {
		if !dropped {
			_, err := db.pool.Exec(context.Background(), `DROP TABLE newer_version`)
			dropped = err == nil
		}
	}
	defer drop()
	if _, err := db.pool.Exec(ctx, `INSERT INTO newer_version VALUES ($1)`, subnet.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteSubnet(ctx, "platform", subnet.ID); !errors.Is(err, ErrSubnetInUse) {
		t.Fatalf("delete subnet: %v, want ErrSubnetInUse", err)
	}
	drop()
	if _, err := db.DeleteSubnet(ctx, "platform", subnet.ID); err != nil {
		t.Fatalf("delete subnet: %v", err)
	}
	if _, err := db.DeleteNetwork(ctx, "platform", network.ID); err != nil {
		t.Fatalf("delete network: %v", err)
	}
}
