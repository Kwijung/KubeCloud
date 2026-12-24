package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

func (s *fakeCatalogStore) ListAllMachineTypes(context.Context) ([]domain.MachineType, error) {
	return s.machineTypes, nil
}

func (s *fakeCatalogStore) CreateMachineType(_ context.Context, input domain.MachineTypeInput) (domain.MachineType, error) {
	if s.machineTypeErr != nil {
		return domain.MachineType{}, s.machineTypeErr
	}
	f := domain.MachineType{ID: input.Name, Name: input.Name, CPU: input.CPU, MemoryBytes: input.MemoryBytes, RootDiskBytes: input.RootDiskBytes, Enabled: true}
	s.machineTypes = append(s.machineTypes, f)
	return f, nil
}

func (s *fakeCatalogStore) UpdateMachineType(_ context.Context, id string, update domain.MachineTypeUpdate) (domain.MachineType, error) {
	if s.machineTypeErr != nil {
		return domain.MachineType{}, s.machineTypeErr
	}
	for i := range s.machineTypes {
		if s.machineTypes[i].ID == id {
			if update.Name != nil {
				s.machineTypes[i].Name = *update.Name
			}
			if update.Enabled != nil {
				s.machineTypes[i].Enabled = *update.Enabled
			}
			return s.machineTypes[i], nil
		}
	}
	return domain.MachineType{}, storepkg.ErrMachineTypeNotFound
}

func (s *fakeCatalogStore) DeleteMachineType(_ context.Context, id string) error {
	if s.machineTypeErr != nil {
		return s.machineTypeErr
	}
	for i := range s.machineTypes {
		if s.machineTypes[i].ID == id {
			s.machineTypes = append(s.machineTypes[:i], s.machineTypes[i+1:]...)
			return nil
		}
	}
	return storepkg.ErrMachineTypeNotFound
}

