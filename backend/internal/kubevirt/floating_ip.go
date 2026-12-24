package kubevirt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

var (
	ovnIptablesEIPs     = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "iptables-eips"}
	ovnIptablesFIPRules = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "iptables-fip-rules"}
)

// floatingIPPrefix starts the cluster name of every floating IP attachment.
const floatingIPPrefix = "fjord-fip-"

// floatingIPPolicyPriority goes before egressPolicyPriority, so a VM with a floating IP leaves through its
// gateway and not with the rest of its subnet. It stays below kube-ovn's priority-31000 policies, which keep
// traffic inside the VPC.
const floatingIPPolicyPriority = 20100

// FloatingIPLookup lists the floating IPs attached in a VPC, by the VPC's cluster name.
type FloatingIPLookup func(ctx context.Context, ovnVPCName string) ([]domain.FloatingIP, error)

// UseFloatingIPs lets the provisioner look up floating IPs: a VPC's routes are written as one list, so a
// change of its subnets has to keep the routes of its floating IPs.
func (p *NetworkProvisioner) UseFloatingIPs(lookup FloatingIPLookup) {
	p.floatingIPs = lookup
}

// floatingIPGatewayName names the gateway a VPC's floating IPs use in the node egress mode. It is a hash
// because kube-ovn puts the name in a pod label, which takes 63 characters.
func floatingIPGatewayName(ovnVPCName string) string {
	sum := sha256.Sum256([]byte(ovnVPCName))
	return "fjord-fipgw-" + hex.EncodeToString(sum[:6])
}

// floatingIPGatewayLanIP is that gateway's address in the anchor subnet: the host before the egress gateway.
func floatingIPGatewayLanIP(anchor domain.Subnet) (string, error) {
	egress, err := natGatewayLanIP(anchor)
	if err != nil {
		return "", err
	}
	addr, err := netip.ParseAddr(egress)
	if err != nil {
		return "", err
	}
	if addr = addr.Prev(); addr.String() == anchor.Gateway {
		addr = addr.Prev()
	}
	return addr.String(), nil
}

func kubeOVNReference(kind, name string) map[string]any {
	return map[string]any{"apiVersion": "kubeovn.io/v1", "kind": kind, "metadata": map[string]any{"name": name}}
}

// BuildFloatingIPResources builds an attachment's EIP on a NAT gateway and the 1:1 NAT rule to its target.
func BuildFloatingIPResources(gateway, externalNetwork string, f domain.FloatingIP) (eip, rule map[string]any) {
	metadata := func() map[string]any {
		return map[string]any{
			"name":   f.Target.OVNName,
			"labels": map[string]any{"app.kubernetes.io/managed-by": "fjord", "fjord-cloud.io/project": f.ProjectID},
		}
	}
	eip = map[string]any{
		"apiVersion": "kubeovn.io/v1", "kind": "IptablesEIP", "metadata": metadata(),
		"spec": map[string]any{"natGwDp": gateway, "externalSubnet": externalNetwork, "v4ip": f.Address},
	}
	rule = map[string]any{
		"apiVersion": "kubeovn.io/v1", "kind": "IptablesFIPRule", "metadata": metadata(),
		"spec": map[string]any{"eip": f.Target.OVNName, "internalIp": f.Target.PrivateIP},
	}
	return eip, rule
}

