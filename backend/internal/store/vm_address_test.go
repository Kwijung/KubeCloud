package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestPostgresChosenPrivateIP(t *testing.T) {
	db := sgTestDB(t)
	ctx := context.Background()
	_, subnet := sgTestVPC(t, db, "chosen", 59)
	create := func(name, ip string) (string, error) {
		plan, err := db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{
			Name: name, ImageID: "platform-cirros", MachineTypeID: "small", SubnetID: subnet.ID, PrivateIP: ip})
		if err == nil && plan.PrivateIP != ip {
			t.Errorf("%s: plan has %q", name, plan.PrivateIP)
		}
		return plan.VirtualMachine.ID, err
	}
	id, err := create("chosen-1", "10.59.1.7")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := create("chosen-2", "10.59.1.7"); !errors.Is(err, ErrPrivateIPTaken) {
		t.Errorf("second VM with the address: %v", err)
	}
	if _, err := db.GetVirtualMachine(ctx, "platform", "platform-chosen-2"); err == nil {
		t.Error("the refused VM left a record")
	}
	any, err := create("chosen-any", "")
	if err != nil {
		t.Fatal(err)
	}
	for vm, want := range map[string]string{id: "10.59.1.7", any: ""} {
		if ip, err := db.GetChosenPrivateIP(ctx, vm); err != nil || ip != want {
			t.Errorf("%s: %q %v", vm, ip, err)
		}
	}
	if ips, err := db.ListSubnetReservedIPs(ctx, subnet.ID); err != nil || !slices.Equal(ips, []string{"10.59.1.7"}) {
		t.Errorf("reserved %v %v", ips, err)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", id); err != nil {
		t.Fatal(err)
	}
	if ips, err := db.ListSubnetReservedIPs(ctx, subnet.ID); err != nil || len(ips) != 0 {
		t.Errorf("reserved after delete %v %v", ips, err)
	}
}
