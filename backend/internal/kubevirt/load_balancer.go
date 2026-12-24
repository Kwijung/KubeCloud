package kubevirt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// ErrNoSubnetAddress is returned when a subnet has no free address for a load balancer or container.
var ErrNoSubnetAddress = errors.New("the subnet has no free address")

// loadBalancerIDLabel is on a load balancer's objects and pod.
const loadBalancerIDLabel = "fjord-cloud.io/load-balancer-id"

// UseLoadBalancers sets the HAProxy image and how to look up the private IPs that a subnet's load balancers and
// containers and the VPC's DNS server hold: a subnet's reserved addresses are written as one list, so every writer
// has to include them.
func (p *NetworkProvisioner) UseLoadBalancers(image string, ips func(ctx context.Context, subnetID string) ([]string, error)) {
	p.loadBalancerImage, p.reservedIPs = image, ips
}

// lookUpReservedIPs lists the addresses to reserve in a subnet for its load balancers, containers and DNS server.
func (p *NetworkProvisioner) lookUpReservedIPs(ctx context.Context, subnet domain.Subnet) ([]string, error) {
	if p.reservedIPs == nil {
		return nil, nil
	}
	ips, err := p.reservedIPs(ctx, subnet.ID)
	if err != nil {
		return nil, fmt.Errorf("list reserved addresses: %w", err)
	}
	return slices.Clone(ips), nil
}

// patchReservedIPs replaces the addresses kube-ovn does not hand out in a subnet: its gateways' and reserved.
func (p *NetworkProvisioner) patchReservedIPs(ctx context.Context, ovnVPCName string, subnet domain.Subnet, reserved []string) error {
	spec := BuildSubnetResource(p.namespace, ovnVPCName, subnet, reserved...)["spec"].(map[string]any)
	patch := kubeOVNReference("Subnet", subnet.OVNSubnetName)
	// Nothing to reserve gives a null, which removes the field.
	patch["spec"] = map[string]any{"excludeIps": spec["excludeIps"]}
	return p.applier.Patch(ctx, patch)
}

// ReserveSubnetIP keeps kube-ovn from handing out an address, next to all that the database has reserved. The
// caller holds the lock of the VPC.
func (p *NetworkProvisioner) ReserveSubnetIP(ctx context.Context, ovnVPCName string, subnet domain.Subnet, ip string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	reserved, err := p.lookUpReservedIPs(ctx, subnet)
	if err != nil {
		return err
	}
	if !slices.Contains(reserved, ip) {
		reserved = append(reserved, ip)
	}
	if err := p.patchReservedIPs(ctx, ovnVPCName, subnet, reserved); err != nil {
		return fmt.Errorf("reserve address: %w", err)
	}
	return nil
}

// ReleaseSubnetIP gives an address back, also when the database still has it. The caller holds the lock of the VPC.
func (p *NetworkProvisioner) ReleaseSubnetIP(ctx context.Context, ovnVPCName string, subnet domain.Subnet, ip string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	reserved, err := p.lookUpReservedIPs(ctx, subnet)
	if err != nil {
		return err
	}
	reserved = slices.DeleteFunc(reserved, func(held string) bool { return held == ip })
	// A subnet that is already gone reserves nothing.
	if err := p.patchReservedIPs(ctx, ovnVPCName, subnet, reserved); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("give back address: %w", err)
	}
	return nil
}

// PickSubnetIP picks the highest free address of a subnet, as kube-ovn hands them out from the lowest.
// The subnet's gateway and the addresses kept for the NAT and floating IP gateways are never picked.
func PickSubnetIP(subnet domain.Subnet, used map[string]bool) (string, error) {
	nat, err := natGatewayLanIP(subnet)
	if err != nil {
		return "", err
	}
	floating, err := floatingIPGatewayLanIP(subnet)
	if err != nil {
		return "", err
	}
	prefix, err := netip.ParsePrefix(subnet.CIDR)
	if err != nil {
		return "", err
	}
	prefix = prefix.Masked()
	for addr := lastAddr(prefix).Prev(); addr.Compare(prefix.Addr()) > 0; addr = addr.Prev() {
		if ip := addr.String(); ip != subnet.Gateway && ip != nat && ip != floating && !used[ip] {
			return ip, nil
		}
	}
	return "", ErrNoSubnetAddress
}

