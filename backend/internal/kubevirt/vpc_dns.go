package kubevirt

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// vpcDNSPolicyPriority sends queries to the VPC's DNS server before any egress route could take them out of the
// VPC. It stays below kube-ovn's 31000, which keeps traffic between subnets in the VPC router.
const vpcDNSPolicyPriority = 30500

const vpcDNSLabel = "fjord-cloud.io/dns-network-id"

// vpcDNSNetworkScript runs once before the DNS server. DNS_ADDRESS, which guests ask, is on the pod's loopback;
// the VPC router sends it here. Answers go back through the VPC router, and nothing else goes into the VPC, not
// even to net1's own subnet: a VPC may use the same range as the cluster or the upstream servers. From the VPC only DNS and ping of that
// address get in, and nothing passes through.
const vpcDNSNetworkScript = `set -eu
sysctl -w net.ipv4.ip_forward=0 net.ipv4.conf.net1.rp_filter=0
sysctl -w net.ipv6.conf.net1.disable_ipv6=1 || true
iptables -P FORWARD DROP
iptables -F INPUT
for proto in udp tcp; do
  iptables -A INPUT -i net1 -d "$DNS_ADDRESS" -p "$proto" --dport 53 -j ACCEPT
done
iptables -A INPUT -i net1 -d "$DNS_ADDRESS" -p icmp -j ACCEPT
iptables -A INPUT -i net1 -j DROP
ip addr replace "$DNS_ADDRESS/32" dev lo
ip route replace default via "$LAN_GATEWAY" dev net1 onlink table 100
ip route flush dev net1 table main
ip rule del from "$DNS_ADDRESS" lookup 100 2>/dev/null || true
ip rule add from "$DNS_ADDRESS" lookup 100
`

// vpcDNS is how DNS servers are made; see UseVPCDNS.
type vpcDNS struct {
	image, networkImage string
	address             string
	upstream            []string
}

// UseVPCDNS sets how VPCs get a DNS server: image is CoreDNS and networkImage has sh, ip, sysctl and iptables.
// Guests ask address, in every VPC. Names outside the VPC go to upstream, or without any to the nodes' own
// servers. An empty image turns making and changing servers off.
func (p *NetworkProvisioner) UseVPCDNS(image, networkImage, address string, upstream []string) {
	p.dns = &vpcDNS{image: image, networkImage: networkImage, address: address, upstream: slices.Clone(upstream)}
}

// UseVPCDNSLookup sets how to look up the private IP of a VPC's DNS server by the VPC's cluster name: a VPC's
// routes are written as one list, so every writer has to include the server's.
func (p *NetworkProvisioner) UseVPCDNSLookup(lookup func(ctx context.Context, ovnVPCName string) (string, error)) {
	p.dnsLookup = lookup
}

func (p *NetworkProvisioner) lookUpVPCDNS(ctx context.Context, ovnVPCName string) (string, error) {
	if p.dnsLookup == nil || p.dns == nil {
		return "", nil
	}
	ip, err := p.dnsLookup(ctx, ovnVPCName)
	if err != nil {
		return "", fmt.Errorf("look up dns server: %w", err)
	}
	return ip, nil
}

// addDNSRoute adds the route to the DNS server at ip to a VPC's route patch.
func (p *NetworkProvisioner) addDNSRoute(patch map[string]any, ip string) {
	spec := patch["spec"].(map[string]any)
	policies, _ := spec["policyRoutes"].([]any)
	spec["policyRoutes"] = append(policies, map[string]any{
		"priority":  vpcDNSPolicyPriority,
		"match":     "ip4.dst == " + p.dns.address,
		"action":    "reroute",
		"nextHopIP": ip,
	})
}

func vpcDNSName(ovnVPCName string) string { return ovnVPCName + "-dns" }

// VPCDNSData is what a VPC's DNS server reads. Equal records give equal data, in any order.
func VPCDNSData(address string, upstream []string, records []domain.DNSRecord) map[string]string {
	records = slices.Clone(records)
	slices.SortFunc(records, func(a, b domain.DNSRecord) int {
		return strings.Compare(a.Name+" "+a.Address, b.Name+" "+b.Address)
	})
	var names, hosts strings.Builder
	for _, r := range records {
		fmt.Fprintf(&names, "%s IN A %s\n", r.Name, r.Address)
		fmt.Fprintf(&hosts, "%s %s.%s\n", r.Address, r.Name, domain.VPCDomain)
	}
	// The server loads a zone again only when its serial differs.
	sum := sha256.Sum256([]byte(names.String()))
	zone := fmt.Sprintf("$ORIGIN %s.\n$TTL 5\n@ IN SOA @ hostmaster %d 3600 600 86400 5\n@ IN NS @\n@ IN A %s\n%s",
		domain.VPCDomain, binary.BigEndian.Uint32(sum[:4]), address, names.String())
	forward := "/etc/resolv.conf"
	if len(upstream) > 0 {
		forward = strings.Join(upstream, " ")
	}
	corefile := fmt.Sprintf(`%[1]s:53 {
  bind %[2]s
  file /cfg/zone %[1]s {
    reload 2s
  }
  errors
}
.:53 {
  bind %[2]s
  hosts /cfg/hosts %[1]s in-addr.arpa {
    ttl 5
    reload 2s
    fallthrough
  }
  forward . %[3]s {
    max_concurrent 1000
  }
  cache 30
  errors
  ready
}
`, domain.VPCDomain, address, forward)
	return map[string]string{"Corefile": corefile, "zone": zone, "hosts": hosts.String()}
}

