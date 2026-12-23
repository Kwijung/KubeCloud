package kubevirt

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func TestBuildResourcesUsesRunStrategyAndDataVolumeSource(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{
			ID:            "platform-web-01",
			ProjectID:     "platform",
			Name:          "web-01",
			ImageID:       "platform-cirros",
			MachineTypeID: "small",
			Status:        "Provisioning",
			CPU:           1,
			MemoryBytes:   512 * 1024 * 1024,
			RootDiskBytes: 2 * 1024 * 1024 * 1024,
		},
		Image: domain.Image{
			ID:        "platform-cirros",
			ProjectID: "platform",
			SourceURL: "https://example.invalid/cirros.img",
		},
	}

	resources := BuildResources("kloudia-vms", "test-delete", plan)

	if resources.DataVolume["apiVersion"] != "cdi.kubevirt.io/v1beta1" {
		t.Fatalf("expected CDI DataVolume apiVersion, got %#v", resources.DataVolume["apiVersion"])
	}
	dvSpec := resources.DataVolume["spec"].(map[string]any)
	source := dvSpec["source"].(map[string]any)
	httpSource := source["http"].(map[string]any)
	if httpSource["url"] != "https://example.invalid/cirros.img" {
		t.Fatalf("expected image source URL, got %#v", httpSource["url"])
	}
	pvc := dvSpec["pvc"].(map[string]any)
	if pvc["storageClassName"] != "test-delete" {
		t.Fatalf("expected storage class test-delete, got %#v", pvc["storageClassName"])
	}

	vmSpec := resources.VirtualMachine["spec"].(map[string]any)
	if vmSpec["runStrategy"] != "Always" {
		t.Fatalf("expected runStrategy Always, got %#v", vmSpec["runStrategy"])
	}
	template := vmSpec["template"].(map[string]any)
	templateSpec := template["spec"].(map[string]any)
	domainSpec := templateSpec["domain"].(map[string]any)
	cpu := domainSpec["cpu"].(map[string]any)
	if cpu["cores"] != int64(1) {
		t.Fatalf("expected 1 core, got %#v", cpu["cores"])
	}
	resourceRequests := domainSpec["resources"].(map[string]any)
	requests := resourceRequests["requests"].(map[string]any)
	if requests["memory"] != "512Mi" {
		t.Fatalf("expected 512Mi memory, got %#v", requests["memory"])
	}
}

func TestBuildResourcesAddsCloudInitNoCloudWhenProvided(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", Name: "web-01", CPU: 1, MemoryBytes: 512 * 1024 * 1024, RootDiskBytes: 2 * 1024 * 1024 * 1024},
		Image:          domain.Image{ID: "platform-cirros", SourceURL: "https://example.invalid/cirros.img"},
		CloudInit: &domain.CloudInitConfig{
			Username:     "cloudia",
			Password:     "cloudia",
			SSHPublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey cloudia@test",
		},
	}

	resources := BuildResources("kloudia-vms", "test-delete", plan)

	templateSpec := resources.VirtualMachine["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	volumes := templateSpec["volumes"].([]any)
	if len(volumes) != 2 {
		t.Fatalf("expected rootdisk and cloudinitdisk volumes, got %#v", volumes)
	}
	cloudInit := volumes[1].(map[string]any)["cloudInitNoCloud"].(map[string]any)
	userData := cloudInit["userData"].(string)
	for _, want := range []string{
		"#cloud-config",
		"name: cloudia",
		"shell: /bin/sh",
		"ssh_pwauth: true",
		"cloudia:cloudia",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey cloudia@test",
	} {
		if !strings.Contains(userData, want) {
			t.Fatalf("expected userData to contain %q, got:\n%s", want, userData)
		}
	}
	disks := templateSpec["domain"].(map[string]any)["devices"].(map[string]any)["disks"].([]any)
	if len(disks) != 2 {
		t.Fatalf("expected rootdisk and cloudinitdisk disks, got %#v", disks)
	}
	if disks[1].(map[string]any)["name"] != "cloudinitdisk" {
		t.Fatalf("expected cloudinitdisk device, got %#v", disks[1])
	}
}

func TestBuildResourcesUsesCirrOSDefaultUserWithoutDuplicateUserBlock(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", Name: "web-01", CPU: 1, MemoryBytes: 512 * 1024 * 1024, RootDiskBytes: 2 * 1024 * 1024 * 1024},
		Image:          domain.Image{ID: "platform-cirros", SourceURL: "https://example.invalid/cirros.img"},
		CloudInit: &domain.CloudInitConfig{
			Username: "cirros",
			Password: "gocubsgo",
		},
	}

	resources := BuildResources("kloudia-vms", "test-delete", plan)

	templateSpec := resources.VirtualMachine["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	volumes := templateSpec["volumes"].([]any)
	cloudInit := volumes[1].(map[string]any)["cloudInitNoCloud"].(map[string]any)
	userData := cloudInit["userData"].(string)
	if strings.Contains(userData, "name: cirros") {
		t.Fatalf("expected CirrOS default user to avoid duplicate user block, got:\n%s", userData)
	}
	if !strings.Contains(userData, "cirros:gocubsgo") {
		t.Fatalf("expected userData to set CirrOS password, got:\n%s", userData)
	}
}

