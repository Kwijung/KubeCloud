package kubevirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func testLoadBalancer() domain.LoadBalancer {
	return domain.LoadBalancer{
		ID: "lb-1", ProjectID: "data", SubnetID: "a", Name: "web", PrivateIP: "10.0.0.252", OVNName: "kloudia-lb-1",
		Listeners: []domain.LoadBalancerListener{{
			Port: 80, TargetPort: 8080, Algorithm: domain.AlgorithmRoundRobin, AllowedCIDRs: []string{"10.0.0.0/8"},
			Targets: []domain.LoadBalancerTarget{{VMID: "data-vm-a", PrivateIP: "10.0.0.5"}},
		}},
	}
}

func lbSubnet(kind string) domain.Subnet {
	s := publicSubnet("a", "10.0.0.0/24", 0)
	s.Gateway, s.Type = "10.0.0.1", kind
	return s
}

// lbProvisioner has these load balancer addresses in the database for every subnet.
func lbProvisioner(applier Applier, ips ...string) *NetworkProvisioner {
	p := NewNetworkProvisioner("kloudia-vms", "external", applier)
	p.UseLoadBalancers("haproxy:test", func(context.Context, string) ([]string, error) { return ips, nil })
	return p
}

func excludeIPs(resource map[string]any) any {
	return resource["spec"].(map[string]any)["excludeIps"]
}

func TestLoadBalancerDeploymentIsConfined(t *testing.T) {
	lb, subnet := testLoadBalancer(), lbSubnet("private")
	deployment := buildLoadBalancerDeployment("kloudia-vms", "haproxy:test", lb, subnet)
	template := deployment["spec"].(map[string]any)["template"].(map[string]any)

	prefix := nadProvider("kloudia-vms", subnet) + ".kubernetes.io/"
	annotations := template["metadata"].(map[string]any)["annotations"]
	if want := map[string]any{
		"v1.multus-cni.io/default-network": "kloudia-vms/" + subnet.NADName, // instead of the cluster pod network
		prefix + "ip_address":              "10.0.0.252",
		prefix + "mac_address":             fixedMAC("kloudia-lb-1"),
		prefix + "security_groups":         "kloudia-lb-1",
		prefix + "port_security":           "true",
	}; !reflect.DeepEqual(annotations, want) {
		t.Errorf("annotations\n got %v\nwant %v", annotations, want)
	}

	spec := template["spec"].(map[string]any)
	if spec["automountServiceAccountToken"] != false {
		t.Error("the pod gets a service account token")
	}
	for _, field := range []string{"hostNetwork", "hostPID", "hostIPC", "serviceAccountName"} {
		if _, ok := spec[field]; ok {
			t.Errorf("the pod sets %s", field)
		}
	}
	if want := map[string]any{"sysctls": []any{map[string]any{"name": "net.ipv4.ip_unprivileged_port_start", "value": "0"}}}; !reflect.DeepEqual(spec["securityContext"], want) {
		t.Errorf("pod security context %v", spec["securityContext"])
	}
	container := spec["containers"].([]any)[0].(map[string]any)
	if want := map[string]any{
		"runAsNonRoot": true, "runAsUser": int64(99), "allowPrivilegeEscalation": false,
		"capabilities": map[string]any{"drop": []any{"ALL"}},
	}; !reflect.DeepEqual(container["securityContext"], want) {
		t.Errorf("container security context %v", container["securityContext"])
	}
	// What maxconn and the socket buffers in the config were measured with.
	if want := map[string]any{"memory": "512Mi"}; !reflect.DeepEqual(container["resources"].(map[string]any)["limits"], want) {
		t.Errorf("limits %v", container["resources"])
	}
	if container["image"] != "haproxy:test" {
		t.Errorf("image %v", container["image"])
	}
}

// A changed template restarts the pod, which cuts every connection, so nothing about the listeners may be in it.
func TestLoadBalancerDeploymentDoesNotDependOnListeners(t *testing.T) {
	lb := testLoadBalancer()
	before := buildLoadBalancerDeployment("kloudia-vms", "haproxy:test", lb, lbSubnet("private"))
	lb.Listeners[0].Port, lb.Listeners[0].Targets, lb.Name = 443, nil, "renamed"
	if after := buildLoadBalancerDeployment("kloudia-vms", "haproxy:test", lb, lbSubnet("private")); !reflect.DeepEqual(before, after) {
		t.Errorf("before %v\nafter %v", before, after)
	}
}

