package domain

import "time"

const (
	// VolumeMinGiB and VolumeMaxGiB bound a volume's size.
	VolumeMinGiB = 1
	VolumeMaxGiB = 1024
	// MaxVolumesPerVM is how many volumes one virtual machine can have attached.
	MaxVolumesPerVM = 8
)

// Volume is an extra disk a project creates on its own and attaches to one virtual machine at a time. It
// outlives the virtual machine: deleting the machine detaches it.
type Volume struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	SizeBytes int64  `json:"sizeBytes"`
	// VMID is the attached virtual machine, empty when detached.
	VMID string `json:"vmId,omitempty"`
	// Status and StatusMessage come from the cluster; the store leaves them empty.
	Status        string `json:"status,omitempty"`
	StatusMessage string `json:"statusMessage,omitempty"`
	// DevicePath is where an attached volume shows up inside the guest.
	DevicePath string `json:"devicePath,omitempty"`
	// SourceSnapshotID is the snapshot the volume was made from, if any.
	SourceSnapshotID string `json:"sourceSnapshotId,omitempty"`
	// DiskGeneration counts the disks a volume has had: each revert to a snapshot moves it to a new one.
	DiskGeneration int `json:"-"`
	// RevertDisk is the generation of the newest disk a revert made; while reverting, the one being made.
	// Each revert takes a new one, so a cancelled revert's disk, still going away, is never reused.
	RevertDisk int `json:"-"`
	// RevertingTo is the snapshot the volume is being reverted to, empty otherwise.
	RevertingTo string `json:"revertingTo,omitempty"`
	// RevertError is why the last revert failed; a new revert clears it.
	RevertError string    `json:"revertError,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

type CreateVolumeInput struct {
	Name    string `json:"name"`
	SizeGiB int    `json:"sizeGiB"`
	// SnapshotID makes the volume from a snapshot; its size is then the snapshot's.
	SnapshotID string `json:"snapshotId,omitempty"`
}
