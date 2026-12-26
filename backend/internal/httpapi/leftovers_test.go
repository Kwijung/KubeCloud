package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func TestVPCStaysWhenTheClusterDoesNotDeleteIt(t *testing.T) {
	store := &fakeCatalogStore{networks: []domain.Network{{ID: "platform-app", ProjectID: "platform", Name: "app"}},
		subnets: []domain.Subnet{{ID: "platform-app-a", ProjectID: "platform", NetworkID: "platform-app", Name: "a", Type: "private"}}}
	np := &recordingNetworkProvisioner{deleteErr: errors.New("no")}
	router := NewRouterWithDependencies(Dependencies{Store: store, NetworkProvisioner: np})
	del := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/v1/projects/platform/networks/platform-app"+path, nil))
		return w
	}
	if w := del("/subnets/platform-app-a"); w.Code != 502 || !strings.Contains(w.Body.String(), "SUBNET_DEPROVISION_FAILED") || len(store.subnets) != 1 {
		t.Errorf("subnet: %d %s, %d rows", w.Code, w.Body, len(store.subnets))
	}
	np.deleteErr = nil
	if w := del("/subnets/platform-app-a"); w.Code != 204 || len(store.subnets) != 0 {
		t.Errorf("subnet again: %d, %d rows", w.Code, len(store.subnets))
	}
	np.deleteErr = errors.New("no")
	if w := del(""); w.Code != 502 || !strings.Contains(w.Body.String(), "NETWORK_DEPROVISION_FAILED") || len(store.networks) != 1 {
		t.Errorf("vpc: %d %s, %d rows", w.Code, w.Body, len(store.networks))
	}
	np.deleteErr = nil
	if w := del(""); w.Code != 204 || len(store.networks) != 0 {
		t.Errorf("vpc again: %d, %d rows", w.Code, len(store.networks))
	}
}

// The answer of the cluster may have been lost after it made the VPC.
func TestFailedVPCIsDeletedInTheClusterToo(t *testing.T) {
	const body = `{"name":"app","cidr":"10.8.0.0/16"}`
	store := &fakeCatalogStore{}
	np := &recordingNetworkProvisioner{createErr: errors.New("timeout")}
	router := NewRouterWithDependencies(Dependencies{Store: store, NetworkProvisioner: np})
	post := func() int {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/projects/platform/networks", strings.NewReader(body)))
		return w.Code
	}
	if code := post(); code != 502 || len(np.deletedNetworks) != 1 || len(store.networks) != 0 {
		t.Errorf("%d, deleted %v, rows %v", code, np.deletedNetworks, store.networks)
	}
	np.deleteErr = errors.New("timeout")
	if code := post(); code != 502 || len(store.networks) != 1 {
		t.Errorf("not deleted either: %d, rows %v", code, store.networks)
	}
}

func TestFailedDiskKeepsItsRowUntilTheClusterDeletedIt(t *testing.T) {
	e := newSnapEnv()
	vol := e.volume(t, "data-01")
	e.prov.volumes.createErr, e.prov.snaps.createErr = errors.New("timeout"), errors.New("timeout")
	for _, fails := range []bool{false, true} {
		if fails {
			e.prov.deleteErr = errors.New("timeout")
		}
		volumes, snapshots := len(e.prov.volumes.deleted), len(e.prov.snaps.deleted)
		if code, body := e.do(t, http.MethodPost, "/volumes", `{"name":"lost","sizeGiB":1}`); code != 502 {
			t.Fatalf("volume: %d %v", code, body)
		}
		if code, body := e.do(t, http.MethodPost, "/snapshots", `{"name":"lost","volumeId":"`+vol+`"}`); code != 502 {
			t.Fatalf("snapshot: %d %v", code, body)
		}
		if len(e.prov.volumes.deleted) != volumes+1 || len(e.prov.snaps.deleted) != snapshots+1 {
			t.Error("the cluster was not asked to delete what it may have made")
		}
		if kept := slices.ContainsFunc(e.store.volumes, func(v domain.Volume) bool { return v.Name == "lost" }); kept != fails {
			t.Errorf("volume row kept: %v, want %v", kept, fails)
		}
		if kept := len(e.store.snapshots) == 1; kept != fails {
			t.Errorf("snapshot row kept: %v, want %v", kept, fails)
		}
	}
}

// Deleting something whose creation is still on its way to the cluster waits for that.
func TestDeleteWaitsForTheCreation(t *testing.T) {
	for _, c := range []struct{ name, create, body, item string }{
		{"volume", "/volumes", `{"name":"new","sizeGiB":1}`, "/volumes/platform-new-x"},
		{"snapshot", "/snapshots", `{"name":"new","volumeId":"VOL"}`, "/snapshots/platform-new-s"},
		{"vm", "/vms", `{"name":"new","imageId":"platform-cirros","machineTypeId":"small"}`, "/vms/platform-new"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSnapEnv()
			vol := e.volume(t, "data-01")
			vm := domain.VirtualMachine{ID: "platform-new", ProjectID: "platform", Name: "new"}
			e.store.createdPlan = domain.VirtualMachineProvisioningPlan{VirtualMachine: vm}
			e.store.vms = append(e.store.vms, vm)
			entered, release := make(chan struct{}), make(chan struct{})
			e.prov.onCreate = func() { entered <- struct{}{}; <-release }
			created, deleted := make(chan int, 1), make(chan int, 1)
			go func() {
				code, _ := e.do(t, http.MethodPost, c.create, strings.Replace(c.body, "VOL", vol, 1))
				created <- code
			}()
			<-entered
			go func() {
				code, _ := e.do(t, http.MethodDelete, c.item, "")
				deleted <- code
			}()
			select {
			case code := <-deleted:
				t.Errorf("deleted before it was made: %d", code)
				deleted <- code
			case <-time.After(100 * time.Millisecond):
			}
			release <- struct{}{}
			if code := <-created; code != http.StatusCreated {
				t.Errorf("create: %d", code)
			}
			if code := <-deleted; code != http.StatusNoContent {
				t.Errorf("delete: %d", code)
			}
		})
	}
}