func TestSubnetKeepsLoadBalancerAddresses(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		kind string
		ips  []string
		want any
	}{
		{"public", nil, []any{"10.0.0.254", "10.0.0.253"}},
		{"public", []string{"10.0.0.252", "10.0.0.251"}, []any{"10.0.0.254", "10.0.0.253", "10.0.0.252", "10.0.0.251"}},
		{"private", nil, nil},
		{"private", []string{"10.0.0.252"}, []any{"10.0.0.252"}},
	} {
		applier := &recordingApplier{}
		subnet := lbSubnet(tc.kind)
		if err := lbProvisioner(applier, tc.ips...).CreateSubnet(ctx, "kloudia-vpc-x", subnet, []domain.Subnet{subnet}); err != nil {
			t.Fatal(err)
		}
		if got := excludeIPs(applier.resources[0]); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s subnet with %v: excludeIps %v, want %v", tc.kind, tc.ips, got, tc.want)
		}
	}
	if _, ok := BuildSubnetResource("kloudia-vms", "kloudia-vpc-x", lbSubnet("private"))["spec"].(map[string]any)["excludeIps"]; ok {
		t.Error("a private subnet without load balancers must be written as before, without excludeIps")
	}
}

func TestAttachFloatingIPKeepsLoadBalancerAddresses(t *testing.T) {
	applier := &recordingApplier{}
	p := lbProvisioner(applier, "10.0.0.252")
	p.UseNodeEgress("image", nil, nil)
	if err := p.AttachFloatingIP(context.Background(), "kloudia-vpc-x", attachedIP("a", "172.31.50.243", "10.0.0.5"), []domain.Subnet{lbSubnet("public")}); err != nil {
		t.Fatal(err)
	}
	name := lbSubnet("public").OVNSubnetName + " "
	if got, want := applier.reservedIPs, []string{name + "10.0.0.252", name + "10.0.0.254", name + "10.0.0.253"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reserved %v, want %v", got, want)
	}
}

// Without the full list of addresses a writer would free the ones it does not know about.
func TestSubnetIsNotWrittenWhenLoadBalancersCannotBeRead(t *testing.T) {
	ctx, lb := context.Background(), testLoadBalancer()
	subnet := lbSubnet("public")
	for name, run := range map[string]func(p *NetworkProvisioner) error{
		"create subnet": func(p *NetworkProvisioner) error {
			return p.CreateSubnet(ctx, "kloudia-vpc-x", subnet, []domain.Subnet{subnet})
		},
		"attach floating ip": func(p *NetworkProvisioner) error {
			return p.AttachFloatingIP(ctx, "kloudia-vpc-x", attachedIP("a", "172.31.50.243", "10.0.0.5"), []domain.Subnet{subnet})
		},
		"apply load balancer":  func(p *NetworkProvisioner) error { return p.ApplyLoadBalancer(ctx, lb, subnet, "kloudia-vpc-x") },
		"delete load balancer": func(p *NetworkProvisioner) error { return p.DeleteLoadBalancer(ctx, lb, subnet, "kloudia-vpc-x") },
	} {
		applier, down := &recordingApplier{}, errors.New("database down")
		p := NewNetworkProvisioner("kloudia-vms", "external", applier)
		p.UseNodeEgress("image", nil, nil)
		p.UseLoadBalancers("haproxy:test", func(context.Context, string) ([]string, error) { return nil, down })
		if err := run(p); !errors.Is(err, down) {
			t.Errorf("%s: %v", name, err)
		}
		if len(applier.resources)+len(applier.patchedResources) != 0 {
			t.Errorf("%s wrote %v", name, applier.calls)
		}
	}
}

