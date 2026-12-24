package kubevirt

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func ptr[T any](v T) *T { return &v }

func TestBuildSecurityGroupResource(t *testing.T) {
	got := BuildSecurityGroupResource(domain.SecurityGroupDetail{
		SecurityGroup: domain.SecurityGroup{ID: "sg-1", ProjectID: "data", NetworkID: "data-web", OVNName: "kloudia-sg-1"},
		Rules: []domain.SecurityGroupRule{
			{Direction: "outbound", Protocol: "all", RemoteCIDR: ptr("0.0.0.0/0")},
			{Direction: "inbound", Protocol: "tcp", PortMin: ptr(80), PortMax: ptr(90), RemoteCIDR: ptr("10.0.0.0/8")},
			{Direction: "inbound", Protocol: "icmp", RemoteGroupID: ptr("sg-2"), RemoteGroupOVNName: "kloudia-sg-2"},
		},
	})
	want := map[string]any{
		"ingressRules": []any{
			map[string]any{"ipVersion": "ipv4", "priority": int64(1), "policy": "allow", "protocol": "tcp", "remoteType": "address", "remoteAddress": "10.0.0.0/8", "portRangeMin": int64(80), "portRangeMax": int64(90)},
			map[string]any{"ipVersion": "ipv4", "priority": int64(1), "policy": "allow", "protocol": "icmp", "remoteType": "securityGroup", "remoteSecurityGroup": "kloudia-sg-2"},
		},
		"egressRules": []any{
			map[string]any{"ipVersion": "ipv4", "priority": int64(1), "policy": "allow", "protocol": "all", "remoteType": "address", "remoteAddress": "0.0.0.0/0"},
		},
	}
	if !reflect.DeepEqual(got["spec"], want) {
		t.Errorf("spec:\n got %v\nwant %v", got["spec"], want)
	}
	meta := got["metadata"].(map[string]any)
	if meta["name"] != "kloudia-sg-1" || meta["labels"].(map[string]any)["app.kubernetes.io/managed-by"] != "kloudia" {
		t.Errorf("metadata: %v", meta)
	}
}

const (
	sgAnnotation           = "kloudia-net-data-web-a.kloudia-vms.ovn.kubernetes.io/security_groups"
	portSecurityAnnotation = "kloudia-net-data-web-a.kloudia-vms.ovn.kubernetes.io/port_security"
)

func TestVirtualMachineIsCreatedWithItsSecurityGroups(t *testing.T) {
	plan := domain.VirtualMachineProvisioningPlan{
		VirtualMachine: domain.VirtualMachine{ID: "data-vm"},
		Subnet:         &domain.Subnet{NADName: "kloudia-net-data-web-a"},
		SecurityGroups: []domain.SecurityGroupRef{{OVNName: "kloudia-sg-1"}, {OVNName: "kloudia-sg-2"}},
	}
	annotations := func(plan domain.VirtualMachineProvisioningPlan) map[string]any {
		vm := BuildResources("kloudia-vms", "sc", plan).VirtualMachine
		got, _, _ := unstructured.NestedMap(vm, "spec", "template", "metadata", "annotations")
		return got
	}
	// port_security keeps the VM from sending with another VM's address, which rules go by.
	if got := annotations(plan); !reflect.DeepEqual(got, map[string]any{sgAnnotation: "kloudia-sg-1,kloudia-sg-2", portSecurityAnnotation: "true"}) {
		t.Errorf("annotations %v", got)
	}
	plan.Subnet, plan.SecurityGroups = nil, nil
	if got := annotations(plan); len(got) != 0 {
		t.Errorf("a VM on the pod network got %v", got)
	}
}

