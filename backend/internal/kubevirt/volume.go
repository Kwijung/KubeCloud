package kubevirt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// ErrVirtualMachineNotFound is returned when the VirtualMachine does not exist in the cluster.
var ErrVirtualMachineNotFound = errors.New("virtual machine not found in the cluster")

// VolumeDataVolumeName is the DataVolume (and PVC) that holds a volume's first disk.
func VolumeDataVolumeName(volumeID string) string {
	return VolumeClaimName(volumeID, 0)
}

// VolumeClaimName is the DataVolume (and PVC) of a volume's disk of the given generation. Generation 0 keeps
// the name volumes had before reverts existed; each revert to a snapshot makes the next one.
func VolumeClaimName(volumeID string, generation int) string {
	if generation == 0 {
		return volumeID + "-volume"
	}
	return volumeID + "-volume-r" + strconv.Itoa(generation)
}

func volumeHash(volumeID string) string {
	sum := sha256.Sum256([]byte(volumeID))
	return hex.EncodeToString(sum[:])[:12]
}

// volumeSerial is the disk serial the guest sees; it names the /dev/disk/by-id link. 15 characters.
func volumeSerial(volumeID string) string {
	return "kv-" + volumeHash(volumeID)
}

// volumeDiskName names the volume's disk and volume entries in the VirtualMachine spec.
func volumeDiskName(volumeID string) string {
	return "vol-" + volumeHash(volumeID)
}

// VolumeDevicePath is where an attached volume appears inside a Linux guest. Volumes attach on the SCSI bus,
// and QEMU's SCSI disks show up as scsi-0QEMU_QEMU_HARDDISK_<serial> (measured on KubeVirt v1.9.1).
func VolumeDevicePath(volumeID string) string {
	return "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_" + volumeSerial(volumeID)
}

// BuildVolumeDataVolume builds the DataVolume of a volume: blank, or restored from its snapshot. It requests its size with spec.storage, so
// CDI adds the file system overhead and the guest sees the full size. Nothing owns it, so deleting a VM
// leaves it.
func BuildVolumeDataVolume(namespace string, storageClassName string, accessMode string, v domain.Volume) map[string]any {
	if accessMode == "" {
		accessMode = "ReadWriteOnce"
	}
	return map[string]any{
		"apiVersion": "cdi.kubevirt.io/v1beta1",
		"kind":       "DataVolume",
		"metadata": map[string]any{
			"name":      VolumeClaimName(v.ID, v.DiskGeneration),
			"namespace": namespace,
			"labels": map[string]any{
				"app.kubernetes.io/name":       "fjord",
				"app.kubernetes.io/managed-by": "fjord",
				"fjord-cloud.io/project":       v.ProjectID,
				// Label values stop at 63 characters and volume IDs can be longer, so the label is a hash.
				"fjord-cloud.io/volume": volumeHash(v.ID),
			},
			"annotations": map[string]any{"fjord-cloud.io/volume-id": v.ID},
		},
		"spec": map[string]any{
			"source": volumeSource(namespace, v),
			"storage": map[string]any{
				"accessModes":      []any{accessMode},
				"resources":        map[string]any{"requests": map[string]any{"storage": formatBytes(v.SizeBytes)}},
				"storageClassName": storageClassName,
			},
		},
	}
}

// BuildRevertDataVolume builds the next disk of a volume being reverted, made from the snapshot it is
// reverting to.
func BuildRevertDataVolume(namespace string, storageClassName string, accessMode string, v domain.Volume) map[string]any {
	next := v
	next.DiskGeneration = v.RevertDisk
	next.SourceSnapshotID = v.RevertingTo
	return BuildVolumeDataVolume(namespace, storageClassName, accessMode, next)
}

// volumeSource is where a volume's data comes from: its snapshot, or nothing.
func volumeSource(namespace string, v domain.Volume) map[string]any {
	if v.SourceSnapshotID != "" {
		return map[string]any{"snapshot": map[string]any{"namespace": namespace, "name": SnapshotName(v.SourceSnapshotID)}}
	}
	return map[string]any{"blank": map[string]any{}}
}

func templateSpec(vm map[string]any) map[string]any {
	spec := childMap(childMap(childMap(vm, "spec"), "template"), "spec")
	childMap(childMap(spec, "domain"), "devices")
	return spec
}

func childMap(m map[string]any, key string) map[string]any {
	if c, ok := m[key].(map[string]any); ok {
		return c
	}
	c := map[string]any{}
	m[key] = c
	return c
}

func hasNamed(items []any, name string) bool {
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["name"] == name {
			return true
		}
	}
	return false
}

func withoutNamed(items []any, name string) ([]any, bool) {
	out := make([]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok && m["name"] == name {
			continue
		}
		out = append(out, it)
	}
	return out, len(out) != len(items)
}

