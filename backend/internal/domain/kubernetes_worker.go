package domain

import (
	"slices"
	"time"
)

const (
	KubernetesWorkerCreating = "Creating"
	KubernetesWorkerReady    = "Ready"
	KubernetesWorkerNotReady = "NotReady"
	KubernetesWorkerDeleting = "Deleting"
)

const (
	// KubernetesJoinTimeout is how long a new worker has to join, and how long its token is good for. One that has
	// not joined by then is replaced.
	KubernetesJoinTimeout = 30 * time.Minute
	// KubernetesDrainTimeout is how long pods get to leave a worker that goes.
	KubernetesDrainTimeout = 5 * time.Minute
)

// KubernetesWorker is a VM that runs a cluster's pods. Its ID is also the name of its node.
type KubernetesWorker struct {
	ID        string    `json:"id"`
	Version   string    `json:"version"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`

	// Joined says that its node has been in the cluster, Ready that it was fine when last seen.
	Joined bool `json:"-"`
	Ready  bool `json:"-"`
	// DeletingAt is when it was asked to go; zero for one that stays.
	DeletingAt time.Time `json:"-"`
}

// SetStatus works out the status from what the database knows.
func (w *KubernetesWorker) SetStatus() {
	switch {
	case !w.DeletingAt.IsZero():
		w.Status = KubernetesWorkerDeleting
	case !w.Joined:
		w.Status = KubernetesWorkerCreating
	case w.Ready:
		w.Status = KubernetesWorkerReady
	default:
		w.Status = KubernetesWorkerNotReady
	}
}

// PlanKubernetesWorkers says how many workers to add and which ones to remove next. An upgrade adds one worker of the
// new version, waits until it is ready, and only then removes an old one, so a version that does not work stops there
// with the old workers in place.
func PlanKubernetesWorkers(c KubernetesCluster, now time.Time) (add int, remove []string) {
	var old, current []KubernetesWorker
	allReady, leaving := true, false
	for _, w := range c.Workers {
		switch {
		case !w.DeletingAt.IsZero():
			leaving = true
		case !w.Joined && now.Sub(w.CreatedAt) > KubernetesJoinTimeout:
			remove = append(remove, w.ID)
		case w.Version != c.Version:
			old = append(old, w)
		default:
			current = append(current, w)
			allReady = allReady && w.Joined && w.Ready
		}
	}
	excess := len(old) + len(current) - c.WorkerCount
	switch {
	case excess < 0:
		return -excess, remove
	case excess == 0:
		if len(old) > 0 && allReady && !leaving && len(remove) == 0 {
			return 1, nil
		}
		return 0, remove
	}
	if len(old) > 0 && len(current) > 0 && !allReady {
		excess-- // the new one has yet to show that it works
	}
	// The least useful first: of the old version, then not ready, then the newest.
	candidates := append(old, current...)
	slices.SortStableFunc(candidates, func(a, b KubernetesWorker) int {
		rank := func(w KubernetesWorker) int {
			r := 0
			if w.Version == c.Version {
				r += 2
			}
			if w.Joined && w.Ready {
				r++
			}
			return r
		}
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	for _, w := range candidates[:excess] {
		remove = append(remove, w.ID)
	}
	return 0, remove
}
