package domain

import "time"

// Snapshot is a copy of a volume at one moment. It outlives the volume, so it keeps the volume's name and
// size, and a new volume can be made from it.
type Snapshot struct {
	ID         string `json:"id"`
	ProjectID  string `json:"projectId"`
	Name       string `json:"name"`
	VolumeID   string `json:"volumeId"`
	VolumeName string `json:"volumeName"`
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