func TestSetVirtualMachineSecurityGroups(t *testing.T) {
	vm := domain.VirtualMachine{ID: "data-vm"}
	subnet := domain.Subnet{NADName: "kloudia-net-data-web-a"}
	run := func(applier *recordingApplier, groups ...domain.SecurityGroupRef) error {
		return NewNetworkProvisioner("kloudia-vms", "", applier).SetVirtualMachineSecurityGroups(context.Background(), vm, subnet, groups)
	}
	annotations := func(groups, portSecurity any) map[string]any {
		return map[string]any{"annotations": map[string]any{sgAnnotation: groups, portSecurityAnnotation: portSecurity}}
	}

	applier := &recordingApplier{}
	if err := run(applier, domain.SecurityGroupRef{OVNName: "kloudia-sg-1"}); err != nil {
		t.Fatal(err)
	}
	// The VM first, so a launcher pod made in between already starts with the new groups.
	if len(applier.patchedResources) != 2 || applier.patchedResources[0]["kind"] != "VirtualMachine" || applier.patchedResources[1]["kind"] != "VirtualMachineInstance" {
		t.Fatalf("patched %v", applier.patchedResources)
	}
	template := applier.patchedResources[0]["spec"].(map[string]any)["template"].(map[string]any)
	if !reflect.DeepEqual(template, map[string]any{"metadata": annotations("kloudia-sg-1", "true")}) {
		t.Errorf("vm template patch %v", template)
	}
	if len(applier.patchedPods) != 1 || applier.patchedPods[0].selector != "kloudia.io/vm-id=data-vm" || !reflect.DeepEqual(applier.patchedPods[0].patch, map[string]any{"metadata": annotations("kloudia-sg-1", "true")}) {
		t.Errorf("pod patch %v", applier.patchedPods)
	}

	// No groups removes both annotations, so a VM from before security groups is as it was.
	applier = &recordingApplier{}
	if err := run(applier); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(applier.patchedPods[0].patch, map[string]any{"metadata": annotations(nil, nil)}) {
		t.Errorf("pod patch without groups %v", applier.patchedPods)
	}

	// A VM that is off has no instance.
	applier = &recordingApplier{patchErrs: map[string]error{"VirtualMachineInstance": apierrors.NewNotFound(schema.GroupResource{}, "data-vm")}}
	if err := run(applier); err != nil || len(applier.patchedPods) != 1 {
		t.Errorf("stopped VM: %v, pods %v", err, applier.patchedPods)
	}
	for _, kind := range []string{"VirtualMachine", "VirtualMachineInstance"} {
		if err := run(&recordingApplier{patchErrs: map[string]error{kind: errors.New("boom")}}); err == nil {
			t.Errorf("%s patch failure was ignored", kind)
		}
	}
}

func TestSyncSecurityGroupsAppliesAllAndRemovesUnknown(t *testing.T) {
	applier := &recordingApplier{securityGroups: []string{"kloudia-sg-1", "kloudia-sg-gone"}}
	err := NewNetworkProvisioner("kloudia-vms", "", applier).SyncSecurityGroups(context.Background(), func(context.Context) ([]domain.SecurityGroupDetail, error) {
		return []domain.SecurityGroupDetail{
			{SecurityGroup: domain.SecurityGroup{OVNName: "kloudia-sg-1"}},
			{SecurityGroup: domain.SecurityGroup{OVNName: "kloudia-sg-2"}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	names := func(resources []map[string]any) (out []string) {
		for _, r := range resources {
			out = append(out, r["metadata"].(map[string]any)["name"].(string))
		}
		return out
	}
	if got := names(applier.resources); !reflect.DeepEqual(got, []string{"kloudia-sg-1", "kloudia-sg-2"}) {
		t.Errorf("applied %v", got)
	}
	if got := names(applier.deletedResources); !reflect.DeepEqual(got, []string{"kloudia-sg-gone"}) {
		t.Errorf("deleted %v", got)
	}

	// Groups are not known when the database cannot be read, so none may be deleted.
	applier = &recordingApplier{securityGroups: []string{"kloudia-sg-1"}}
	err = NewNetworkProvisioner("kloudia-vms", "", applier).SyncSecurityGroups(context.Background(), func(context.Context) ([]domain.SecurityGroupDetail, error) {
		return nil, errors.New("database down")
	})
	if err == nil || len(applier.deletedResources) != 0 {
		t.Errorf("database down: %v, deleted %v", err, applier.deletedResources)
	}
}

func clusterObject(apiVersion, kind, namespace, name string, labels map[string]any, status map[string]any) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "labels": labels}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta, "status": status}}
}

