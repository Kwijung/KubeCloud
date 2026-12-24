package kubevirt

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// CanBeVMAddress says whether a VM of a subnet could have the address, were it free: one of the subnet's hosts,
// but not a gateway's.
func CanBeVMAddress(subnet domain.Subnet, address netip.Addr) bool {
	prefix, err := netip.ParsePrefix(subnet.CIDR)
	if err != nil {
		return false
	}
	prefix = prefix.Masked()
	return prefix.Contains(address) && address != prefix.Addr() && address != lastAddr(prefix) &&
		address.String() != subnet.Gateway && !slices.Contains(reservedGatewayIPs(subnet), address.String())
}

// chosenIPAnnotations has kube-ovn give a VM's pod the address the user chose. KubeVirt puts the template's
// annotations on every pod of the VM.
func chosenIPAnnotations(namespace string, subnet domain.Subnet, ip string) map[string]any {
	return map[string]any{nadProvider(namespace, subnet) + ".kubernetes.io/ip_address": ip}
}

// ErrAddressInUse is returned when kube-ovn has already given an address to something.
var ErrAddressInUse = errors.New("the address is in use")

const (
	reservePollInterval = 200 * time.Millisecond
	reserveTimeout      = 15 * time.Second
)

// ReserveAddress keeps kube-ovn from giving a chosen address to anything that does not ask for it. It returns once
// kube-ovn does so, as a pod starting right then could still get the address. After an error the caller releases it.
func (p *NetworkProvisioner) ReserveAddress(ctx context.Context, subnet domain.Subnet, ip string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if err := p.applier.ReserveSubnetIPs(ctx, subnet.OVNSubnetName, []string{ip}); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, reserveTimeout)
	defer cancel()
	for {
		available, used, err := p.applier.SubnetIPState(ctx, subnet.OVNSubnetName, ip)
		switch {
		case err != nil:
			return err
		case used:
			return ErrAddressInUse
		case !available:
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s to reserve %s: %w", subnet.OVNSubnetName, ip, ctx.Err())
		case <-time.After(reservePollInterval):
		}
	}
}

// inIPRanges says whether ip is in ranges as a Subnet's status has them: "10.0.0.2,10.0.0.5-10.0.0.9".
func inIPRanges(ranges, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	for _, r := range strings.Split(ranges, ",") {
		from, to, isRange := strings.Cut(strings.TrimSpace(r), "-")
		if !isRange {
			to = from
		}
		first, err := netip.ParseAddr(from)
		last, err2 := netip.ParseAddr(to)
		if err == nil && err2 == nil && first.Compare(addr) <= 0 && addr.Compare(last) <= 0 {
			return true
		}
	}
	return false
}

// ReleaseAddress undoes ReserveAddress. A subnet that is gone is no error.
func (p *NetworkProvisioner) ReleaseAddress(ctx context.Context, subnet domain.Subnet, ip string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if err := p.applier.ReleaseSubnetIP(ctx, subnet.OVNSubnetName, ip); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}
