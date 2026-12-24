package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// failingSubnetProvisioner fails to create the subnet with the given name, and records everything else.
type failingSubnetProvisioner struct {
	recordingNetworkProvisioner
	failName string
}

func (p *failingSubnetProvisioner) CreateSubnet(ctx context.Context, vpc string, s domain.Subnet, public []domain.Subnet) error {
	if s.Name == p.failName {
		return errors.New("kube-ovn refused")
	}
	return p.recordingNetworkProvisioner.CreateSubnet(ctx, vpc, s, public)
}

func createNetworkRequest(router http.Handler, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/platform/networks", bytes.NewBufferString(body)))
	return rec
}

func TestCreateNetworkWithSubnets(t *testing.T) {
	store := &fakeCatalogStore{}
	np := &recordingNetworkProvisioner{}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: np})

	rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":[
		{"name":"web","cidr":"10.20.1.0/24","type":"public"},
		{"name":"db","cidr":"10.20.2.0/24"}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Data struct {
			ID      string          `json:"id"`
			Subnets []domain.Subnet `json:"subnets"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.ID != "platform-app" || len(body.Data.Subnets) != 2 || body.Data.Subnets[1].Type != "private" {
		t.Fatalf("unexpected response: %s", rec.Body.String())
	}
	if got := subnetIDs(np.createdSubnets); !reflect.DeepEqual(got, []string{"platform-app-web", "platform-app-db"}) {
		t.Fatalf("provisioned subnets %v", got)
	}
	// The public subnet sets up the NAT gateway with itself as the only public subnet.
	if got := subnetIDs(np.createdPublic[0]); !reflect.DeepEqual(got, []string{"platform-app-web"}) {
		t.Fatalf("public subnets for web: %v", got)
	}

	// Without subnets, a VPC is created as before.
	if rec := createNetworkRequest(router, `{"name":"bare","cidr":"10.30.0.0/16"}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"subnets":[]`) {
		t.Fatalf("vpc without subnets: %d %s", rec.Code, rec.Body.String())
	}
	// A second VPC with the same name is a conflict, not a server error.
	if rec := createNetworkRequest(router, `{"name":"app","cidr":"10.40.0.0/16"}`); rec.Code != http.StatusConflict || errorCode(t, rec) != "NETWORK_NAME_TAKEN" {
		t.Fatalf("duplicate vpc: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCreateNetworkChecksSubnetsBeforeCreatingAnything(t *testing.T) {
	for _, tc := range []struct {
		name, subnets, code string
		status              int
	}{
		{"outside", `[{"name":"web","cidr":"10.99.1.0/24"}]`, "SUBNET_CIDR_OUTSIDE_VPC", http.StatusBadRequest},
		{"larger than vpc", `[{"name":"web","cidr":"10.0.0.0/8"}]`, "SUBNET_CIDR_OUTSIDE_VPC", http.StatusBadRequest},
		{"overlap", `[{"name":"web","cidr":"10.20.1.0/24"},{"name":"db","cidr":"10.20.1.128/25"}]`, "SUBNET_CIDR_OVERLAP", http.StatusConflict},
		{"same name", `[{"name":"web","cidr":"10.20.1.0/24"},{"name":"WEB","cidr":"10.20.2.0/24"}]`, "SUBNET_NAME_TAKEN", http.StatusConflict},
		{"bad type", `[{"name":"web","cidr":"10.20.1.0/24","type":"dmz"}]`, "SUBNET_TYPE_INVALID", http.StatusBadRequest},
		{"no cidr", `[{"name":"web"}]`, "INVALID_SUBNET_REQUEST", http.StatusBadRequest},
		{"bad cidr", `[{"name":"web","cidr":"10.20.1/24"}]`, "SUBNET_CIDR_INVALID", http.StatusBadRequest},
		{"too small", `[{"name":"web","cidr":"10.20.1.0/29"}]`, "SUBNET_CIDR_INVALID", http.StatusBadRequest},
		{"same id", `[{"name":"web_1","cidr":"10.20.1.0/24"},{"name":"web-1","cidr":"10.20.2.0/24"}]`, "SUBNET_NAME_TAKEN", http.StatusConflict},
		{"no letters", `[{"name":"웹","cidr":"10.20.1.0/24"}]`, "INVALID_SUBNET_REQUEST", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeCatalogStore{}
			np := &recordingNetworkProvisioner{}
			router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: np})
			rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":`+tc.subnets+`}`)
			if rec.Code != tc.status || errorCode(t, rec) != tc.code {
				t.Fatalf("expected %d %s, got %d %s", tc.status, tc.code, rec.Code, rec.Body.String())
			}
			if len(store.networks) != 0 || len(np.createdNetworks) != 0 {
				t.Fatalf("nothing should be created: store %v, provisioned %v", store.networks, np.createdNetworks)
			}
		})
	}
}

