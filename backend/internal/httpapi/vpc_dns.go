package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/kloudia/kloudia/backend/internal/domain"
	"github.com/kloudia/kloudia/backend/internal/kubevirt"
	storepkg "github.com/kloudia/kloudia/backend/internal/store"
)

// dnsReapplyInterval is how often a DNS server that needs no change is written again, in case the cluster lost it.
const dnsReapplyInterval = time.Minute

// vpcDNS gives each VPC with a subnet a DNS server. The caller of a method that changes one holds the VPC's lock.
type vpcDNS struct {
	deps        Dependencies
	store       Store
	provisioner NetworkProvisioner
	locks       *vpcLocks
	// applied has a dnsApplied for each VPC's server as last written, by VPC ID.
	applied *sync.Map
}

type dnsApplied struct {
	form      string
	addresses map[string]string // by VM ID
	at        time.Time
}

func dnsForm(d domain.VPCDNS, records []domain.DNSRecord) string {
	return fmt.Sprint(d.Subnet.ID, " ", d.PrivateIP, " ", records)
}

// vpcDNSRecords returns the records of a VPC's VMs that have an address.
func vpcDNSRecords(d domain.VPCDNS, addresses map[string]string) []domain.DNSRecord {
	labels := domain.DNSLabels(d.VMs)
	records := []domain.DNSRecord{}
	for _, vm := range d.VMs {
		if label, ip := labels[vm.ID], addresses[vm.ID]; label != "" && ip != "" {
			records = append(records, domain.DNSRecord{Name: label, Address: ip})
		}
	}
	return records
}

// addresses returns the addresses of a project's running VMs by ID, empty when one is not known.
func (s vpcDNS) addresses(ctx context.Context, projectID string) (map[string]string, error) {
	if s.deps.NetworkStatusReader == nil {
		return nil, nil
	}
	return s.deps.NetworkStatusReader.VirtualMachineIPs(ctx, projectID)
}

// ofVPC picks the VPC's VMs out of its project's addresses. A running VM whose address is not known for now, as
// at the end of a live migration, keeps the one last written.
func (s vpcDNS) ofVPC(d domain.VPCDNS, project map[string]string) map[string]string {
	last := s.lastApplied(d.Network.ID).addresses
	addresses := map[string]string{}
	for _, vm := range d.VMs {
		if ip, running := project[vm.ID]; ip != "" {
			addresses[vm.ID] = ip
		} else if running && last[vm.ID] != "" {
			addresses[vm.ID] = last[vm.ID]
		}
	}
	return addresses
}

func (s vpcDNS) lastApplied(networkID string) dnsApplied {
	last, _ := s.applied.Load(networkID)
	applied, _ := last.(dnsApplied)
	return applied
}

// ensure gives a VPC a DNS server if it has none.
func (s vpcDNS) ensure(ctx context.Context, network domain.Network) error {
	if !s.deps.VPCDNS {
		return nil
	}
	if _, err := s.store.GetVPCDNS(ctx, network.ID); !errors.Is(err, storepkg.ErrNotFound) {
		return err
	}
	if placed, err := s.place(ctx, network, ""); err != nil || !placed {
		return err
	}
	return s.apply(ctx, network.ID)
}

// ensureLater is ensure for a request that has made what it was asked to: the loop makes up for a failure.
func (s vpcDNS) ensureLater(ctx context.Context, network domain.Network) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if err := s.ensure(ctx, network); err != nil {
		log.Printf("make dns server of vpc %s: %v", network.ID, err)
	}
}

// place saves an address for the VPC's server in one of its subnets other than except. It says false when there
// is no such subnet.
func (s vpcDNS) place(ctx context.Context, network domain.Network, except string) (bool, error) {
	subnets, err := s.store.ListSubnets(ctx, network.ProjectID, network.ID)
	if err != nil {
		return false, err
	}
	var full error
	for _, subnet := range subnets {
		if subnet.ID == except {
			continue
		}
		if reader := s.deps.NetworkStatusReader; reader != nil {
			// A request that was cut off may have left a subnet that is only in the database.
			status, _, err := reader.GetSubnetStatus(ctx, subnet)
			if err != nil {
				return false, err
			}
			if status == "Missing" {
				continue
			}
		}
		ip, err := pickSubnetAddress(ctx, s.deps, s.store, subnet)
		if errors.Is(err, kubevirt.ErrNoLoadBalancerAddress) {
			full = fmt.Errorf("no subnet has a free address: %w", err)
			continue
		}
		if err != nil {
			return false, err
		}
		return true, s.store.SaveVPCDNS(ctx, network.ID, subnet.ID, ip)
	}
	return false, full
}

