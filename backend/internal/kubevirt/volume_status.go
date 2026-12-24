package kubevirt

import (
	"context"
	"strings"

	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

// Volume statuses as the API reports them.
const (
	VolumeCreating  = "Creating"
	VolumeAvailable = "Available"
	VolumeAttaching = "Attaching"
	VolumeInUse     = "InUse"
	VolumeDetaching = "Detaching"
	VolumeFailed    = "Failed"
	VolumeMissing   = "Missing"
	VolumeReverting = "Reverting"
)

// How the disk a revert makes has turned out, in VolumeState.Revert; empty while it is still being made.
const (
	RevertSucceeded = "Succeeded"
	RevertFailed    = "Failed"
)

// VolumeState is a volume's status worked out from the cluster, with the cluster's reason when it failed or
// is stuck.
type VolumeState struct {
	Status  string
	Message string
	// Revert says how a revert's new disk turned out, for the caller to finish or end the revert.
	Revert string
}

// VolumeStates works out the status of each volume, keyed by volume ID. It lists the namespace's volume
// DataVolumes and VMIs once, however many volumes are asked about.
func (r *StatusReader) VolumeStates(ctx context.Context, volumes []domain.Volume) (map[string]VolumeState, error) {
	dvs, err := r.client.Resource(schema.GroupVersionResource{Group: "cdi.kubevirt.io", Version: "v1beta1", Resource: "datavolumes"}).
		Namespace(r.namespace).List(ctx, v1.ListOptions{LabelSelector: "kloudia.io/volume"})
	if err != nil {
		return nil, err
	}
	vmiList, err := r.client.Resource(schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}).
		Namespace(r.namespace).List(ctx, v1.ListOptions{})
	if err != nil {
		return nil, err
	}
	byName := map[string]*unstructured.Unstructured{}
	for i := range dvs.Items {
		byName[dvs.Items[i].GetName()] = &dvs.Items[i]
	}
	vmis := make([]*unstructured.Unstructured, len(vmiList.Items))
	for i := range vmiList.Items {
		vmis[i] = &vmiList.Items[i]
	}
	states := make(map[string]VolumeState, len(volumes))
	for _, v := range volumes {
		if v.RevertingTo != "" {
			states[v.ID] = revertState(byName[VolumeClaimName(v.ID, v.RevertDisk)])
			continue
		}
		states[v.ID] = volumeState(v, byName[VolumeClaimName(v.ID, v.DiskGeneration)], vmis)
	}
	return states, nil
}

// revertState is the status of a volume being reverted, from the new disk the revert is making. A disk not
// listed yet is still being made.
func revertState(dv *unstructured.Unstructured) VolumeState {
	if dv == nil {
		return VolumeState{Status: VolumeReverting}
	}
	switch statusField(dv, "phase") {
	case "Succeeded":
		return VolumeState{Status: VolumeReverting, Revert: RevertSucceeded}
	case "Failed":
		return VolumeState{Status: VolumeReverting, Revert: RevertFailed, Message: conditionMessage(dv)}
	}
	return VolumeState{Status: VolumeReverting}
}

// volumeState works out one volume's status from its DataVolume and the namespace's VMIs.
func volumeState(v domain.Volume, dv *unstructured.Unstructured, vmis []*unstructured.Unstructured) VolumeState {
	if dv == nil {
		return VolumeState{Status: VolumeMissing}
	}
	switch phase := statusField(dv, "phase"); phase {
	case "Succeeded":
	case "Failed":
		return VolumeState{Status: VolumeFailed, Message: conditionMessage(dv)}
	default:
		return VolumeState{Status: VolumeCreating}
	}
	disk := volumeDiskName(v.ID)
	if v.VMID == "" {
		for _, vmi := range vmis {
			if _, ok := hotplugStatus(vmi, disk); ok {
				return VolumeState{Status: VolumeDetaching}
			}
		}
		return VolumeState{Status: VolumeAvailable}
	}
	for _, vmi := range vmis {
		if vmi.GetName() != v.VMID {
			continue
		}
		st, ok := hotplugStatus(vmi, disk)
		if !ok {
			return VolumeState{Status: VolumeAttaching}
		}
		phase, _ := st["phase"].(string)
		message, _ := st["message"].(string)
		switch {
		case phase == "Ready":
			return VolumeState{Status: VolumeInUse}
		case strings.Contains(strings.ToLower(phase), "fail"):
			return VolumeState{Status: VolumeFailed, Message: message}
		default:
			return VolumeState{Status: VolumeAttaching, Message: message}
		}
	}
	// A stopped VM has no VMI; the volume is in its spec and attaches when it starts.
	return VolumeState{Status: VolumeInUse}
}

func hotplugStatus(vmi *unstructured.Unstructured, disk string) (map[string]any, bool) {
	list, _, _ := unstructured.NestedSlice(vmi.Object, "status", "volumeStatus")
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && m["name"] == disk {
			return m, true
		}
	}
	return nil, false
}

func conditionMessage(obj *unstructured.Unstructured) string {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		if m, ok := c.(map[string]any); ok {
			if msg, _ := m["message"].(string); msg != "" && m["status"] != "True" {
				return msg
			}
		}
	}
	return ""
}
