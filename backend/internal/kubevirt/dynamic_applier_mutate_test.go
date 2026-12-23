package kubevirt

import (
	"context"
	"errors"
	"reflect"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

var vmGVR = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachines"}

// Two attaches racing on one VM must both end up in its spec: the loser of the race re-reads and re-applies.
func TestMutateVirtualMachineRetriesOnConflict(t *testing.T) {
	existing := &unstructured.Unstructured{Object: testVMSpec()}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{vmGVR: "VirtualMachineList"}, existing)
	tracker := client.Tracker()
	conflicts := 1
	client.PrependReactor("update", "virtualmachines", func(k8stesting.Action) (bool, runtime.Object, error) {
		if conflicts == 0 {
			return false, nil, nil
		}
		conflicts--
		// Another writer attaches a volume between our read and our update.
		current, err := tracker.Get(vmGVR, "kloudia-vms", "platform-web-01")
		if err != nil {
			return true, nil, err
		}
		other := current.(*unstructured.Unstructured).DeepCopy()
		AttachVolumeToSpec(other.Object, testVolume("platform-other", 1))
		if err := tracker.Update(vmGVR, other, "kloudia-vms"); err != nil {
			return true, nil, err
		}
		return true, nil, apierrors.NewConflict(vmGVR.GroupResource(), "platform-web-01", nil)
	})
	applier := &DynamicApplier{client: client}
	err := applier.MutateVirtualMachine(context.Background(), "kloudia-vms", "platform-web-01", func(vm map[string]any) bool {
		return AttachVolumeToSpec(vm, testVolume("platform-mine", 1))
	})
	if err != nil {
		t.Fatalf("mutate: %v", err)
	}
	got, err := client.Resource(vmGVR).Namespace("kloudia-vms").Get(context.Background(), "platform-web-01", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, volumes := specLists(got.Object)
	want := []string{"rootdisk", "cloudinitdisk", volumeDiskName("platform-other"), volumeDiskName("platform-mine")}
	if !reflect.DeepEqual(namesOf(volumes), want) {
		t.Fatalf("volumes %v, want %v", namesOf(volumes), want)
	}
}

func TestMutateVirtualMachineReportsMissingVM(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{vmGVR: "VirtualMachineList"})
	applier := &DynamicApplier{client: client}
	err := applier.MutateVirtualMachine(context.Background(), "kloudia-vms", "platform-gone", func(map[string]any) bool { return true })
	if !errors.Is(err, ErrVirtualMachineNotFound) {
		t.Fatalf("expected ErrVirtualMachineNotFound, got %v", err)
	}
}
