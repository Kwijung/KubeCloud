package kubevirt

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

var testContainerConfig = ContainerConfig{Namespace: "kloudia-containers", NetworkNamespace: "kloudia-vms", RuntimeClass: "kata-qemu", DNSServers: []string{"172.31.0.2"}, VPCDNSAddress: "198.18.0.53"}

func testContainers(objects ...runtime.Object) (*ContainerCluster, *fake.Clientset) {
	client := fake.NewSimpleClientset(objects...)
	return newContainerCluster(testContainerConfig, client), client
}

func webContainer() (domain.Container, domain.Subnet) {
	return domain.Container{
		ID: "ctr-1", ProjectID: "platform", Name: "web", Image: "nginx:1.27", CPUMillis: 500, MemoryBytes: 1 << 30, PrivateIP: "10.1.1.250",
		RestartPolicy: "on_failure", Command: []string{"sh", "-c", "echo $(HOME) $$"}, Env: []domain.EnvVar{{Name: "A", Value: "pa$$word$(A)"}},
		SecurityGroups: []domain.SecurityGroupRef{{OVNName: "kloudia-sg-1"}, {OVNName: "kloudia-sg-2"}}, Generation: 3,
	}, domain.Subnet{ID: "s", NADName: "kloudia-net-s", CIDR: "10.1.1.0/24"}
}

