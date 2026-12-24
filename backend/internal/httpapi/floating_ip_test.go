package httpapi

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
	storepkg "github.com/kloudia/kloudia/backend/internal/store"
)

func (s *fakeCatalogStore) floatingIP(match func(domain.FloatingIP) bool) *domain.FloatingIP {
	for i := range s.floatingIPs {
		if match(s.floatingIPs[i]) {
			return &s.floatingIPs[i]
		}
	}
	return nil
}

func (s *fakeCatalogStore) ListFloatingIPs(context.Context, string) ([]domain.FloatingIP, error) {
	return append([]domain.FloatingIP{}, s.floatingIPs...), nil
}

func (s *fakeCatalogStore) GetFloatingIP(_ context.Context, _, id string) (domain.FloatingIP, error) {
	if f := s.floatingIP(func(f domain.FloatingIP) bool { return f.ID == id }); f != nil {
		return *f, nil
	}
	return domain.FloatingIP{}, storepkg.ErrNotFound
}

func (s *fakeCatalogStore) GetFloatingIPOfTarget(_ context.Context, _, kind, id string) (domain.FloatingIP, error) {
	if f := s.floatingIP(func(f domain.FloatingIP) bool { return f.Target != nil && f.Target.Type == kind && f.Target.ID == id }); f != nil {
		return *f, nil
	}
	return domain.FloatingIP{}, storepkg.ErrNotFound
}

func (s *fakeCatalogStore) AllocateFloatingIP(_ context.Context, projectID string, ranges []domain.IPRange) (domain.FloatingIP, error) {
	f := domain.FloatingIP{ID: "fip-new", ProjectID: projectID, Address: ranges[0].First.String(), Status: "Available"}
	s.floatingIPs = append(s.floatingIPs, f)
	return f, nil
}

func (s *fakeCatalogStore) ReleaseFloatingIP(ctx context.Context, projectID, id string) error {
	f, err := s.GetFloatingIP(ctx, projectID, id)
	if err != nil {
		return err
	}
	if f.Target != nil {
		return storepkg.ErrFloatingIPAttached
	}
	return nil
}

func (s *fakeCatalogStore) AttachFloatingIP(ctx context.Context, projectID, id string, target domain.FloatingIPTarget) (domain.FloatingIP, error) {
	f := s.floatingIP(func(f domain.FloatingIP) bool { return f.ID == id })
	if f.Target != nil {
		return domain.FloatingIP{}, storepkg.ErrFloatingIPAttached
	}
	target.OVNName = "kloudia-" + id
	f.Target, f.Status = &target, "Provisioning"
	return *f, nil
}

func (s *fakeCatalogStore) DetachFloatingIP(_ context.Context, _, id string) error {
	f := s.floatingIP(func(f domain.FloatingIP) bool { return f.ID == id })
	f.Target, f.Status = nil, "Available"
	return nil
}

func (p *recordingNetworkProvisioner) AttachFloatingIP(_ context.Context, vpc string, f domain.FloatingIP, public []domain.Subnet) error {
	p.floatingIPCalls = append(p.floatingIPCalls, "attach "+f.Target.PrivateIP+" "+vpc+" "+subnetIDs(public)[0])
	return p.failOnce()
}

func (p *recordingNetworkProvisioner) DetachFloatingIP(ctx context.Context, _ string, f domain.FloatingIP, _ []domain.Subnet) error {
	p.detachDeadline, _ = ctx.Deadline()
	p.floatingIPCalls = append(p.floatingIPCalls, "detach "+f.Target.OVNName)
	return p.failOnce()
}

func (p *recordingNetworkProvisioner) failOnce() error {
	err := p.floatingIPErr
	if p.floatingIPErrs--; p.floatingIPErrs < 0 {
		p.floatingIPErr, p.floatingIPErrs = nil, 0
	}
	return err
}

func (fakeNetworkStatusReader) ReadyFloatingIPs(context.Context) (map[string]bool, error) {
	return map[string]bool{"kloudia-fip-1": true}, nil
}

// floatingIPReader has an external network and one running VM.
type floatingIPReader struct{ fakeNetworkStatusReader }

func (floatingIPReader) HasExternalNetwork(_ context.Context, name string) (bool, error) {
	return name == "external", nil
}