func TestCreateNetworkRollsBackWhenASubnetFails(t *testing.T) {
	store := &fakeCatalogStore{}
	np := &failingSubnetProvisioner{failName: "c"}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: np})

	rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":[
		{"name":"a","cidr":"10.20.1.0/24","type":"public"},
		{"name":"b","cidr":"10.20.2.0/24","type":"public"},
		{"name":"c","cidr":"10.20.3.0/24"}]}`)
	if rec.Code != http.StatusBadGateway || errorCode(t, rec) != "SUBNET_PROVISION_FAILED" || !strings.Contains(rec.Body.String(), "the vpc was not created") {
		t.Fatalf("expected 502 SUBNET_PROVISION_FAILED, got %d %s", rec.Code, rec.Body.String())
	}
	if len(store.networks) != 0 || len(store.subnets) != 0 {
		t.Fatalf("records left behind: %v %v", store.networks, store.subnets)
	}
	// The failed subnet's partial resources go first, then the others newest first, so the NAT gateway's
	// public subnet goes last; each removal is told which public subnets remain.
	if got := subnetIDs(np.deletedSubnets); !reflect.DeepEqual(got, []string{"platform-app-c", "platform-app-b", "platform-app-a"}) {
		t.Fatalf("deleted subnets %v", got)
	}
	if got := subnetIDs(np.deletedPublic[1]); !reflect.DeepEqual(got, []string{"platform-app-a"}) {
		t.Fatalf("public subnets left after removing b: %v", got)
	}
	if len(np.deletedPublic[2]) != 0 || len(np.deletedNetworks) != 1 {
		t.Fatalf("expected the NAT gateway and then the vpc removed: %v %v", np.deletedPublic[2], np.deletedNetworks)
	}
}

func TestCreateSubnetNameTaken(t *testing.T) {
	store := &fakeCatalogStore{networks: []domain.Network{{ID: "platform-app", ProjectID: "platform", Name: "app", CIDR: "10.20.0.0/16", Status: "Ready"}}}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: &recordingNetworkProvisioner{}})
	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/platform/networks/platform-app/subnets", bytes.NewBufferString(`{"name":" web ","cidr":"10.20.1.0/24"}`)))
		return rec
	}
	if rec := post(); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"web"`) {
		t.Fatalf("first: %d %s", rec.Code, rec.Body.String())
	}
	store.createSubnetErr = errNameTakenForTest
	if rec := post(); rec.Code != http.StatusConflict || errorCode(t, rec) != "SUBNET_NAME_TAKEN" {
		t.Fatalf("second: %d %s", rec.Code, rec.Body.String())
	}
}

var errNameTakenForTest = storepkg.ErrSubnetNameTaken