// AttachFloatingIP routes a floating IP to its target. In the node egress mode the VPC's first one also makes
// the gateway; until that runs, its target has no way out.
func (p *NetworkProvisioner) AttachFloatingIP(ctx context.Context, ovnVPCName string, f domain.FloatingIP, publicSubnets []domain.Subnet) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	anchor, ok := domain.NATGatewayAnchor(publicSubnets)
	if !ok {
		return errors.New("the vpc has no public subnet")
	}
	gateway := vpcNatGatewayName(ovnVPCName)
	if p.nodeEgress != nil {
		gateway = floatingIPGatewayName(ovnVPCName)
		resource, err := BuildNATGatewayResource(p.namespace, ovnVPCName, p.externalNetwork, anchor)
		if err != nil {
			return err
		}
		lanIP, err := floatingIPGatewayLanIP(anchor)
		if err != nil {
			return err
		}
		resource["metadata"].(map[string]any)["name"] = gateway
		resource["spec"].(map[string]any)["lanIp"] = lanIP
		// A subnet from before floating IPs does not keep the gateway's address from VMs yet.
		// It may have more reserved addresses than this version knows: a newer one that was rolled back
		// reserves its own, which must stay out of VMs' reach.
		reserved, err := p.lookUpReservedIPs(ctx, anchor)
		if err != nil {
			return err
		}
		egressIP, err := natGatewayLanIP(anchor)
		if err != nil {
			return err
		}
		if err := p.applier.ReserveSubnetIPs(ctx, anchor.OVNSubnetName, append(reserved, egressIP, lanIP)); err != nil {
			return fmt.Errorf("reserve gateway address: %w", err)
		}
		if err := p.applier.Ensure(ctx, resource); err != nil {
			return fmt.Errorf("create gateway: %w", err)
		}
	}
	eip, rule := BuildFloatingIPResources(gateway, p.externalNetwork, f)
	if err := p.ensureAll(ctx, eip, rule); err != nil {
		return err
	}
	if p.nodeEgress == nil { // the subnet's own route already leads to the shared gateway
		return nil
	}
	return p.patchEgressRoutes(ctx, ovnVPCName, publicSubnets)
}

// ensureAll makes an attachment's EIP and rule. Their names come from the address, which the database gives to one
// target at a time, so one that differs is left from an earlier attachment: kube-ovn can make an EIP again that was
// deleted right after it was made. It is deleted first.
func (p *NetworkProvisioner) ensureAll(ctx context.Context, resources ...map[string]any) error {
	for _, resource := range resources {
		err := p.ensureFloatingIP(ctx, resource)
		if errors.Is(err, errLeftover) {
			if err := p.applier.DeleteAndWait(ctx, resource, eipSettleTime); err != nil {
				return fmt.Errorf("delete the earlier %v: %w", resource["kind"], err)
			}
			err = p.ensureFloatingIP(ctx, resource)
		}
		if err != nil {
			return fmt.Errorf("create %v: %w", resource["kind"], err)
		}
	}
	return nil
}

func (p *NetworkProvisioner) ensureFloatingIP(ctx context.Context, resource map[string]any) error {
	p.leftovers.Lock()
	defer p.leftovers.Unlock()
	return p.applier.Ensure(ctx, resource)
}

// eipSettleTime is how long to wait for kube-ovn to finish setting up an EIP before deleting it. One deleted
// in the middle can leave the address on the gateway, or be made again. An EIP whose gateway never came up has
// nothing to wait for, so the wait ends.
const eipSettleTime = 8 * time.Second

// DetachFloatingIP removes an attachment from the cluster and returns once its NAT rule is gone: until then
// the floating IP still leads to the target's address. The database keeps the attachment until this succeeds,
// so a failure can be retried. In the node egress mode the gateway goes with the VPC's last one.
func (p *NetworkProvisioner) DetachFloatingIP(ctx context.Context, ovnVPCName string, f domain.FloatingIP, publicSubnets []domain.Subnet) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if err := p.applier.DeleteAndWait(ctx, kubeOVNReference("IptablesFIPRule", f.Target.OVNName), 0); err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}
	if err := p.applier.DeleteAndWait(ctx, kubeOVNReference("IptablesEIP", f.Target.OVNName), eipSettleTime); err != nil {
		return fmt.Errorf("delete eip: %w", err)
	}
	if p.nodeEgress == nil {
		return nil
	}
	remaining, err := p.lookUpFloatingIPs(ctx, ovnVPCName)
	if err != nil {
		return err
	}
	remaining = slices.DeleteFunc(remaining, func(other domain.FloatingIP) bool { return other.ID == f.ID })
	// A Vpc that is already gone has no routes left to clear.
	if err := p.patchEgressRoutesFor(ctx, ovnVPCName, publicSubnets, remaining); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("remove route: %w", err)
	}
	if len(remaining) > 0 {
		return nil
	}
	return p.applier.Delete(ctx, kubeOVNReference("VpcNatGateway", floatingIPGatewayName(ovnVPCName)))
}

