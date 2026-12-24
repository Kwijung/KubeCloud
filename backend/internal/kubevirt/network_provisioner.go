package kubevirt

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

type NetworkProvisioner struct {
	namespace       string
	externalNetwork string
	applier         Applier
	// nodeEgress is set in the node egress mode: public subnets leave through a gateway pod instead of a
	// kube-ovn NAT gateway with EIPs.
	nodeEgress *nodeEgress
	// floatingIPs lists a VPC's attached floating IPs; nil when there are none to keep.
	floatingIPs FloatingIPLookup
	// loadBalancerImage runs load balancers; empty when they are not set up.
	loadBalancerImage string
	// reservedIPs lists the private IPs a subnet's load balancers, containers and DNS server hold; nil when there are none.
	reservedIPs func(ctx context.Context, subnetID string) ([]string, error)
	// dns is how VPC DNS servers are made, and dnsLookup finds a VPC's; nil when there are none.
	dns       *vpcDNS
	dnsLookup func(ctx context.Context, ovnVPCName string) (string, error)
	// leftovers keeps DeleteLeftoverFloatingIPs from deleting what an attach is just making.
	leftovers sync.Mutex
}

type nodeEgress struct {
	image      string
	blocked    []string
	dnsServers []string
}

func NewNetworkProvisioner(namespace string, externalNetwork string, applier Applier) *NetworkProvisioner {
	return &NetworkProvisioner{namespace: namespace, externalNetwork: externalNetwork, applier: applier}
}

// UseNodeEgress switches public subnets to the node egress mode: a gateway pod running image masquerades them
// out through the cluster pod network, and refuses blockedCIDRs (the cluster, node and other private ranges)
// except DNS to dnsServers.
func (p *NetworkProvisioner) UseNodeEgress(image string, blockedCIDRs []string, dnsServers []string) {
	p.nodeEgress = &nodeEgress{
		image:      image,
		blocked:    append([]string(nil), blockedCIDRs...),
		dnsServers: append([]string(nil), dnsServers...),
	}
}

func (p *NetworkProvisioner) CreateNetwork(ctx context.Context, network domain.Network) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	return p.applier.Apply(ctx, BuildVPCResource(network))
}

func (p *NetworkProvisioner) DeleteNetwork(ctx context.Context, network domain.Network) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	// The gateway normally goes with the VPC's last public subnet; deleting it here also covers a gateway
	// left behind by a failed subnet deletion.
	if p.nodeEgress != nil {
		if err := p.applier.Delete(ctx, egressGatewayRef(p.namespace, network.OVNVPCName)); err != nil {
			return err
		}
		if err := p.applier.Delete(ctx, kubeOVNReference("VpcNatGateway", floatingIPGatewayName(network.OVNVPCName))); err != nil {
			return err
		}
	} else if err := p.applier.Delete(ctx, natGatewayRef(network.OVNVPCName)); err != nil {
		return err
	}
	return p.applier.Delete(ctx, BuildVPCResource(network))
}

// CreateSubnet applies the subnet and its NAD. A public subnet also gets SNAT egress through the VPC's shared
// NAT gateway, which is created when the subnet is the gateway anchor. publicSubnets are the VPC's public
// subnets including this one; they set the VPC egress policy routes.
func (p *NetworkProvisioner) CreateSubnet(ctx context.Context, ovnVPCName string, subnet domain.Subnet, publicSubnets []domain.Subnet) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	reserved, err := p.lookUpReservedIPs(ctx, subnet)
	if err != nil {
		return err
	}
	if err := p.applier.Apply(ctx, BuildSubnetResource(p.namespace, ovnVPCName, subnet, reserved...)); err != nil {
		return err
	}
	if err := p.applier.Apply(ctx, BuildNADResource(p.namespace, subnet)); err != nil {
		return err
	}
	if subnet.Type != "public" {
		return nil
	}
	if p.nodeEgress != nil {
		if err := p.applyEgressGateway(ctx, ovnVPCName, publicSubnets); err != nil {
			return err
		}
		return p.patchEgressRoutes(ctx, ovnVPCName, publicSubnets)
	}
	if anchor, ok := domain.NATGatewayAnchor(publicSubnets); ok && anchor.ID == subnet.ID {
		gateway, err := BuildNATGatewayResource(p.namespace, ovnVPCName, p.externalNetwork, subnet)
		if err != nil {
			return err
		}
		if err := p.applier.Apply(ctx, gateway); err != nil {
			return err
		}
	}
	egress := BuildSubnetEgressResources(ovnVPCName, p.externalNetwork, subnet)
	if err := p.applier.Apply(ctx, egress.EIP); err != nil {
		return err
	}
	if err := p.applier.Apply(ctx, egress.SnatRule); err != nil {
		return err
	}
	// Route to the gateway only once the SNAT rule is in place, so no traffic leaves un-NATed.
	return p.patchEgressRoutes(ctx, ovnVPCName, publicSubnets)
}