func (floatingIPReader) VirtualMachineIPs(context.Context, string) (map[string]string, error) {
	return map[string]string{"platform-vm": "10.20.1.5"}, nil
}

type orderedProvisioner struct {
	recordingProvisioner
	onDelete func()
}

func (p *orderedProvisioner) DeleteVirtualMachine(ctx context.Context, vm domain.VirtualMachine) error {
	p.onDelete()
	return nil
}

func newFloatingIPFixture(t *testing.T, change func(*Dependencies)) sgFixture {
	f := newSGFixture(t, func(d *Dependencies) {
		d.NetworkStatusReader = floatingIPReader{}
		d.FloatingIPNetwork = "external"
		d.FloatingIPRanges = []domain.IPRange{{First: netip.MustParseAddr("172.31.50.243"), Last: netip.MustParseAddr("172.31.50.249")}}
		if change != nil {
			change(d)
		}
	})
	f.store.networks[0].OVNVPCName = "kloudia-vpc-app"
	f.store.subnets[0].Type, f.store.subnets[0].CIDR = "public", "10.20.1.0/24"
	f.store.subnets = append(f.store.subnets, domain.Subnet{ID: "platform-app-b", NetworkID: "platform-app", ProjectID: "platform", Name: "b", Type: "private"})
	f.store.vms = append(f.store.vms,
		domain.VirtualMachine{ID: "platform-off", ProjectID: "platform", Name: "off", SubnetID: "platform-app-a"},
		domain.VirtualMachine{ID: "platform-private", ProjectID: "platform", Name: "private", SubnetID: "platform-app-b"})
	f.store.floatingIPs = []domain.FloatingIP{{ID: "fip-1", ProjectID: "platform", Address: "172.31.50.248", Status: "Available"}}
	return f
}

func TestFloatingIPRoutes(t *testing.T) {
	f := newFloatingIPFixture(t, nil)
	if got := f.expect("POST", "/floating-ips", "", 201, "").(map[string]any); got["address"] != "172.31.50.243" || got["target"] != nil {
		t.Errorf("allocated %v", got)
	}
	const target = "/floating-ips/fip-1/target"
	f.expect("PUT", "/floating-ips/none/target", `{"type":"vm","id":"platform-vm"}`, 404, "FLOATING_IP_NOT_FOUND")
	f.expect("PUT", target, `{"type":"lb","id":"x"}`, 400, "INVALID_FLOATING_IP_TARGET")
	f.expect("PUT", target, `{"type":"vm","id":"none"}`, 404, "VM_NOT_FOUND")
	f.expect("PUT", target, `{"type":"vm","id":"platform-pod"}`, 409, "TARGET_NOT_PUBLIC")
	f.expect("PUT", target, `{"type":"vm","id":"platform-private"}`, 409, "TARGET_NOT_PUBLIC")
	f.expect("PUT", target, `{"type":"vm","id":"platform-off"}`, 409, "TARGET_ADDRESS_UNKNOWN")
	if len(f.provisioner.floatingIPCalls) != 0 {
		t.Fatalf("refused requests reached the cluster: %v", f.provisioner.floatingIPCalls)
	}
	f.expect("PUT", target, `{"type":"vm","id":"platform-vm"}`, 200, "")
	f.expect("PUT", target, `{"type":"vm","id":"platform-vm"}`, 409, "FLOATING_IP_ATTACHED")
	f.expect("DELETE", "/floating-ips/fip-1", "", 409, "FLOATING_IP_ATTACHED")
	list := f.expect("GET", "/floating-ips", "", 200, "").([]any)
	if first := list[0].(map[string]any); first["status"] != "Ready" || first["target"].(map[string]any)["privateIp"] != "10.20.1.5" {
		t.Errorf("list %v", list)
	}
	if vm := f.expect("GET", "/vms/platform-vm", "", 200, "").(map[string]any); !reflect.DeepEqual(vm["floatingIp"], map[string]any{"id": "fip-1", "address": "172.31.50.248"}) {
		t.Errorf("vm detail %v", vm["floatingIp"])
	}
	f.expect("DELETE", target, "", 200, "")
	f.expect("DELETE", target, "", 200, "") // already detached
	f.expect("DELETE", "/floating-ips/fip-1", "", 204, "")
	if want := []string{"attach 10.20.1.5 kloudia-vpc-app platform-app-a", "detach kloudia-fip-1"}; !reflect.DeepEqual(f.provisioner.floatingIPCalls, want) {
		t.Errorf("cluster calls %v, want %v", f.provisioner.floatingIPCalls, want)
	}
}

