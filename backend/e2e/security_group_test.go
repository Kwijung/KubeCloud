//go:build e2e

package e2e

import (
	"fmt"
	"math/rand"
	"net/http"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

var gvrSG = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "security-groups"}

type groupView struct {
	ID        string `json:"id"`
	IsDefault bool   `json:"isDefault"`
	VMs       []struct {
		ID        string `json:"id"`
		PrivateIP string `json:"privateIp"`
	} `json:"vms"`
}

// TestSecurityGroups runs two VMs in one subnet and checks from inside one of them what reaches the other as
// security groups and rules change, without restarting either, and that the groups survive a restart.
func TestSecurityGroups(t *testing.T) {
	e := newEnv(t)
	e.requireVPCNetworking(t)
	const project = "platform"
	base := "/projects/" + project
	name := fmt.Sprintf("sg%d", time.Now().Unix()%100000)
	networkID := project + "-" + name
	octet := 112 + rand.Intn(38) // past the service range, 10.96.0.0/12

	// A public subnet: a CirrOS guest boots slowly without a way out.
	e.mustCall(t, http.MethodPost, base+"/networks", map[string]any{
		"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet),
		"subnets": []map[string]string{{"name": "a", "cidr": fmt.Sprintf("10.%d.1.0/24", octet), "type": "public"}},
	}, http.StatusCreated, nil)
	t.Cleanup(func() { e.deleteNetwork(t, base+"/networks/"+networkID) })
	t.Cleanup(func() { e.deleteSubnets(t, base+"/networks/"+networkID+"/subnets") })

	var list struct {
		Data []groupView `json:"data"`
	}
	e.mustCall(t, http.MethodGet, base+"/security-groups?networkId="+networkID, nil, http.StatusOK, &list)
	if len(list.Data) != 1 || !list.Data[0].IsDefault {
		t.Fatalf("a new vpc must have just its default group, got %+v", list.Data)
	}
	defaultID := list.Data[0].ID

	client := e.createVM(t, project, name+"-client", networkID+"-a")
	server := e.createVM(t, project, name+"-server", networkID+"-a")
	e.waitRunning(t, project, client)
	e.waitRunning(t, project, server)
	serverIP := ""
	eventually(t, time.Minute, "the group to show the server's address", func() (bool, string) {
		var group struct {
			Data groupView `json:"data"`
		}
		e.mustCall(t, http.MethodGet, base+"/security-groups/"+defaultID, nil, http.StatusOK, &group)
		for _, vm := range group.Data.VMs {
			if vm.ID == server {
				serverIP = vm.PrivateIP
			}
		}
		return len(group.Data.VMs) == 2 && serverIP != "", fmt.Sprintf("%+v", group.Data.VMs)
	})

	guest := e.openConsole(t, project, client)
	guest.login()
	guest.waitForDefaultRoute()
	probe := func() string {
		state := func(rc int) string {
			if rc == 0 {
				return "open"
			}
			return "blocked"
		}
		ping, _ := guest.run("ping -c 1 -W 1 "+serverIP+" >/dev/null 2>&1", 15*time.Second)
		ssh, _ := guest.run("nc -w 3 "+serverIP+" 22 </dev/null 2>/dev/null | grep -q SSH", 15*time.Second)
		return "ping " + state(ping) + ", ssh " + state(ssh)
	}
	expect := func(timeout time.Duration, when, want string) {
		t.Helper()
		last := ""
		for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
			if last = probe(); last == want {
				t.Logf("%s: %s", when, last)
				return
			}
		}
		t.Fatalf("%s: %s, want %s", when, last, want)
	}
	expect(4*time.Minute, "both in default", "ping open, ssh open")
	if rc, out := guest.run("ping -c 2 -W 3 8.8.8.8", 20*time.Second); rc != 0 {
		t.Errorf("the default group must let VMs out: %s", out)
	}

	var created struct {
		Data groupView `json:"data"`
	}
	e.mustCall(t, http.MethodPost, base+"/security-groups", map[string]string{"name": "서버", "networkId": networkID}, http.StatusCreated, &created)
	group := base + "/security-groups/" + created.Data.ID
	setGroups := func(ids ...string) {
		t.Helper()
		e.mustCall(t, http.MethodPut, base+"/vms/"+server+"/security-groups", map[string]any{"securityGroupIds": ids}, http.StatusOK, nil)
	}
	addRule := func(peer, value string) string {
		t.Helper()
		var rule struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		e.mustCall(t, http.MethodPost, group+"/rules", newRule(map[string]any{"direction": "inbound", "protocol": "tcp", "portMin": 22, "portMax": 22, peer: value}), http.StatusCreated, &rule)
		return rule.Data[0].ID
	}
	const soon = 30 * time.Second

	setGroups(created.Data.ID)
	expect(soon, "server in a group without inbound rules", "ping blocked, ssh blocked")
	rule := addRule("remoteCidr", fmt.Sprintf("10.%d.1.0/24", octet))
	expect(soon, "ssh allowed from the subnet", "ping blocked, ssh open")
	e.mustCall(t, http.MethodDelete, group+"/rules/"+rule, nil, http.StatusNoContent, nil)
	expect(soon, "rule deleted", "ping blocked, ssh blocked")
	addRule("remoteGroupId", defaultID)
	expect(soon, "ssh allowed from the client's group", "ping blocked, ssh open")
	setGroups(created.Data.ID, defaultID)
	expect(soon, "server in both groups", "ping open, ssh open")
	setGroups(created.Data.ID)
	expect(soon, "server back in one group", "ping blocked, ssh open")

	// A guest cannot get past a rule by taking an address the rule allows. Without the check the server answers:
	// the client also replies to ARP for the address it took.
	taken := fmt.Sprintf("10.%d.1.200", octet)
	e.mustCall(t, http.MethodPost, group+"/rules", newRule(map[string]any{"direction": "inbound", "protocol": "icmp", "remoteCidr": taken + "/32"}), http.StatusCreated, nil)
	time.Sleep(5 * time.Second)
	if rc, out := guest.run("sudo ip addr add "+taken+"/32 dev eth0", 10*time.Second); rc != 0 {
		t.Fatalf("add an address in the guest: %s", out)
	}
	if rc, out := guest.run("ping -c 3 -W 1 -I "+taken+" "+serverIP, 15*time.Second); rc == 0 {
		t.Errorf("the client reached the server from an address it does not own: %s", out)
	} else {
		t.Logf("ping from a taken address: %s", out)
	}
	guest.run("sudo ip addr del "+taken+"/32 dev eth0", 10*time.Second)
	expect(soon, "client back on its own address", "ping blocked, ssh open")

	before, err := e.get(t, gvrVMI, vmNamespace, server)
	if err != nil {
		t.Fatal(err)
	}
	e.mustCall(t, http.MethodPost, base+"/vms/"+server+"/restart", nil, http.StatusAccepted, nil)
	eventually(t, 4*time.Minute, "the server to restart", func() (bool, string) {
		vmi, err := e.get(t, gvrVMI, vmNamespace, server)
		if err != nil {
			return false, err.Error()
		}
		return vmi.GetUID() != before.GetUID() && conditionTrue(vmi, "Ready"), string(vmi.GetUID())
	})
	expect(4*time.Minute, "after a restart", "ping blocked, ssh open")

	refused := func(id, code string) {
		t.Helper()
		var response struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if status := e.call(t, http.MethodDelete, base+"/security-groups/"+id, nil, &response); status != http.StatusConflict || response.Error.Code != code {
			t.Errorf("delete %s: %d %s, want 409 %s", id, status, response.Error.Code, code)
		}
	}
	refused(created.Data.ID, "SECURITY_GROUP_IN_USE")
	refused(defaultID, "SECURITY_GROUP_IS_DEFAULT")

	// The VPC takes its groups with it, in the cluster too.
	e.deleteVM(t, project, client)
	// A group stays while a deleted VM that used it still runs.
	e.mustCall(t, http.MethodDelete, base+"/vms/"+server, nil, http.StatusNoContent, nil)
	refused(created.Data.ID, "SECURITY_GROUP_VM_STOPPING")
	e.deleteVM(t, project, server)
	e.deleteSubnets(t, base+"/networks/"+networkID+"/subnets")
	e.mustCall(t, http.MethodDelete, base+"/networks/"+networkID, nil, http.StatusNoContent, nil)
	for _, id := range []string{created.Data.ID, defaultID} {
		if _, err := e.get(t, gvrSG, "", "kloudia-"+id); err == nil {
			t.Errorf("security group %s is still in the cluster", id)
		}
	}
}

// newRule is the request that adds one rule to a group.
func newRule(rule map[string]any) map[string]any {
	return map[string]any{"rules": []any{rule}}
}
