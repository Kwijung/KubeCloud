//go:build e2e

package e2e

import (
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"testing"
	"time"
)

// VMs of a VPC find each other by name, in public and private subnets, also after the DNS server moved to another
// subnet; a VM that is gone is no longer found.
func TestVPCDNS(t *testing.T) {
	e := newEnv(t)
	e.requireVPCNetworking(t)
	const project = "platform"
	octet := 50 + rand.Intn(10)
	name := fmt.Sprintf("e2edns%d", time.Now().Unix()%100000)
	networkID := project + "-" + name
	base := "/projects/" + project
	e.mustCall(t, http.MethodPost, base+"/networks", map[string]string{"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet)}, http.StatusCreated, nil)
	t.Cleanup(func() { e.deleteNetwork(t, base+"/networks/"+networkID) })
	subnetPath := base + "/networks/" + networkID + "/subnets"
	t.Cleanup(func() { e.deleteSubnets(t, subnetPath) })
	// The first subnet gets the DNS server.
	for i, s := range []struct{ name, kind string }{{"first", "private"}, {"pub", "public"}, {"priv", "private"}} {
		e.mustCall(t, http.MethodPost, subnetPath, map[string]string{
			"name": s.name, "cidr": fmt.Sprintf("10.%d.%d.0/24", octet, i+1), "type": s.kind}, http.StatusCreated, nil)
	}
	pubVM := e.createVM(t, project, name+"-pub", networkID+"-pub")
	privVM := e.createVM(t, project, name+"-priv", networkID+"-priv")
	e.waitRunning(t, project, pubVM)
	e.waitRunning(t, project, privVM)

	var detail struct {
		Data struct {
			InternalName string `json:"internalName"`
			IP           string `json:"vmiIp"`
		} `json:"data"`
	}
	addresses := map[string]string{}
	for _, id := range []string{pubVM, privVM} {
		e.mustCall(t, http.MethodGet, base+"/vms/"+id, nil, http.StatusOK, &detail)
		if want := strings.TrimPrefix(id, project+"-") + ".vpc.internal"; detail.Data.InternalName != want {
			t.Errorf("internal name %q, want %q", detail.Data.InternalName, want)
		}
		addresses[id] = detail.Data.IP
	}

	pub, priv := e.openConsole(t, project, pubVM), e.openConsole(t, project, privVM)
	for _, c := range []*console{pub, priv} {
		c.login()
		c.waitForDefaultRoute()
	}
	finds := func(c *console, who, target, want string) {
		t.Helper()
		eventually(t, time.Minute, who+" finds "+target, func() (bool, string) {
			rc, out := c.run("nslookup -type=a "+target, 20*time.Second)
			return rc == 0 && strings.Contains(out, want), out
		})
	}
	both := func() {
		t.Helper()
		finds(pub, "public VM", name+"-priv.vpc.internal", addresses[privVM])
		finds(priv, "private VM", name+"-pub.vpc.internal", addresses[pubVM])
		finds(priv, "private VM", "cirros-cloud.net", "Name:")
	}
	both()
	// Without the domain, as a program would.
	if rc, out := pub.run("ping -c 1 -W 3 "+name+"-priv", 30*time.Second); rc != 0 {
		t.Errorf("ping by short name: %s", out)
	}
	if rc, out := priv.run("nslookup -type=a nothere.vpc.internal", 20*time.Second); rc == 0 || !strings.Contains(out, "NXDOMAIN") {
		t.Errorf("a name nobody has: %d %s", rc, out)
	}

	// The server's subnet can be deleted; the server moves first.
	e.deleteUntilGone(t, subnetPath+"/"+networkID+"-first")
	eventually(t, 90*time.Second, "dns server in another subnet", func() (bool, string) {
		d, err := e.get(t, gvrDeployment, vmNamespace, "kloudia-vpc-"+networkID+"-dns")
		if err != nil {
			return false, err.Error()
		}
		status, _ := d.Object["status"].(map[string]any)
		return fmt.Sprint(status["readyReplicas"]) == "1", fmt.Sprint(status)
	})
	both()

	e.deleteVM(t, project, privVM)
	eventually(t, time.Minute, "deleted VM's name gone", func() (bool, string) {
		_, out := pub.run("nslookup -type=a "+name+"-priv.vpc.internal", 20*time.Second)
		return strings.Contains(out, "NXDOMAIN"), out
	})
}
