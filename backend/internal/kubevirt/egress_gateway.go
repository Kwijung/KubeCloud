package kubevirt

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// Egress modes: how public subnets of a VPC get out.
const (
	// EgressEIP SNATs public subnets to EIPs on a kube-ovn VPC NAT gateway attached to the external network.
	EgressEIP = "eip"
	// EgressNode sends public subnets through a gateway pod that masquerades them to its pod address, which the
	// cluster CNI masquerades to the node address on the way out. It needs no external network or EIPs.
	EgressNode = "node"
)

// egressGatewayScript sets up the node egress gateway pod: net1 is the pod's interface on the VPC's anchor
// subnet, eth0 the cluster pod network. Only the public subnets (the anchor's on net1, the others routed back
// through the VPC router) are forwarded and masqueraded. The blocked ranges are refused with a reject, so guests
// fail fast instead of waiting, except DNS to the servers VPC VMs are given. Nothing in the VPC can reach the
// pod itself beyond a ping of its LAN address from a public subnet (the pod has no route back to the others).
// The rules are rebuilt on every start, with forwarding dropped before they are flushed.
const egressGatewayScript = `set -eu
sysctl -w net.ipv4.ip_forward=1 net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.default.rp_filter=0
iptables -P FORWARD DROP
iptables -F FORWARD
iptables -F INPUT
iptables -t nat -F POSTROUTING
iptables -A FORWARD -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
for cidr in $PUBLIC_CIDRS; do
  for dns in $DNS_SERVERS; do
    iptables -A FORWARD -i net1 -o eth0 -s "$cidr" -d "$dns" -p udp --dport 53 -j ACCEPT
    iptables -A FORWARD -i net1 -o eth0 -s "$cidr" -d "$dns" -p tcp --dport 53 -j ACCEPT
  done
done
for cidr in $BLOCKED_CIDRS; do
  iptables -A FORWARD -i net1 -d "$cidr" -j REJECT
done
for cidr in $ROUTED_CIDRS; do
  ip route replace "$cidr" via "$LAN_GATEWAY" dev net1
done
for cidr in $PUBLIC_CIDRS; do
  iptables -A FORWARD -i net1 -o eth0 -s "$cidr" -j ACCEPT
  iptables -t nat -A POSTROUTING -o eth0 -s "$cidr" -j MASQUERADE
  iptables -A INPUT -i net1 -s "$cidr" -d "$LAN_IP" -p icmp -j ACCEPT
done
iptables -A INPUT -i net1 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
iptables -A INPUT -i net1 -j DROP
echo "egress gateway ready: public $PUBLIC_CIDRS"
exec sleep infinity
`

func egressGatewayName(ovnVPCName string) string { return ovnVPCName + "-egress" }

// egressGatewayMAC is the gateway's fixed, locally administered MAC on net1. The VPC router keeps a learned
// MAC for the gateway's address for minutes (kube-ovn sets mac_binding_age_threshold to 300s), so a pod that
// came back with a new MAC would black-hole the VPC's outbound traffic until that binding aged out.
func egressGatewayMAC(ovnVPCName string) string { return fixedMAC(ovnVPCName) }

// fixedMAC derives a locally administered MAC from a cluster name.
func fixedMAC(name string) string {
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", sum[0], sum[1], sum[2], sum[3], sum[4])
}

func egressGatewayRef(namespace string, ovnVPCName string) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": egressGatewayName(ovnVPCName), "namespace": namespace},
	}
}

// BuildEgressGatewayResource builds the node egress gateway of a VPC for its current public subnets: one pod with a fixed LAN address on the
// anchor subnet (the address the VPC's egress policy routes point at). Recreate, not a rolling update, as two
// pods cannot hold the same address.
func BuildEgressGatewayResource(namespace string, image string, ovnVPCName string, anchor domain.Subnet, publicSubnets []domain.Subnet, blockedCIDRs []string, dnsServers []string) (map[string]any, error) {
	lanIP, err := natGatewayLanIP(anchor)
	if err != nil {
		return nil, err
	}
	// The anchor's own subnet is on net1; the other public subnets are reached back through the VPC router.
	public := make([]string, 0, len(publicSubnets))
	var routed []string
	for _, s := range publicSubnets {
		public = append(public, s.CIDR)
		if s.ID != anchor.ID {
			routed = append(routed, s.CIDR)
		}
	}
	sort.Strings(public)
	sort.Strings(routed)
	labels := map[string]any{
		"app.kubernetes.io/managed-by": "fjord",
		"app.kubernetes.io/component":  "egress-gateway",
		"fjord-cloud.io/network-id":    anchor.NetworkID,
	}
	env := func(name, value string) map[string]any { return map[string]any{"name": name, "value": value} }
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":      egressGatewayName(ovnVPCName),
			"namespace": namespace,
			"labels":    labels,
		},
		"spec": map[string]any{
			"replicas": int64(1),
			"strategy": map[string]any{"type": "Recreate"},
			"selector": map[string]any{"matchLabels": map[string]any{
				"app.kubernetes.io/component": "egress-gateway",
				"fjord-cloud.io/network-id":   anchor.NetworkID,
			}},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": labels,
					"annotations": map[string]any{
						"k8s.v1.cni.cncf.io/networks":                                 namespace + "/" + anchor.NADName,
						nadProvider(namespace, anchor) + ".kubernetes.io/ip_address":  lanIP,
						nadProvider(namespace, anchor) + ".kubernetes.io/mac_address": egressGatewayMAC(ovnVPCName),
					},
				},
				"spec": map[string]any{
					"terminationGracePeriodSeconds": int64(5),
					"automountServiceAccountToken":  false,
					"containers": []any{map[string]any{
						"name":            "gateway",
						"image":           image,
						"imagePullPolicy": "IfNotPresent",
						"command":         []any{"/bin/sh", "-c", egressGatewayScript},
						"env": []any{
							env("LAN_IP", lanIP),
							env("LAN_GATEWAY", anchor.Gateway),
							env("PUBLIC_CIDRS", strings.Join(public, " ")),
							env("ROUTED_CIDRS", strings.Join(routed, " ")),
							env("BLOCKED_CIDRS", strings.Join(blockedCIDRs, " ")),
							env("DNS_SERVERS", strings.Join(dnsServers, " ")),
						},
						"securityContext": map[string]any{"privileged": true},
						"resources": map[string]any{
							"requests": map[string]any{"cpu": "10m", "memory": "16Mi"},
							"limits":   map[string]any{"memory": "64Mi"},
						},
					}},
				},
			},
		},
	}, nil
}
