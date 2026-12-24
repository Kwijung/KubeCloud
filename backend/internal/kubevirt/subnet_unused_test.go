package kubevirt

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// kube-ovn finds the subnet of a pod that ends through its network attachment definition or the Subnet itself: with
// both gone before the pod, it keeps the address record for good.
func TestDeleteSubnetWaitsForItsAddressesBeforeTheNAD(t *testing.T) {
	a, b := publicSubnet("a", "10.0.0.0/24", 0), publicSubnet("b", "10.0.2.0/24", 1)
	for name, c := range map[string]struct {
		subnet    domain.Subnet
		remaining []domain.Subnet
		gateway   string // the call that makes the gateway pod leave the subnet
	}{
		"last public subnet": {a, nil, "delete Deployment"},
		"gateway moves away": {a, []domain.Subnet{b}, "apply Deployment"},
		"private subnet":     {domain.Subnet{ID: "p", Type: "private", OVNSubnetName: "fjord-subnet-p", NADName: "fjord-net-p"}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			applier := &recordingApplier{}
			if err := nodeEgressProvisioner(applier).DeleteSubnet(context.Background(), "fjord-vpc-x", c.subnet, c.remaining); err != nil {
				t.Fatal(err)
			}
			at := func(prefix string) int {
				return slices.IndexFunc(applier.calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
			}
			wait, nad := at("wait unused "+c.subnet.OVNSubnetName), at("delete NetworkAttachmentDefinition")
			if wait < 0 || nad < wait || at(c.gateway) > wait {
				t.Errorf("calls %q", applier.calls)
			}
		})
	}
}

// The database no longer has the subnet by then, so nobody would delete what is left.
func TestDeleteSubnetGoesOnWhenItsAddressesStay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		applier := &recordingApplier{subnetInUse: true}
		start := time.Now()
		if err := nodeEgressProvisioner(applier).DeleteSubnet(context.Background(), "fjord-vpc-x", publicSubnet("a", "10.0.0.0/24", 0), nil); err != nil {
			t.Fatal(err)
		}
		assertKinds(t, "deleted", applier.deletedResources, []string{"Deployment", "NetworkAttachmentDefinition", "Subnet"})
		if took := time.Since(start); took != subnetUnusedTimeout {
			t.Errorf("waited %s", took)
		}
	})
}

func TestDeleteSubnetGoesOnWhenTheCallerLeaves(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	applier := &recordingApplier{}
	if err := nodeEgressProvisioner(applier).DeleteSubnet(ctx, "fjord-vpc-x", publicSubnet("a", "10.0.0.0/24", 0), nil); err != nil {
		t.Fatal(err)
	}
	if applier.unusedWaitCtxErr != nil {
		t.Errorf("waited with a context that is over: %v", applier.unusedWaitCtxErr)
	}
}

func TestWaitSubnetUnused(t *testing.T) {
	ip := func(name, subnet string) *unstructured.Unstructured {
		o := clusterObject("kubeovn.io/v1", "IP", "", name, nil, nil)
		o.Object["spec"] = map[string]any{"subnet": subnet, "v4IpAddress": "10.0.0.2"}
		return o
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{ovnIPs: "IPList"},
		ip("gateway", "fjord-subnet-a"), ip("other", "fjord-subnet-b"))
	applier := &DynamicApplier{client: client}

	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := applier.WaitSubnetUnused(short, "fjord-subnet-a"); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "gateway") {
		t.Errorf("with an address left: %v", err)
	}
	if err := client.Tracker().Delete(ovnIPs, "", "gateway"); err != nil {
		t.Fatal(err)
	}
	if err := applier.WaitSubnetUnused(context.Background(), "fjord-subnet-a"); err != nil {
		t.Errorf("with only another subnet's address left: %v", err)
	}
}
