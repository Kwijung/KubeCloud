package kubevirt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// kubernetesLinkNetworkScript runs once before the proxy. The pod has eth0 on the cluster pod network, where the
// control plane is, and net1 in the VPC. From the VPC only the API, the workers' tunnel and ping get in. The pod
// answers into the VPC but cannot open a connection there, and nothing passes through.
const kubernetesLinkNetworkScript = `set -eu
sysctl -w net.ipv4.ip_forward=0 net.ipv4.conf.net1.rp_filter=0
sysctl -w net.ipv6.conf.net1.disable_ipv6=1 || true
iptables -P FORWARD DROP
iptables -F INPUT
iptables -A INPUT -i net1 -d "$API_ADDRESS" -p tcp -m multiport --dports "$PORTS" -j ACCEPT
iptables -A INPUT -i net1 -d "$API_ADDRESS" -p icmp -j ACCEPT
iptables -A INPUT -i net1 -j DROP
ip route replace "$SUBNET" dev net1 table 100
ip route replace default via "$LAN_GATEWAY" dev net1 onlink table 100
ip route flush dev net1 table main
ip rule del from "$API_ADDRESS" lookup 100 2>/dev/null || true
ip rule add from "$API_ADDRESS" lookup 100
`

// KubernetesLink leads from an address in a VPC to a control plane in the cluster network.
type KubernetesLink struct {
	ClusterID  string
	ProjectID  string
	OVNVPCName string
	Subnet     domain.Subnet
	PrivateIP  string
	// Endpoint is the control plane's address in the cluster network.
	Endpoint string
}

func kubernetesLinkRef(apiVersion, kind, namespace, clusterID string) map[string]any {
	return map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": "fjord-" + clusterID + "-api", "namespace": namespace},
	}
}

func kubernetesLinkLabels(l KubernetesLink) map[string]any {
	return map[string]any{
		"app.kubernetes.io/managed-by": "fjord",
		"app.kubernetes.io/component":  "kubernetes-link",
		"fjord-cloud.io/project":       l.ProjectID,
		kubernetesClusterIDLabel:       l.ClusterID,
	}
}

func kubernetesLinkConfig(l KubernetesLink) string {
	config := `global
  maxconn 4000
defaults
  mode tcp
  timeout connect 5s
  timeout client 1h
  timeout server 1h
  timeout tunnel 24h
`
	for _, port := range []int{kubernetesAPIPort, kubernetesTunnelPort} {
		config += fmt.Sprintf("listen p%[1]d\n  bind %[2]s:%[1]d\n  server control-plane %[3]s:%[1]d\n", port, l.PrivateIP, l.Endpoint)
	}
	return config
}