func TestBuildResourcesAddsMultusNICWhenSubnetPresent(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-01", ProjectID: "platform", Name: "web-01", CPU: 1, MemoryBytes: 512 * 1024 * 1024, RootDiskBytes: 2 * 1024 * 1024 * 1024},
		Image:          domain.Image{ID: "platform-cirros", SourceURL: "https://example.invalid/cirros.img"},
		Subnet:         &domain.Subnet{ID: "platform-app-web", NADName: "kloudia-net-platform-app-web"},
	}

	resources := BuildResources("kloudia-vms", "test-delete", plan)

	templateSpec := resources.VirtualMachine["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	networks := templateSpec["networks"].([]any)
	if len(networks) != 1 {
		t.Fatalf("expected exactly one network, got %#v", networks)
	}
	net0 := networks[0].(map[string]any)
	multus := net0["multus"].(map[string]any)
	if multus["networkName"] != "kloudia-vms/kloudia-net-platform-app-web" {
		t.Fatalf("expected multus networkName, got %#v", multus["networkName"])
	}
	// The subnet must be the pod's default network: KubeVirt only hands the gateway to the guest over DHCP
	// for the default network, so a secondary attachment leaves the VM without a default route.
	if multus["default"] != true {
		t.Fatalf("expected multus default network, got %#v", multus["default"])
	}
	ifaces := templateSpec["domain"].(map[string]any)["devices"].(map[string]any)["interfaces"].([]any)
	if len(ifaces) != 1 {
		t.Fatalf("expected one interface, got %#v", ifaces)
	}
	if _, hasBridge := ifaces[0].(map[string]any)["bridge"]; !hasBridge {
		t.Fatalf("expected bridge binding, got %#v", ifaces[0])
	}
}

func TestBuildResourcesOmitsNetworksWhenNoSubnet(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "platform-web-02", ProjectID: "platform", Name: "web-02", CPU: 1, MemoryBytes: 512 * 1024 * 1024, RootDiskBytes: 2 * 1024 * 1024 * 1024},
		Image:          domain.Image{ID: "platform-cirros", SourceURL: "https://example.invalid/cirros.img"},
	}
	resources := BuildResources("kloudia-vms", "test-delete", plan)
	templateSpec := resources.VirtualMachine["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if _, hasNetworks := templateSpec["networks"]; hasNetworks {
		t.Fatalf("expected no networks block when subnet is absent")
	}
}

func TestFormatBytesNeverRoundsDown(t *testing.T) {
	const mib, gib = int64(1) << 20, int64(1) << 30
	for bytes, want := range map[int64]string{
		512 * mib:   "512Mi",
		2 * gib:     "2Gi",
		gib + gib/2: "1536Mi", // 1.5 GiB entered as a custom size
		10*gib + 1:  "10241Mi",
		1:           "1Mi",
	} {
		if got := formatBytes(bytes); got != want {
			t.Errorf("formatBytes(%d) = %s, want %s", bytes, got, want)
		}
	}
}

// A user made with /bin/sh gets dash on Ubuntu, which has no line editing: the console's Up arrow prints ^[[A.
// The user data switches the login shell to bash where the image has it, and passes the name as an argument.
func TestCloudInitSwitchesLoginShellToBashWhenPresent(t *testing.T) {
	userData := buildCloudInitUserData(domain.CloudInitConfig{Username: "dev'; rm -rf /", Password: "pw"})
	want := `runcmd:
  - ["sh", "-c", "if [ -x /bin/bash ]; then usermod -s /bin/bash -- \"$1\"; fi", "sh", "dev'; rm -rf /"]
`
	if !strings.Contains(userData, want) {
		t.Fatalf("expected runcmd\n%s\nin:\n%s", want, userData)
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(userData), &parsed); err != nil {
		t.Fatalf("user data is not YAML: %v", err)
	}
	cmd := parsed["runcmd"].([]any)[0].([]any)
	if len(cmd) != 5 || cmd[4] != "dev'; rm -rf /" {
		t.Fatalf("runcmd = %#v", cmd)
	}
	var comma map[string]any
	if err := yaml.Unmarshal([]byte(buildCloudInitUserData(domain.CloudInitConfig{Username: "a, b"})), &comma); err != nil {
		t.Fatalf("user data is not YAML: %v", err)
	}
	if got := comma["runcmd"].([]any)[0].([]any)[4]; got != "a, b" {
		t.Fatalf("username arg = %#v", got)
	}
	if cirros := buildCloudInitUserData(domain.CloudInitConfig{Username: "cirros", Password: "pw"}); strings.Contains(cirros, "runcmd") {
		t.Fatalf("CirrOS default user needs no shell change:\n%s", cirros)
	}
}
