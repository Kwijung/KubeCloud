//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

var (
	gvrDeployment = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	gvrConfigMap  = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	gvrSubnet     = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "subnets"}
	gvrOVNIP      = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "ips"}
)

type lbTargetView struct {
	VMID        string `json:"vmId"`
	ContainerID string `json:"containerId"`
	PrivateIP   string `json:"privateIp"`
	Status      string `json:"status"`
	Blocked     bool   `json:"blockedBySecurityGroup"`
}

type lbView struct {
	ID         string `json:"id"`
	PrivateIP  string `json:"privateIp"`
	Status     string `json:"status"`
	FloatingIP *struct {
		Address string `json:"address"`
	} `json:"floatingIp"`
	Listeners []struct {
		Port    int            `json:"port"`
		Targets []lbTargetView `json:"targets"`
	} `json:"listeners"`
}

// target is a VM's state on a listener. It is empty when the VM is not a target there.
func (lb lbView) target(port int, vm string) lbTargetView {
	for _, l := range lb.Listeners {
		for _, target := range l.Targets {
			if l.Port == port && target.VMID == vm {
				return target
			}
		}
	}
	return lbTargetView{}
}

// all reports whether the load balancer has count targets over all its listeners and each satisfies ok.
func (lb lbView) all(count int, ok func(lbTargetView) bool) bool {
	n := 0
	for _, l := range lb.Listeners {
		for _, target := range l.Targets {
			if !ok(target) {
				return false
			}
			n++
		}
	}
	return n == count
}

// within is eventually with a check every second, for measuring; it returns how long the wait took.
func within(t *testing.T, timeout time.Duration, what string, check func() (bool, string)) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		ok, state := check()
		if ok {
			return time.Since(start).Round(time.Second)
		}
		if time.Since(start) > timeout {
			t.Fatalf("timed out after %s waiting for %s (last state: %s)", timeout, what, state)
		}
		time.Sleep(time.Second)
	}
}

// lbCluster looks at load balancers from the cluster's side.
type lbCluster struct {
	*env
	core kubernetes.Interface
}

func newLBCluster(t *testing.T, e *env) lbCluster {
	t.Helper()
	cfg, err := clientcmd.BuildConfigFromFlags("", os.Getenv("KUBECONFIG"))
	if err != nil {
		t.Fatalf("kubeconfig: %v", err)
	}
	cfg.Timeout = 30 * time.Second
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("kubernetes client: %v", err)
	}
	return lbCluster{env: e, core: core}
}

// pods lists the pods of a load balancer, those shutting down included.
func (c lbCluster) pods(t *testing.T, lbID string) []corev1.Pod {
	t.Helper()
	list, err := c.core.CoreV1().Pods(vmNamespace).List(context.Background(), metav1.ListOptions{LabelSelector: "kloudia.io/load-balancer-id=" + lbID})
	if err != nil {
		t.Fatalf("list pods of %s: %v", lbID, err)
	}
	return list.Items
}

// log returns the log of a load balancer's only pod, of the last seconds or all of it when that is 0.
func (c lbCluster) log(t *testing.T, lbID string, seconds int64) string {
	t.Helper()
	pods := c.pods(t, lbID)
	if len(pods) != 1 {
		t.Fatalf("load balancer %s has %d pods, want 1", lbID, len(pods))
	}
	options := &corev1.PodLogOptions{}
	if seconds > 0 {
		options.SinceSeconds = &seconds
	}
	stream, err := c.core.CoreV1().Pods(vmNamespace).GetLogs(pods[0].Name, options).Stream(context.Background())
	if err != nil {
		t.Fatalf("log of %s: %v", pods[0].Name, err)
	}
	defer stream.Close()
	raw, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("log of %s: %v", pods[0].Name, err)
	}
	return string(raw)
}

func (c lbCluster) reloads(t *testing.T, lbID string) int {
	t.Helper()
	return strings.Count(c.log(t, lbID, 0), "reload requested")
}

