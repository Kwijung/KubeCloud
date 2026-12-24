//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestVPCEgressDNSAndLiveMigratableDisks builds a VPC with two public subnets created at the same time and a
// private subnet, runs a VM in a public and a private subnet, and checks from inside the guests that the
// public VM reaches the internet and DNS while the private VM does not. It also checks that both public
// subnets kept their egress route and that root disks are ReadWriteMany and live-migratable.
func TestVPCEgressDNSAndLiveMigratableDisks(t *testing.T) {
	e := newEnv(t)
	e.requireVPCNetworking(t)
	const project = "platform"
	octet := 60 + rand.Intn(30)
	name := fmt.Sprintf("e2e%d", time.Now().Unix()%100000)
	networkID := project + "-" + name

	e.mustCall(t, http.MethodPost, "/projects/"+project+"/networks",
		map[string]string{"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet)}, http.StatusCreated, nil)
	t.Cleanup(func() { e.deleteNetwork(t, "/projects/"+project+"/networks/"+networkID) })

	subnetPath := "/projects/" + project + "/networks/" + networkID + "/subnets"
	// Registered after the VPC's cleanup and before any subnet exists, so it runs before the VPC's cleanup
	// (last-in first-out) and covers subnets created by a test that stops half way.
	t.Cleanup(func() { e.deleteSubnets(t, subnetPath) })

	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i, s := range []struct{ name, third string }{{"pub-a", "1"}, {"pub-b", "2"}} {
		wg.Add(1)
		go func(i int, sname, third string) {
			defer wg.Done()
			statuses[i] = e.call(t, http.MethodPost, subnetPath, map[string]string{
				"name": sname, "cidr": fmt.Sprintf("10.%d.%s.0/24", octet, third), "type": "public",
			}, nil)
		}(i, s.name, s.third)
	}
	wg.Wait()
	if statuses[0] != http.StatusCreated || statuses[1] != http.StatusCreated {
		t.Fatalf("concurrent public subnet creates returned %v, want 201 for both", statuses)
	}
	e.mustCall(t, http.MethodPost, subnetPath, map[string]string{
		"name": "priv", "cidr": fmt.Sprintf("10.%d.3.0/24", octet), "type": "private",
	}, http.StatusCreated, nil)

	vpc, err := e.get(t, gvrVPC, "", "fjord-vpc-"+networkID)
	if err != nil {
		t.Fatalf("vpc: %v", err)
	}
	routes, _, _ := unstructured.NestedSlice(vpc.Object, "spec", "policyRoutes")
	egress := 0
	for _, r := range routes {
		if match, _ := r.(map[string]any)["match"].(string); strings.HasPrefix(match, "ip4.src ==") { // the other is to the DNS server
			egress++
		}
	}
	if egress != 2 {
		t.Fatalf("both concurrently created public subnets need an egress route, got %d: %v", egress, routes)
	}

	pubVM := e.createVM(t, project, name+"-pub", networkID+"-pub-a")
	privVM := e.createVM(t, project, name+"-priv", networkID+"-priv")
	e.waitRunning(t, project, pubVM)
	e.waitRunning(t, project, privVM)

	// The disk checks apply when the deployment uses ReadWriteMany root disks (FJORD_KUBEVIRT_DISK_ACCESS_MODE).
	wantMode := os.Getenv("FJORD_E2E_DISK_ACCESS_MODE")
	for _, id := range []string{pubVM, privVM} {
		if wantMode == "" {
			break
		}
		dv, err := e.get(t, gvrDV, vmNamespace, id+"-rootdisk")
		if err != nil {
			t.Fatalf("datavolume %s: %v", id, err)
		}
		modes, _, _ := unstructured.NestedStringSlice(dv.Object, "spec", "pvc", "accessModes")
		if len(modes) != 1 || modes[0] != wantMode {
			t.Errorf("%s root disk access modes = %v, want [%s]", id, modes, wantMode)
		}
		if wantMode != "ReadWriteMany" {
			continue
		}
		vmi, err := e.get(t, gvrVMI, vmNamespace, id)
		if err != nil {
			t.Fatalf("vmi %s: %v", id, err)
		}
		if !conditionTrue(vmi, "LiveMigratable") {
			t.Errorf("%s is not live-migratable", id)
		}
	}

	pub := e.openConsole(t, project, pubVM)
	pub.login()
	// The login prompt appears a few seconds before DHCP finishes (dhcpcd probes the address first).
	pub.waitForDefaultRoute()
	if rc, out := pub.run("ping -c 3 -W 3 8.8.8.8", 30*time.Second); rc != 0 {
		t.Errorf("public VM cannot reach the internet: %s", out)
	}
	if rc, out := pub.run("nslookup -type=a cirros-cloud.net", 30*time.Second); rc != 0 {
		t.Errorf("public VM cannot resolve names: %s", out)
	}

	priv := e.openConsole(t, project, privVM)
	priv.login()
	priv.waitForDefaultRoute()
	// The private VM has a working network inside the VPC ...
	vmi, err := e.get(t, gvrVMI, vmNamespace, pubVM)
	if err != nil {
		t.Fatalf("vmi %s: %v", pubVM, err)
	}
	interfaces, _, _ := unstructured.NestedSlice(vmi.Object, "status", "interfaces")
	if len(interfaces) == 0 {
		t.Fatalf("vmi %s has no interface status", pubVM)
	}
	// ... through the VPC router. The router's own address does not answer a VM whose security groups do not
	// allow ICMP from it.
	if rc, out := priv.run(fmt.Sprintf("ping -c 2 -W 2 %v", interfaces[0].(map[string]any)["ipAddress"]), 30*time.Second); rc != 0 {
		t.Errorf("private VM cannot reach a VM in the VPC's other subnet: %s", out)
	}
	// ... but no way out of it.
	if rc, out := priv.run("ping -c 2 -W 2 8.8.8.8", 30*time.Second); rc == 0 {
		t.Errorf("private VM must not reach the internet: %s", out)
	}
}

// deleteNetwork deletes a VPC without subnets, waiting for its deleted VMs to shut down.
func (e *env) deleteNetwork(t *testing.T, path string) {
	t.Helper()
	e.deleteUntilGone(t, path)
}

// deleteSubnets deletes every subnet of a VPC. The public subnet hosting the NAT gateway can only go last,
// and which one that is depends on creation order, so it retries until none are left. None of their addresses may
// stay behind in kube-ovn.
func (e *env) deleteSubnets(t *testing.T, subnetPath string) {
	t.Helper()
	deleted := map[string]bool{}
	retry(t, "deleting the subnets under "+subnetPath, func() (bool, string) {
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		status, err := e.request(http.MethodGet, subnetPath, nil, &resp)
		if err != nil || status != http.StatusOK {
			return false, fmt.Sprintf("list: %d %v", status, err)
		}
		left, last := 0, ""
		for _, s := range resp.Data {
			deleted["fjord-subnet-"+s.ID] = true
			if gone, state := e.tryDelete(subnetPath + "/" + s.ID); !gone {
				left++
				last = s.ID + ": " + state
			}
		}
		return left == 0, last
	})
	ips, err := e.kube.Resource(gvrOVNIP).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Errorf("list addresses: %v", err)
		return
	}
	for _, ip := range ips.Items {
		if subnet, _, _ := unstructured.NestedString(ip.Object, "spec", "subnet"); deleted[subnet] {
			t.Errorf("address %s is left of the deleted subnet %s", ip.GetName(), subnet)
		}
	}
}

func conditionTrue(obj *unstructured.Unstructured, conditionType string) bool {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		m, ok := c.(map[string]any)
		if ok && m["type"] == conditionType && m["status"] == "True" {
			return true
		}
	}
	return false
}