// A public subnet that fails after another public subnet exists keeps that subnet's NAT gateway.
func TestFailedPublicSubnetKeepsOtherPublicSubnets(t *testing.T) {
	store := &fakeCatalogStore{}
	np := &failingSubnetProvisioner{failName: "b"}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: np})
	if rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":[{"name":"a","cidr":"10.20.1.0/24","type":"public"}]}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/platform/networks/platform-app/subnets", bytes.NewBufferString(`{"name":"b","cidr":"10.20.2.0/24","type":"public"}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d %s", rec.Code, rec.Body.String())
	}
	if got := subnetIDs(np.deletedSubnets); !reflect.DeepEqual(got, []string{"platform-app-b"}) {
		t.Fatalf("cleaned up %v", got)
	}
	if got := subnetIDs(np.deletedPublic[0]); !reflect.DeepEqual(got, []string{"platform-app-a"}) {
		t.Fatalf("public subnets kept: %v", got)
	}
	if got := subnetIDs(store.subnets); !reflect.DeepEqual(got, []string{"platform-app-a"}) {
		t.Fatalf("records left: %v", got)
	}
}

// Without VPC networking, health says so and VPCs and subnets are refused instead of stored as dead records.
func TestVPCNetworkingOff(t *testing.T) {
	store := &fakeCatalogStore{}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, VPCNetworkingUnavailable: true})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	var health struct {
		VPCNetworking *bool `json:"vpcNetworking"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil || health.VPCNetworking == nil || *health.VPCNetworking {
		t.Fatalf("health: %s", rec.Body.String())
	}

	rec = createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "VPC_NETWORKING_UNAVAILABLE") {
		t.Fatalf("create vpc: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/platform/networks/platform-app/subnets", bytes.NewBufferString(`{"name":"a","cidr":"10.20.1.0/24"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("create subnet: %d %s", rec.Code, rec.Body.String())
	}
	if len(store.networks) != 0 || len(store.subnets) != 0 {
		t.Fatalf("stored %v %v", store.networks, store.subnets)
	}
}

type fakeNetworkStatusReader struct{}

func (fakeNetworkStatusReader) GetNetworkStatus(context.Context, domain.Network) (string, string, error) {
	return "Provisioning", "", nil
}

func (fakeNetworkStatusReader) HasExternalNetwork(context.Context, string) (bool, error) {
	return false, nil
}

func (fakeNetworkStatusReader) GetSubnetStatus(_ context.Context, s domain.Subnet) (string, string, error) {
	if s.Name == "bad" {
		return "Failed", "cidr conflict", nil
	}
	return "", "", errors.New("cluster unreachable")
}

// Listed VPCs and subnets show the cluster's state, keep the stored one when the cluster cannot be read, and
// are Unavailable on a cluster without VPC networking.
func TestListsShowClusterStatus(t *testing.T) {
	store := &fakeCatalogStore{}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: &recordingNetworkProvisioner{}, NetworkStatusReader: fakeNetworkStatusReader{}})
	if rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":[{"name":"bad","cidr":"10.20.1.0/24"},{"name":"ok","cidr":"10.20.2.0/24"}]}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	get := func(router http.Handler, path string) []map[string]any {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var body struct{ Data []map[string]any }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %s", path, rec.Body.String())
		}
		return body.Data
	}
	if got := get(router, "/api/v1/projects/platform/networks"); got[0]["status"] != "Provisioning" {
		t.Fatalf("vpc %v", got)
	}
	subnets := get(router, "/api/v1/projects/platform/networks/platform-app/subnets")
	if subnets[0]["status"] != "Failed" || subnets[0]["statusMessage"] != "cidr conflict" || subnets[1]["status"] != "Ready" {
		t.Fatalf("subnets %v", subnets)
	}

	off := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, VPCNetworkingUnavailable: true})
	if got := get(off, "/api/v1/projects/platform/networks"); got[0]["status"] != "Unavailable" {
		t.Fatalf("vpc without networking %v", got)
	}
	if got := get(off, "/api/v1/projects/platform/networks/platform-app/subnets"); got[0]["status"] != "Unavailable" {
		t.Fatalf("subnet without networking %v", got)
	}
}

// Without the external network, health says public subnets are off and they are refused before anything is made.
func TestPublicSubnetsNeedTheExternalNetwork(t *testing.T) {
	store := &fakeCatalogStore{}
	np := &recordingNetworkProvisioner{}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store, NetworkProvisioner: np, NetworkStatusReader: fakeNetworkStatusReader{}, OVNExternalNetwork: "ovn-vpc-external-network"})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if !strings.Contains(rec.Body.String(), `"publicSubnets":false`) {
		t.Fatalf("health %s", rec.Body.String())
	}
	if rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":[{"name":"a","cidr":"10.20.1.0/24","type":"public"}]}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "PUBLIC_SUBNETS_UNAVAILABLE") {
		t.Fatalf("create vpc: %d %s", rec.Code, rec.Body.String())
	}
	if len(store.networks) != 0 {
		t.Fatalf("stored %v", store.networks)
	}
	if rec := createNetworkRequest(router, `{"name":"app","cidr":"10.20.0.0/16","subnets":[{"name":"a","cidr":"10.20.1.0/24"}]}`); rec.Code != http.StatusCreated {
		t.Fatalf("private vpc: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/platform/networks/platform-app/subnets", bytes.NewBufferString(`{"name":"b","cidr":"10.20.2.0/24","type":"public"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("public subnet: %d %s", rec.Code, rec.Body.String())
	}
}