func TestApplyLoadBalancerOrder(t *testing.T) {
	applier := &recordingApplier{}
	lb, subnet := testLoadBalancer(), lbSubnet("private")
	// The new load balancer's own address counts whether or not the database has it already.
	p := lbProvisioner(applier, "10.0.0.250")
	if err := p.ApplyLoadBalancer(context.Background(), lb, subnet, "kloudia-vpc-x"); err != nil {
		t.Fatal(err)
	}
	// The address is reserved and guarded before a pod takes it.
	if want := []string{
		"patch Subnet/" + subnet.OVNSubnetName, "apply SecurityGroup/kloudia-lb-1", "apply ConfigMap/kloudia-lb-1",
		"apply Deployment/kloudia-lb-1", "patch pods kloudia.io/load-balancer-id=lb-1",
	}; !reflect.DeepEqual(applier.calls, want) {
		t.Fatalf("calls\n got %v\nwant %v", applier.calls, want)
	}
	if got, want := excludeIPs(applier.patchedResources[0]), []any{"10.0.0.250", "10.0.0.252"}; !reflect.DeepEqual(got, want) {
		t.Errorf("excludeIps %v, want %v", got, want)
	}
	if got := applier.resources[1]["data"].(map[string]any)["haproxy.cfg"]; got != BuildLoadBalancerConfig(lb) {
		t.Errorf("config map holds %v", got)
	}
	hash := func(a *recordingApplier) any {
		return a.patchedPods[0].patch["metadata"].(map[string]any)["annotations"].(map[string]any)["kloudia.io/config-hash"]
	}
	first := hash(applier)
	again := &recordingApplier{}
	if err := lbProvisioner(again, "10.0.0.252").ApplyLoadBalancer(context.Background(), lb, subnet, "kloudia-vpc-x"); err != nil {
		t.Fatal(err)
	}
	if got, want := excludeIPs(again.patchedResources[0]), []any{"10.0.0.252"}; !reflect.DeepEqual(got, want) {
		t.Errorf("excludeIps of a saved load balancer %v, want %v", got, want)
	}
	if first == "" || hash(again) != first {
		t.Errorf("hash of the same config %v, then %v", first, hash(again))
	}
	lb.Listeners[0].Algorithm = domain.AlgorithmSourceIP
	changed := &recordingApplier{}
	if err := lbProvisioner(changed).ApplyLoadBalancer(context.Background(), lb, subnet, "kloudia-vpc-x"); err != nil {
		t.Fatal(err)
	}
	if hash(changed) == first {
		t.Error("a changed config kept its hash, so the kubelet would not hurry")
	}
}

func TestApplyLoadBalancerRefuses(t *testing.T) {
	ctx, applier := context.Background(), &recordingApplier{}
	if err := NewNetworkProvisioner("kloudia-vms", "external", applier).ApplyLoadBalancer(ctx, testLoadBalancer(), lbSubnet("private"), "kloudia-vpc-x"); err == nil {
		t.Error("applied without an image")
	}
	lb := testLoadBalancer()
	lb.PrivateIP = "10.0.0.252\n  server x 1.2.3.4:80"
	if err := lbProvisioner(applier).ApplyLoadBalancer(ctx, lb, lbSubnet("private"), "kloudia-vpc-x"); err == nil {
		t.Error("applied an address that is not one")
	}
	if len(applier.calls) != 0 {
		t.Errorf("wrote %v", applier.calls)
	}
}

