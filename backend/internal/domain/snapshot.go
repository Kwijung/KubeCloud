package domain

import "time"

// Where a snapshot was taken from.
const (
	SnapshotSourceVolume   = "volume"
	SnapshotSourceRootDisk = "rootdisk"
)

// Snapshot is a copy of a volume, or of a virtual machine's root disk, at one moment. It outlives what it
// was taken of, so it keeps its name and size, and a new volume can be made from it.
type Snapshot struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	Source    string `json:"source"`
	// VolumeID and VolumeName name the volume of a volume snapshot.
	VolumeID   string `json:"volumeId"`
	VolumeName string `json:"volumeName"`
	// VMID and VMName name the VM of a root disk snapshot. VMID is cleared when the VM is deleted, as a VM
	// created again under the same name gets the same ID.
	VMID   string `json:"vmId,omitempty"`
	VMName string `json:"vmName,omitempty"`
	// VMDiskGeneration is the root disk the snapshot is taken from; only creating it uses it.
	VMDiskGeneration int `json:"-"`
	// VolumeDiskGeneration is the disk of the volume the snapshot is taken from; only creating it uses it.
	VolumeDiskGeneration int `json:"-"`
	// SizeBytes is the volume's size, which a volume made from the snapshot also gets.
	SizeBytes int64 `json:"sizeBytes"`
	// StoredBytes is the space the snapshot takes, compressed; the cluster reports it once the snapshot is ready.
	StoredBytes int64 `json:"storedBytes,omitempty"`
	// Status and StatusMessage come from the cluster; the store leaves them empty.
	Status        string `json:"status,omitempty"`
	StatusMessage string `json:"statusMessage,omitempty"`
	// ReadyAt is when the snapshot was first seen ready. While it is empty the snapshot may still be copying
	// the volume, and the cluster is asked.
	ReadyAt   *time.Time `json:"-"`
	CreatedAt time.Time  `json:"createdAt"`
}
