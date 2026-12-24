package kubevirt

import (
	"context"
	"errors"
	"net/netip"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kloudia/kloudia/backend/internal/domain"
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

// ReserveAddress keeps kube-ovn from giving a chosen address to anything that does not ask for it.
func (p *NetworkProvisioner) ReserveAddress(ctx context.Context, subnet domain.Subnet, ip string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	return p.applier.ReserveSubnetIPs(ctx, subnet.OVNSubnetName, []string{ip})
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
