//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	containerNamespace = "fjord-containers"
	webImage           = "docker.io/library/nginx:1.27-alpine"
	newWebImage        = "docker.io/library/nginx:1.28-alpine"
	noShellImage       = "registry.k8s.io/pause:3.10"
)

type containerView struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	PrivateIP    string `json:"privateIp"`
	Image        string `json:"image"`
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	Message      string `json:"message"`
	ExitCode     *int   `json:"exitCode"`
	RestartCount int    `json:"restartCount"`
	FloatingIP   *struct {
		Address string `json:"address"`
	} `json:"floatingIp"`
}

type containers struct {
	lbCluster
	t    *testing.T
	base string
}

func (c containers) create(name, subnetID string, more map[string]any) containerView {
	c.t.Helper()
	body := map[string]any{"name": name, "image": webImage, "cpuMillis": 250, "memoryBytes": 256 << 20, "subnetId": subnetID}
	for key, value := range more {
		body[key] = value
	}
	var out struct {
		Data containerView `json:"data"`
	}
	c.mustCall(c.t, http.MethodPost, c.base+"/containers", body, http.StatusCreated, &out)
	return out.Data
}

func (c containers) read(id string) containerView {
	c.t.Helper()
	var out struct {
		Data containerView `json:"data"`
	}
	c.mustCall(c.t, http.MethodGet, c.base+"/containers/"+id, nil, http.StatusOK, &out)
	return out.Data
}

// change asks for something and, as the answer comes before it is done, waits for a status.
func (c containers) change(id, method, path string, body any, status string) containerView {
	c.t.Helper()
	c.mustCall(c.t, method, c.base+"/containers/"+id+path, body, http.StatusAccepted, nil)
	start := time.Now()
	now := c.wait(id, status)
	c.t.Logf("%s%s to %s: %s", now.Name, path, status, time.Since(start).Round(time.Second))
	return now
}

func (c containers) wait(id, status string) containerView {
	c.t.Helper()
	var now containerView
	within(c.t, 3*time.Minute, "container "+id+" to be "+status, func() (bool, string) {
		now = c.read(id)
		return now.Status == status, fmt.Sprintf("%+v", now)
	})
	return now
}

func (c containers) shell(id string) *console {
	c.t.Helper()
	shell := c.openStream(c.t, c.base+"/containers/"+id+"/console/stream")
	if shell.waitFor(30*time.Second, "# ") == "" {
		c.t.Fatalf("no prompt: %q, closed with %d", shell.buf.String(), shell.closeCode)
	}
	return shell
}

// deleteAll deletes a VPC's containers and waits until their records are gone, which is when a subnet can be deleted.
func (c containers) deleteAll(networkID string) {
	c.t.Helper()
	retry(c.t, "deleting the containers of "+networkID, func() (bool, string) {
		var list struct {
			Data []containerView `json:"data"`
		}
		status, err := c.request(http.MethodGet, c.base+"/containers?networkId="+networkID, nil, &list)
		if err != nil || status != http.StatusOK {
			return false, fmt.Sprintf("list: %d %v", status, err)
		}
		for _, x := range list.Data {
			if x.Status != "Deleting" {
				_, _ = c.request(http.MethodDelete, c.base+"/containers/"+x.ID, nil, nil)
			}
		}
		return len(list.Data) == 0, fmt.Sprintf("%+v", list.Data)
	})
}