// buildKubernetesLinkDeployment builds the pod between a VPC and a control plane. Recreate, as two pods cannot
// hold the same address. It reads its config only when it starts, so another config makes another pod.
func buildKubernetesLinkDeployment(namespace, networkImage, proxyImage string, l KubernetesLink, config string) map[string]any {
	resource := kubernetesLinkRef("apps/v1", "Deployment", namespace, l.ClusterID)
	name := resource["metadata"].(map[string]any)["name"].(string)
	resource["metadata"].(map[string]any)["labels"] = kubernetesLinkLabels(l)
	prefix := nadProvider(namespace, l.Subnet) + ".kubernetes.io/"
	hash := sha256.Sum256([]byte(config))
	resource["spec"] = map[string]any{
		"replicas": int64(1),
		"strategy": map[string]any{"type": "Recreate"},
		"selector": map[string]any{"matchLabels": map[string]any{kubernetesClusterIDLabel: l.ClusterID}},
		"template": map[string]any{
			"metadata": map[string]any{
				"labels": kubernetesLinkLabels(l),
				"annotations": map[string]any{
					"k8s.v1.cni.cncf.io/networks": namespace + "/" + l.Subnet.NADName,
					prefix + "ip_address":         l.PrivateIP,
					prefix + "mac_address":        fixedMAC(name),
					"fjord-cloud.io/config-hash":  hex.EncodeToString(hash[:8]),
				},
			},
			"spec": map[string]any{
				"terminationGracePeriodSeconds": int64(5),
				"automountServiceAccountToken":  false,
				"initContainers": []any{map[string]any{
					"name":            "network",
					"image":           networkImage,
					"imagePullPolicy": "IfNotPresent",
					"command":         []any{"/bin/sh", "-c", kubernetesLinkNetworkScript},
					"env": []any{
						map[string]any{"name": "API_ADDRESS", "value": l.PrivateIP},
						map[string]any{"name": "SUBNET", "value": l.Subnet.CIDR},
						map[string]any{"name": "LAN_GATEWAY", "value": l.Subnet.Gateway},
						map[string]any{"name": "PORTS", "value": fmt.Sprintf("%d,%d", kubernetesAPIPort, kubernetesTunnelPort)},
					},
					"securityContext": map[string]any{"privileged": true},
				}},
				"containers": []any{map[string]any{
					"name":            "proxy",
					"image":           proxyImage,
					"imagePullPolicy": "IfNotPresent",
					"command":         []any{"haproxy", "-W", "-db", "-f", "/cfg/haproxy.cfg"},
					// From inside the pod: the kubelet cannot reach the VPC.
					"readinessProbe": map[string]any{
						"exec":          map[string]any{"command": []any{"nc", "-z", l.PrivateIP, fmt.Sprint(kubernetesAPIPort)}},
						"periodSeconds": int64(2),
					},
					"securityContext": map[string]any{
						"runAsNonRoot":             true,
						"runAsUser":                int64(99),
						"allowPrivilegeEscalation": false,
						"readOnlyRootFilesystem":   true,
						"capabilities":             map[string]any{"drop": []any{"ALL"}},
					},
					"resources": map[string]any{
						"requests": map[string]any{"cpu": "10m", "memory": "32Mi"},
						"limits":   map[string]any{"memory": "256Mi"},
					},
					"volumeMounts": []any{map[string]any{"name": "config", "mountPath": "/cfg"}},
				}},
				"volumes": []any{map[string]any{"name": "config", "configMap": map[string]any{"name": name}}},
			},
		},
	}
	return resource
}

// ApplyKubernetesLink makes a control plane reachable at its address in the VPC. The caller holds the lock of the
// VPC, and the database has the address already.
func (p *NetworkProvisioner) ApplyKubernetesLink(ctx context.Context, l KubernetesLink) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if p.loadBalancerImage == "" || p.dns == nil || p.dns.networkImage == "" {
		return errors.New("kubernetes links are not configured")
	}
	// Both go into a config and a script.
	for _, address := range []string{l.PrivateIP, l.Endpoint} {
		if addr, err := netip.ParseAddr(address); err != nil || !addr.Is4() {
			return fmt.Errorf("kubernetes cluster %s has invalid address %q", l.ClusterID, address)
		}
	}
	if err := p.ReserveSubnetIP(ctx, l.OVNVPCName, l.Subnet, l.PrivateIP); err != nil {
		return err
	}
	config := kubernetesLinkConfig(l)
	configMap := kubernetesLinkRef("v1", "ConfigMap", p.namespace, l.ClusterID)
	configMap["metadata"].(map[string]any)["labels"] = kubernetesLinkLabels(l)
	configMap["data"] = map[string]any{"haproxy.cfg": config}
	if err := p.applier.Apply(ctx, configMap); err != nil {
		return fmt.Errorf("apply config: %w", err)
	}
	if err := p.applier.Apply(ctx, buildKubernetesLinkDeployment(p.namespace, p.dns.networkImage, p.loadBalancerImage, l, config)); err != nil {
		return fmt.Errorf("apply deployment: %w", err)
	}
	return nil
}

// DeleteKubernetesLink removes the way to a control plane. Its address is given back only once the pod is gone,
// and also when the database still has it. It can be repeated after a failure.
func (p *NetworkProvisioner) DeleteKubernetesLink(ctx context.Context, l KubernetesLink) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	if err := p.applier.DeleteAndWait(ctx, kubernetesLinkRef("apps/v1", "Deployment", p.namespace, l.ClusterID), 0); err != nil {
		return fmt.Errorf("delete deployment: %w", err)
	}
	if err := p.applier.Delete(ctx, kubernetesLinkRef("v1", "ConfigMap", p.namespace, l.ClusterID)); err != nil {
		return fmt.Errorf("delete config: %w", err)
	}
	return p.ReleaseSubnetIP(ctx, l.OVNVPCName, l.Subnet, l.PrivateIP)
}
