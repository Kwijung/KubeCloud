package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/kloudia/kloudia/backend/internal/domain"
	storepkg "github.com/kloudia/kloudia/backend/internal/store"
)

// syncLogInterval is how often the loop logs a failure that goes on.
const syncLogInterval = 10 * time.Minute

// LoadBalancerSync keeps load balancers in the cluster as the database has them, with their targets' current
// addresses: a VM that is started again may get another one. It also finishes what a failed request left.
type LoadBalancerSync struct {
	routes loadBalancerRoutes
	// logged is when each failure that still goes on was last logged, by what it is about.
	logged map[string]time.Time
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
			project, ok := projects[lb.ProjectID]
			if !ok {
				project.addresses, project.err = s.addresses(ctx, lb.ProjectID)
				projects[lb.ProjectID] = project
			}
			if project.err != nil {
				failures["read VM addresses of "+lb.ProjectID] = project.err
				continue
			}
			setTargetAddresses(lb, project.addresses)
			if applied, ok := s.routes.applied.Load(lb.ID); ok && applied == appliedForm(lb) {
				continue
			}
			if err := s.apply(ctx, lb); err != nil {
				failures["apply load balancer "+lb.ID] = err
			}
		}
	}
	s.log(failures)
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

// apply writes a load balancer under the lock of its VPC, reading it again first: a request may have changed
// or deleted it since the round began.
func (s *LoadBalancerSync) apply(ctx context.Context, listed domain.LoadBalancer) error {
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
	return s.routes.apply(ctx, lb)
}

// log logs a failure when it begins, at every syncLogInterval while it goes on, and when it ends.
func (s *LoadBalancerSync) log(failures map[string]error) {
	for what := range s.logged {
		if failures[what] == nil {
			log.Printf("load balancer sync: %s: no longer fails", what)
			delete(s.logged, what)
		}
	}
	for what, err := range failures {
		if last, ok := s.logged[what]; !ok || time.Since(last) >= syncLogInterval {
			log.Printf("load balancer sync: %s: %v", what, err)
			s.logged[what] = time.Now()
		}
	}
}
