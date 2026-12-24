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

// A VM has the private IP chosen for it, also after a stop and a start. No other VM gets that address until the
// VM is deleted.
func TestChosenPrivateIP(t *testing.T) {
	e := newEnv(t)
	e.requireVPCNetworking(t)
	const project = "platform"
	octet := 100 + rand.Intn(9)
	name := fmt.Sprintf("e2eip%d", time.Now().Unix()%100000)
	networkID := project + "-" + name
	base := "/projects/" + project
	e.mustCall(t, http.MethodPost, base+"/networks", map[string]any{"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet),
		"subnets": []map[string]string{{"name": "a", "cidr": fmt.Sprintf("10.%d.1.0/24", octet)}}}, http.StatusCreated, nil)
	t.Cleanup(func() { e.deleteNetwork(t, base+"/networks/"+networkID) })
	t.Cleanup(func() { e.deleteSubnets(t, base+"/networks/"+networkID+"/subnets") })

	// The address the network would give out first, so it only stays free when it is reserved.
	ip := fmt.Sprintf("10.%d.1.2", octet)
	vm := e.createVMAt(t, project, name+"-chosen", networkID+"-a", ip)
	other := e.createVM(t, project, name+"-any", networkID+"-a")
	address := func(id string) string {
		var detail struct {
			Data struct {
				IP string `json:"vmiIp"`
			} `json:"data"`
		}
		e.mustCall(t, http.MethodGet, base+"/vms/"+id, nil, http.StatusOK, &detail)
		return detail.Data.IP
	}
	e.waitRunning(t, project, vm)
	e.waitRunning(t, project, other)
	if got := address(vm); got != ip {
		t.Errorf("the VM has %s, want %s", got, ip)
	}
	if got := address(other); got == ip || got == "" {
		t.Errorf("the other VM has %q", got)
	}
	c := e.openConsole(t, project, vm)
	c.login()
	c.waitForDefaultRoute()
	if _, out := c.run("ip -4 addr", 20*time.Second); !strings.Contains(out, ip+"/") {
		t.Errorf("the guest does not have %s: %s", ip, out)
	}

	if code := e.call(t, http.MethodPost, base+"/vms", map[string]any{"name": name + "-dup", "imageId": "platform-cirros",
		"machineTypeId": "small", "subnetId": networkID + "-a", "privateIp": address(other)}, nil); code != http.StatusConflict {
		t.Errorf("a VM with the address the network gave another: %d", code)
	}
	refused := func(when string) {
		t.Helper()
		if code := e.call(t, http.MethodPost, base+"/vms", map[string]any{"name": name + "-dup", "imageId": "platform-cirros",
			"machineTypeId": "small", "subnetId": networkID + "-a", "privateIp": ip}, nil); code != http.StatusConflict {
			t.Errorf("a second VM with the address while the first is %s: %d", when, code)
		}
	}
	refused("on")
	e.mustCall(t, http.MethodPost, base+"/vms/"+vm+"/stop", nil, http.StatusAccepted, nil)
	eventually(t, 2*time.Minute, "vm off", func() (bool, string) {
		_, err := e.get(t, gvrVMI, vmNamespace, vm)
		return err != nil, fmt.Sprint(err)
	})
	refused("off")
	e.mustCall(t, http.MethodPost, base+"/vms/"+vm+"/start", nil, http.StatusAccepted, nil)
	e.waitRunning(t, project, vm)
	if got := address(vm); got != ip {
		t.Errorf("after a restart the VM has %s, want %s", got, ip)
	}

	e.deleteVM(t, project, vm)
	var again string
	eventually(t, 2*time.Minute, "the address free again", func() (bool, string) {
		code := e.call(t, http.MethodPost, base+"/vms", map[string]any{"name": name + "-again", "imageId": "platform-cirros",
			"machineTypeId": "small", "subnetId": networkID + "-a", "privateIp": ip}, nil)
		return code == http.StatusCreated, fmt.Sprint(code)
	})
	again = project + "-" + name + "-again"
	t.Cleanup(func() { e.deleteVM(t, project, again) })
	e.waitRunning(t, project, again)
	if got := address(again); got != ip {
		t.Errorf("the next VM has %s, want %s", got, ip)
	}
}
