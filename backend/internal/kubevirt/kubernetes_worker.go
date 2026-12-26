package kubevirt

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// kubernetesWorkerScript turns a plain Ubuntu into a worker and joins it, at the first boot. It takes the version
// without the v, such as 1.36.0. Flannel needs br_netfilter, as pods are on a bridge.
const kubernetesWorkerScript = `#!/bin/bash
set -euo pipefail
version=$1
minor=${version%.*}
export DEBIAN_FRONTEND=noninteractive
retry() {
  for i in $(seq 1 20); do
    "$@" && return 0
    sleep 15
  done
  echo "fjord-worker: gave up: $1" >&2
  return 1
}
swapoff -a
modprobe br_netfilter
sysctl --system >/dev/null
get_key() {
  curl -fsSL --max-time 30 "https://pkgs.k8s.io/core:/stable:/v$minor/deb/Release.key" -o /run/kubernetes.key
}
install -d -m 755 /etc/apt/keyrings
retry get_key
gpg --batch --yes --dearmor -o /etc/apt/keyrings/kubernetes.gpg /run/kubernetes.key
echo "deb [signed-by=/etc/apt/keyrings/kubernetes.gpg] https://pkgs.k8s.io/core:/stable:/v$minor/deb/ /" > /etc/apt/sources.list.d/kubernetes.list
retry apt-get -q update
retry apt-get -q install -y --no-install-recommends containerd conntrack "kubelet=$version-*" "kubeadm=$version-*"
apt-mark hold containerd kubelet kubeadm
install -d /etc/containerd
containerd config default | sed 's/SystemdCgroup = false/SystemdCgroup = true/' > /etc/containerd/config.toml
grep -q 'SystemdCgroup = true' /etc/containerd/config.toml
systemctl enable containerd kubelet
systemctl restart containerd
join() {
  kubeadm join --config /etc/fjord/join.yaml && return 0
  kubeadm reset --force >/dev/null 2>&1
  return 1
}
retry join
rm -f /etc/fjord/join.yaml
echo "fjord-worker: joined"
`

