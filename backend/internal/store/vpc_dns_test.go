package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestPostgresVPCDNS(t *testing.T) {
	db := sgTestDB(t)
	ctx := context.Background()
	network, subnet := sgTestVPC(t, db, "dns", 58)
	without := func() bool {
		t.Helper()
		list, err := db.ListNetworksWithoutDNS(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(n domain.Network) bool { return n.ID == network.ID && n.OVNVPCName == network.OVNVPCName })
	}
	if _, err := db.GetVPCDNS(ctx, network.ID); !errors.Is(err, ErrNotFound) || !without() {
		t.Fatalf("before: %v", err)
	}
	public, err := db.CreateSubnet(ctx, "platform", network.ID, "pub", "10.58.2.0/24", "public", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.DeleteSubnet(ctx, "platform", public.ID, nil) })
	if err := db.SaveVPCDNS(ctx, network.ID, "platform-no-such", "10.58.1.9"); !errors.Is(err, ErrNotFound) {
		t.Errorf("save in a missing subnet: %v", err)
	}
	if err := db.SaveVPCDNS(ctx, network.ID, subnet.ID, "10.58.1.252"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.DeleteVPCDNS(ctx, network.ID) })
	d, err := db.GetVPCDNS(ctx, network.ID)
	if err != nil || d.Network.OVNVPCName != network.OVNVPCName || d.Subnet.NADName != subnet.NADName || d.Subnet.Gateway != subnet.Gateway ||
		d.PrivateIP != "10.58.1.252" || len(d.PublicSubnets) != 1 || d.PublicSubnets[0].ID != public.ID || len(d.VMs) != 0 || without() {
		t.Errorf("saved: %+v %v", d, err)
	}
	if ip, err := db.VPCDNSAddress(ctx, network.OVNVPCName); err != nil || ip != "10.58.1.252" {
		t.Errorf("address %q %v", ip, err)
	}
	if ips, err := db.ListSubnetReservedIPs(ctx, subnet.ID); err != nil || !slices.Equal(ips, []string{"10.58.1.252"}) {
		t.Errorf("reserved %v %v", ips, err)
	}
	if _, err := db.DeleteSubnet(ctx, "platform", subnet.ID, nil); !errors.Is(err, ErrSubnetHostsDNS) {
		t.Errorf("delete its subnet: %v", err)
	}
	// A VM in the subnet is the reason given first: the server need not move for a subnet that stays.
	if _, err := db.pool.Exec(ctx, `INSERT INTO virtual_machines (id, project_id, name, image_id, machine_type_id, status, cpu, memory_bytes, root_disk_bytes, subnet_id)
SELECT 'platform-dnsvm-' || $1, 'platform', 'dnsvm', i.id, m.id, 'Provisioning', 1, 1, 1, $1
FROM (SELECT id FROM images LIMIT 1) i, (SELECT id FROM machine_types LIMIT 1) m`, subnet.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteSubnet(ctx, "platform", subnet.ID, nil); !errors.Is(err, ErrSubnetInUse) {
		t.Errorf("delete its subnet with a VM: %v", err)
	}
	if d, err := db.GetVPCDNS(ctx, network.ID); err != nil || len(d.VMs) != 1 || d.VMs[0].Name != "dnsvm" {
		t.Errorf("vms %+v %v", d.VMs, err)
	}
	if err := db.SaveVPCDNS(ctx, network.ID, public.ID, "10.58.2.251"); err != nil {
		t.Fatal(err)
	}
	if d, err := db.GetVPCDNS(ctx, network.ID); err != nil || d.Subnet.ID != public.ID || d.PrivateIP != "10.58.2.251" {
		t.Errorf("moved: %+v %v", d, err)
	}
	if err := db.DeleteVPCDNS(ctx, network.ID); err != nil || !without() {
		t.Errorf("delete: %v", err)
	}
	if ip, err := db.VPCDNSAddress(ctx, network.OVNVPCName); err != nil || ip != "" {
		t.Errorf("address after delete %q %v", ip, err)
	}
}