// ValidTargetAddress says whether a load balancer may send a target's traffic to address: only
// one of its own subnet that is not a load balancer's or a gateway's. The network does not give a VM any other;
// this keeps a mistake there from cutting off more than the target.
func ValidTargetAddress(target domain.LoadBalancerTarget, address string) bool {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	prefix, err := netip.ParsePrefix(target.Subnet.CIDR)
	if err != nil || !prefix.Contains(addr) {
		return false
	}
	return address != target.Subnet.Gateway && !slices.Contains(reservedGatewayIPs(target.Subnet), address) &&
		!slices.Contains(target.ReservedIPs, address)
}

func loadBalancerRef(apiVersion, kind, namespace string, lb domain.LoadBalancer) map[string]any {
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": lb.OVNName, "namespace": namespace},
	}
}

func loadBalancerLabels(lb domain.LoadBalancer) map[string]any {
	return map[string]any{
		"app.kubernetes.io/managed-by": "fjord",
		"app.kubernetes.io/component":  "load-balancer",
		"fjord-cloud.io/project":       lb.ProjectID,
		loadBalancerIDLabel:            lb.ID,
	}
}

func buildLoadBalancerConfigMap(namespace string, lb domain.LoadBalancer, config string) map[string]any {
	resource := loadBalancerRef("v1", "ConfigMap", namespace, lb)
	resource["metadata"].(map[string]any)["labels"] = loadBalancerLabels(lb)
	resource["data"] = map[string]any{"haproxy.cfg": config}
	return resource
}

// buildLoadBalancerDeployment builds a load balancer's pod: HAProxy with its only interface on the VPC subnet,
// so it has no way to the cluster even when it is broken into. Recreate, as two pods cannot hold the same
// address. It depends on nothing that can change later: a changed template would restart the pod and cut its
// connections.
func buildLoadBalancerDeployment(namespace, image string, lb domain.LoadBalancer, subnet domain.Subnet) map[string]any {
	prefix := nadProvider(namespace, subnet) + ".kubernetes.io/"
	annotations := securityGroupAnnotations(namespace, subnet, []domain.SecurityGroupRef{{OVNName: lb.OVNName}})["annotations"].(map[string]any)
	annotations["v1.multus-cni.io/default-network"] = namespace + "/" + subnet.NADName
	annotations[prefix+"ip_address"] = lb.PrivateIP
	annotations[prefix+"mac_address"] = fixedMAC(lb.OVNName)

	resource := loadBalancerRef("apps/v1", "Deployment", namespace, lb)
	resource["metadata"].(map[string]any)["labels"] = loadBalancerLabels(lb)
	resource["spec"] = map[string]any{
		"replicas": int64(1),
		"strategy": map[string]any{"type": "Recreate"},
		"selector": map[string]any{"matchLabels": map[string]any{loadBalancerIDLabel: lb.ID}},
		"template": map[string]any{
			"metadata": map[string]any{"labels": loadBalancerLabels(lb), "annotations": annotations},
			"spec": map[string]any{
				"terminationGracePeriodSeconds": int64(5),
				"automountServiceAccountToken":  false,
				// Lets HAProxy listen on ports below 1024 without root.
				"securityContext": map[string]any{
					"sysctls": []any{map[string]any{"name": "net.ipv4.ip_unprivileged_port_start", "value": "0"}},
				},
				"containers": []any{map[string]any{
					"name":            loadBalancerContainer,
					"image":           image,
					"imagePullPolicy": "IfNotPresent",
					"command":         []any{"/bin/sh", "-c", loadBalancerScript},
					// Not a network probe: the kubelet cannot reach the VPC.
					"readinessProbe": map[string]any{
						"exec":          map[string]any{"command": []any{"nc", "-z", "127.0.0.1", "9999"}},
						"periodSeconds": int64(2),
					},
					"securityContext": map[string]any{
						"runAsNonRoot":             true,
						"runAsUser":                int64(99),
						"allowPrivilegeEscalation": false,
						"capabilities":             map[string]any{"drop": []any{"ALL"}},
					},
					"resources": map[string]any{
						"requests": map[string]any{"cpu": "10m", "memory": "32Mi"},
						"limits":   map[string]any{"memory": "512Mi"},
					},
					"volumeMounts": []any{map[string]any{"name": "config", "mountPath": "/cfg"}},
				}},
				"volumes": []any{map[string]any{"name": "config", "configMap": map[string]any{"name": lb.OVNName}}},
			},
		},
	}
	return resource
}