// DeleteSubnet removes the subnet's resources. remainingPublicSubnets are the VPC's public subnets left after
// this one is gone; when none remain, the shared NAT gateway is removed as well. The database no longer has the
// subnet by now, so this goes on when the caller leaves.
func (p *NetworkProvisioner) DeleteSubnet(ctx context.Context, ovnVPCName string, subnet domain.Subnet, remainingPublicSubnets []domain.Subnet) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	ctx = context.WithoutCancel(ctx)
	if subnet.Type == "public" {
		// A Vpc that is already gone has no routes left to clear; its subnets must still be deletable.
		// Leave its gateway alone too, so no gateway is made for a VPC that is not there.
		if err := p.patchEgressRoutes(ctx, ovnVPCName, remainingPublicSubnets); apierrors.IsNotFound(err) {
			return p.deleteSubnetResources(ctx, ovnVPCName, subnet)
		} else if err != nil {
			return err
		}
		if p.nodeEgress != nil {
			if len(remainingPublicSubnets) == 0 {
				if err := p.applier.Delete(ctx, egressGatewayRef(p.namespace, ovnVPCName)); err != nil {
					return err
				}
			} else if err := p.applyEgressGateway(ctx, ovnVPCName, remainingPublicSubnets); err != nil {
				return err
			}
			return p.deleteSubnetResources(ctx, ovnVPCName, subnet)
		}
		egress := BuildSubnetEgressResources(ovnVPCName, p.externalNetwork, subnet)
		_ = p.applier.Delete(ctx, egress.SnatRule)
		_ = p.applier.Delete(ctx, egress.EIP)
		if len(remainingPublicSubnets) == 0 {
			if err := p.applier.Delete(ctx, natGatewayRef(ovnVPCName)); err != nil {
				return err
			}
		}
	}
	return p.deleteSubnetResources(ctx, ovnVPCName, subnet)
}

// subnetUnusedTimeout is how long deleting a subnet waits for the pods in it to go. A NAT gateway's pod may take
// Kubernetes' default 30 seconds to stop.
const subnetUnusedTimeout = 45 * time.Second

// deleteSubnetResources deletes the subnet and its NAD once no pod has an address there: kube-ovn cannot tell the
// subnet of a pod that ends after both are gone, and then keeps the pod's address record for good.
func (p *NetworkProvisioner) deleteSubnetResources(ctx context.Context, ovnVPCName string, subnet domain.Subnet) error {
	wait, cancel := context.WithTimeout(ctx, subnetUnusedTimeout)
	defer cancel()
	if err := p.applier.WaitSubnetUnused(wait, subnet.OVNSubnetName); err != nil {
		// A record left behind does less harm than a subnet the database no longer has.
		log.Printf("delete subnet %s without waiting longer: %v", subnet.OVNSubnetName, err)
	}
	if err := p.applier.Delete(ctx, BuildNADResource(p.namespace, subnet)); err != nil {
		return err
	}
	return p.applier.Delete(ctx, BuildSubnetResource(p.namespace, ovnVPCName, subnet))
}

// applyEgressGateway creates or updates the VPC's node egress gateway for its current public subnets. A change
// of the set restarts the gateway pod, which briefly interrupts the VPC's outbound traffic.
func (p *NetworkProvisioner) applyEgressGateway(ctx context.Context, ovnVPCName string, publicSubnets []domain.Subnet) error {
	anchor, ok := domain.NATGatewayAnchor(publicSubnets)
	if !ok {
		return nil
	}
	gateway, err := BuildEgressGatewayResource(p.namespace, p.nodeEgress.image, ovnVPCName, anchor, publicSubnets, p.nodeEgress.blocked, p.nodeEgress.dnsServers)
	if err != nil {
		return err
	}
	return p.applier.Apply(ctx, gateway)
}

// patchEgressRoutes reroutes every public subnet's traffic, by source, to the NAT gateway's LAN address on
// the anchor subnet, or clears the egress policies when there are no public subnets.
func (p *NetworkProvisioner) patchEgressRoutes(ctx context.Context, ovnVPCName string, publicSubnets []domain.Subnet) error {
	attached, err := p.routedFloatingIPs(ctx, ovnVPCName, publicSubnets)
	if err != nil {
		return err
	}
	return p.patchEgressRoutesFor(ctx, ovnVPCName, publicSubnets, attached)
}

// routedFloatingIPs looks up the floating IPs that need a route, which are those of the node egress mode.
func (p *NetworkProvisioner) routedFloatingIPs(ctx context.Context, ovnVPCName string, publicSubnets []domain.Subnet) ([]domain.FloatingIP, error) {
	if p.nodeEgress == nil || len(publicSubnets) == 0 {
		return nil, nil
	}
	return p.lookUpFloatingIPs(ctx, ovnVPCName)
}

// patchEgressRoutesFor is patchEgressRoutes with the floating IPs to route.
func (p *NetworkProvisioner) patchEgressRoutesFor(ctx context.Context, ovnVPCName string, publicSubnets []domain.Subnet, attached []domain.FloatingIP) error {
	dnsIP, err := p.lookUpVPCDNS(ctx, ovnVPCName)
	if err != nil {
		return err
	}
	return p.patchRoutes(ctx, ovnVPCName, publicSubnets, attached, dnsIP)
}

// patchRoutes writes a VPC's policy routes. dnsIP is the address of its DNS server, empty when it has none.
func (p *NetworkProvisioner) patchRoutes(ctx context.Context, ovnVPCName string, publicSubnets []domain.Subnet, attached []domain.FloatingIP, dnsIP string) error {
	patch := BuildVPCEgressRoutePatch(ovnVPCName, "", nil)
	if anchor, ok := domain.NATGatewayAnchor(publicSubnets); ok {
		lanIP, err := natGatewayLanIP(anchor)
		if err != nil {
			return err
		}
		cidrs := make([]string, 0, len(publicSubnets))
		for _, s := range publicSubnets {
			cidrs = append(cidrs, s.CIDR)
		}
		patch = BuildVPCEgressRoutePatch(ovnVPCName, lanIP, cidrs)
		if err := addFloatingIPRoutes(patch, anchor, attached); err != nil {
			return err
		}
	}
	if dnsIP != "" {
		p.addDNSRoute(patch, dnsIP)
	}
	return p.applier.PatchVPCRoutes(ctx, patch)
}
