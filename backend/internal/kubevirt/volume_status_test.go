package kubevirt

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func dvObject(volumeID, phase string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cdi.kubevirt.io/v1beta1", "kind": "DataVolume",
		"metadata": map[string]any{"name": VolumeDataVolumeName(volumeID), "namespace": "fjord-vms",
			"labels": map[string]any{"fjord-cloud.io/volume": volumeHash(volumeID)}},
		"status": map[string]any{"phase": phase},
	}}
}

// vmiObject is a VMI whose volumeStatus lists the given volumes with their hotplug phases.
func vmiObject(vmID string, phases map[string]string) *unstructured.Unstructured {
	var statuses []any
	for volumeID, phase := range phases {
		statuses = append(statuses, map[string]any{"name": volumeDiskName(volumeID), "phase": phase, "message": "msg-" + phase})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]any{"name": vmID, "namespace": "fjord-vms"},
		"status":   map[string]any{"phase": "Running", "volumeStatus": statuses},
	}}
}

func TestVolumeStateTable(t *testing.T) {
	attached := domain.Volume{ID: "v1", VMID: "vm-a"}
	free := domain.Volume{ID: "v1"}
	cases := []struct {
		name string
		v    domain.Volume
		dv   *unstructured.Unstructured
		vmis []*unstructured.Unstructured
		want string
	}{
		{"no DataVolume", free, nil, nil, "Missing"},
		{"importing", free, dvObject("v1", "ImportInProgress"), nil, "Creating"},
		{"pending blank", free, dvObject("v1", ""), nil, "Creating"},
		{"failed", free, dvObject("v1", "Failed"), nil, "Failed"},
		{"ready and free", free, dvObject("v1", "Succeeded"), nil, "Available"},
		{"free but still in a VMI", free, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-a", map[string]string{"v1": "Ready"})}, "Detaching"},
		{"detached before it was made", free, dvObject("v1", "ImportInProgress"), []*unstructured.Unstructured{vmiObject("vm-a", map[string]string{"v1": "Pending"})}, "Detaching"},
		{"attached to a stopped VM", attached, dvObject("v1", "Succeeded"), nil, "InUse"},
		{"attached and ready", attached, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-a", map[string]string{"v1": "Ready"})}, "InUse"},
		{"attached, hotplug in progress", attached, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-a", map[string]string{"v1": "AttachedToNode"})}, "Attaching"},
		{"attached, not yet seen", attached, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-a", nil)}, "Attaching"},
		{"attached, hotplug failed", attached, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-a", map[string]string{"v1": "Failed"})}, "Failed"},
		{"attached, other VMI irrelevant", attached, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-b", map[string]string{"v1": "Ready"})}, "InUse"},
	}
	for _, tc := range cases {
		got := volumeState(tc.v, tc.dv, tc.vmis)
		if got.Status != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got.Status, tc.want)
		}
	}
	if got := volumeState(attached, dvObject("v1", "Succeeded"), []*unstructured.Unstructured{vmiObject("vm-a", map[string]string{"v1": "Failed"})}); got.Message != "msg-Failed" {
		t.Errorf("hotplug failure message %q", got.Message)
	}
}

func TestVolumeStatesDetachingWhileOldVMIHoldsIt(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "cdi.kubevirt.io", Version: "v1beta1", Resource: "datavolumes"}:    "DataVolumeList",
		{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}: "VirtualMachineInstanceList",
	}, dvObject("v1", "Succeeded"), dvObject("v2", "Succeeded"), vmiObject("vm-gone", map[string]string{"v1": "Ready"}))
	r := NewStatusReader("fjord-vms", "kvirt", client)
	states, err := r.VolumeStates(context.Background(), []domain.Volume{{ID: "v1"}, {ID: "v2"}, {ID: "v3"}})
	if err != nil {
		t.Fatal(err)
	}
	if states["v1"].Status != "Detaching" || states["v2"].Status != "Available" || states["v3"].Status != "Missing" {
		t.Fatalf("states %#v", states)
	}
}