func TestDeleteLoadBalancerWaitsForPod(t *testing.T) {
	ctx, lb, subnet := context.Background(), testLoadBalancer(), lbSubnet("public")
	applier := &recordingApplier{}
	// The database may still have the load balancer.
	p := lbProvisioner(applier, "10.0.0.250", "10.0.0.252")
	if err := p.DeleteLoadBalancer(ctx, lb, subnet, "kloudia-vpc-x"); err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"delete and wait Deployment/kloudia-lb-1", "delete ConfigMap/kloudia-lb-1", "delete SecurityGroup/kloudia-lb-1",
		"patch Subnet/" + subnet.OVNSubnetName,
	}; !reflect.DeepEqual(applier.calls, want) {
		t.Fatalf("calls\n got %v\nwant %v", applier.calls, want)
	}
	if got, want := excludeIPs(applier.patchedResources[0]), []any{"10.0.0.254", "10.0.0.253", "10.0.0.250"}; !reflect.DeepEqual(got, want) {
		t.Errorf("excludeIps %v, want %v", got, want)
	}

	// The last one of a private subnet leaves it as it was: a null in a merge patch removes the field.
	applier = &recordingApplier{}
	if err := lbProvisioner(applier, "10.0.0.252").DeleteLoadBalancer(ctx, lb, lbSubnet("private"), "kloudia-vpc-x"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(applier.patchedResources[0]["spec"]); string(raw) != `{"excludeIps":null}` {
		t.Errorf("patch %s", raw)
	}

	// While the pod is there its address stays reserved and its group stays in place.
	applier = &recordingApplier{deleteErr: errors.New("still there")}
	if err := lbProvisioner(applier).DeleteLoadBalancer(ctx, lb, subnet, "kloudia-vpc-x"); err == nil || len(applier.calls) != 0 {
		t.Errorf("%v, calls %v", err, applier.calls)
	}

	gone := apierrors.NewNotFound(schema.GroupResource{}, subnet.OVNSubnetName)
	if err := lbProvisioner(&recordingApplier{patchErr: gone}).DeleteLoadBalancer(ctx, lb, subnet, "kloudia-vpc-x"); err != nil {
		t.Errorf("a subnet that is already gone: %v", err)
	}
	if err := lbProvisioner(&recordingApplier{patchErr: errors.New("boom")}).DeleteLoadBalancer(ctx, lb, subnet, "kloudia-vpc-x"); err == nil {
		t.Error("the address is still reserved, but the delete succeeded")
	}
}

// Deleting a Deployment normally returns while its pods still run.
func TestDeleteAndWaitKeepsADeploymentUntilItsPodsAreGone(t *testing.T) {
	ref := loadBalancerRef("apps/v1", "Deployment", "kloudia-vms", testLoadBalancer())
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), clusterObject("apps/v1", "Deployment", "kloudia-vms", "kloudia-lb-1", nil, nil))
	if err := (&DynamicApplier{client: client}).DeleteAndWait(context.Background(), ref, 0); err != nil {
		t.Fatal(err)
	}
	for _, action := range client.Actions() {
		if d, ok := action.(clienttesting.DeleteActionImpl); ok {
			if policy := d.DeleteOptions.PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationForeground {
				t.Errorf("propagation policy %v", policy)
			}
			return
		}
	}
	t.Error("nothing was deleted")
}

// An update of a Deployment that is going away succeeds, and then there is no pod.
func TestApplyFailsWhileADeploymentIsBeingDeleted(t *testing.T) {
	deleting := clusterObject("apps/v1", "Deployment", "kloudia-vms", "kloudia-lb-1", nil, nil)
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	deleting.SetFinalizers([]string{"foregroundDeletion"})
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), deleting)
	resource := buildLoadBalancerDeployment("kloudia-vms", "haproxy:test", testLoadBalancer(), lbSubnet("private"))
	if err := (&DynamicApplier{client: client}).Apply(context.Background(), resource); err == nil || !strings.Contains(err.Error(), "still being deleted") {
		t.Errorf("apply: %v", err)
	}
}