// AttachVolumeToSpec adds a volume's hotpluggable disk to a VirtualMachine object. It reports whether the
// spec changed: false when the volume is already there.
func AttachVolumeToSpec(vm map[string]any, v domain.Volume) bool {
	spec := templateSpec(vm)
	devices := spec["domain"].(map[string]any)["devices"].(map[string]any)
	disks, _ := devices["disks"].([]any)
	volumes, _ := spec["volumes"].([]any)
	name := volumeDiskName(v.ID)
	if hasNamed(disks, name) && hasNamed(volumes, name) {
		return false
	}
	disks, _ = withoutNamed(disks, name)
	volumes, _ = withoutNamed(volumes, name)
	devices["disks"] = append(disks, map[string]any{
		"name":   name,
		"serial": volumeSerial(v.ID),
		"disk":   map[string]any{"bus": "scsi"},
	})
	spec["volumes"] = append(volumes, map[string]any{
		"name":       name,
		"dataVolume": map[string]any{"name": VolumeClaimName(v.ID, v.DiskGeneration), "hotpluggable": true},
	})
	return true
}

// DetachVolumeFromSpec removes a volume's disk from a VirtualMachine object and reports whether it was there.
func DetachVolumeFromSpec(vm map[string]any, volumeID string) bool {
	spec := templateSpec(vm)
	devices := spec["domain"].(map[string]any)["devices"].(map[string]any)
	disks, _ := devices["disks"].([]any)
	volumes, _ := spec["volumes"].([]any)
	name := volumeDiskName(volumeID)
	disks, diskGone := withoutNamed(disks, name)
	volumes, volumeGone := withoutNamed(volumes, name)
	if !diskGone && !volumeGone {
		return false
	}
	devices["disks"] = disks
	spec["volumes"] = volumes
	return true
}

func (p *Provisioner) CreateVolume(ctx context.Context, v domain.Volume) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	return p.applier.Apply(ctx, BuildVolumeDataVolume(p.namespace, p.storageClassName, p.diskAccessMode, v))
}

// DeleteVolume deletes every disk the volume has had: the one in use, older ones and any a revert made, so
// none outlives the volume. Disks already gone count as deleted.
func (p *Provisioner) DeleteVolume(ctx context.Context, v domain.Volume) error {
	last := max(v.DiskGeneration, v.RevertDisk)
	var errs []error
	for generation := 0; generation <= last; generation++ {
		errs = append(errs, p.DeleteVolumeDisk(ctx, v, generation))
	}
	return errors.Join(errs...)
}

// DeleteVolumeDisk deletes one disk of a volume: its DataVolume and its PVC, since CDI may already have
// removed a finished DataVolume and left the PVC without an owner.
func (p *Provisioner) DeleteVolumeDisk(ctx context.Context, v domain.Volume, generation int) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	disk := v
	disk.DiskGeneration = generation
	return errors.Join(
		p.applier.Delete(ctx, BuildVolumeDataVolume(p.namespace, p.storageClassName, p.diskAccessMode, disk)),
		p.applier.Delete(ctx, map[string]any{
			"apiVersion": "v1", "kind": "PersistentVolumeClaim",
			"metadata": map[string]any{"name": VolumeClaimName(v.ID, generation), "namespace": p.namespace},
		}),
	)
}

// CreateRevertDisk makes the disk a volume being reverted moves onto.
func (p *Provisioner) CreateRevertDisk(ctx context.Context, v domain.Volume) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	return p.applier.Apply(ctx, BuildRevertDataVolume(p.namespace, p.storageClassName, p.diskAccessMode, v))
}

// DeleteRevertDisk removes the disk a revert made, when it failed or was cancelled.
func (p *Provisioner) DeleteRevertDisk(ctx context.Context, v domain.Volume) error {
	return p.DeleteVolumeDisk(ctx, v, v.RevertDisk)
}

// AttachVolume adds the volume to the VM's spec. KubeVirt hotplugs it into a running VM, and a stopped VM
// gets it when it starts.
func (p *Provisioner) AttachVolume(ctx context.Context, vmID string, v domain.Volume) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	return p.applier.MutateVirtualMachine(ctx, p.namespace, vmID, func(vm map[string]any) bool {
		return AttachVolumeToSpec(vm, v)
	})
}

// DetachVolume removes the volume from the VM's spec. A VM missing from the cluster has nothing to detach.
func (p *Provisioner) DetachVolume(ctx context.Context, vmID string, volumeID string) error {
	if p == nil || p.applier == nil {
		return errors.New("kubevirt applier is not configured")
	}
	err := p.applier.MutateVirtualMachine(ctx, p.namespace, vmID, func(vm map[string]any) bool {
		return DetachVolumeFromSpec(vm, volumeID)
	})
	if errors.Is(err, ErrVirtualMachineNotFound) {
		return nil
	}
	return err
}