func TestAdminMachineTypeRoutes(t *testing.T) {
	store := &fakeCatalogStore{}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store})
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewBufferString(body)))
		return rec
	}

	if rec := do(http.MethodPost, "/api/v1/admin/machine-types", `{"name":"xlarge","cpu":8,"memoryBytes":8589934592,"rootDiskBytes":42949672960}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/v1/admin/machine-types", `{"name":"","cpu":8}`); rec.Code != http.StatusBadRequest || errorCode(t, rec) != "INVALID_MACHINE_TYPE_REQUEST" {
		t.Fatalf("missing fields: expected 400 INVALID_MACHINE_TYPE_REQUEST, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPatch, "/api/v1/admin/machine-types/xlarge", `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("update: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if store.machineTypes[0].Enabled {
		t.Fatal("the machine type should be disabled")
	}
	if rec := do(http.MethodGet, "/api/v1/admin/machine-types", ""); rec.Code != http.StatusOK {
		t.Fatalf("list: expected 200, got %d", rec.Code)
	}
	if rec := do(http.MethodDelete, "/api/v1/admin/machine-types/xlarge", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodDelete, "/api/v1/admin/machine-types/xlarge", ""); rec.Code != http.StatusNotFound || errorCode(t, rec) != "MACHINE_TYPE_NOT_FOUND" {
		t.Fatalf("expected 404 MACHINE_TYPE_NOT_FOUND, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminMachineTypeErrors(t *testing.T) {
	cases := []struct {
		err    error
		method string
		status int
		code   string
	}{
		{storepkg.ErrMachineTypeInvalid, http.MethodPost, http.StatusBadRequest, "MACHINE_TYPE_INVALID"},
		{storepkg.ErrMachineTypeNameTaken, http.MethodPost, http.StatusConflict, "MACHINE_TYPE_NAME_TAKEN"},
		{storepkg.ErrMachineTypeInUse, http.MethodPatch, http.StatusConflict, "MACHINE_TYPE_IN_USE"},
		{storepkg.ErrMachineTypeInUse, http.MethodDelete, http.StatusConflict, "MACHINE_TYPE_IN_USE"},
	}
	for _, tc := range cases {
		router := NewRouterWithDependencies(Dependencies{Version: "test", Store: &fakeCatalogStore{machineTypeErr: tc.err}})
		path, body := "/api/v1/admin/machine-types/small", `{"cpu":4}`
		if tc.method == http.MethodPost {
			path, body = "/api/v1/admin/machine-types", `{"name":"x","cpu":1,"memoryBytes":1073741824,"rootDiskBytes":1073741824}`
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc.method, path, bytes.NewBufferString(body)))
		if rec.Code != tc.status || errorCode(t, rec) != tc.code {
			t.Errorf("%s with %v: expected %d %s, got %d: %s", tc.method, tc.err, tc.status, tc.code, rec.Code, rec.Body.String())
		}
	}
}

func TestCustomMachineTypeRoutes(t *testing.T) {
	store := &fakeCatalogStore{customSettings: domain.CustomMachineTypeSettings{MaxCPU: 8, MaxMemoryBytes: 16 << 30, MaxRootDiskBytes: 100 << 30}}
	router := NewRouterWithDependencies(Dependencies{Version: "test", Store: store})
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewBufferString(body)))
		return rec
	}
	createCustom := func(cpu int) *httptest.ResponseRecorder {
		return do(http.MethodPost, "/api/v1/projects/platform/vms",
			`{"name":"c1","imageId":"platform-cirros","custom":{"cpu":`+strconv.Itoa(cpu)+`,"memoryBytes":2147483648,"rootDiskBytes":10737418240}}`)
	}

	if rec := do(http.MethodGet, "/api/v1/machine-types/custom", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("get settings: %d %s", rec.Code, rec.Body.String())
	}
	// Entering a size is refused until an admin allows it.
	if rec := createCustom(2); rec.Code != http.StatusForbidden || errorCode(t, rec) != "CUSTOM_MACHINE_TYPE_DISABLED" {
		t.Fatalf("custom while disabled: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPut, "/api/v1/admin/machine-types/custom", `{"enabled":true,"maxCpu":0}`); rec.Code != http.StatusBadRequest || errorCode(t, rec) != "MACHINE_TYPE_INVALID" {
		t.Fatalf("invalid settings: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPut, "/api/v1/admin/machine-types/custom", `{"enabled":true,"maxCpu":4,"maxMemoryBytes":8589934592,"maxRootDiskBytes":53687091200}`); rec.Code != http.StatusOK {
		t.Fatalf("update settings: %d %s", rec.Code, rec.Body.String())
	}
	if rec := createCustom(8); rec.Code != http.StatusBadRequest || errorCode(t, rec) != "CUSTOM_MACHINE_TYPE_OUT_OF_RANGE" {
		t.Fatalf("custom above the limit: %d %s", rec.Code, rec.Body.String())
	}
	if rec := createCustom(2); rec.Code != http.StatusCreated {
		t.Fatalf("custom within the limit: %d %s", rec.Code, rec.Body.String())
	}
	last := store.createInputs[len(store.createInputs)-1]
	if last.MachineTypeID != "" || last.Custom == nil || last.Custom.CPU != 2 || last.Custom.MemoryBytes != 2<<30 {
		t.Fatalf("custom size not passed to the store: %+v", last)
	}
	// A machine type and a custom size together, or neither, is a bad request.
	for _, body := range []string{
		`{"name":"c2","imageId":"platform-cirros","machineTypeId":"small","custom":{"cpu":1,"memoryBytes":1073741824,"rootDiskBytes":2147483648}}`,
		`{"name":"c3","imageId":"platform-cirros"}`,
		`{"name":"c4","imageId":"platform-cirros","machineTypeId":" "}`,
	} {
		if rec := do(http.MethodPost, "/api/v1/projects/platform/vms", body); rec.Code != http.StatusBadRequest || errorCode(t, rec) != "INVALID_VM_REQUEST" {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
