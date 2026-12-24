package domain

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// FloatingIPTargetLoadBalancer is the target type of a floating IP attached to a load balancer.
const FloatingIPTargetLoadBalancer = "load_balancer"

// LoadBalancerDeleting is the status of a load balancer whose deletion was requested and has not finished. It
// cannot be changed any more.
const LoadBalancerDeleting = "Deleting"

const (
	AlgorithmRoundRobin       = "round_robin"
	AlgorithmLeastConnections = "least_connections"
	AlgorithmSourceIP         = "source_ip"
)

const (
	MaxLoadBalancerListeners = 10
	MaxListenerTargets       = 50
	MaxListenerCIDRs         = 20
)

// ErrInvalidListeners is returned for a malformed listener list; the wrapping error says what is wrong.
var ErrInvalidListeners = errors.New("invalid load balancer listeners")

// LoadBalancer spreads TCP connections to its listener ports over VMs and
// containers of its VPC. It lives on one subnet and
// keeps its private IP until it is deleted.
type LoadBalancer struct {
	ID          string                 `json:"id"`
	ProjectID   string                 `json:"projectId"`
	NetworkID   string                 `json:"networkId"`
	NetworkName string                 `json:"networkName"`
	SubnetID    string                 `json:"subnetId"`
	SubnetName  string                 `json:"subnetName"`
	Name        string                 `json:"name"`
	PrivateIP   string                 `json:"privateIp"`
	Status      string                 `json:"status"` // Provisioning | Ready | Deleting
	Listeners   []LoadBalancerListener `json:"listeners"`
	// FloatingIP is nil when none is attached.
	FloatingIP *FloatingIPRef `json:"floatingIp"`
	CreatedAt  time.Time      `json:"createdAt"`
	// OVNName names the load balancer's security group and pod in the cluster.
	OVNName string `json:"-"`
}

type LoadBalancerListener struct {
	Port         int                  `json:"port"`
	TargetPort   int                  `json:"targetPort"`
	Algorithm    string               `json:"algorithm"`
	AllowedCIDRs []string             `json:"allowedCidrs"`
	Targets      []LoadBalancerTarget `json:"targets"`
}

// LoadBalancerTarget is a VM or a container; the other one's ID and name are empty.
type LoadBalancerTarget struct {
	VMID          string `json:"vmId"`
	VMName        string `json:"vmName"`
	ContainerID   string `json:"containerId"`
	ContainerName string `json:"containerName"`
	// PrivateIP is empty while the VM is off or its address cannot be read.
	PrivateIP string `json:"privateIp"`
	Status    string `json:"status"` // healthy | unhealthy | unknown
	// BlockedBySecurityGroup is set when the VM's groups refuse the load balancer's connections to the target port.
	BlockedBySecurityGroup bool `json:"blockedBySecurityGroup"`
	// Subnet is the VM's, and ReservedIPs are the addresses load balancers hold in it. The address reported for
	// the VM is checked against them.
	Subnet      Subnet   `json:"-"`
	ReservedIPs []string `json:"-"`
}

// ID is that of the VM or container.
func (t LoadBalancerTarget) ID() string {
	if t.ContainerID != "" {
		return t.ContainerID
	}
	return t.VMID
}

// LoadBalancerListenerInput is a listener as a caller gives it, with its targets as VM and container IDs.
type LoadBalancerListenerInput struct {
	Port         int      `json:"port"`
	TargetPort   int      `json:"targetPort"`
	Algorithm    string   `json:"algorithm"`
	AllowedCIDRs []string `json:"allowedCidrs"`
	VMIDs        []string `json:"vmIds"`
	ContainerIDs []string `json:"containerIds"`
}