// apply writes the VPC's server to the cluster as the database has it.
func (s vpcDNS) apply(ctx context.Context, networkID string) error {
	d, err := s.store.GetVPCDNS(ctx, networkID)
	if err != nil {
		return err
	}
	addresses, err := s.addresses(ctx, d.Network.ProjectID)
	if err != nil {
		return fmt.Errorf("read VM addresses: %w", err)
	}
	addresses = s.ofVPC(d, addresses)
	records := vpcDNSRecords(d, addresses)
	if err := s.provisioner.ApplyVPCDNS(ctx, d, records); err != nil {
		return err
	}
	s.applied.Store(networkID, dnsApplied{dnsForm(d, records), addresses, time.Now()})
	return nil
}

// leave moves the VPC's server out of a subnet that is to be deleted, or removes it with the last subnet. The
// loop makes up for a failure after the server is gone.
func (s vpcDNS) leave(ctx context.Context, network domain.Network, subnetID string) error {
	// It holds the VPC, and the pod of a dead node stays for long.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	d, err := s.store.GetVPCDNS(ctx, network.ID)
	if errors.Is(err, storepkg.ErrNotFound) || err == nil && d.Subnet.ID != subnetID {
		return nil
	}
	if err != nil {
		return err
	}
	s.applied.Delete(network.ID)
	if err := s.provisioner.DeleteVPCDNS(ctx, d); err != nil {
		return err
	}
	placed := false
	if s.deps.VPCDNS {
		if placed, err = s.place(ctx, network, subnetID); err != nil && !errors.Is(err, kubevirt.ErrNoLoadBalancerAddress) {
			return err
		}
	}
	if placed {
		// The subnet can go now, also when this fails.
		if err := s.apply(ctx, network.ID); err != nil {
			log.Printf("move dns server of vpc %s: %v", network.ID, err)
		}
		return nil
	}
	return s.forget(ctx, d)
}

// forget removes what the cluster kept for a server that is gone, and then its record.
func (s vpcDNS) forget(ctx context.Context, d domain.VPCDNS) error {
	if err := s.provisioner.ReleaseVPCDNS(ctx, d); err != nil {
		return err
	}
	return s.store.DeleteVPCDNS(ctx, d.Network.ID)
}

// internalName returns the VM's full name inside its VPC, empty when the VPC has no DNS server or the VM no name.
func (s vpcDNS) internalName(ctx context.Context, networkID, vmID string) string {
	d, err := s.store.GetVPCDNS(ctx, networkID)
	if err != nil {
		if !errors.Is(err, storepkg.ErrNotFound) {
			log.Printf("read dns server of vpc %s: %v", networkID, err)
		}
		return ""
	}
	if label := domain.DNSLabels(d.VMs)[vmID]; label != "" {
		return label + "." + domain.VPCDomain
	}
	return ""
}

// VPCDNSSync keeps the VPCs' DNS servers: it makes missing ones, gives them the current addresses of the VMs,
// and has VMs from before their VPC's server ask it. When DNS is turned off it removes them all.
type VPCDNSSync struct {
	dns      vpcDNS
	vms      Provisioner
	failures failureLog
	// asking has the VMs known to ask the DNS server from their next start on.
	asking map[string]bool
}

