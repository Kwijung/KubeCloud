package kubevirt

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"sigs.k8s.io/yaml"
)

func testWorkerJoin() KubernetesWorkerJoin {
	return KubernetesWorkerJoin{NodeName: "prod-w1", Version: "v1.36.0", PrivateIP: "10.20.1.5",
		Token: "abcdef.0123456789abcdef", CAHash: "sha256:" + strings.Repeat("0a", 32)}
}

func TestKubernetesWorkerUserData(t *testing.T) {
	data, err := buildKubernetesWorkerUserData(testWorkerJoin())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(data, "#cloud-config\n") {
		t.Error("cloud-init would not take it")
	}
	var config struct {
		Hostname   string `json:"hostname"`
		WriteFiles []struct{ Path, Permissions, Content string }
		Runcmd     [][]string
	}
	// write_files is matched by its own name.
	var raw map[string]any
	if err := yaml.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(strings.Replace(data, `"write_files"`, `"WriteFiles"`, 1)), &config); err != nil {
		t.Fatal(err)
	}
	if config.Hostname != "prod-w1" || len(config.Runcmd) != 1 || strings.Join(config.Runcmd[0], " ") != "/usr/local/sbin/fjord-worker 1.36.0" {
		t.Errorf("%+v", config)
	}
	files := map[string]string{}
	for _, f := range config.WriteFiles {
		files[f.Path] = f.Content
		if strings.Contains(f.Content, "abcdef.") && f.Permissions != "0600" {
			t.Errorf("%s holds the token with mode %s", f.Path, f.Permissions)
		}
	}
	var join struct {
		Discovery struct {
			BootstrapToken struct {
				APIServerEndpoint string   `json:"apiServerEndpoint"`
				Token             string   `json:"token"`
				CACertHashes      []string `json:"caCertHashes"`
			} `json:"bootstrapToken"`
		} `json:"discovery"`
	}
	if err := yaml.UnmarshalStrict([]byte(files["/etc/fjord/join.yaml"]), &map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(files["/etc/fjord/join.yaml"]), &join); err != nil {
		t.Fatal(err)
	}
	if b := join.Discovery.BootstrapToken; b.APIServerEndpoint != "10.20.1.5:6443" || b.Token != "abcdef.0123456789abcdef" || len(b.CACertHashes) != 1 {
		t.Errorf("join %+v", b)
	}
	check := exec.Command("bash", "-n")
	check.Stdin = strings.NewReader(files["/usr/local/sbin/fjord-worker"])
	if out, err := check.CombinedOutput(); err != nil {
		t.Errorf("script: %v %s", err, out)
	}
}

func TestKubernetesWorkerUserDataRefusesOddValues(t *testing.T) {
	for name, change := range map[string]func(j *KubernetesWorkerJoin){
		"name":    func(j *KubernetesWorkerJoin) { j.NodeName = "a\"\nb" },
		"version": func(j *KubernetesWorkerJoin) { j.Version = "v1.36.0; reboot" },
		"address": func(j *KubernetesWorkerJoin) { j.PrivateIP = "example.com" },
		"token":   func(j *KubernetesWorkerJoin) { j.Token = "ABCDEF.hush" },
		"hash":    func(j *KubernetesWorkerJoin) { j.CAHash = "sha256:00" },
	} {
		j := testWorkerJoin()
		change(&j)
		data, err := buildKubernetesWorkerUserData(j)
		if err == nil || data != "" {
			t.Errorf("%s: taken", name)
		} else if strings.Contains(err.Error(), "hush") {
			t.Errorf("the error shows the token: %v", err)
		}
	}
}

func TestKubernetesWorkerIsNotAUsersVM(t *testing.T) {
	w := KubernetesWorker{ID: "k8s-1-w1", ClusterID: "k8s-1", ProjectID: "platform", Size: domain.MachineSize{CPU: 2, MemoryBytes: 2 << 30, RootDiskBytes: 20 << 30},
		Subnet: domain.Subnet{NADName: "net-a"}, Image: domain.Image{SourceURL: "https://example.com/a.img"}}
	r := buildKubernetesWorker("fjord-vms", "fast", w, "#cloud-config\nhush")
	if r.Secret["stringData"].(map[string]any)["userdata"] != "#cloud-config\nhush" {
		t.Errorf("secret %v", r.Secret["metadata"])
	}
	for what, object := range map[string]map[string]any{"disk": r.DataVolume, "vm": r.VirtualMachine} {
		data, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		if text := string(data); strings.Contains(text, "hush") || strings.Contains(text, "vm-id") || !strings.Contains(text, `"fjord-cloud.io/worker-id":"k8s-1-w1"`) {
			t.Errorf("%s: %s", what, text)
		}
	}
	if data, _ := json.Marshal(r.VirtualMachine); !strings.Contains(string(data), `{"secretRef":{"name":"k8s-1-w1-first-boot"}}`) {
		t.Errorf("vm does not read the secret: %s", data)
	}
}