// TestContainers runs containers next to a VM: what reaches what, the shell and the logs, a load balancer and a
// floating IP in front of one, and every change a user can make to one.
func TestContainers(t *testing.T) {
	e := newEnv(t)
	var health struct {
		Containers  bool `json:"containers"`
		FloatingIPs bool `json:"floatingIps"`
	}
	e.call(t, http.MethodGet, "/health", nil, &health)
	if !health.Containers {
		t.Skip("the cluster runs no containers")
	}
	const project, base = "platform", "/projects/platform"
	c := containers{newLBCluster(t, e), t, base}
	started := time.Now()
	name := fmt.Sprintf("ctr%d", started.Unix()%100000)
	octet := 152 + 2*rand.Intn(20) // between the other tests' ranges

	createNetwork := func(name string, octet int) (network, subnet string) {
		t.Helper()
		id := project + "-" + name
		t.Cleanup(func() { e.deleteNetwork(t, base+"/networks/"+id) })
		t.Cleanup(func() { e.deleteSubnets(t, base+"/networks/"+id+"/subnets") })
		t.Cleanup(func() { c.deleteAll(id) })
		e.mustCall(t, http.MethodPost, base+"/networks", map[string]any{
			"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet),
			"subnets": []map[string]string{{"name": "a", "cidr": fmt.Sprintf("10.%d.1.0/24", octet), "type": "public"}},
		}, http.StatusCreated, nil)
		return id, id + "-a"
	}
	network, subnet := createNetwork(name, octet)
	outside, outsideSubnet := createNetwork(name+"-out", octet+1)
	vm := e.createVM(t, project, name+"-vm", subnet)
	t.Cleanup(func() { e.deleteLoadBalancers(t, base, network) })

	const password = `pa$$word $(HOME) "x" 한글`
	web := c.create("web", subnet, map[string]any{"env": []map[string]string{{"name": "PASSWORD", "value": password}}})
	// The others start meanwhile, all on the one node that has Kata.
	client := c.create("client", outsideSubnet, nil)
	job := c.create("job", subnet, map[string]any{"restartPolicy": "never", "command": []string{"sh", "-c", `echo "$((40+2)) $1"; exit 3`, "sh", "$(PATH)"}})
	broken := c.create("broken", subnet, map[string]any{"command": []string{"/no/such/program"}})
	bare := c.create("bare", subnet, map[string]any{"image": noShellImage})

	c.wait(web.ID, "Running")
	t.Logf("create to Running: %s", time.Since(started).Round(time.Second))
	if now := c.wait(job.ID, "Exited"); now.ExitCode == nil || *now.ExitCode != 3 {
		t.Errorf("the job ended with %v, want 3", now.ExitCode)
	}
	if status, out := c.logs(job.ID); status != http.StatusOK || out != "42 $(PATH)\n" {
		t.Errorf("log of the job: %d %q", status, out)
	}
	// It is done for good, even when its pod goes away.
	time.Sleep(20 * time.Second) // the loop saves that it ended
	if err := c.core.CoreV1().Pods(containerNamespace).Delete(context.Background(), "fjord-"+job.ID, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second)
	if now := c.wait(job.ID, "Exited"); now.ExitCode == nil || *now.ExitCode != 3 {
		t.Errorf("the job whose pod is gone: %+v", now)
	}
	if now := c.wait(broken.ID, "Error"); now.Reason != "START_FAILED" {
		t.Errorf("a program that is not there: %+v", now)
	} else {
		if now.Message != "the file /no/such/program was not found" {
			t.Errorf("a program that is not there: %q", now.Message)
		}
	}
	c.wait(bare.ID, "Running")
	noShell := e.openStream(t, base+"/containers/"+bare.ID+"/console/stream")
	noShell.waitFor(30*time.Second, "never")
	if noShell.closeCode != 4404 {
		t.Errorf("console of an image without a shell: closed with %d, want 4404 (%q)", noShell.closeCode, noShell.buf.String())
	}

	// The shell.
	shell := c.shell(web.ID)
	if err := shell.conn.WriteMessage(websocket.TextMessage, []byte(`{"cols":101,"rows":33}`)); err != nil {
		t.Fatal(err)
	}
	within(t, 10*time.Second, "the window size to arrive", func() (bool, string) {
		_, out := shell.run("stty size", 10*time.Second)
		return strings.Contains(out, "33 101"), out
	})
	if _, out := shell.run("printenv PASSWORD", 10*time.Second); !strings.Contains(out, password+"\n") {
		t.Errorf("PASSWORD is %q, want %q", out, password)
	}
	shell.send("sleep 100\n")
	time.Sleep(time.Second)
	shell.send("\x03")
	if rc, _ := shell.run("true", 10*time.Second); rc != 0 {
		t.Errorf("after ctrl+c: %d", rc)
	}
	_, kernel := shell.run("uname -r", 10*time.Second)
	nodes, err := c.core.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes.Items {
		if strings.Contains(kernel, node.Status.NodeInfo.KernelVersion) {
			t.Errorf("the container shares the kernel of %s", node.Name)
		}
	}

	// What it reaches: the Internet, a VM of its VPC, but neither the cluster nor another VPC.
	reach := func(from *console, address string, port int) bool {
		t.Helper()
		rc, _ := from.run(fmt.Sprintf("nc -z -w 3 %s %d", address, port), 15*time.Second)
		return rc == 0
	}
	if rc, out := shell.run("curl -sS -m 10 -o /dev/null https://www.cloudflare.com", 20*time.Second); rc != 0 {
		t.Errorf("no way out: %s", out)
	}
	for _, x := range []struct {
		what, address string
		port          int
	}{{"the api server", "10.96.0.1", 443}, {"another vpc", client.PrivateIP, 80}, {"the node", nodeIP(nodes.Items), 10250}} {
		if x.what == "another vpc" {
			c.wait(client.ID, "Running")
		}
		if reach(shell, x.address, x.port) {
			t.Errorf("the container reaches %s at %s:%d", x.what, x.address, x.port)
		}
	}
	e.waitRunning(t, project, vm)
	guest := e.openConsole(t, project, vm)
	guest.login()
	guest.waitForDefaultRoute()
	if rc, out := guest.run("curl -sf -m 5 -o /dev/null http://"+web.PrivateIP, 15*time.Second); rc != 0 {
		t.Errorf("vm to container: %s", out)
	}
	_, out := guest.run("ip -4 -o addr show eth0", 10*time.Second)
	if !reach(shell, address(out), 22) {
		t.Errorf("container to vm: %s", out)
	}

	// The VPC's DNS server, when there is one, knows the VM by its name.
	if _, conf := shell.run("cat /etc/resolv.conf", 10*time.Second); strings.Contains(conf, "vpc.internal") {
		within(t, time.Minute, "the container to find the vm by name", func() (bool, string) {
			rc, found := shell.run("getent hosts "+name+"-vm", 15*time.Second)
			return rc == 0 && strings.Contains(found, address(out)), found
		})
	} else {
		t.Log("no vpc dns server")
	}

	// Its log, line by line as it is written.
	lines := c.follow(web.ID)
	guest.run("curl -s -m 5 http://"+web.PrivateIP+"/marker-1", 15*time.Second)
	if took := waitLine(lines, "/marker-1", 10*time.Second); took < 0 {
		t.Error("the line of a request does not arrive in the log")
	} else {
		t.Logf("a line arrives in the log after %s", took.Round(10*time.Millisecond))
	}

	// A security group of its own, without a restart.
	var group struct {
		Data groupView `json:"data"`
	}
	e.mustCall(t, http.MethodPost, base+"/security-groups", map[string]string{"name": "closed", "networkId": network}, http.StatusCreated, &group)
	setGroups := func(id string) {
		t.Helper()
		e.mustCall(t, http.MethodPut, base+"/containers/"+web.ID+"/security-groups", map[string]any{"securityGroupIds": []string{id}}, http.StatusOK, nil)
	}
	var groups struct {
		Data []groupView `json:"data"`
	}
	e.mustCall(t, http.MethodGet, base+"/security-groups?networkId="+network, nil, http.StatusOK, &groups)
	defaultID := groups.Data[slices.IndexFunc(groups.Data, func(g groupView) bool { return g.IsDefault })].ID
	expect := func(from *console, url, when string, want bool) {
		t.Helper()
		took := within(t, time.Minute, fmt.Sprintf("%s: open=%v", when, want), func() (bool, string) {
			rc, _ := from.run("curl -sf -m 3 -o /dev/null "+url, 15*time.Second)
			return (rc == 0) == want, fmt.Sprintf("curl exit status %d", rc)
		})
		t.Logf("%s: open=%v after %s", when, want, took)
	}
	setGroups(group.Data.ID)
	expect(guest, "http://"+web.PrivateIP, "a group that lets nobody in", false)
	setGroups(defaultID)
	expect(guest, "http://"+web.PrivateIP, "the default group again", true)

	// Behind a load balancer, together with the VM's SSH as an unhealthy web server.
	var lb struct {
		Data lbView `json:"data"`
	}
	e.mustCall(t, http.MethodPost, base+"/load-balancers", map[string]any{
		"name": "front", "subnetId": subnet, "listeners": []map[string]any{{"port": 8000, "targetPort": 80, "vmIds": []string{vm}, "containerIds": []string{web.ID}}},
	}, http.StatusCreated, &lb)
	e.mustCall(t, http.MethodPost, base+"/security-groups/"+defaultID+"/rules", newRule(map[string]any{
		"direction": "inbound", "protocol": "tcp", "portMin": 80, "portMax": 80, "remoteCidr": "0.0.0.0/0",
	}), http.StatusCreated, nil)
	target := func() lbTargetView {
		t.Helper()
		var now struct {
			Data lbView `json:"data"`
		}
		e.mustCall(t, http.MethodGet, base+"/load-balancers/"+lb.Data.ID, nil, http.StatusOK, &now)
		for _, x := range now.Data.Listeners[0].Targets {
			if x.ContainerID == web.ID {
				return x
			}
		}
		return lbTargetView{}
	}
	waitTarget := func(status string) {
		t.Helper()
		took := within(t, 2*time.Minute, "the target to be "+status, func() (bool, string) { x := target(); return x.Status == status, fmt.Sprintf("%+v", x) })
		t.Logf("target %s after %s", status, took)
	}
	waitTarget("healthy")
	front := fmt.Sprintf("http://%s:8000", lb.Data.PrivateIP)
	expect(guest, front, "through the load balancer", true)

	// From outside: a container in another VPC, both with floating IPs.
	if health.FloatingIPs {
		attach := func(id string) string {
			t.Helper()
			var f struct {
				Data floatingIPView `json:"data"`
			}
			e.mustCall(t, http.MethodPost, base+"/floating-ips", nil, http.StatusCreated, &f)
			t.Cleanup(func() { e.releaseFloatingIP(t, base, f.Data.ID) })
			e.mustCall(t, http.MethodPut, base+"/floating-ips/"+f.Data.ID+"/target", map[string]string{"type": "container", "id": id}, http.StatusOK, nil)
			return f.Data.Address
		}
		address := attach(web.ID)
		attach(client.ID)
		if now := c.read(web.ID); now.FloatingIP == nil || now.FloatingIP.Address != address {
			t.Errorf("the container shows floating ip %+v, want %s", now.FloatingIP, address)
		}
		expect(c.shell(client.ID), "http://"+address, "through the floating ip", true)
	}

	// Changes. The address stays, and the old one is always gone before the new one starts.
	unchanged := func(now containerView, what string) {
		t.Helper()
		if now.PrivateIP != web.PrivateIP {
			t.Errorf("%s: address %s, was %s", what, now.PrivateIP, web.PrivateIP)
		}
		expect(guest, "http://"+web.PrivateIP, what, true)
	}
	before := time.Now()
	c.mustCall(t, http.MethodPost, base+"/containers/"+web.ID+"/restart", nil, http.StatusAccepted, nil)
	if now := c.read(web.ID); now.Status != "Restarting" {
		t.Errorf("right after restart: %s", now.Status)
	}
	unchanged(c.wait(web.ID, "Running"), "restarted")
	t.Logf("restart: %s", time.Since(before).Round(time.Second))
	if now := c.change(web.ID, http.MethodPut, "/image", map[string]string{"image": webImage + "-none"}, "Error"); now.Reason != "IMAGE_PULL_FAILED" {
		t.Errorf("a tag that is not there: %+v", now)
	}
	unchanged(c.change(web.ID, http.MethodPut, "/image", map[string]string{"image": newWebImage}, "Running"), "another image")
	if rc, out := guest.run("curl -sI -m 5 http://"+web.PrivateIP+" | grep -i 'nginx/1.28'", 15*time.Second); rc != 0 {
		t.Errorf("the old image answers: %s", out)
	}
	c.change(web.ID, http.MethodPost, "/stop", nil, "Stopped")
	if held := c.addressTraces(t, web.PrivateIP, subnet); !slices.Contains(held, "reserved address") {
		t.Errorf("the address of a stopped container is held by %v only", held)
	}
	waitTarget("unhealthy")
	unchanged(c.change(web.ID, http.MethodPost, "/start", nil, "Running"), "started")
	waitTarget("healthy")

	// A browser that goes away without a word: its shell ends, and what runs in it.
	shell = c.shell(web.ID)
	lost, idle := c.shell(web.ID), c.shell(web.ID)
	lost.send("sleep 4242\n")
	time.Sleep(time.Second)
	_ = lost.conn.UnderlyingConn().Close()
	_ = idle.conn.UnderlyingConn().Close()
	took := within(t, time.Minute, "the shells of lost consoles to end", func() (bool, string) {
		_, out := shell.run("ps | grep -c '[s]leep 4242\\|[k]loudia-console'", 20*time.Second)
		return strings.Contains(out, "\n1\n"), out // the console that asks is left
	})
	t.Logf("shells of lost consoles end after %s", took)

	// Deleting takes it off the load balancer and the floating IP, and frees the address.
	if status := e.call(t, http.MethodDelete, base+"/networks/"+network+"/subnets/"+subnet, nil, nil); status != http.StatusConflict {
		t.Errorf("deleting a subnet with containers: %d", status)
	}
	before = time.Now()
	e.mustCall(t, http.MethodDelete, base+"/containers/"+web.ID, nil, http.StatusAccepted, nil)
	t.Logf("delete answered after %s", time.Since(before).Round(100*time.Millisecond))
	if x := target(); x.ContainerID != "" {
		t.Errorf("still a target: %+v", x)
	}
	within(t, 2*time.Minute, "the container to be gone", func() (bool, string) {
		status := e.call(t, http.MethodGet, base+"/containers/"+web.ID, nil, nil)
		return status == http.StatusNotFound, fmt.Sprint(status)
	})
	t.Logf("delete: %s", time.Since(before).Round(time.Second))
	if _, err := c.core.CoreV1().Pods(containerNamespace).Get(context.Background(), "fjord-"+web.ID, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("its pod: %v", err)
	}
	within(t, 30*time.Second, "the address to be free", func() (bool, string) {
		held := c.addressTraces(t, web.PrivateIP, subnet)
		return len(held) == 0, strings.Join(held, ", ")
	})
	c.deleteAll(network)
	c.deleteAll(outside)
	t.Logf("whole test: %s", time.Since(started).Round(time.Second))
}

