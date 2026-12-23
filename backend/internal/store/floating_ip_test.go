package store

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func TestPostgresFloatingIPs(t *testing.T) {
	db := sgTestDB(t)
	ctx := context.Background()
	network, subnet := sgTestVPC(t, db, "fip", 47)
	ranges := []domain.IPRange{
		{First: netip.MustParseAddr("203.0.113.9"), Last: netip.MustParseAddr("203.0.113.10")},
		{First: netip.MustParseAddr("203.0.113.20"), Last: netip.MustParseAddr("203.0.113.20")},
	}
	clean := func() {
		_, _ = db.pool.Exec(ctx, `DELETE FROM floating_ips WHERE address << '203.0.113.0/24'`)
	}
	clean()
	t.Cleanup(clean) // before the VPC is removed: cleanups run last first

	// All at once: every caller gets another address.
	var wg sync.WaitGroup
	got := make([]domain.FloatingIP, 3)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if got[i], err = db.AllocateFloatingIP(ctx, "platform", ranges); err != nil {
				t.Errorf("allocate: %v", err)
			}
		}()
	}
	wg.Wait()
	byAddress := map[string]domain.FloatingIP{}
	for _, f := range got {
		byAddress[f.Address] = f
		if f.Status != "Available" || f.Target != nil {
			t.Errorf("allocated %+v", f)
		}
	}
	if len(byAddress) != 3 || byAddress["203.0.113.20"].ID == "" {
		t.Fatalf("allocated %v", byAddress)
	}
	if _, err := db.AllocateFloatingIP(ctx, "platform", ranges); !errors.Is(err, ErrFloatingIPExhausted) {
		t.Errorf("full range: %v", err)
	}
	a, b := byAddress["203.0.113.9"], byAddress["203.0.113.10"]
	if err := db.ReleaseFloatingIP(ctx, "data", b.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("release of another project's: %v", err)
	}
	if err := db.ReleaseFloatingIP(ctx, "platform", b.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ = db.AllocateFloatingIP(ctx, "platform", ranges); b.Address != "203.0.113.10" {
		t.Errorf("a released address must be given out again, got %s", b.Address)
	}

	vmID := network.ID + "-vm"
	if _, err := db.pool.Exec(ctx, `
INSERT INTO virtual_machines (id, project_id, name, image_id, machine_type_id, status, subnet_id, cpu, memory_bytes, root_disk_bytes)
SELECT $1, 'platform', 'web', 'platform-cirros', id, 'Running', $2, cpu, memory_bytes, root_disk_bytes FROM machine_types LIMIT 1`, vmID, subnet.ID); err != nil {
		t.Fatal(err)
	}
	target := domain.FloatingIPTarget{Type: "vm", ID: vmID, NetworkID: network.ID, PrivateIP: "10.47.1.5"}
	gone := target
	gone.ID = "platform-none"
	if _, err := db.AttachFloatingIP(ctx, "platform", a.ID, gone); !errors.Is(err, ErrFloatingIPTargetGone) {
		t.Errorf("attach to a missing vm: %v", err)
	}
	attached, err := db.AttachFloatingIP(ctx, "platform", a.ID, target)
	if err != nil {
		t.Fatal(err)
	}
	if v := attached.Target; v == nil || v.Name != "web" || v.NetworkName != network.Name || v.PrivateIP != "10.47.1.5" || v.OVNName == "" || attached.Status != "Provisioning" {
		t.Fatalf("attached %+v %+v", attached, attached.Target)
	}
	if _, err := db.AttachFloatingIP(ctx, "platform", a.ID, target); !errors.Is(err, ErrFloatingIPAttached) {
		t.Errorf("attach twice: %v", err)
	}
	if _, err := db.AttachFloatingIP(ctx, "platform", b.ID, target); !errors.Is(err, ErrTargetHasFloatingIP) {
		t.Errorf("second floating ip on a vm: %v", err)
	}
	if err := db.ReleaseFloatingIP(ctx, "platform", a.ID); !errors.Is(err, ErrFloatingIPAttached) {
		t.Errorf("release while attached: %v", err)
	}
	if f, err := db.GetFloatingIPOfTarget(ctx, "platform", "vm", vmID); err != nil || f.ID != a.ID {
		t.Errorf("of target: %+v %v", f, err)
	}
	if list, err := db.ListNetworkFloatingIPs(ctx, network.OVNVPCName); err != nil || len(list) != 1 {
		t.Errorf("of vpc: %v %v", list, err)
	}
	networks, err := db.ListFloatingIPNetworks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range networks {
		found = found || n.Network.ID == network.ID && len(n.FloatingIPs) == 1 && len(n.PublicSubnets) == 0
	}
	if !found {
		t.Errorf("networks %+v", networks)
	}

	detached, err := db.DetachFloatingIP(ctx, "platform", a.ID)
	if err != nil || detached.Target != nil || detached.Status != "Available" {
		t.Errorf("detached %+v %v", detached, err)
	}
	// Undoing keeps the cluster name; attaching anew gets another.
	if undone, err := db.AttachFloatingIP(ctx, "platform", a.ID, *attached.Target); err != nil || undone.Target.OVNName != attached.Target.OVNName {
		t.Errorf("undone %+v %v", undone.Target, err)
	}
	_, _ = db.DetachFloatingIP(ctx, "platform", a.ID)
	if again, err := db.AttachFloatingIP(ctx, "platform", a.ID, target); err != nil || again.Target.OVNName == attached.Target.OVNName {
		t.Errorf("attached again %+v %v", again.Target, err)
	}
}
