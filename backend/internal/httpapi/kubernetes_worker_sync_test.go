package httpapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
)

func (f *fakeKubernetes) worker(id string) *domain.KubernetesWorker {
	for i := range f.clusters {
		for j := range f.clusters[i].Workers {
			if w := &f.clusters[i].Workers[j]; w.ID == id {
				return w
			}
		}
	}
	return &domain.KubernetesWorker{}
}

func (f *fakeKubernetes) CreateKubernetesWorker(_ context.Context, clusterID, version string) error {
	f.made++
	for i := range f.clusters {
		if f.clusters[i].ID == clusterID {
			f.clusters[i].Workers = append(slices.Clone(f.clusters[i].Workers),
				domain.KubernetesWorker{ID: fmt.Sprintf("w%d", f.made), Version: version, CreatedAt: time.Now()})
		}
	}
	return nil
}
func (f *fakeKubernetes) SetKubernetesWorkerNode(_ context.Context, id string, joined, ready bool) error {
	w := f.worker(id)
	w.Joined, w.Ready = w.Joined || joined, ready
	return nil
}
func (f *fakeKubernetes) MarkKubernetesWorkerDeleting(_ context.Context, id string) error {
	f.worker(id).DeletingAt = time.Now()
	return nil
}
func (f *fakeKubernetes) DeleteKubernetesWorker(_ context.Context, id string) error {
	for i := range f.clusters {
		f.clusters[i].Workers = slices.DeleteFunc(slices.Clone(f.clusters[i].Workers), func(w domain.KubernetesWorker) bool { return w.ID == id })
	}
	return f.call("forget " + id)
}

func (f *fakeKubernetes) InstallNetwork(context.Context, string) error { return f.call("network") }
func (f *fakeKubernetes) Nodes(context.Context, string) (map[string]bool, error) {
	return f.nodes, nil
}
func (f *fakeKubernetes) NewJoinToken(_ context.Context, _, worker string) (string, string, error) {
	return "abcdef.0123456789abcdef", "sha256:0", f.call("token " + worker)
}
func (f *fakeKubernetes) DeleteJoinTokens(_ context.Context, _, worker string) error {
	return errors.Join(f.tenantErr, f.call("untoken "+worker))
}
func (f *fakeKubernetes) Drain(_ context.Context, _, node string) (int, error) {
	return f.podsLeft, errors.Join(f.tenantErr, f.call("drain "+node))
}
func (f *fakeKubernetes) DeleteNode(_ context.Context, _, node string) error {
	if f.tenantErr == nil {
		delete(f.nodes, node)
	}
	return errors.Join(f.tenantErr, f.call("unnode "+node))
}

// fakeWorkers has the methods whose names the store or the control planes have too.
type fakeWorkers struct{ *fakeKubernetes }

func (f fakeWorkers) ImageReady(context.Context) (bool, error) { return !f.noImage, nil }
func (f fakeWorkers) Create(_ context.Context, w kubevirt.KubernetesWorker, join kubevirt.KubernetesWorkerJoin) error {
	if w.ID != join.NodeName || join.PrivateIP == "" || w.Subnet.ID == "" {
		return errors.New("incomplete worker")
	}
	f.vms[w.ID] = join.Version
	return f.call("vm " + w.ID + " " + join.Version)
}
func (f fakeWorkers) Exists(_ context.Context, id string) (bool, bool, error) {
	_, ok := f.vms[id]
	return ok, ok, nil
}
func (f fakeWorkers) Delete(_ context.Context, id string) error {
	delete(f.vms, id)
	return f.call("unvm " + id)
}

// calls leaves out what every round does.
func (f kubernetesFixture) wantWorkerCalls(what string, want ...string) {
	f.t.Helper()
	f.loop.round(context.Background())
	f.k.calls = slices.DeleteFunc(f.k.calls, func(c string) bool { return strings.HasPrefix(c, "apply ") || strings.HasPrefix(c, "link ") })
	f.wantCalls(what, want...)
}