var (
	kubernetesNodeName   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	kubernetesFullNumber = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	kubernetesJoinToken  = regexp.MustCompile(`^[a-z0-9]{6}\.[a-z0-9]{16}$`)
	kubernetesCAHash     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// KubernetesWorkerJoin is what a new worker needs to join its cluster.
type KubernetesWorkerJoin struct {
	// NodeName is also the host name.
	NodeName string
	Version  string // with the v, such as v1.36.0
	// PrivateIP is the address of the API in the VPC.
	PrivateIP string
	// Token is a secret: whoever has it can join the cluster until it expires.
	Token  string
	CAHash string
}

// buildKubernetesWorkerUserData builds a worker's cloud-init. It holds the token, so it belongs in a Secret and not
// in a log. Nobody can log in to a worker: there is no password and no key.
func buildKubernetesWorkerUserData(j KubernetesWorkerJoin) (string, error) {
	addr, err := netip.ParseAddr(j.PrivateIP)
	switch {
	case !kubernetesNodeName.MatchString(j.NodeName):
		return "", fmt.Errorf("invalid worker name %q", j.NodeName)
	case !kubernetesFullNumber.MatchString(j.Version):
		return "", fmt.Errorf("invalid kubernetes version %q", j.Version)
	case err != nil || !addr.Is4():
		return "", fmt.Errorf("invalid api address %q", j.PrivateIP)
	case !kubernetesJoinToken.MatchString(j.Token):
		return "", errors.New("invalid join token") // not which: it is a secret
	case !kubernetesCAHash.MatchString(j.CAHash):
		return "", fmt.Errorf("invalid ca hash %q", j.CAHash)
	}
	join := fmt.Sprintf(`apiVersion: kubeadm.k8s.io/v1beta4
kind: JoinConfiguration
discovery:
  bootstrapToken:
    apiServerEndpoint: "%s:%d"
    token: "%s"
    caCertHashes: ["%s"]
nodeRegistration:
  name: "%s"
  criSocket: unix:///run/containerd/containerd.sock
`, j.PrivateIP, kubernetesAPIPort, j.Token, j.CAHash, j.NodeName)
	file := func(path, mode, content string) map[string]any {
		return map[string]any{"path": path, "permissions": mode, "owner": "root:root", "content": content}
	}
	// JSON is YAML too, and needs no care with quotes and indents.
	config, err := json.MarshalIndent(map[string]any{
		"hostname":          j.NodeName,
		"preserve_hostname": false,
		"ssh_pwauth":        false,
		"disable_root":      true,
		"write_files": []any{
			file("/etc/modules-load.d/fjord.conf", "0644", "br_netfilter\n"),
			file("/etc/sysctl.d/90-fjord.conf", "0644", "net.ipv4.ip_forward = 1\nnet.bridge.bridge-nf-call-iptables = 1\n"),
			file("/etc/fjord/join.yaml", "0600", join),
			file("/usr/local/sbin/fjord-worker", "0700", kubernetesWorkerScript),
		},
		"runcmd": []any{[]any{"/usr/local/sbin/fjord-worker", strings.TrimPrefix(j.Version, "v")}},
	}, "", "  ")
	if err != nil {
		return "", errors.New("the worker's cloud-init cannot be written")
	}
	return "#cloud-config\n" + string(config) + "\n", nil
}

// KubernetesWorker is a VM that runs a cluster's pods. The console's list of VMs does not have it.
type KubernetesWorker struct {
	ID        string
	ClusterID string
	ProjectID string
	Size      domain.MachineSize
	Subnet    domain.Subnet
	Image     domain.Image
	// SecurityGroups holds the cluster's own group.
	SecurityGroups []domain.SecurityGroupRef
}

// kubernetesWorkerResources are a worker's objects in the cluster. The Secret holds the first-boot configuration.
type kubernetesWorkerResources struct {
	Secret, DataVolume, VirtualMachine map[string]any
}

func kubernetesWorkerLabels(w KubernetesWorker) map[string]any {
	return map[string]any{
		"app.kubernetes.io/managed-by": "fjord",
		"app.kubernetes.io/component":  "kubernetes-worker",
		"fjord-cloud.io/project":       w.ProjectID,
		kubernetesClusterIDLabel:       w.ClusterID,
		"fjord-cloud.io/worker-id":     w.ID,
	}
}

// buildKubernetesWorker builds a worker like any other VM, with labels of its own: those of a VM would show it to
// the code that looks after users' VMs.
func buildKubernetesWorker(namespace, storageClass string, w KubernetesWorker, userData string) kubernetesWorkerResources {
	built := BuildResources(namespace, storageClass, domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: w.ID, ProjectID: w.ProjectID, CPU: w.Size.CPU, MemoryBytes: w.Size.MemoryBytes, RootDiskBytes: w.Size.RootDiskBytes},
		Image:          w.Image,
		Subnet:         &w.Subnet,
		SecurityGroups: w.SecurityGroups,
		CloudInit:      &domain.CloudInitConfig{},
	})
	built.DataVolume["metadata"].(map[string]any)["labels"] = kubernetesWorkerLabels(w)
	built.VirtualMachine["metadata"].(map[string]any)["labels"] = kubernetesWorkerLabels(w)
	template := built.VirtualMachine["spec"].(map[string]any)["template"].(map[string]any)
	template["metadata"].(map[string]any)["labels"] = kubernetesWorkerLabels(w)
	secret := w.ID + "-first-boot"
	for _, volume := range template["spec"].(map[string]any)["volumes"].([]any) {
		if v := volume.(map[string]any); v["cloudInitNoCloud"] != nil {
			v["cloudInitNoCloud"] = map[string]any{"secretRef": map[string]any{"name": secret}}
		}
	}
	return kubernetesWorkerResources{
		Secret: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata":   map[string]any{"name": secret, "namespace": namespace, "labels": kubernetesWorkerLabels(w)},
			"type":       "Opaque",
			"stringData": map[string]any{"userdata": userData},
		},
		DataVolume:     built.DataVolume,
		VirtualMachine: built.VirtualMachine,
	}
}