// checkLog fails the test when a config was refused or a config change cut the open connections. The pod does
// that when it uses much memory, which it does not here, or when it cannot read how much it uses.
func (c lbCluster) checkLog(t *testing.T, lbID string) {
	t.Helper()
	log := c.log(t, lbID, 0)
	if !strings.Contains(log, "reload requested") {
		t.Errorf("the pod of %s never took a new config, so its log shows nothing about that", lbID)
	}
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "memory in use") || strings.Contains(line, "config refused") {
			t.Errorf("log of %s: %s", lbID, line)
		}
	}
}

// traces names what the cluster holds of a load balancer in a subnet.
func (c lbCluster) traces(t *testing.T, lb lbView, subnetID string) []string {
	t.Helper()
	found := []string{}
	name := "kloudia-" + lb.ID
	for _, o := range []struct {
		kind, namespace string
		gvr             schema.GroupVersionResource
	}{{"Deployment", vmNamespace, gvrDeployment}, {"ConfigMap", vmNamespace, gvrConfigMap}, {"SecurityGroup", "", gvrSG}} {
		if _, err := c.get(t, o.gvr, o.namespace, name); err == nil {
			found = append(found, o.kind)
		} else if !apierrors.IsNotFound(err) {
			t.Fatalf("read %s %s: %v", o.kind, name, err)
		}
	}
	if len(c.pods(t, lb.ID)) > 0 {
		found = append(found, "Pod")
	}
	return append(found, c.addressTraces(t, lb.PrivateIP, subnetID)...)
}

// addressTraces names what keeps an address of a subnet from being given out.
func (c lbCluster) addressTraces(t *testing.T, address, subnetID string) []string {
	t.Helper()
	found := []string{}
	subnetName := "kloudia-subnet-" + subnetID
	ips, err := c.kube.Resource(gvrOVNIP).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list ip records: %v", err)
	}
	for _, ip := range ips.Items {
		held, _, _ := unstructured.NestedString(ip.Object, "spec", "v4IpAddress")
		subnet, _, _ := unstructured.NestedString(ip.Object, "spec", "subnet")
		if held == address && subnet == subnetName {
			found = append(found, "IP record")
		}
	}
	subnet, err := c.get(t, gvrSubnet, "", subnetName)
	if err != nil {
		t.Fatalf("read subnet %s: %v", subnetName, err)
	}
	if reserved, _, _ := unstructured.NestedStringSlice(subnet.Object, "spec", "excludeIps"); slices.Contains(reserved, address) {
		found = append(found, "reserved address")
	}
	return found
}

// waitSubnetGone waits until kube-ovn has let go of a deleted subnet, which it does not do while an address in
// it is still in use.
func (c lbCluster) waitSubnetGone(t *testing.T, subnetID string) {
	t.Helper()
	within(t, time.Minute, "subnet "+subnetID+" to leave the cluster", func() (bool, string) {
		_, err := c.get(t, gvrSubnet, "", "kloudia-subnet-"+subnetID)
		return apierrors.IsNotFound(err), fmt.Sprint(err)
	})
}

// deleteLoadBalancers deletes every load balancer of a VPC, also one whose creation answered with an error.
func (e *env) deleteLoadBalancers(t *testing.T, base, networkID string) {
	t.Helper()
	retry(t, "deleting the load balancers of "+networkID, func() (bool, string) {
		var list struct {
			Data []lbView `json:"data"`
		}
		status, err := e.request(http.MethodGet, base+"/load-balancers?networkId="+networkID, nil, &list)
		if err != nil || status != http.StatusOK {
			return false, fmt.Sprintf("list: %d %v", status, err)
		}
		left, last := 0, ""
		for _, lb := range list.Data {
			if gone, state := e.tryDelete(base + "/load-balancers/" + lb.ID); !gone {
				left++
				last = lb.ID + ": " + state
			}
		}
		return left == 0, last
	})
}

