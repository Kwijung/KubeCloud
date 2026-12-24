package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// syncLogInterval is how often the loop logs a failure that goes on.
const syncLogInterval = 10 * time.Minute

// syncDeleteTimeout is how long the loop waits for a pod to go, holding the lock of the VPC. It is short, as a
// pod on a dead node stays for long; a later round goes on.
const syncDeleteTimeout = 5 * time.Second

// syncAddressRounds is how many rounds a load balancer is left as it is because a running target has no known
// address. After that it is written without the target.
const syncAddressRounds = 3

// LoadBalancerSync keeps load balancers in the cluster as the database has them, with their targets' current
// addresses: a VM that is started again may get another one. It also finishes what a failed request left, and
// deletes the load balancers marked for it.
type LoadBalancerSync struct {
	routes   loadBalancerRoutes
	failures failureLog
	// waited counts the rounds a load balancer has been left as it is, by ID.
	waited map[string]int
}

// Run syncs once and then at every interval until ctx ends.
func (s *LoadBalancerSync) Run(ctx context.Context, every time.Duration) {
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

// round writes the load balancers that differ from what was last written. One that fails does not stop the
// others, and is tried again in the next round.
func (s *LoadBalancerSync) round(ctx context.Context) {
	failures := map[string]error{}
	if lbs, err := s.list(ctx); err != nil {
		failures["list load balancers"] = err
	} else {
		type lookup struct {
			addresses map[string]string
			err       error
		}
		projects := map[string]lookup{}
		for _, lb := range lbs {
			if lb.Status == domain.LoadBalancerDeleting {
				if err := s.update(ctx, lb); err != nil {
					failures["delete load balancer "+lb.ID] = err
				}
				continue
			}
			project, ok := projects[lb.ProjectID]
			if !ok {
				project.addresses, project.err = s.addresses(ctx, lb.ProjectID)
				projects[lb.ProjectID] = project
			}
			if project.err != nil {
				failures["read VM addresses of "+lb.ProjectID] = project.err
				continue
			}
			s.routes.setTargetAddresses(lb, project.addresses)
			if s.routes.lastApplied(lb.ID).form == appliedForm(lb) {
				continue
			}
			err := s.update(ctx, lb)
			if errors.Is(err, errTargetAddressUnknown) {
				s.waited[lb.ID]++
				continue
			}
			delete(s.waited, lb.ID)
			if err != nil {
				failures["apply load balancer "+lb.ID] = err
			}
		}
	}
	s.failures.log(failures)
}

func (s *LoadBalancerSync) list(ctx context.Context) ([]domain.LoadBalancer, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	return s.routes.store.ListAllLoadBalancers(ctx)
}

func (s *LoadBalancerSync) addresses(ctx context.Context, projectID string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	return s.routes.vmAddresses(ctx, projectID)
}

// update writes or deletes a load balancer under the lock of its VPC, reading it again first: a request may have
// changed or deleted it since the round began.
func (s *LoadBalancerSync) update(ctx context.Context, listed domain.LoadBalancer) error {
	waitCtx, cancelWait := context.WithTimeout(ctx, changeTimeout)
	defer cancelWait()
	unlock, err := s.routes.locks.lock(waitCtx, listed.NetworkID)
	if err != nil {
		return fmt.Errorf("wait for the vpc: %w", err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	lb, err := s.routes.store.GetLoadBalancer(ctx, listed.ProjectID, listed.ID)
	if errors.Is(err, storepkg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if lb.Status == domain.LoadBalancerDeleting {
		ctx, cancel := context.WithTimeout(ctx, syncDeleteTimeout)
		defer cancel()
		return s.routes.remove(ctx, lb)
	}
	return s.routes.apply(ctx, lb, s.waited[lb.ID] < syncAddressRounds)
}

// failureLog logs a sync loop's failures when they begin, at every syncLogInterval while they go on, and when they
// end.
type failureLog struct {
	loop string
	// logged is when each failure that still goes on was last logged, by what it is about.
	logged map[string]time.Time
}

// log takes the failures of one round, by what they are about.
func (l failureLog) log(failures map[string]error) {
	for what := range l.logged {
		if failures[what] == nil {
			log.Printf("%s: %s: no longer fails", l.loop, what)
			delete(l.logged, what)
		}
	}
	for what, err := range failures {
		if last, ok := l.logged[what]; !ok || time.Since(last) >= syncLogInterval {
			log.Printf("%s: %s: %v", l.loop, what, err)
			l.logged[what] = time.Now()
		}
	}
}