func TestContainerPodManifest(t *testing.T) {
	cluster, client := testContainers()
	container, subnet := webContainer()
	if err := cluster.CreatePod(context.Background(), container, subnet, false); err != nil {
		t.Fatal(err)
	}
	pod, err := client.CoreV1().Pods("kloudia-containers").Get(context.Background(), "kloudia-ctr-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "kloudia-net-s.kloudia-vms.ovn.kubernetes.io/"
	for key, want := range map[string]string{
		"v1.multus-cni.io/default-network": "kloudia-vms/kloudia-net-s",
		prefix + "ip_address":              "10.1.1.250",
		prefix + "mac_address":             fixedMAC("kloudia-ctr-1"),
		prefix + "security_groups":         "kloudia-sg-1,kloudia-sg-2",
		prefix + "port_security":           "true",
		"kloudia.io/generation":            "3",
	} {
		if pod.Annotations[key] != want {
			t.Errorf("annotation %s = %q, want %q", key, pod.Annotations[key], want)
		}
	}
	spec := pod.Spec
	if *spec.RuntimeClassName != "kata-qemu" || *spec.AutomountServiceAccountToken || *spec.EnableServiceLinks || spec.HostNetwork ||
		len(spec.Volumes) != 0 || spec.RestartPolicy != corev1.RestartPolicyOnFailure || spec.DNSPolicy != corev1.DNSNone || spec.DNSConfig.Nameservers[0] != "172.31.0.2" {
		t.Errorf("spec %+v", spec)
	}
	main := spec.Containers[0]
	if main.SecurityContext != nil || main.ImagePullPolicy != corev1.PullAlways {
		t.Errorf("container %+v", main)
	}
	for name, want := range map[corev1.ResourceName]string{"cpu": "500m", "memory": "1Gi", "ephemeral-storage": "10Gi"} {
		request, limit := main.Resources.Requests[name], main.Resources.Limits[name]
		if request.String() != want || limit.String() != want {
			t.Errorf("%s: request %s, limit %s, want %s", name, &request, &limit, want)
		}
	}
	// Kubernetes turns $$ into $ and leaves the rest alone.
	if main.Command[2] != "echo $$(HOME) $$$$" || main.Env[0].Value != "pa$$$$word$$(A)" {
		t.Errorf("command %q, env %q", main.Command, main.Env)
	}

	container.SecurityGroups = nil
	container.ID = "ctr-2"
	if err := cluster.CreatePod(context.Background(), container, subnet, false); err == nil {
		t.Error("made a pod that is open to everyone")
	}
}

func TestContainerDNSServers(t *testing.T) {
	cluster, _ := testContainers()
	container, subnet := webContainer()
	if dns := cluster.buildPod(container, subnet, true).Spec.DNSConfig; !slices.Equal(dns.Nameservers, []string{"198.18.0.53"}) || !slices.Equal(dns.Searches, []string{"vpc.internal"}) {
		t.Errorf("with the vpc's server: %+v", dns)
	}
	cluster.dnsServers = nil
	if pod := cluster.buildPod(container, subnet, false); pod.Spec.DNSPolicy != corev1.DNSDefault || pod.Spec.DNSConfig != nil {
		t.Errorf("dns %v %v", pod.Spec.DNSPolicy, pod.Spec.DNSConfig)
	}
}

func TestContainerPodState(t *testing.T) {
	for _, test := range []struct {
		name, policy, status string
		want                 func(domain.ContainerPod) bool
	}{
		{"running", "Always", `{"phase":"Running","containerStatuses":[{"restartCount":2,"state":{"running":{"startedAt":"2026-12-24T05:31:14Z"}},"lastState":{"terminated":{"exitCode":137,"reason":"OOMKilled"}}}]}`,
			func(p domain.ContainerPod) bool {
				return p.Running && p.StartedAt != nil && p.Restarts == 2 && p.Exit.Code == 137 && p.Exit.Message == "OOMKilled" && !p.Finished && !p.Failed
			}},
		{"pulling", "Always", `{"phase":"Pending","containerStatuses":[{"state":{"waiting":{"reason":"ContainerCreating"}}}]}`,
			func(p domain.ContainerPod) bool { return p.Waiting == "ContainerCreating" && p.Exit == nil }},
		{"no image", "Always", `{"phase":"Pending","containerStatuses":[{"state":{"waiting":{"reason":"ImagePullBackOff","message":"Back-off"}}}]}`,
			func(p domain.ContainerPod) bool { return p.Waiting == "ImagePullBackOff" && p.Message == "Back-off" }},
		{"crash loop", "Always", `{"phase":"Running","containerStatuses":[{"restartCount":1,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"exitCode":1,"reason":"Error"}}}]}`,
			func(p domain.ContainerPod) bool {
				return p.Waiting == "CrashLoopBackOff" && p.Exit.Code == 1 && p.Exit.Message == "" && !p.Finished
			}},
		{"between runs", "OnFailure", `{"phase":"Running","containerStatuses":[{"state":{"terminated":{"exitCode":1}}}]}`,
			func(p domain.ContainerPod) bool { return !p.Finished && !p.Running && !p.Failed }},
		{"done", "OnFailure", `{"phase":"Succeeded","containerStatuses":[{"state":{"terminated":{"exitCode":0,"reason":"Completed"}}}]}`,
			func(p domain.ContainerPod) bool { return p.Finished && !p.Failed && p.Exit.Code == 0 }},
		{"failed for good", "Never", `{"phase":"Failed","containerStatuses":[{"state":{"terminated":{"exitCode":3,"reason":"Error"}}}]}`,
			func(p domain.ContainerPod) bool { return p.Finished && !p.Failed && p.Exit.Code == 3 }},
		{"evicted", "Never", `{"phase":"Failed","reason":"Evicted","message":"Pod ephemeral local storage usage exceeds","containerStatuses":[{"state":{"terminated":{"exitCode":137}}}]}`,
			func(p domain.ContainerPod) bool {
				return p.Failed && !p.Finished && p.FailureReason == "Evicted" && p.Message != ""
			}},
		{"evicted without status", "Always", `{"phase":"Failed","reason":"Evicted"}`, func(p domain.ContainerPod) bool { return p.Failed }},
		{"no node", "Always", `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable","message":"0/3 nodes"}]}`,
			func(p domain.ContainerPod) bool { return p.Unschedulable == "0/3 nodes" }},
	} {
		pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{generationAnnotation: "4"}}, Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicy(test.policy)}}
		if err := json.Unmarshal([]byte(test.status), &pod.Status); err != nil {
			t.Fatal(err)
		}
		if got := containerPod(&pod); got.Generation != 4 || !test.want(got) {
			t.Errorf("%s: %+v", test.name, got)
		}
	}
}

