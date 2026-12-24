package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

const (
	// containerStepInterval is how soon a change that waits for a pod to go is looked at again.
	containerStepInterval = time.Second
	// containerFollowTime is how long a change is followed that closely. The loop goes on after it.
	containerFollowTime = time.Minute

	containerFirstRetry = 10 * time.Second
	containerLastRetry  = 5 * time.Minute
	// containerSteady is how long a replaced pod has to last for the next retry to be quick again.
	containerSteady = 10 * time.Minute
)

// ContainerSync brings containers in the cluster to what the database says. A request saves what the user wants and
// calls follow, which takes the steps one after the other; the loop takes those that are left, and replaces pods
// that were evicted or are missing. A step never waits for a pod, so it holds the lock of the VPC only shortly.
type ContainerSync struct {
	store       Store
	provisioner NetworkProvisioner
	cluster     ContainerCluster // nil when there are no containers
	locks       *vpcLocks
	vpcDNS      bool // whether VPCs get DNS servers
	failures    failureLog

	mu       sync.Mutex
	followed map[string]time.Time // until when, by container ID
	retries  map[string]*containerRetry
	now      func() time.Time
	interval time.Duration
}

// containerRetry spaces out the pods that replace a container's lost ones.
type containerRetry struct {
	generation int
	count      int
	at         time.Time // when the next pod may be made; zero while there is a pod
	replaced   time.Time // when the last one was made
}

func newContainerSync(store Store, provisioner NetworkProvisioner, cluster ContainerCluster, locks *vpcLocks, vpcDNS bool) *ContainerSync {
	return &ContainerSync{
		store: store, provisioner: provisioner, cluster: cluster, locks: locks, vpcDNS: vpcDNS, failures: failureLog{"container sync", map[string]time.Time{}},
		followed: map[string]time.Time{}, retries: map[string]*containerRetry{}, now: time.Now, interval: containerStepInterval,
	}
}

// Run looks at all containers once and then at every interval until ctx ends.
func (s *ContainerSync) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		s.round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// round takes a step for every container that needs one. One that fails does not stop the others.
func (s *ContainerSync) round(ctx context.Context) {
	failures := map[string]error{}
	containers, pods, err := s.read(ctx)
	if err != nil {
		failures["read containers"] = err
	}
	s.forget(containers, err)
	for _, c := range containers {
		if next := s.next(c, pods[c.ID]); next == stepNone || next == stepWait {
			continue
		}
		if _, err := s.step(ctx, c); err != nil {
			failures["container "+c.ID] = err
		}
	}
	s.failures.log(failures)
}

