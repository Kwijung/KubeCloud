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
	SourceSnapshotID string    `json:"sourceSnapshotId,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

type CreateVolumeInput struct {
	Name    string `json:"name"`
	SizeGiB int    `json:"sizeGiB"`
	// SnapshotID makes the volume from a snapshot; its size is then the snapshot's.
	SnapshotID string `json:"snapshotId,omitempty"`
}