// Run syncs once and then at every interval until ctx ends.
func (s *VPCDNSSync) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		s.round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *VPCDNSSync) round(ctx context.Context) {
	failures := map[string]error{}
	defer func() { s.failures.log(failures) }()

	if s.dns.deps.VPCDNS {
		without, err := withTimeout(ctx, s.dns.store.ListNetworksWithoutDNS)
		if err != nil {
			failures["list vpcs without a dns server"] = err
		}
		for _, network := range without {
			if err := s.locked(ctx, network.ID, func(ctx context.Context) error { return s.dns.ensure(ctx, network) }); err != nil {
				failures["make dns server of vpc "+network.ID] = err
			}
		}
	}
	servers, err := withTimeout(ctx, s.dns.store.ListVPCDNS)
	if err != nil {
		failures["list dns servers"] = err
		return
	}
	type lookup struct {
		addresses map[string]string
		err       error
	}
	projects := map[string]lookup{}
	asking := map[string]bool{}
	for _, d := range servers {
		if !s.dns.deps.VPCDNS {
			if err := s.locked(ctx, d.Network.ID, func(ctx context.Context) error { return s.remove(ctx, d.Network.ID) }); err != nil {
				failures["remove dns server of vpc "+d.Network.ID] = err
			}
			continue
		}
		for _, vm := range d.VMs {
			if s.asking[vm.ID] {
				asking[vm.ID] = true
			}
		}
		project, ok := projects[d.Network.ProjectID]
		if !ok {
			project.addresses, project.err = withTimeout(ctx, func(ctx context.Context) (map[string]string, error) {
				return s.dns.addresses(ctx, d.Network.ProjectID)
			})
			projects[d.Network.ProjectID] = project
		}
		if project.err != nil {
			failures["read VM addresses of "+d.Network.ProjectID] = project.err
			continue
		}
		applied := s.dns.lastApplied(d.Network.ID)
		if applied.form != dnsForm(d, vpcDNSRecords(d, s.dns.ofVPC(d, project.addresses))) || time.Since(applied.at) >= dnsReapplyInterval {
			err := s.locked(ctx, d.Network.ID, func(ctx context.Context) error { return s.dns.apply(ctx, d.Network.ID) })
			if err != nil && !errors.Is(err, storepkg.ErrNotFound) { // it may have been deleted since
				failures["apply dns server of vpc "+d.Network.ID] = err
			}
			if err != nil {
				continue
			}
		}
		for _, vm := range d.VMs {
			if asking[vm.ID] {
				continue
			}
			err := s.setVMDNS(ctx, vm, true)
			if err == nil {
				asking[vm.ID] = true
			} else if !errors.Is(err, kubevirt.ErrVirtualMachineNotFound) { // which is being created or deleted
				failures["set dns server of vm "+vm.ID] = err
			}
		}
	}
	s.asking = asking
}

// remove takes a VPC's server away after DNS was turned off.
func (s *VPCDNSSync) remove(ctx context.Context, networkID string) error {
	d, err := s.dns.store.GetVPCDNS(ctx, networkID)
	if errors.Is(err, storepkg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, vm := range d.VMs {
		if err := s.setVMDNS(ctx, vm, false); err != nil && !errors.Is(err, kubevirt.ErrVirtualMachineNotFound) {
			return fmt.Errorf("vm %s: %w", vm.ID, err)
		}
	}
	s.dns.applied.Delete(networkID)
	deleteCtx, cancel := context.WithTimeout(ctx, syncDeleteTimeout)
	defer cancel()
	if err := s.dns.provisioner.DeleteVPCDNS(deleteCtx, d); err != nil {
		return err
	}
	return s.dns.forget(ctx, d)
}

func (s *VPCDNSSync) setVMDNS(ctx context.Context, vm domain.VirtualMachine, vpcDNS bool) error {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	return s.vms.SetVirtualMachineDNS(ctx, vm, vpcDNS)
}

// locked runs change with the VPC's lock.
func (s *VPCDNSSync) locked(ctx context.Context, networkID string, change func(context.Context) error) error {
	waitCtx, cancelWait := context.WithTimeout(ctx, changeTimeout)
	defer cancelWait()
	unlock, err := s.dns.locks.lock(waitCtx, networkID)
	if err != nil {
		return fmt.Errorf("wait for the vpc: %w", err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	return change(ctx)
}

func withTimeout[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	return read(ctx)
}