func TestDynamicApplierPatchesPodsAndListsSecurityGroups(t *testing.T) {
	vmLabels := map[string]any{"kloudia.io/vm-id": "data-vm"}
	objects := []runtime.Object{
		clusterObject("v1", "Pod", "kloudia-vms", "running", vmLabels, map[string]any{"phase": "Running"}),
		clusterObject("v1", "Pod", "kloudia-vms", "pending", vmLabels, map[string]any{"phase": "Pending"}),
		clusterObject("v1", "Pod", "kloudia-vms", "done", vmLabels, map[string]any{"phase": "Succeeded"}),
		clusterObject("v1", "Pod", "kloudia-vms", "other", map[string]any{"kloudia.io/vm-id": "x"}, map[string]any{"phase": "Running"}),
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		corePods: "PodList", ovnSecurityGroups: "SecurityGroupList",
	}, objects...)
	applier := &DynamicApplier{client: client}
	ctx := context.Background()
	// Created through the client: given as objects, the fake would file them under the wrong plural.
	for name, labels := range map[string]map[string]any{
		"ours": {"app.kubernetes.io/managed-by": "kloudia"}, "lb": {"app.kubernetes.io/managed-by": "kloudia-load-balancer"}, "theirs": nil,
	} {
		if _, err := client.Resource(ovnSecurityGroups).Create(ctx, clusterObject("kubeovn.io/v1", "SecurityGroup", "", name, labels, nil), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := applier.PatchPods(ctx, "kloudia-vms", "kloudia.io/vm-id=data-vm", map[string]any{"metadata": map[string]any{"annotations": map[string]any{"a": "b"}}}); err != nil {
		t.Fatal(err)
	}
	patched := map[string]bool{}
	for _, action := range client.Actions() {
		if action.GetVerb() == "patch" {
			patched[action.(interface{ GetName() string }).GetName()] = true
		}
	}
	if !reflect.DeepEqual(patched, map[string]bool{"running": true, "pending": true}) {
		t.Errorf("patched %v", patched)
	}
	got, err := applier.ListSecurityGroups(ctx)
	if slices.Sort(got); err != nil || !reflect.DeepEqual(got, []string{"lb", "ours"}) {
		t.Errorf("security groups %v %v", got, err)
	}
}

// The address is the one on the pod the instance runs in, whatever the instance's status says.
func TestVirtualMachineIPs(t *testing.T) {
	vmi := func(name, project, phase string) *unstructured.Unstructured {
		o := clusterObject("kubevirt.io/v1", "VirtualMachineInstance", "kloudia-vms", name, map[string]any{"kloudia.io/project": project}, map[string]any{
			"phase": phase, "nodeName": "node-1", "interfaces": []any{map[string]any{"ipAddress": "10.0.1.99"}},
		})
		o.SetUID(types.UID("uid-" + name))
		o.Object["spec"] = map[string]any{"networks": []any{map[string]any{"name": "net1", "multus": map[string]any{"networkName": "kloudia-vms/net-a"}}}}
		return o
	}
	pod := func(name, vm, project, node, phase, ip string) *unstructured.Unstructured {
		o := clusterObject("v1", "Pod", "kloudia-vms", name, map[string]any{
			"kubevirt.io": "virt-launcher", "kubevirt.io/created-by": "uid-" + vm, "kloudia.io/project": project,
		}, map[string]any{"phase": phase})
		o.Object["spec"] = map[string]any{"nodeName": node}
		if ip != "" {
			o.SetAnnotations(map[string]string{"net-a.kloudia-vms.ovn.kubernetes.io/ip_address": ip, "net-b.kloudia-vms.ovn.kubernetes.io/ip_address": "10.0.2.1"})
		}
		return o
	}
	onPodNetwork := vmi("data-podnet", "data", "Running")
	onPodNetwork.Object["spec"] = map[string]any{"networks": []any{map[string]any{"name": "default", "pod": map[string]any{}}}}
	stopping := vmi("data-stopping", "data", "Running")
	now := metav1.Now()
	stopping.SetDeletionTimestamp(&now)
	stopping.SetFinalizers([]string{"x"})
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		vmInstances: "VirtualMachineInstanceList", corePods: "PodList",
	},
		vmi("data-a", "data", "Running"), pod("a", "data-a", "data", "node-1", "Running", "10.0.1.5"),
		pod("a-target", "data-a", "data", "node-2", "Running", "10.0.1.6"),        // of a live migration
		pod("a-old", "data-a", "data", "node-1", "Succeeded", "10.0.1.7"),         // of an earlier migration
		pod("a-before", "data-a-before", "data", "node-1", "Running", "10.0.1.8"), // of the VM's instance before a restart
		vmi("data-bare", "data", "Running"), pod("bare", "data-bare", "data", "node-1", "Running", ""),
		vmi("data-podless", "data", "Running"),
		vmi("data-starting", "data", "Scheduled"), pod("starting", "data-starting", "data", "node-1", "Running", "10.0.1.9"),
		stopping, pod("stopping", "data-stopping", "data", "node-1", "Running", "10.0.1.10"),
		onPodNetwork, pod("podnet", "data-podnet", "data", "node-1", "Running", ""),
		vmi("other-a", "other", "Running"), pod("other", "other-a", "other", "node-1", "Running", "10.0.1.5"),
	)
	got, err := NewStatusReader("kloudia-vms", "", client).VirtualMachineIPs(context.Background(), "data")
	if err != nil || !reflect.DeepEqual(got, map[string]string{"data-a": "10.0.1.5", "data-bare": "", "data-podless": "", "data-podnet": ""}) {
		t.Errorf("%v %v", got, err)
	}
}

func TestSecurityGroupsInUse(t *testing.T) {
	vmi := clusterObject("kubevirt.io/v1", "VirtualMachineInstance", "kloudia-vms", "data-a", map[string]any{"kloudia.io/project": "data"}, nil)
	vmi.SetAnnotations(map[string]string{"net.kloudia-vms.ovn.kubernetes.io/security_groups": "kloudia-sg-1,kloudia-sg-22"})
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{vmInstances: "VirtualMachineInstanceList"}, vmi)
	for name, want := range map[string]bool{"kloudia-sg-1": true, "kloudia-sg-22": true, "kloudia-sg-2": false} {
		got, err := NewStatusReader("kloudia-vms", "", client).SecurityGroupsInUse(context.Background(), "data", []domain.SecurityGroup{{OVNName: "kloudia-sg-other"}, {OVNName: name}})
		if err != nil || got != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