// ApplyLoadBalancer writes a load balancer to the cluster, or updates it to its current listeners and targets.
// The running pod takes a changed config without a restart.
func (p *NetworkProvisioner) ApplyLoadBalancer(ctx context.Context, lb domain.LoadBalancer, subnet domain.Subnet, ovnVPCName string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if p.loadBalancerImage == "" {
		return errors.New("load balancers are not configured")
	}
	if addr, err := netip.ParseAddr(lb.PrivateIP); err != nil || !addr.Is4() {
		return fmt.Errorf("load balancer %s has invalid address %q", lb.ID, lb.PrivateIP)
	}
	if err := p.ReserveSubnetIP(ctx, ovnVPCName, subnet, lb.PrivateIP); err != nil {
		return err
	}
	if err := p.ApplySecurityGroup(ctx, lb.SecurityGroup()); err != nil {
		return fmt.Errorf("apply security group: %w", err)
	}
	config := BuildLoadBalancerConfig(lb)
	if err := p.applier.Apply(ctx, buildLoadBalancerConfigMap(p.namespace, lb, config)); err != nil {
		return fmt.Errorf("apply config: %w", err)
	}
	if err := p.applier.Apply(ctx, buildLoadBalancerDeployment(p.namespace, p.loadBalancerImage, lb, subnet)); err != nil {
		return fmt.Errorf("apply deployment: %w", err)
	}
	// The kubelet updates a mounted ConfigMap about once a minute, but at once when the pod changes.
	sum := sha256.Sum256([]byte(config))
	if err := p.applier.PatchPods(ctx, p.namespace, loadBalancerIDLabel+"="+lb.ID, map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{"fjord-cloud.io/config-hash": hex.EncodeToString(sum[:8])}},
	}); err != nil {
		return fmt.Errorf("announce config: %w", err)
	}
	return nil
}

// DeleteLoadBalancer removes a load balancer from the cluster. Its address is given back only once the pod is
// gone, and also when the database still has it. It can be repeated after a failure.
func (p *NetworkProvisioner) DeleteLoadBalancer(ctx context.Context, lb domain.LoadBalancer, subnet domain.Subnet, ovnVPCName string) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if err := p.applier.DeleteAndWait(ctx, loadBalancerRef("apps/v1", "Deployment", p.namespace, lb), 0); err != nil {
		return fmt.Errorf("delete deployment: %w", err)
	}
	if err := p.applier.Delete(ctx, loadBalancerRef("v1", "ConfigMap", p.namespace, lb)); err != nil {
		return fmt.Errorf("delete config: %w", err)
	}
	if err := p.applier.Delete(ctx, securityGroupReference(lb.OVNName)); err != nil {
		return fmt.Errorf("delete security group: %w", err)
	}
	return p.ReleaseSubnetIP(ctx, ovnVPCName, subnet, lb.PrivateIP)
}