func (p *NetworkProvisioner) lookUpFloatingIPs(ctx context.Context, ovnVPCName string) ([]domain.FloatingIP, error) {
	if p.floatingIPs == nil {
		return nil, nil
	}
	return p.floatingIPs(ctx, ovnVPCName)
}

// addFloatingIPRoutes adds a reroute to the floating IP gateway for each target to a VPC's egress route patch.
func addFloatingIPRoutes(patch map[string]any, anchor domain.Subnet, attached []domain.FloatingIP) error {
	if len(attached) == 0 {
		return nil
	}
	lanIP, err := floatingIPGatewayLanIP(anchor)
	if err != nil {
		return err
	}
	spec := patch["spec"].(map[string]any)
	policies, _ := spec["policyRoutes"].([]any)
	for _, f := range attached {
		policies = append(policies, map[string]any{
			"priority":  floatingIPPolicyPriority,
			"match":     "ip4.src == " + f.Target.PrivateIP,
			"action":    "reroute",
			"nextHopIP": lanIP,
		})
	}
	spec["policyRoutes"] = policies
	return nil
}

// FloatingIPNetworks lists every VPC with attached floating IPs, from the database.
type FloatingIPNetworks func(ctx context.Context) ([]domain.FloatingIPNetwork, error)

// SyncFloatingIPs writes every attachment list returns to the cluster and deletes those it does not return.
// It goes on after a failure and returns all of them. It is for startup: it must not run beside a detach,
// whose rule it could make again.
func (p *NetworkProvisioner) SyncFloatingIPs(ctx context.Context, list FloatingIPNetworks) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	networks, err := list(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range networks {
		for _, f := range n.FloatingIPs {
			if err := p.AttachFloatingIP(ctx, n.Network.OVNVPCName, f, n.PublicSubnets); err != nil {
				errs = append(errs, fmt.Errorf("attach %s: %w", f.Target.OVNName, err))
			}
		}
	}
	return errors.Join(append(errs, p.DeleteLeftoverFloatingIPs(ctx, list))...)
}

// DeleteLeftoverFloatingIPs deletes the attachments in the cluster that list does not return, such as an EIP
// kube-ovn made again after it was deleted. It may run at any time: an attachment is in the database for as
// long as it is in the cluster.
func (p *NetworkProvisioner) DeleteLeftoverFloatingIPs(ctx context.Context, list FloatingIPNetworks) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	p.leftovers.Lock()
	defer p.leftovers.Unlock()
	existing, err := p.applier.ListFloatingIPs(ctx)
	if err != nil || len(existing) == 0 {
		return err
	}
	networks, err := list(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, n := range networks {
		for _, f := range n.FloatingIPs {
			known[f.Target.OVNName] = true
		}
	}
	var errs []error
	for _, name := range existing {
		if known[name] {
			continue
		}
		log.Printf("deleting leftover floating ip %s", name)
		for _, kind := range []string{"IptablesFIPRule", "IptablesEIP"} {
			if err := p.applier.Delete(ctx, kubeOVNReference(kind, name)); err != nil {
				errs = append(errs, fmt.Errorf("delete %s %s: %w", kind, name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// ReadyFloatingIPs returns the cluster names of the attachments whose NAT rule is in place.
func (r *StatusReader) ReadyFloatingIPs(ctx context.Context) (map[string]bool, error) {
	if r == nil || r.client == nil {
		return nil, nil
	}
	list, err := r.client.Resource(ovnIptablesFIPRules).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	ready := map[string]bool{}
	for i := range list.Items {
		if ok, _, _ := unstructured.NestedBool(list.Items[i].Object, "status", "ready"); ok {
			ready[list.Items[i].GetName()] = true
		}
	}
	return ready, nil
}