func (s *ContainerSync) read(ctx context.Context) ([]domain.Container, map[string]*domain.ContainerPod, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	containers, err := s.store.ListAllContainers(ctx)
	if err != nil || len(containers) == 0 {
		return nil, nil, err
	}
	pods, err := s.cluster.Pods(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	return containers, pods, nil
}

// forget drops the retries of containers that no longer exist.
func (s *ContainerSync) forget(containers []domain.Container, err error) {
	if err != nil {
		return
	}
	known := map[string]bool{}
	for _, c := range containers {
		known[c.ID] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.retries {
		if !known[id] {
			delete(s.retries, id)
		}
	}
}

// follow brings one container to what the database says in the background.
func (s *ContainerSync) follow(c domain.Container) {
	if s.cluster == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, running := s.followed[c.ID]
	s.followed[c.ID] = s.now().Add(containerFollowTime)
	if !running {
		go s.run(c)
	}
}

func (s *ContainerSync) run(c domain.Container) {
	for {
		s.mu.Lock()
		until := s.followed[c.ID]
		s.mu.Unlock()
		settled, err := s.step(context.Background(), c)
		if err != nil {
			log.Printf("container %s: %v", c.ID, err)
		}
		s.mu.Lock()
		// A request that came during the step may want something else.
		if s.followed[c.ID].Equal(until) && (settled || s.now().After(until)) {
			delete(s.followed, c.ID)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if !settled || err != nil {
			time.Sleep(s.interval)
		}
	}
}

type containerStep int

const (
	stepNone      containerStep = iota
	stepWait                    // for a pod to go
	stepDeletePod               // the old one, or all there is
	stepReplace                 // delete a pod that was evicted
	stepCreatePod
	stepRemember // that the pod was made
	stepEnded    // remember that it finished, should the pod go
	stepRemove   // the record, as the pod is gone
)

// next says what a container needs. It is the only place that decides.
func (s *ContainerSync) next(c domain.Container, pod *domain.ContainerPod) containerStep {
	switch {
	case pod != nil && pod.Terminating:
		return stepWait
	case c.Deleting && pod == nil:
		return stepRemove
	case c.Stopped && pod == nil:
		return stepNone
	case c.Deleting, c.Stopped:
		return stepDeletePod
	case pod == nil && !c.Launched:
		return stepCreatePod
	case pod == nil && c.Ended != nil:
		return stepNone
	case pod == nil:
		if c.RestartPolicy != domain.RestartNever && s.due(c) {
			return stepCreatePod
		}
		return stepNone
	case !c.Current(pod):
		return stepDeletePod
	case pod.Failed && c.RestartPolicy != domain.RestartNever:
		if s.due(c) {
			return stepReplace
		}
		return stepNone
	case pod.Finished && pod.Exit != nil && c.Ended == nil:
		return stepEnded
	case !c.Launched:
		return stepRemember
	}
	return stepNone
}

// due says whether a lost pod may be replaced now. The first time it is asked it starts the wait.
func (s *ContainerSync) due(c domain.Container) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	r := s.retries[c.ID]
	if r == nil || r.generation != c.Generation {
		r = &containerRetry{generation: c.Generation}
		s.retries[c.ID] = r
	}
	if r.at.IsZero() {
		if now.Sub(r.replaced) >= containerSteady {
			r.count = 0
		}
		r.at = now.Add(min(containerFirstRetry<<min(r.count, 10), containerLastRetry))
	}
	return !now.Before(r.at)
}

// replaced notes that a container has a pod again, so that the next loss starts a new, longer wait.
func (s *ContainerSync) replaced(c domain.Container) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.retries[c.ID]; r != nil && r.generation == c.Generation && !r.at.IsZero() {
		r.count++
		r.at, r.replaced = time.Time{}, s.now()
	}
}

// step takes the lock of a container's VPC and does what the container needs next, reading it again first.
// settled is false when there is more to come.
func (s *ContainerSync) step(ctx context.Context, listed domain.Container) (settled bool, err error) {
	waitCtx, cancelWait := context.WithTimeout(ctx, changeTimeout)
	defer cancelWait()
	unlock, err := s.locks.lock(waitCtx, listed.NetworkID)
	if err != nil {
		return false, fmt.Errorf("wait for the vpc: %w", err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	c, err := s.store.GetContainer(ctx, listed.ProjectID, listed.ID)
	if errors.Is(err, storepkg.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return s.advance(ctx, c)
}

// advance is step for a caller that holds the lock of the VPC and has just read the container.
func (s *ContainerSync) advance(ctx context.Context, c domain.Container) (settled bool, err error) {
	pod, err := s.cluster.Pod(ctx, c.ID)
	if err != nil {
		return false, fmt.Errorf("read pod: %w", err)
	}
	switch s.next(c, pod) {
	case stepWait:
		return false, nil
	case stepDeletePod, stepReplace:
		if err := s.cluster.DeletePod(ctx, c.ID); err != nil {
			return false, fmt.Errorf("delete pod: %w", err)
		}
		return false, nil
	case stepCreatePod:
		subnet, err := s.store.GetSubnet(ctx, c.ProjectID, c.SubnetID)
		if err != nil {
			return false, fmt.Errorf("read subnet: %w", err)
		}
		// A VPC may be without a server, as when its subnets are full.
		hasDNS := false
		if s.vpcDNS {
			if _, err := s.store.GetVPCDNS(ctx, c.NetworkID); err == nil {
				hasDNS = true
			} else if !errors.Is(err, storepkg.ErrNotFound) {
				return false, fmt.Errorf("read dns server: %w", err)
			}
		}
		if err := s.cluster.CreatePod(ctx, c, subnet, hasDNS); err != nil {
			return false, fmt.Errorf("create pod: %w", err)
		}
		s.replaced(c)
		return s.remember(ctx, c)
	case stepRemember:
		return s.remember(ctx, c)
	case stepEnded:
		if err := s.store.MarkContainerEnded(ctx, c.ID, c.Generation, pod.Exit.Code); err != nil {
			return false, fmt.Errorf("save that it ended: %w", err)
		}
		return true, nil
	case stepRemove:
		return s.remove(ctx, c)
	}
	return true, nil
}

func (s *ContainerSync) remember(ctx context.Context, c domain.Container) (bool, error) {
	if err := s.store.MarkContainerLaunched(ctx, c.ID, c.Generation); err != nil {
		return false, fmt.Errorf("save that it was started: %w", err)
	}
	return true, nil
}

// remove gives back the address of a container whose pod is gone, and then deletes its record.
func (s *ContainerSync) remove(ctx context.Context, c domain.Container) (bool, error) {
	subnet, err := s.store.GetSubnet(ctx, c.ProjectID, c.SubnetID)
	if err != nil {
		return false, fmt.Errorf("read subnet: %w", err)
	}
	network, err := s.store.GetNetwork(ctx, c.ProjectID, c.NetworkID)
	if err != nil {
		return false, fmt.Errorf("read network: %w", err)
	}
	if err := s.provisioner.ReleaseSubnetIP(ctx, network.OVNVPCName, subnet, c.PrivateIP); err != nil {
		return false, err
	}
	if err := s.store.DeleteContainer(ctx, c.ProjectID, c.ID); err != nil && !errors.Is(err, storepkg.ErrNotFound) {
		return false, fmt.Errorf("delete record: %w", err)
	}
	return true, nil
}