// NormalizeListeners validates listeners and fills their defaults: round robin, any source address, host bits
// of CIDRs cleared, repeated targets dropped. It returns a new list.
func NormalizeListeners(in []LoadBalancerListenerInput) ([]LoadBalancerListenerInput, error) {
	invalid := func(format string, args ...any) ([]LoadBalancerListenerInput, error) {
		return nil, fmt.Errorf("%w: %s", ErrInvalidListeners, fmt.Sprintf(format, args...))
	}
	if len(in) < 1 || len(in) > MaxLoadBalancerListeners {
		return invalid("a load balancer needs 1 to %d listeners", MaxLoadBalancerListeners)
	}
	out := make([]LoadBalancerListenerInput, 0, len(in))
	ports := map[int]bool{}
	for _, l := range in {
		if l.Port < 1 || l.Port > 65535 || l.TargetPort < 1 || l.TargetPort > 65535 {
			return invalid("ports must be between 1 and 65535")
		}
		if ports[l.Port] {
			return invalid("port %d is used by two listeners", l.Port)
		}
		ports[l.Port] = true
		switch l.Algorithm {
		case "":
			l.Algorithm = AlgorithmRoundRobin
		case AlgorithmRoundRobin, AlgorithmLeastConnections, AlgorithmSourceIP:
		default:
			return invalid("algorithm must be %s, %s or %s", AlgorithmRoundRobin, AlgorithmLeastConnections, AlgorithmSourceIP)
		}
		cidrs := []string{}
		seen := map[string]bool{}
		for _, c := range l.AllowedCIDRs {
			// A bare address means that one host, as in security group rules.
			c = strings.TrimSpace(c)
			if addr, err := netip.ParseAddr(c); err == nil && addr.Is4() {
				c += "/32"
			}
			prefix, err := netip.ParsePrefix(c)
			if err != nil || !prefix.Addr().Is4() {
				return invalid("allowedCidrs must be ipv4 cidrs")
			}
			if masked := prefix.Masked().String(); !seen[masked] {
				seen[masked] = true
				cidrs = append(cidrs, masked)
			}
		}
		if len(cidrs) > MaxListenerCIDRs {
			return invalid("a listener takes at most %d allowedCidrs", MaxListenerCIDRs)
		}
		if len(cidrs) == 0 {
			cidrs = []string{"0.0.0.0/0"}
		}
		l.AllowedCIDRs = cidrs
		if slices.Contains(l.VMIDs, "") || slices.Contains(l.ContainerIDs, "") {
			return invalid("vmIds and containerIds must not hold an empty id")
		}
		l.VMIDs, l.ContainerIDs = withoutRepeats(l.VMIDs), withoutRepeats(l.ContainerIDs)
		if len(l.VMIDs)+len(l.ContainerIDs) > MaxListenerTargets {
			return invalid("a listener takes at most %d targets", MaxListenerTargets)
		}
		out = append(out, l)
	}
	return out, nil
}

// withoutRepeats returns ids in their order, each once.
func withoutRepeats(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// SecurityGroup is the group that guards the load balancer: its listener ports from their allowed CIDRs in,
// everything out. While the load balancer is being deleted it has no rules, which stops all of its traffic: its
// pod may run on where the cluster cannot reach it, and its targets' addresses may go to other VMs.
func (lb LoadBalancer) SecurityGroup() SecurityGroupDetail {
	all := "0.0.0.0/0"
	g := SecurityGroupDetail{
		SecurityGroup: SecurityGroup{
			ID: lb.ID, ProjectID: lb.ProjectID, NetworkID: lb.NetworkID, NetworkName: lb.NetworkName,
			Name: lb.Name, OVNName: lb.OVNName, CreatedAt: lb.CreatedAt, OfLoadBalancer: true,
		},
		Rules: []SecurityGroupRule{},
	}
	if lb.Status == LoadBalancerDeleting {
		return g
	}
	for _, l := range lb.Listeners {
		for _, cidr := range l.AllowedCIDRs {
			g.Rules = append(g.Rules, SecurityGroupRule{Direction: "inbound", Protocol: "tcp", PortMin: &l.Port, PortMax: &l.Port, RemoteCIDR: &cidr})
			g.InboundRuleCount++
		}
	}
	g.Rules = append(g.Rules, SecurityGroupRule{Direction: "outbound", Protocol: "all", RemoteCIDR: &all})
	g.OutboundRuleCount = 1
	return g
}

// InboundAllowed reports whether a VM or container with these groups takes a TCP connection from source to port. A VM
// without groups is open. Rules that name a peer group are not counted: they match by the peer's VMs, which
// a load balancer is not.
func InboundAllowed(groups []SecurityGroupDetail, source netip.Addr, port int) bool {
	if len(groups) == 0 {
		return true
	}
	for _, g := range groups {
		for _, r := range g.Rules {
			if r.Direction != "inbound" || r.RemoteCIDR == nil {
				continue
			}
			switch r.Protocol {
			case "all":
			case "tcp":
				if port < *r.PortMin || port > *r.PortMax {
					continue
				}
			default:
				continue
			}
			if prefix, err := netip.ParsePrefix(*r.RemoteCIDR); err == nil && prefix.Contains(source) {
				return true
			}
		}
	}
	return false
}
