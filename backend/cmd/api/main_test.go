package main

import (
	"context"
	"errors"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

// The startup sync deletes every group it is not given: a load balancer's would leave its ports open, and a
// list that could not be read must not pass for an empty one.
func TestSyncedSecurityGroupsHoldLoadBalancers(t *testing.T) {
	groups := func(err error) func(context.Context) ([]domain.SecurityGroupDetail, error) {
		return func(context.Context) ([]domain.SecurityGroupDetail, error) {
			return []domain.SecurityGroupDetail{{SecurityGroup: domain.SecurityGroup{OVNName: "kloudia-sg-1"}}}, err
		}
	}
	lbs := func(err error) func(context.Context) ([]domain.LoadBalancer, error) {
		return func(context.Context) ([]domain.LoadBalancer, error) {
			return []domain.LoadBalancer{{OVNName: "kloudia-lb-1", Listeners: []domain.LoadBalancerListener{{Port: 80, AllowedCIDRs: []string{"0.0.0.0/0"}}}}}, err
		}
	}
	got, err := securityGroupsToSync(groups(nil), lbs(nil))(context.Background())
	if err != nil || len(got) != 2 || got[0].OVNName != "kloudia-sg-1" || got[1].OVNName != "kloudia-lb-1" || len(got[1].Rules) != 2 {
		t.Errorf("groups %+v, %v", got, err)
	}
	down := errors.New("database down")
	if _, err := securityGroupsToSync(groups(down), lbs(nil))(context.Background()); !errors.Is(err, down) {
		t.Errorf("unreadable security groups: %v", err)
	}
	if _, err := securityGroupsToSync(groups(nil), lbs(down))(context.Background()); !errors.Is(err, down) {
		t.Errorf("unreadable load balancers: %v", err)
	}
}