func TestKubernetesWorkersJoinAndLeave(t *testing.T) {
	f := newKubernetesFixture(t).up()
	f.k.noImage = true
	f.expect("PUT", clusterPath+"/worker-count", `{"workerCount":2}`, 202, "")
	f.wantWorkerCalls("without the image", "network")
	f.k.noImage = false
	f.wantWorkerCalls("both", "token w1", "vm w1 v1.36.0", "token w2", "vm w2 v1.36.0")
	f.wantWorkerCalls("while they start", []string{}...)
	f.k.nodes["w1"] = false
	f.wantWorkerCalls("one joined", "untoken w1")
	f.k.nodes["w1"], f.k.nodes["w2"] = true, true
	f.wantWorkerCalls("the other too", "untoken w2")
	if w := f.k.worker("w1"); !w.Joined || !w.Ready {
		t.Errorf("worker %+v", w)
	}

	f.expect("PUT", clusterPath+"/worker-count", `{"workerCount":1}`, 202, "")
	f.wantWorkerCalls("marked", []string{}...)
	f.k.podsLeft = 3
	f.wantWorkerCalls("pods leave", "drain w2")
	f.k.podsLeft = 0
	f.wantWorkerCalls("empty", "drain w2", "untoken w2", "unnode w2", "unvm w2", "forget w2")
	f.wantWorkerCalls("settled", []string{}...)
}

func TestKubernetesWorkerWhoseUsersRefuse(t *testing.T) {
	f := newKubernetesFixture(t).up()
	f.expect("PUT", clusterPath+"/worker-count", `{"workerCount":1}`, 202, "")
	f.loop.round(context.Background())
	f.k.nodes["w1"] = true
	f.loop.round(context.Background())
	f.expect("PUT", clusterPath+"/worker-count", `{"workerCount":0}`, 202, "")
	f.loop.round(context.Background())
	f.k.calls = nil
	f.k.tenantErr = errors.New("a webhook says no")
	f.wantWorkerCalls("in time", "drain w1")
	f.k.worker("w1").DeletingAt = time.Now().Add(-domain.KubernetesDrainTimeout)
	f.wantWorkerCalls("after that the vm goes", "untoken w1", "unnode w1", "unvm w1", "forget w1")
}

func TestKubernetesWorkersUpgrade(t *testing.T) {
	ctx := context.Background()
	f := newKubernetesFixture(t).up()
	f.expect("PUT", clusterPath+"/worker-count", `{"workerCount":1}`, 202, "")
	f.loop.round(ctx)
	f.k.nodes["w1"] = true
	f.loop.round(ctx)
	f.k.calls = nil
	f.expect("PUT", clusterPath+"/version", `{"version":"v1.37.0"}`, 202, "")
	f.wantWorkerCalls("the control plane is still old", []string{}...)
	f.k.states["k8s-prod"].Version = "v1.37.0"
	f.answers("GET", clusterPath, "", 200, `"status":"Upgrading"`)
	f.wantWorkerCalls("a new worker", "token w2", "vm w2 v1.37.0")
	f.wantWorkerCalls("the old one waits", []string{}...)
	f.k.nodes["w2"] = true
	f.wantWorkerCalls("the new one is ready", "untoken w2")
	f.wantWorkerCalls("the old one goes", "drain w1", "untoken w1", "unnode w1", "unvm w1", "forget w1")
	f.answers("GET", clusterPath, "", 200, `"status":"Running"`)
}

func TestKubernetesClusterGoesAfterItsWorkers(t *testing.T) {
	f := newKubernetesFixture(t).up()
	f.expect("PUT", clusterPath+"/worker-count", `{"workerCount":1}`, 202, "")
	f.loop.round(context.Background())
	f.expect("DELETE", clusterPath, "", 202, "")
	f.k.calls = nil
	f.k.fail = "unvm"
	f.wantWorkerCalls("the vm stays, so all else must", []string{}...)
	f.k.fail = ""
	f.k.vms["w1"] = "v1.36.0"
	ip := f.k.clusters[0].PrivateIP
	f.wantWorkerCalls("all", "unvm w1", "forget w1", "unlink "+ip, "delete k8s-prod", "forget k8s-prod")
}