func TestSyncSecurityGroupsKeepsLoadBalancerGroups(t *testing.T) {
	applier := &recordingApplier{securityGroups: []string{"kloudia-lb-1", "kloudia-lb-gone"}}
	err := lbProvisioner(applier).SyncSecurityGroups(context.Background(), func(context.Context) ([]domain.SecurityGroupDetail, error) {
		return []domain.SecurityGroupDetail{testLoadBalancer().SecurityGroup()}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"apply SecurityGroup/kloudia-lb-1", "delete SecurityGroup/kloudia-lb-gone"}; !reflect.DeepEqual(applier.calls, want) {
		t.Errorf("calls %v, want %v", applier.calls, want)
	}
}

// Versions from before load balancers delete, at startup, every group this selector finds that they do not know.
// Without its group a load balancer is open to everyone.
func TestOlderVersionsDoNotSeeLoadBalancerGroups(t *testing.T) {
	users, err := k8slabels.Parse("app.kubernetes.io/managed-by=kloudia")
	if err != nil {
		t.Fatal(err)
	}
	matches := func(group domain.SecurityGroupDetail) bool {
		object := &unstructured.Unstructured{Object: BuildSecurityGroupResource(group)}
		return users.Matches(k8slabels.Set(object.GetLabels()))
	}
	if matches(testLoadBalancer().SecurityGroup()) {
		t.Error("the users' groups selector matches a load balancer's group")
	}
	if !matches(domain.SecurityGroupDetail{SecurityGroup: domain.SecurityGroup{ID: "sg-1", OVNName: "kloudia-sg-1"}}) {
		t.Error("the users' groups selector does not match a user's group")
	}
}

func TestValidTargetAddress(t *testing.T) {
	for _, c := range []struct {
		kind, address string
		want          bool
	}{
		{"public", "10.0.0.5", true},
		{"public", "10.0.0.1", false},
		{"public", "10.0.0.252", false}, // a load balancer's
		{"public", "10.0.0.254", false}, // kept for gateways
		{"public", "10.0.0.253", false},
		{"private", "10.0.0.254", true}, // no gateways there, so a VM can have it
		{"private", "10.0.1.5", false},
		{"private", "8.8.8.8", false},
		{"private", "", false},
	} {
		target := domain.LoadBalancerTarget{Subnet: lbSubnet(c.kind), ReservedIPs: []string{"10.0.0.252"}}
		if got := ValidTargetAddress(target, c.address); got != c.want {
			t.Errorf("%s subnet, %q: %v", c.kind, c.address, got)
		}
	}
}

func TestPickLoadBalancerIP(t *testing.T) {
	subnet := domain.Subnet{CIDR: "10.0.0.0/28", Gateway: "10.0.0.1"}
	pick := func(gateway string, used ...string) string {
		t.Helper()
		taken := map[string]bool{}
		for _, ip := range used {
			taken[ip] = true
		}
		s := subnet
		s.Gateway = gateway
		ip, err := PickLoadBalancerIP(s, taken)
		if err != nil {
			t.Fatal(err)
		}
		return ip
	}
	if got := pick("10.0.0.1"); got != "10.0.0.12" { // .13 and .14 are for the NAT and floating IP gateways
		t.Errorf("picked %s", got)
	}
	if got := pick("10.0.0.1", "10.0.0.12", "10.0.0.10"); got != "10.0.0.11" {
		t.Errorf("picked %s next to used addresses", got)
	}
	if got := pick("10.0.0.12"); got != "10.0.0.11" {
		t.Errorf("picked %s, the gateway is .12", got)
	}
	if got := pick("10.0.0.14"); got != "10.0.0.11" { // the NAT and floating IP gateways move down to .13 and .12
		t.Errorf("picked %s, the gateway is .14", got)
	}
	all := map[string]bool{}
	for i := 2; i <= 12; i++ {
		all[fmt.Sprintf("10.0.0.%d", i)] = true
	}
	if ip, err := PickLoadBalancerIP(subnet, all); !errors.Is(err, ErrNoLoadBalancerAddress) {
		t.Errorf("a full subnet gave %q, %v", ip, err)
	}
	if ip, err := PickLoadBalancerIP(domain.Subnet{CIDR: "10.0.0.0/30", Gateway: "10.0.0.1"}, nil); !errors.Is(err, ErrNoLoadBalancerAddress) {
		t.Errorf("a /30 gave %q, %v", ip, err)
	}
	if _, err := PickLoadBalancerIP(domain.Subnet{CIDR: "nonsense"}, nil); err == nil {
		t.Error("picked from an invalid cidr")
	}
}

func TestSubnetAddresses(t *testing.T) {
	ip := func(name, subnet, address string) *unstructured.Unstructured {
		o := clusterObject("kubeovn.io/v1", "IP", "", name, nil, nil)
		o.Object["spec"] = map[string]any{"subnet": subnet, "v4IpAddress": address}
		return o
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{ovnIPs: "IPList"},
		ip("vm-a", "kloudia-subnet-a", "10.0.0.2"), ip("vm-b", "kloudia-subnet-a", "10.0.0.3"),
		ip("starting", "kloudia-subnet-a", ""), ip("other", "kloudia-subnet-b", "10.0.0.4"))
	got, err := NewStatusReader("kloudia-vms", "", client).SubnetAddresses(context.Background(), domain.Subnet{OVNSubnetName: "kloudia-subnet-a"})
	if want := map[string]bool{"10.0.0.2": true, "10.0.0.3": true}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("addresses %v %v, want %v", got, err, want)
	}
}
