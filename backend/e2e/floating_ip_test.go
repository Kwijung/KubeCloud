//go:build e2e

package e2e

import (
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	gvrNATGateway = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "vpc-nat-gateways"}
	gvrEIP        = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "iptables-eips"}
	gvrFIPRule    = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "iptables-fip-rules"}
)

type floatingIPView struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	Status  string `json:"status"`
	Target  *struct {
		ID        string `json:"id"`
		PrivateIP string `json:"privateIp"`
	} `json:"target"`
}

// TestFloatingIPs puts two VMs in two VPCs, gives each a floating IP and connects one to the other: the VPCs
// share nothing but the external network.
func TestFloatingIPs(t *testing.T) {
	e := newEnv(t)
	var health struct {
		FloatingIPs bool `json:"floatingIps"`
	}
	e.call(t, http.MethodGet, "/health", nil, &health)
	if !health.FloatingIPs {
		t.Skip("the cluster has no floating IP range")
	}
	const base = "/projects/platform"
	stamp := time.Now().Unix() % 100000
	octet := 150 + rand.Intn(50)

	get := func(id string) floatingIPView {
		t.Helper()
		var list struct {
			Data []floatingIPView `json:"data"`
		}
		e.mustCall(t, http.MethodGet, base+"/floating-ips", nil, http.StatusOK, &list)
		for _, f := range list.Data {
			if f.ID == id {
				return f
			}
		}
		t.Fatalf("floating ip %s is not listed", id)
		return floatingIPView{}
	}
	allocate := func() floatingIPView {
		t.Helper()
		var f struct {
			Data floatingIPView `json:"data"`
		}
		e.mustCall(t, http.MethodPost, base+"/floating-ips", nil, http.StatusCreated, &f)
		t.Cleanup(func() {
			e.call(t, http.MethodDelete, base+"/floating-ips/"+f.Data.ID+"/target", nil, nil)
			e.call(t, http.MethodDelete, base+"/floating-ips/"+f.Data.ID, nil, nil)
		})
		return f.Data
	}
	// ourObjects names the cluster's gateways, EIPs and rules, to see that the test leaves none behind.
	ourObjects := func() map[string]bool {
		t.Helper()
		out := map[string]bool{}
		for _, gvr := range []schema.GroupVersionResource{gvrNATGateway, gvrEIP, gvrFIPRule} {
			list, err := e.list(gvr)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range list {
				if strings.HasPrefix(name, "kloudia-fip") {
					out[gvr.Resource+"/"+name] = true
				}
			}
		}
		return out
	}
	before := ourObjects()

	type side struct{ network, vm string }
	setUp := func(role string, octet int) side {
		t.Helper()
		name := fmt.Sprintf("fip%s%d", role, stamp)
		s := side{network: "platform-" + name}
		e.mustCall(t, http.MethodPost, base+"/networks", map[string]any{
			"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet),
			"subnets": []map[string]string{{"name": "a", "cidr": fmt.Sprintf("10.%d.1.0/24", octet), "type": "public"}},
		}, http.StatusCreated, nil)
		t.Cleanup(func() { e.call(t, http.MethodDelete, base+"/networks/"+s.network, nil, nil) })
		t.Cleanup(func() { e.deleteSubnets(t, base+"/networks/"+s.network+"/subnets") })
		s.vm = e.createVM(t, "platform", name, s.network+"-a")
		return s
	}
	client, server := setUp("c", octet), setUp("s", octet+1)
	e.waitRunning(t, "platform", client.vm)
	e.waitRunning(t, "platform", server.vm)

	clientIP, serverIP := allocate(), allocate()
	if clientIP.Address == serverIP.Address {
		t.Fatalf("both got %s", clientIP.Address)
	}
	attach := func(f floatingIPView, vm string) {
		t.Helper()
		start := time.Now()
		eventually(t, time.Minute, "the vm to have an address", func() (bool, string) {
			code := e.call(t, http.MethodPut, base+"/floating-ips/"+f.ID+"/target", map[string]string{"type": "vm", "id": vm}, nil)
			return code == http.StatusOK, fmt.Sprint(code)
		})
		eventually(t, 2*time.Minute, "floating ip "+f.Address+" to be ready", func() (bool, string) {
			now := get(f.ID)
			return now.Status == "Ready", now.Status
		})
		t.Logf("%s on %s ready after %s", f.Address, vm, time.Since(start).Round(time.Second))
	}
	attach(clientIP, client.vm)
	// Detached while kube-ovn is still making the VPC's first gateway: the address must stay usable.
	e.mustCall(t, http.MethodPut, base+"/floating-ips/"+serverIP.ID+"/target", map[string]string{"type": "vm", "id": server.vm}, http.StatusOK, nil)
	e.mustCall(t, http.MethodDelete, base+"/floating-ips/"+serverIP.ID+"/target", nil, http.StatusOK, nil)
	attach(serverIP, server.vm)

	guest := e.openConsole(t, "platform", client.vm)
	guest.login()
	guest.waitForDefaultRoute()
	expectSSH := func(timeout time.Duration, when string, want bool) {
		t.Helper()
		open := !want
		for deadline := time.Now().Add(timeout); open != want && time.Now().Before(deadline); {
			rc, _ := guest.run("nc -w 3 "+serverIP.Address+" 22 </dev/null 2>/dev/null | grep -q SSH", 15*time.Second)
			open = rc == 0
		}
		if open != want {
			t.Fatalf("%s: ssh to the floating ip open=%v, want %v", when, open, want)
		}
		t.Logf("%s: ssh open=%v", when, open)
	}
	if rc, out := guest.run("ping -c 2 -W 3 8.8.8.8", 20*time.Second); rc != 0 {
		t.Errorf("a vm with a floating ip must reach the internet: %s", out)
	}
	expectSSH(20*time.Second, "default group", false)

	var groups struct {
		Data []groupView `json:"data"`
	}
	e.mustCall(t, http.MethodGet, base+"/security-groups?networkId="+server.network, nil, http.StatusOK, &groups)
	rules := base + "/security-groups/" + groups.Data[0].ID + "/rules"
	// Only the client's own floating IP is let in, so this also shows that the server sees the real source.
	e.mustCall(t, http.MethodPost, rules, map[string]any{"direction": "inbound", "protocol": "tcp", "portMin": 22, "portMax": 22, "remoteCidr": clientIP.Address + "/32"}, http.StatusCreated, nil)
	expectSSH(4*time.Minute, "the client's floating ip allowed", true)

	// Another public subnet rewrites the VPC's routes.
	e.mustCall(t, http.MethodPost, base+"/networks/"+server.network+"/subnets", map[string]string{"name": "b", "cidr": fmt.Sprintf("10.%d.2.0/24", octet+1), "type": "public"}, http.StatusCreated, nil)
	time.Sleep(5 * time.Second)
	expectSSH(30*time.Second, "after adding a public subnet", true)

	e.mustCall(t, http.MethodDelete, base+"/floating-ips/"+serverIP.ID+"/target", nil, http.StatusOK, nil)
	expectSSH(30*time.Second, "detached", false)
	attach(serverIP, server.vm)
	expectSSH(time.Minute, "attached again", true)

	// Deleting a VM leaves its floating IP to the project and nothing in the cluster.
	guest.conn.Close()
	e.deleteVM(t, "platform", server.vm)
	if f := get(serverIP.ID); f.Status != "Available" || f.Target != nil {
		t.Errorf("after the vm is gone: %+v", f)
	}
	e.mustCall(t, http.MethodDelete, base+"/floating-ips/"+clientIP.ID+"/target", nil, http.StatusOK, nil)
	eventually(t, time.Minute, "gateways, eips and rules to be gone", func() (bool, string) {
		var left []string
		for name := range ourObjects() {
			if !before[name] {
				left = append(left, name)
			}
		}
		return len(left) == 0, strings.Join(left, " ")
	})
}