func TestContainerPodCalls(t *testing.T) {
	ctx := context.Background()
	cluster, client := testContainers()
	container, subnet := webContainer()
	if pod, err := cluster.Pod(ctx, "ctr-1"); pod != nil || err != nil {
		t.Fatalf("no pod: %v %v", pod, err)
	}
	if err := cluster.DeletePod(ctx, "ctr-1"); err != nil {
		t.Errorf("delete a pod that is not there: %v", err)
	}
	if err := cluster.SetSecurityGroups(ctx, "ctr-1", subnet, container.SecurityGroups); err != nil {
		t.Errorf("groups of a container that is off: %v", err)
	}
	if err := cluster.CreatePod(ctx, container, subnet, false); err != nil {
		t.Fatal(err)
	}
	other := container
	other.ID, other.ProjectID = "ctr-2", "data"
	if err := cluster.CreatePod(ctx, other, subnet, false); err != nil {
		t.Fatal(err)
	}
	if pods, err := cluster.Pods(ctx, "platform"); err != nil || len(pods) != 1 || pods["ctr-1"].Generation != 3 {
		t.Errorf("pods of the project %+v %v", pods, err)
	}
	if pods, err := cluster.Pods(ctx, ""); err != nil || len(pods) != 2 {
		t.Errorf("all pods %+v %v", pods, err)
	}
	if err := cluster.SetSecurityGroups(ctx, "ctr-1", subnet, container.SecurityGroups[:1]); err != nil {
		t.Fatal(err)
	}
	pod, _ := client.CoreV1().Pods("kloudia-containers").Get(ctx, "kloudia-ctr-1", metav1.GetOptions{})
	if got := pod.Annotations["kloudia-net-s.kloudia-vms.ovn.kubernetes.io/security_groups"]; got != "kloudia-sg-1" {
		t.Errorf("groups %q", got)
	}
	if err := cluster.SetSecurityGroups(ctx, "ctr-1", subnet, nil); err == nil {
		t.Error("took the last group off")
	}
	if err := cluster.DeletePod(ctx, "ctr-1"); err != nil {
		t.Fatal(err)
	}
	if pod, _ := cluster.Pod(ctx, "ctr-1"); pod != nil {
		t.Error("still there")
	}
}

func TestContainersAvailable(t *testing.T) {
	class := &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "kata-qemu"}}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kloudia-containers"}}
	for _, test := range []struct {
		objects []runtime.Object
		want    bool
	}{{nil, false}, {[]runtime.Object{class}, false}, {[]runtime.Object{namespace}, false}, {[]runtime.Object{class, namespace}, true}} {
		cluster, _ := testContainers(test.objects...)
		if got, err := cluster.Available(context.Background()); got != test.want || err != nil {
			t.Errorf("%d objects: %v %v", len(test.objects), got, err)
		}
	}
}

func TestRuntimeMessage(t *testing.T) {
	for text, want := range map[string]string{
		// Kata 4.5.0 on kvirt, 2026-12-24
		`failed to create shim task: Others("failed to handle message create container\n\nCaused by:\n    0: agent create container\n    1: rpc status: Status { code: INTERNAL, message: \"the file /no/such/program was not found\\n\\nStack backtrace:\\n   0: <unknown>\", details: [] }\n\nStack backtrace:\n   0: <anyhow>")`: "the file /no/such/program was not found",
		"it broke\n\nStack backtrace:\n 0: x":                       "it broke",
		`exec: "nope": executable file not found in $PATH: unknown`: `exec: "nope": executable file not found in $PATH: unknown`,
		"": "",
	} {
		if got := runtimeMessage(text); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