// logs returns the log of a container as it is.
func (c containers) logs(id string) (int, string) {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodGet, c.api+c.base+"/containers/"+id+"/logs", nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.AddCookie(c.session)
	resp, err := apiClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out strings.Builder
	for scanner := bufio.NewScanner(resp.Body); scanner.Scan(); {
		out.WriteString(scanner.Text() + "\n")
	}
	return resp.StatusCode, out.String()
}

// follow sends the lines of a container's log as they come.
func (c containers) follow(id string) <-chan string {
	c.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c.t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.api+c.base+"/containers/"+id+"/logs?follow=1", nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.AddCookie(c.session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		c.t.Fatalf("follow the log: %v %v", resp, err)
	}
	lines := make(chan string, 1000)
	go func() {
		defer resp.Body.Close()
		defer close(lines)
		for scanner := bufio.NewScanner(resp.Body); scanner.Scan(); {
			lines <- scanner.Text()
		}
	}()
	return lines
}

// waitLine returns how long it took until a line with text came, negative when none did.
func waitLine(lines <-chan string, text string, timeout time.Duration) time.Duration {
	start, deadline := time.Now(), time.After(timeout)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return -1
			}
			if strings.Contains(line, text) {
				return time.Since(start)
			}
		case <-deadline:
			return -1
		}
	}
}

func nodeIP(nodes []corev1.Node) string {
	for _, a := range nodes[0].Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			return a.Address
		}
	}
	return ""
}

// address takes the address out of a line of "ip -4 -o addr".
func address(line string) string {
	_, rest, _ := strings.Cut(line, "inet ")
	ip, _, _ := strings.Cut(rest, "/")
	return ip
}