// count runs a command in a guest and counts the output lines that are exactly one of words.
func (c *console) count(cmd string, timeout time.Duration, words ...string) map[string]int {
	_, out := c.run(cmd, timeout)
	counts := map[string]int{}
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); slices.Contains(words, line) {
			counts[line]++
		}
	}
	return counts
}

// TestLoadBalancer runs two VMs behind a load balancer and calls it from one of them, and from a VM in another
// VPC through floating IPs. Each VM serves its own name on port 8080, so the caller sees who answered; listener
// 2222 leads to their SSH, which is back by itself after a VM was off.
func TestLoadBalancer(t *testing.T) {
	e := newEnv(t)
	e.requireVPCNetworking(t)
	var health struct {
		FloatingIPs bool `json:"floatingIps"`
	}
	e.call(t, http.MethodGet, "/health", nil, &health)
	if !health.FloatingIPs {
		t.Skip("the cluster has no floating IP range")
	}
	cluster := newLBCluster(t, e)
	const project, base = "platform", "/projects/platform"
	name := fmt.Sprintf("lb%d", time.Now().Unix()%100000)
	octet := 201 + rand.Intn(40) // past the other tests' ranges, before the cluster's 10.244.0.0/16
	started := time.Now()

	// Two VPCs, as a client outside the load balancer's VPC is needed. Public subnets: a CirrOS guest boots
	// slowly without a way out.
	network, outside := project+"-"+name, project+"-"+name+"-out"
	public, private := network+"-pub", network+"-priv"
	createNetwork := func(id, name string, octet int, subnets ...map[string]string) {
		t.Helper()
		for i, s := range subnets {
			s["cidr"] = fmt.Sprintf("10.%d.%d.0/24", octet, i+1)
		}
		// The cleanups go by ID, so a VPC of someone else must not have it.
		var networks struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		e.mustCall(t, http.MethodGet, base+"/networks", nil, http.StatusOK, &networks)
		for _, n := range networks.Data {
			if n.ID == id {
				t.Fatalf("vpc %s exists already", id)
			}
		}
		// Before the request, as an answer that gets lost would leave the VPC behind.
		t.Cleanup(func() { e.deleteNetwork(t, base+"/networks/"+id) })
		t.Cleanup(func() { e.deleteSubnets(t, base+"/networks/"+id+"/subnets") })
		e.mustCall(t, http.MethodPost, base+"/networks", map[string]any{
			"name": name, "cidr": fmt.Sprintf("10.%d.0.0/16", octet), "subnets": subnets,
		}, http.StatusCreated, nil)
	}
	createNetwork(network, name, octet, map[string]string{"name": "pub", "type": "public"}, map[string]string{"name": "priv", "type": "private"})
	createNetwork(outside, name+"-out", octet+1, map[string]string{"name": "pub", "type": "public"})

	vmA := e.createVM(t, project, name+"-a", public)
	vmB := e.createVM(t, project, name+"-b", public)
	client := e.createVM(t, project, name+"-c", outside+"-pub")
	// Cleanups run last to first: floating IPs, load balancers, VMs, subnets, VPCs. The VMs' own wait for one VM
	// after the other to be off, so all are told to stop here.
	t.Cleanup(func() {
		e.deleteLoadBalancers(t, base, network)
		for _, vm := range []string{vmA, vmB, client} {
			e.tryDelete(base + "/vms/" + vm)
		}
	})

	const web, ssh = 80, 2222
	listeners := func(algorithm string, cidrs []string, vms ...string) []map[string]any {
		return []map[string]any{
			{"port": web, "targetPort": 8080, "algorithm": algorithm, "allowedCidrs": cidrs, "vmIds": vms},
			{"port": ssh, "targetPort": 22, "vmIds": vms},
		}
	}
	anywhere := []string{"0.0.0.0/0"}
	getLB := func(id string) lbView {
		t.Helper()
		var lb struct {
			Data lbView `json:"data"`
		}
		e.mustCall(t, http.MethodGet, base+"/load-balancers/"+id, nil, http.StatusOK, &lb)
		return lb.Data
	}
	createLB := func(name, subnetID string) (lbView, time.Time) {
		t.Helper()
		start := time.Now()
		var lb struct {
			Data lbView `json:"data"`
		}
		e.mustCall(t, http.MethodPost, base+"/load-balancers", map[string]any{
			"name": name, "subnetId": subnetID, "listeners": listeners("round_robin", anywhere, vmA, vmB),
		}, http.StatusCreated, &lb)
		return lb.Data, start
	}
	waitReady := func(id string, start time.Time, where string) {
		t.Helper()
		within(t, 3*time.Minute, "the load balancer on a "+where+" subnet to be ready", func() (bool, string) {
			status := getLB(id).Status
			return status == "Ready", status
		})
		t.Logf("create to Ready, %s subnet: %s", where, time.Since(start).Round(time.Second))
	}

	// The VMs are still being made: the load balancers must take their addresses when they get them.
	lb, lbStart := createLB("main", public)
	internal, internalStart := createLB("internal", private)
	waitReady(lb.ID, lbStart, "public")
	waitReady(internal.ID, internalStart, "private")
	for _, x := range []struct {
		lb     lbView
		subnet string
	}{{lb, public}, {internal, private}} {
		// Also shows that the check after deleting looks for the right things.
		within(t, 30*time.Second, "all parts of load balancer "+x.lb.ID, func() (bool, string) {
			found := cluster.traces(t, x.lb, x.subnet)
			return len(found) == 6, strings.Join(found, ", ")
		})
	}
	listStart := time.Now()
	e.mustCall(t, http.MethodGet, base+"/load-balancers?networkId="+network, nil, http.StatusOK, nil)
	t.Logf("list of 2 load balancers: %s", time.Since(listStart).Round(time.Millisecond))

	for _, vm := range []string{vmA, vmB, client} {
		e.waitRunning(t, project, vm)
	}
	open := func(vm string) *console {
		t.Helper()
		guest := e.openConsole(t, project, vm)
		guest.login()
		return guest
	}
	const serve = "busybox httpd -f -p 8080 -h /tmp/www & echo $! >/tmp/httpd.pid"
	startServer := func(guest *console) {
		t.Helper()
		guest.run(serve, 10*time.Second)
		if rc, out := guest.run("sleep 1; curl -sf -m 3 http://127.0.0.1:8080/", 15*time.Second); rc != 0 {
			t.Fatalf("the test's web server does not answer in its own vm: %s", out)
		}
	}
	guestB := open(vmB)
	guestB.waitForDefaultRoute()
	guestB.run("mkdir -p /tmp/www && echo "+vmB+" >/tmp/www/index.html", 10*time.Second)
	startServer(guestB)
	guestB.conn.Close()
	guestA := open(vmA)
	guestA.waitForDefaultRoute()
	guestA.run("mkdir -p /tmp/www && echo "+vmA+" >/tmp/www/index.html", 10*time.Second)
	startServer(guestA)
	// reopenA is for after a long wait, as something on the way may have dropped the idle console.
	reopenA := func() {
		t.Helper()
		guestA.conn.Close()
		guestA = open(vmA)
	}

	// The default group only lets its own VMs in: the web servers can be reached, but not from a load balancer.
	refused := func(target lbTargetView) bool {
		return target.PrivateIP != "" && target.Blocked && target.Status == "unhealthy"
	}
	for _, id := range []string{lb.ID, internal.ID} {
		within(t, time.Minute, "the targets to be shown as blocked and unhealthy", func() (bool, string) {
			now := getLB(id)
			return now.all(4, refused), fmt.Sprintf("%+v", now.Listeners)
		})
	}
	if rc, out := guestA.run("curl -sf -m 5 http://"+getLB(lb.ID).target(web, vmB).PrivateIP+":8080/", 15*time.Second); rc != 0 {
		t.Fatalf("vms of the default group must reach each other: %s", out)
	}
	time.Sleep(12 * time.Second) // two good checks, 5 s apart, would make a target healthy
	if now := getLB(lb.ID); !now.all(4, refused) {
		t.Errorf("with only the default group: %+v", now.Listeners)
	}
	var groups struct {
		Data []groupView `json:"data"`
	}
	e.mustCall(t, http.MethodGet, base+"/security-groups?networkId="+network, nil, http.StatusOK, &groups)
	if len(groups.Data) != 1 {
		t.Fatalf("the load balancers' own groups must not be listed: %+v", groups.Data)
	}
	for _, source := range []string{lb.PrivateIP, internal.PrivateIP} {
		for _, port := range []int{8080, 22} {
			e.mustCall(t, http.MethodPost, base+"/security-groups/"+groups.Data[0].ID+"/rules", newRule(map[string]any{
				"direction": "inbound", "protocol": "tcp", "portMin": port, "portMax": port, "remoteCidr": source + "/32",
			}), http.StatusCreated, nil)
		}
	}
	for _, id := range []string{lb.ID, internal.ID} {
		took := within(t, time.Minute, "the targets to be healthy", func() (bool, string) {
			now := getLB(id)
			return now.all(4, func(target lbTargetView) bool { return target.Status == "healthy" && !target.Blocked }), fmt.Sprintf("%+v", now.Listeners)
		})
		t.Logf("%s: targets healthy %s after the rules", id, took)
	}

	fetch := func(address string) string { return "curl -sf -m 5 http://" + address + "/ || echo FAIL" }
	// answers makes ten connections one after the other and says how many each VM answered.
	answers := func(address, when string) map[string]int {
		t.Helper()
		got := guestA.count("for i in $(seq 10); do "+fetch(address)+"; done", time.Minute, vmA, vmB, "FAIL")
		t.Logf("%s: %v", when, got)
		if got[vmA]+got[vmB] != 10 {
			t.Fatalf("%s: %v, want 10 answers", when, got)
		}
		return got
	}
	// sshAnswers does the same on the SSH listener. One at a time: the SSH server limits connections that have
	// not logged in, and all come from the load balancer's address.
	sshAnswers := func(when string) {
		t.Helper()
		got := guestA.count(fmt.Sprintf("for i in $(seq 10); do sleep 1 | nc -w 3 %s %d | grep -q SSH && echo OK || echo FAIL; done", lb.PrivateIP, ssh), 90*time.Second, "OK", "FAIL")
		if got["OK"] != 10 {
			t.Fatalf("%s: ssh %v, want 10 answers", when, got)
		}
	}
	spread := func(got map[string]int, when string) {
		t.Helper()
		if got[vmA] < 4 || got[vmB] < 4 {
			t.Errorf("%s: %v, want about half each", when, got)
		}
	}
	setListeners := func(algorithm string, cidrs []string, vms ...string) {
		t.Helper()
		e.mustCall(t, http.MethodPut, base+"/load-balancers/"+lb.ID+"/listeners", map[string]any{"listeners": listeners(algorithm, cidrs, vms...)}, http.StatusOK, nil)
	}
	waitReload := func(before int) {
		t.Helper()
		took := within(t, 30*time.Second, "the pod to take the new config", func() (bool, string) {
			now := cluster.reloads(t, lb.ID)
			return now > before, fmt.Sprintf("%d reloads", now)
		})
		time.Sleep(2 * time.Second) // the new process takes over
		t.Logf("config taken after %s", took)
	}
	// throughChange changes the algorithm and connects 30 times over ten seconds, starting at once, which
	// covers the moment the pod switches to the new config.
	throughChange := func(algorithm, when string) {
		t.Helper()
		before := cluster.reloads(t, lb.ID)
		setListeners(algorithm, anywhere, vmA, vmB)
		got := guestA.count("for i in $(seq 10); do for j in 1 2 3; do "+fetch(lb.PrivateIP)+"; done; sleep 1; done", 3*time.Minute, vmA, vmB, "FAIL")
		t.Logf("%s: %v", when, got)
		if got[vmA] != 30 {
			t.Fatalf("%s: %v, want all 30 answered by the vm that is up", when, got)
		}
		if cluster.reloads(t, lb.ID) == before {
			t.Errorf("%s: the pod did not take the new config meanwhile", when)
		}
	}

	spread(answers(lb.PrivateIP, "round robin"), "round robin")
	spread(answers(internal.PrivateIP, "private subnet"), "private subnet")
	sshAnswers("both vms up")
	atOnce := guestA.count("(for i in $(seq 20); do ("+fetch(lb.PrivateIP)+") & done; wait) | sort", time.Minute, vmA, vmB, "FAIL")
	t.Logf("20 at once: %v", atOnce)
	if atOnce[vmA]+atOnce[vmB] != 20 {
		t.Errorf("20 connections at once: %v", atOnce)
	}

	reloads := cluster.reloads(t, lb.ID)
	setListeners("source_ip", anywhere, vmA, vmB)
	waitReload(reloads)
	if got := answers(lb.PrivateIP, "source ip"); got[vmA] != 10 && got[vmB] != 10 {
		t.Errorf("source ip: %v, want all from one vm", got)
	}
	reloads = cluster.reloads(t, lb.ID)
	setListeners("least_connections", anywhere, vmA, vmB)
	waitReload(reloads)
	// Both answer at first: it shows that source_ip, which sent all to one VM, is no longer in effect. HAProxy
	// picks at random among idle servers here, so an even split cannot be expected.
	if got := answers(lb.PrivateIP, "least connections"); got[vmA] == 0 || got[vmB] == 0 {
		t.Errorf("least connections: %v, want both vms to answer", got)
	}
	// One VM holds an open connection, so new ones go to the other.
	guestA.run(fmt.Sprintf("(sleep 20 | nc %s %d >/dev/null 2>&1) & sleep 1", lb.PrivateIP, web), 10*time.Second)
	if got := answers(lb.PrivateIP, "least connections with one held open"); got[vmA] < 9 && got[vmB] < 9 {
		t.Errorf("least connections with one held open: %v, want nearly all from the other vm", got)
	}

	// A target that stops answering while its VM runs stays in the config, so the new process has to know that
	// it is down. Round robin would send it every other connection.
	guestB = open(vmB)
	guestB.run("kill $(cat /tmp/httpd.pid)", 10*time.Second)
	took := within(t, time.Minute, "the target to be unhealthy", func() (bool, string) {
		status := getLB(lb.ID).target(web, vmB).Status
		return status == "unhealthy", status
	})
	t.Logf("target down: shown after %s", took)
	throughChange("round_robin", "listener changed with a target down")
	startServer(guestB)
	took = within(t, time.Minute, "the target to be healthy again", func() (bool, string) {
		status := getLB(lb.ID).target(web, vmB).Status
		return status == "healthy", status
	})
	guestB.conn.Close()
	t.Logf("target back: shown after %s", took)
	spread(answers(lb.PrivateIP, "target back"), "target back")

	// The same with the VM off.
	e.mustCall(t, http.MethodPost, base+"/vms/"+vmB+"/stop", nil, http.StatusAccepted, nil)
	took = within(t, 3*time.Minute, "the stopped vm to leave the load balancer", func() (bool, string) {
		if _, err := e.get(t, gvrVMI, vmNamespace, vmB); !apierrors.IsNotFound(err) {
			return false, fmt.Sprintf("vm still there (%v)", err)
		}
		log := cluster.log(t, lb.ID, 7) // the pod writes all states every 5 s
		return strings.Contains(log, "/"+vmA+" UP") && !strings.Contains(log, "/"+vmB+" UP"), log
	})
	t.Logf("vm stop to out of the load balancer: %s", took)
	if status := getLB(lb.ID).target(ssh, vmB).Status; status != "unknown" {
		t.Errorf("a vm that is off is shown as %q, want unknown", status)
	}
	reopenA()
	throughChange("least_connections", "listener changed with a vm off")
	cluster.checkLog(t, lb.ID) // of the pod that is deleted next

	// The VM boots while the pod is replaced.
	bootStart := time.Now()
	e.mustCall(t, http.MethodPost, base+"/vms/"+vmB+"/start", nil, http.StatusAccepted, nil)
	old := cluster.pods(t, lb.ID)
	if len(old) != 1 {
		t.Fatalf("%d pods before deleting it, want 1", len(old))
	}
	podStart := time.Now()
	if err := cluster.core.CoreV1().Pods(vmNamespace).Delete(context.Background(), old[0].Name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete pod %s: %v", old[0].Name, err)
	}
	within(t, 2*time.Minute, "a new pod to answer on the same address", func() (bool, string) {
		pods := cluster.pods(t, lb.ID)
		if len(pods) != 1 || pods[0].UID == old[0].UID {
			return false, fmt.Sprintf("%d pods, no new one alone yet", len(pods))
		}
		rc, _ := guestA.run("curl -sf -m 2 http://"+lb.PrivateIP+"/ >/dev/null", 15*time.Second)
		return rc == 0, "no answer"
	})
	t.Logf("pod delete to first success: %s", time.Since(podStart).Round(time.Second))
	if now := getLB(lb.ID); now.PrivateIP != lb.PrivateIP {
		t.Errorf("the address went from %s to %s", lb.PrivateIP, now.PrivateIP)
	}
	answers(lb.PrivateIP, "new pod")
	within(t, 4*time.Minute, "the started vm to be a healthy target", func() (bool, string) {
		target := getLB(lb.ID).target(ssh, vmB)
		return target.Status == "healthy" && target.PrivateIP != "", fmt.Sprintf("%+v", target)
	})
	t.Logf("vm start to healthy: %s", time.Since(bootStart).Round(time.Second))

	// From outside: a VM in the other VPC, which has its own floating IP.
	allocate := func() floatingIPView {
		t.Helper()
		var f struct {
			Data floatingIPView `json:"data"`
		}
		e.mustCall(t, http.MethodPost, base+"/floating-ips", nil, http.StatusCreated, &f)
		t.Cleanup(func() { e.releaseFloatingIP(t, base, f.Data.ID) })
		return f.Data
	}
	getFloatingIP := func(id string) floatingIPView {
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
	clientIP, lbIP := allocate(), allocate()
	within(t, time.Minute, "the floating ip to be attached to the client", func() (bool, string) {
		code := e.call(t, http.MethodPut, base+"/floating-ips/"+clientIP.ID+"/target", map[string]string{"type": "vm", "id": client}, nil)
		return code == http.StatusOK, fmt.Sprint(code)
	})
	e.mustCall(t, http.MethodPut, base+"/floating-ips/"+lbIP.ID+"/target", map[string]string{"type": "load_balancer", "id": lb.ID}, http.StatusOK, nil)
	took = within(t, 2*time.Minute, "both floating ips to be ready", func() (bool, string) {
		a, b := getFloatingIP(clientIP.ID).Status, getFloatingIP(lbIP.ID).Status
		return a == "Ready" && b == "Ready", a + ", " + b
	})
	t.Logf("floating ips ready after %s", took)
	if now := getLB(lb.ID); now.FloatingIP == nil || now.FloatingIP.Address != lbIP.Address {
		t.Errorf("the load balancer shows floating ip %+v, want %s", now.FloatingIP, lbIP.Address)
	}
	guestC := open(client)
	guestC.waitForDefaultRoute()
	reopenA()
	// expect waits until a guest can, or cannot, connect twice in a row.
	expect := func(guest *console, address, when string, want bool) {
		t.Helper()
		same := 0
		took := within(t, time.Minute, fmt.Sprintf("%s: open=%v", when, want), func() (bool, string) {
			rc, _ := guest.run("curl -sf -m 3 http://"+address+"/ >/dev/null", 15*time.Second)
			if same++; (rc == 0) != want {
				same = 0
			}
			return same == 2, fmt.Sprintf("curl exit status %d", rc)
		})
		t.Logf("%s: open=%v after %s", when, want, took)
	}
	expect(guestC, lbIP.Address, "from outside", true)
	expect(guestA, lb.PrivateIP, "from the vpc with a floating ip attached", true)
	// Only the client's own floating IP is let in, so this also shows that its address is not rewritten.
	setListeners("round_robin", []string{clientIP.Address + "/32"}, vmA, vmB)
	expect(guestA, lb.PrivateIP, "from the vpc, only the client allowed", false)
	expect(guestC, lbIP.Address, "from outside, only the client allowed", true)
	setListeners("round_robin", []string{"198.51.100.0/24"}, vmA, vmB)
	expect(guestC, lbIP.Address, "from outside, another range allowed", false)
	setListeners("round_robin", anywhere, vmA, vmB)
	expect(guestC, lbIP.Address, "from outside, all allowed again", true)
	guestC.conn.Close()

	// Deleting a VM takes it out of the load balancers first.
	reloads = cluster.reloads(t, lb.ID)
	e.mustCall(t, http.MethodDelete, base+"/vms/"+vmB, nil, http.StatusNoContent, nil)
	for _, id := range []string{lb.ID, internal.ID} {
		if now := getLB(id); !now.all(2, func(target lbTargetView) bool { return target.VMID == vmA }) {
			t.Errorf("after deleting a vm the targets are %+v", now.Listeners)
		}
	}
	waitReload(reloads)
	sshAnswers("one vm deleted")
	if got := answers(lb.PrivateIP, "one vm deleted"); got[vmA] != 10 {
		t.Errorf("one vm deleted: %v", got)
	}
	cluster.checkLog(t, lb.ID)

	// Deleting a load balancer leaves nothing, also with a floating IP attached.
	var response struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	privatePath := base + "/networks/" + network + "/subnets/" + private
	if code := e.call(t, http.MethodDelete, privatePath, nil, &response); code != http.StatusConflict || response.Error.Code != "SUBNET_HAS_LOAD_BALANCERS" {
		t.Errorf("delete a subnet with a load balancer: %d %s, want 409 SUBNET_HAS_LOAD_BALANCERS", code, response.Error.Code)
	}
	deleteLB := func(lb lbView, subnetID, what string) {
		t.Helper()
		start := time.Now()
		e.mustCall(t, http.MethodDelete, base+"/load-balancers/"+lb.ID, nil, http.StatusNoContent, nil)
		t.Logf("delete %s: %s", what, time.Since(start).Round(100*time.Millisecond))
		if code := e.call(t, http.MethodGet, base+"/load-balancers/"+lb.ID, nil, nil); code != http.StatusNotFound {
			t.Errorf("a deleted load balancer answers %d, want 404", code)
		}
		// kube-ovn removes the IP record on its own time.
		took := within(t, 30*time.Second, "nothing to be left of "+lb.ID, func() (bool, string) {
			left := cluster.traces(t, lb, subnetID)
			return len(left) == 0, strings.Join(left, ", ")
		})
		t.Logf("nothing left of it after another %s", took)
	}
	deleteLB(lb, public, "a load balancer with a floating ip")
	if f := getFloatingIP(lbIP.ID); f.Status != "Available" || f.Target != nil {
		t.Errorf("the floating ip after its load balancer is gone: %+v", f)
	}
	deleteLB(internal, private, "the load balancer on the private subnet")
	e.mustCall(t, http.MethodDelete, privatePath, nil, http.StatusNoContent, nil)
	cluster.waitSubnetGone(t, private)

	guestA.conn.Close()
	for _, vm := range []string{vmA, client} {
		e.call(t, http.MethodDelete, base+"/vms/"+vm, nil, nil)
	}
	for _, vm := range []string{vmA, vmB, client} {
		e.deleteVM(t, project, vm)
	}
	e.deleteSubnets(t, base+"/networks/"+network+"/subnets")
	cluster.waitSubnetGone(t, public)
	t.Logf("whole test: %s", time.Since(started).Round(time.Second))
}