func TestFloatingIPClusterFailureChangesNothing(t *testing.T) {
	f := newFloatingIPFixture(t, nil)
	const target, body = "/floating-ips/fip-1/target", `{"type":"vm","id":"platform-vm"}`
	f.provisioner.floatingIPErr = errors.New("no")
	f.expect("PUT", target, body, 502, "FLOATING_IP_PROVISION_FAILED")
	if f.store.floatingIPs[0].Target != nil || len(f.provisioner.floatingIPCalls) != 2 {
		t.Errorf("after a failed attach: %+v %v", f.store.floatingIPs[0], f.provisioner.floatingIPCalls)
	}
	f.expect("PUT", target, body, 200, "")
	f.provisioner.floatingIPErr = errors.New("no")
	f.expect("DELETE", target, "", 502, "FLOATING_IP_DETACH_FAILED")
	if f.store.floatingIPs[0].Target == nil {
		t.Error("a failed detach must leave it attached")
	}
	// A VM whose floating IP cannot be detached stays: its address could go to another VM.
	f.provisioner.floatingIPErr = errors.New("no")
	f.expect("DELETE", "/vms/platform-vm", "", 502, "FLOATING_IP_DETACH_FAILED")
	f.expect("GET", "/vms/platform-vm", "", 200, "")
	f.expect("DELETE", target, "", 200, "")

	// When undoing an attach fails as well, the record keeps what is left in the cluster.
	f.provisioner.floatingIPErr, f.provisioner.floatingIPErrs = errors.New("no"), 1
	f.expect("PUT", target, body, 502, "FLOATING_IP_PROVISION_FAILED")
	if f.store.floatingIPs[0].Target == nil {
		t.Error("the leftovers have no owner")
	}
}

func TestFloatingIPRefusesAnAddressOutsideTheSubnet(t *testing.T) {
	f := newFloatingIPFixture(t, nil)
	f.store.subnets[0].CIDR = "10.20.9.0/24" // the VM was replaced by one elsewhere
	f.expect("PUT", "/floating-ips/fip-1/target", `{"type":"vm","id":"platform-vm"}`, 409, "TARGET_ADDRESS_UNKNOWN")
}

func TestDeletingAVMDetachesItsFloatingIPFirst(t *testing.T) {
	provisioner := &orderedProvisioner{}
	f := newFloatingIPFixture(t, func(d *Dependencies) { d.Provisioner = provisioner })
	f.expect("PUT", "/floating-ips/fip-1/target", `{"type":"vm","id":"platform-vm"}`, 200, "")
	deleted := false
	provisioner.onDelete = func() {
		deleted = true
		if calls := f.provisioner.floatingIPCalls; calls[len(calls)-1] != "detach kloudia-fip-1" {
			t.Errorf("the vm went before its floating ip was detached: %v", calls)
		}
	}
	f.expect("DELETE", "/vms/platform-vm", "", 204, "")
	if !deleted || len(f.store.floatingIPs) != 1 || f.store.floatingIPs[0].Target != nil {
		t.Errorf("deleted %v, floating ips %+v", deleted, f.store.floatingIPs)
	}
}

func TestFloatingIPsUnavailable(t *testing.T) {
	for name, change := range map[string]func(*Dependencies){
		"no range":            func(d *Dependencies) { d.FloatingIPRanges = nil },
		"no external network": func(d *Dependencies) { d.FloatingIPNetwork = "other" },
		"no vpc networking":   func(d *Dependencies) { d.VPCNetworkingUnavailable = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFloatingIPFixture(t, change)
			f.expect("POST", "/floating-ips", "", 409, "FLOATING_IPS_UNAVAILABLE")
			f.expect("PUT", "/floating-ips/fip-1/target", `{"type":"vm","id":"platform-vm"}`, 409, "FLOATING_IPS_UNAVAILABLE")
			f.expect("GET", "/floating-ips", "", 200, "")
			f.expect("DELETE", "/floating-ips/fip-1", "", 204, "")
		})
	}
}