func vpcDNSRef(apiVersion, kind, namespace, ovnVPCName string) map[string]any {
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": vpcDNSName(ovnVPCName), "namespace": namespace},
	}
}

func vpcDNSLabels(d domain.VPCDNS) map[string]any {
	return map[string]any{
		"app.kubernetes.io/managed-by": "fjord",
		"app.kubernetes.io/component":  "vpc-dns",
		"fjord-cloud.io/project":       d.Network.ProjectID,
		vpcDNSLabel:                    d.Network.ID,
	}
}

// buildVPCDNSDeployment builds a VPC's DNS server: net1 is its interface on the VPC, eth0 the cluster pod
// network, over which it asks the upstream servers. Recreate, as two pods cannot hold the same address.
// The server only reads its Corefile when it starts, so another corefile makes another pod.
func buildVPCDNSDeployment(namespace string, c vpcDNS, d domain.VPCDNS, corefile string) map[string]any {
	corefileHash := sha256.Sum256([]byte(corefile))
	name := vpcDNSName(d.Network.OVNVPCName)
	prefix := nadProvider(namespace, d.Subnet) + ".kubernetes.io/"
	resource := vpcDNSRef("apps/v1", "Deployment", namespace, d.Network.OVNVPCName)
	resource["metadata"].(map[string]any)["labels"] = vpcDNSLabels(d)
	resource["spec"] = map[string]any{
		"replicas": int64(1),
		"strategy": map[string]any{"type": "Recreate"},
		"selector": map[string]any{"matchLabels": map[string]any{vpcDNSLabel: d.Network.ID}},
		"template": map[string]any{
			"metadata": map[string]any{
				"labels": vpcDNSLabels(d),
				"annotations": map[string]any{
					"k8s.v1.cni.cncf.io/networks":  namespace + "/" + d.Subnet.NADName,
					prefix + "ip_address":          d.PrivateIP,
					prefix + "mac_address":         fixedMAC(name),
					"fjord-cloud.io/corefile-hash": hex.EncodeToString(corefileHash[:8]),
				},
			},
			"spec": map[string]any{
				"terminationGracePeriodSeconds": int64(5),
				"automountServiceAccountToken":  false,
				// The node's servers, not the cluster's: guests must not look up cluster names.
				"dnsPolicy": "Default",
				"initContainers": []any{map[string]any{
					"name":            "network",
					"image":           c.networkImage,
					"imagePullPolicy": "IfNotPresent",
					"command":         []any{"/bin/sh", "-c", vpcDNSNetworkScript},
					"env": []any{
						map[string]any{"name": "DNS_ADDRESS", "value": c.address},
						map[string]any{"name": "LAN_GATEWAY", "value": d.Subnet.Gateway},
					},
					"securityContext": map[string]any{"privileged": true},
				}},
				"containers": []any{map[string]any{
					"name":            "dns",
					"image":           c.image,
					"imagePullPolicy": "IfNotPresent",
					"args":            []any{"-conf", "/cfg/Corefile"},
					"readinessProbe": map[string]any{
						"httpGet":       map[string]any{"path": "/ready", "port": int64(8181)},
						"periodSeconds": int64(2),
					},
					"securityContext": map[string]any{
						"allowPrivilegeEscalation": false,
						"readOnlyRootFilesystem":   true,
						"capabilities":             map[string]any{"drop": []any{"ALL"}, "add": []any{"NET_BIND_SERVICE"}},
					},
					"resources": map[string]any{
						"requests": map[string]any{"cpu": "10m", "memory": "32Mi"},
						"limits":   map[string]any{"memory": "128Mi"},
					},
					"volumeMounts": []any{map[string]any{"name": "config", "mountPath": "/cfg"}},
				}},
				"volumes": []any{map[string]any{"name": "config", "configMap": map[string]any{"name": name}}},
			},
		},
	}
	return resource
}

// ApplyVPCDNS writes a VPC's DNS server to the cluster, or updates it to records. A running server takes
// changed records without a restart. The database must have the server already.
func (p *NetworkProvisioner) ApplyVPCDNS(ctx context.Context, d domain.VPCDNS, records []domain.DNSRecord) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if p.dns == nil || p.dns.image == "" {
		return errors.New("vpc dns is not configured")
	}
	reserved, err := p.lookUpReservedIPs(ctx, d.Subnet)
	if err != nil {
		return err
	}
	if !slices.Contains(reserved, d.PrivateIP) {
		reserved = append(reserved, d.PrivateIP)
	}
	if err := p.patchReservedIPs(ctx, d.Network.OVNVPCName, d.Subnet, reserved); err != nil {
		return fmt.Errorf("reserve address: %w", err)
	}
	config := vpcDNSRef("v1", "ConfigMap", p.namespace, d.Network.OVNVPCName)
	config["metadata"].(map[string]any)["labels"] = vpcDNSLabels(d)
	data, hash := map[string]any{}, sha256.New()
	content := VPCDNSData(p.dns.address, p.dns.upstream, records)
	for name, content := range content {
		data[name] = content
	}
	for _, name := range []string{"Corefile", "zone", "hosts"} {
		fmt.Fprintln(hash, data[name])
	}
	config["data"] = data
	if err := p.applier.Apply(ctx, config); err != nil {
		return fmt.Errorf("apply config: %w", err)
	}
	if err := p.applier.Apply(ctx, buildVPCDNSDeployment(p.namespace, *p.dns, d, content["Corefile"])); err != nil {
		return fmt.Errorf("apply deployment: %w", err)
	}
	if err := p.patchEgressRoutes(ctx, d.Network.OVNVPCName, d.PublicSubnets); err != nil {
		return fmt.Errorf("route: %w", err)
	}
	// The kubelet updates a mounted ConfigMap about once a minute, but at once when the pod changes.
	if err := p.applier.PatchPods(ctx, p.namespace, vpcDNSLabel+"="+d.Network.ID, map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{"fjord-cloud.io/config-hash": hex.EncodeToString(hash.Sum(nil)[:8])}},
	}); err != nil {
		return fmt.Errorf("announce config: %w", err)
	}
	return nil
}

// DeleteVPCDNS removes a VPC's DNS server from the cluster and returns once its pod is gone. Its address stays
// reserved and routed until ReleaseVPCDNS.
func (p *NetworkProvisioner) DeleteVPCDNS(ctx context.Context, d domain.VPCDNS) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if err := p.applier.DeleteAndWait(ctx, vpcDNSRef("apps/v1", "Deployment", p.namespace, d.Network.OVNVPCName), 0); err != nil {
		return fmt.Errorf("delete deployment: %w", err)
	}
	if err := p.applier.Delete(ctx, vpcDNSRef("v1", "ConfigMap", p.namespace, d.Network.OVNVPCName)); err != nil {
		return fmt.Errorf("delete config: %w", err)
	}
	return nil
}

// ReleaseVPCDNS takes away the route to a deleted DNS server and gives back its address. The database still has
// the server, so a failure can be tried again.
func (p *NetworkProvisioner) ReleaseVPCDNS(ctx context.Context, d domain.VPCDNS) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	// A VPC or subnet that is already gone has neither.
	attached, err := p.routedFloatingIPs(ctx, d.Network.OVNVPCName, d.PublicSubnets)
	if err != nil {
		return err
	}
	if err := p.patchRoutes(ctx, d.Network.OVNVPCName, d.PublicSubnets, attached, ""); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("remove route: %w", err)
	}
	reserved, err := p.lookUpReservedIPs(ctx, d.Subnet)
	if err != nil {
		return err
	}
	reserved = slices.DeleteFunc(slices.Clone(reserved), func(ip string) bool { return ip == d.PrivateIP })
	if err := p.patchReservedIPs(ctx, d.Network.OVNVPCName, d.Subnet, reserved); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("give back address: %w", err)
	}
	return nil
}

// SetVPCDNSAddress sets the address VMs ask when their VPC has a DNS server.
func (p *Provisioner) SetVPCDNSAddress(address string) { p.vpcDNSAddress = address }

// SetVirtualMachineDNS makes a VM ask its VPC's DNS server from its next start on, or the servers of
// SetSubnetDNSServers again. It writes nothing when the VM already does.
func (p *Provisioner) SetVirtualMachineDNS(ctx context.Context, vm domain.VirtualMachine, vpcDNS bool) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	return p.applier.MutateVirtualMachine(ctx, p.namespace, vm.ID, func(resource map[string]any) bool {
		spec := resource["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		policy, config := spec["dnsPolicy"], spec["dnsConfig"]
		delete(spec, "dnsPolicy")
		delete(spec, "dnsConfig")
		p.applySubnetDNS(resource, vpcDNS)
		return !reflect.DeepEqual(policy, spec["dnsPolicy"]) || !reflect.DeepEqual(config, spec["dnsConfig"])
	})
}

// applySubnetDNS sets the DNS servers of a VM on a subnet.
func (p *Provisioner) applySubnetDNS(vm map[string]any, vpcDNS bool) {
	if vpcDNS {
		applyDNSServers(vm, []string{p.vpcDNSAddress}, domain.VPCDomain)
	} else if len(p.subnetDNSServers) > 0 {
		applyDNSServers(vm, p.subnetDNSServers)
	}
}
