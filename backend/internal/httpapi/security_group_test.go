package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
	storepkg "github.com/kloudia/kloudia/backend/internal/store"
)

func (s *fakeCatalogStore) groupIndex(projectID, id string) int {
	for i, g := range s.groups {
		if g.ProjectID == projectID && g.ID == id {
			return i
		}
	}
	return -1
}

func (s *fakeCatalogStore) ListSecurityGroups(_ context.Context, projectID, networkID string) ([]domain.SecurityGroup, error) {
	out := []domain.SecurityGroup{}
	for _, g := range s.groups {
		if g.ProjectID == projectID && (networkID == "" || g.NetworkID == networkID) {
			out = append(out, g.SecurityGroup)
		}
	}
	return out, nil
}

func (s *fakeCatalogStore) GetSecurityGroup(_ context.Context, projectID, id string) (domain.SecurityGroupDetail, error) {
	if i := s.groupIndex(projectID, id); i >= 0 {
		g := s.groups[i]
		g.Rules = append([]domain.SecurityGroupRule{}, g.Rules...)
		return g, nil
	}
	return domain.SecurityGroupDetail{}, storepkg.ErrNotFound
}

func (s *fakeCatalogStore) CreateSecurityGroup(_ context.Context, projectID, networkID, name, _ string) (domain.SecurityGroupDetail, error) {
	if s.groupErr != nil {
		return domain.SecurityGroupDetail{}, s.groupErr
	}
	g := domain.SecurityGroupDetail{SecurityGroup: domain.SecurityGroup{ID: "sg-" + name, ProjectID: projectID, NetworkID: networkID, Name: name, OVNName: "kloudia-sg-" + name}, Rules: []domain.SecurityGroupRule{}}
	s.groups = append(s.groups, g)
	return g, nil
}

func (s *fakeCatalogStore) DeleteSecurityGroup(_ context.Context, projectID, id string) error {
	if s.groupErr != nil {
		return s.groupErr
	}
	i := s.groupIndex(projectID, id)
	if i < 0 {
		return storepkg.ErrNotFound
	}
	s.groups = append(s.groups[:i], s.groups[i+1:]...)
	return nil
}

func (s *fakeCatalogStore) AddSecurityGroupRules(_ context.Context, projectID, id string, inputs []domain.SecurityGroupRuleInput) ([]domain.SecurityGroupRule, error) {
	if s.groupErr != nil {
		return nil, s.groupErr
	}
	g := &s.groups[s.groupIndex(projectID, id)]
	added := []domain.SecurityGroupRule{}
	for _, in := range inputs {
		rule := domain.SecurityGroupRule{ID: fmt.Sprintf("rule-%d", len(g.Rules)+1), Direction: in.Direction, Protocol: in.Protocol, PortMin: in.PortMin, PortMax: in.PortMax, RemoteCIDR: in.RemoteCIDR}
		g.Rules = append(g.Rules, rule)
		added = append(added, rule)
	}
	if s.onAddRule != nil {
		s.onAddRule()
	}
	return added, nil
}

func (s *fakeCatalogStore) DeleteSecurityGroupRule(_ context.Context, projectID, id, ruleID string) (domain.SecurityGroupRule, error) {
	g := &s.groups[s.groupIndex(projectID, id)]
	for i, r := range g.Rules {
		if r.ID == ruleID {
			g.Rules = append(append([]domain.SecurityGroupRule{}, g.Rules[:i]...), g.Rules[i+1:]...)
			return r, nil
		}
	}
	return domain.SecurityGroupRule{}, storepkg.ErrSecurityGroupRuleNotFound
}

func (s *fakeCatalogStore) RestoreSecurityGroupRule(_ context.Context, id string, rule domain.SecurityGroupRule) error {
	for i := range s.groups {
		if s.groups[i].ID == id {
			s.groups[i].Rules = append(s.groups[i].Rules, rule)
		}
	}
	return nil
}

func (s *fakeCatalogStore) ListSecurityGroupVMs(context.Context, string, string) ([]domain.SecurityGroupVM, error) {
	return []domain.SecurityGroupVM{{ID: "platform-on", Name: "on"}, {ID: "platform-off", Name: "off"}}, nil
}

func (s *fakeCatalogStore) ListVirtualMachineSecurityGroups(_ context.Context, _, vmID string) ([]domain.SecurityGroupRef, error) {
	return append([]domain.SecurityGroupRef{}, s.vmGroups[vmID]...), nil
}

func (s *fakeCatalogStore) SetVirtualMachineSecurityGroups(_ context.Context, projectID, vmID string, ids []string) ([]domain.SecurityGroupRef, error) {
	refs := []domain.SecurityGroupRef{}
	for _, id := range ids {
		i := s.groupIndex(projectID, id)
		if i < 0 {
			return nil, storepkg.ErrSecurityGroupUnknown
		}
		refs = append(refs, domain.SecurityGroupRef{ID: id, Name: s.groups[i].Name, OVNName: s.groups[i].OVNName})
	}
	if s.vmGroups == nil {
		s.vmGroups = map[string][]domain.SecurityGroupRef{}
	}
	s.vmGroups[vmID] = refs
	return refs, nil
}

func (p *recordingNetworkProvisioner) ApplySecurityGroup(ctx context.Context, g domain.SecurityGroupDetail) error {
	p.applyCtxErr = ctx.Err()
	p.appliedGroups = append(p.appliedGroups, g)
	// Only the first write fails, so a rollback's write shows.
	if p.groupErr != nil && len(p.appliedGroups) == 1 {
		return p.groupErr
	}
	return nil
}

func (p *recordingNetworkProvisioner) DeleteSecurityGroup(_ context.Context, g domain.SecurityGroup) error {
	p.deletedGroups = append(p.deletedGroups, g.ID)
	return nil
}

func (p *recordingNetworkProvisioner) SetVirtualMachineSecurityGroups(_ context.Context, _ domain.VirtualMachine, _ domain.Subnet, groups []domain.SecurityGroupRef) error {
	names := []string{}
	for _, g := range groups {
		names = append(names, g.OVNName)
	}
	p.vmGroups = append(p.vmGroups, names)
	if p.groupErr != nil && len(p.vmGroups) == 1 {
		return p.groupErr
	}
	return nil
}

func (fakeNetworkStatusReader) VirtualMachineIPs(context.Context, string) (map[string]string, error) {
	return map[string]string{"platform-on": "10.20.1.5"}, nil
}

func (fakeNetworkStatusReader) SecurityGroupsInUse(context.Context, string, []domain.SecurityGroup) (bool, error) {
	return false, nil
}

type stoppingVMReader struct {
	fakeNetworkStatusReader
	used bool
	err  error
}

func (r stoppingVMReader) SecurityGroupsInUse(context.Context, string, []domain.SecurityGroup) (bool, error) {
	return r.used, r.err
}

type sgFixture struct {
	t           *testing.T
	store       *fakeCatalogStore
	provisioner *recordingNetworkProvisioner
	router      http.Handler
}

func newSGFixture(t *testing.T, change func(*Dependencies)) sgFixture {
	store := &fakeCatalogStore{
		networks: []domain.Network{{ID: "platform-app", ProjectID: "platform", Name: "app"}},
		subnets:  []domain.Subnet{{ID: "platform-app-a", NetworkID: "platform-app", ProjectID: "platform", Name: "a"}},
		vms: []domain.VirtualMachine{
			{ID: "platform-vm", ProjectID: "platform", Name: "vm", SubnetID: "platform-app-a"},
			{ID: "platform-pod", ProjectID: "platform", Name: "pod"},
		},
		groups: []domain.SecurityGroupDetail{
			{SecurityGroup: domain.SecurityGroup{ID: "sg-default", ProjectID: "platform", NetworkID: "platform-app", Name: "default", IsDefault: true, OVNName: "kloudia-sg-default"}},
			{SecurityGroup: domain.SecurityGroup{ID: "sg-web", ProjectID: "platform", NetworkID: "platform-app", Name: "web", OVNName: "kloudia-sg-web"},
				Rules: []domain.SecurityGroupRule{{ID: "rule-1", Direction: "outbound", Protocol: "all"}}},
		},
	}
	provisioner := &recordingNetworkProvisioner{}
	deps := Dependencies{Version: "test", Store: store, NetworkProvisioner: provisioner, NetworkStatusReader: fakeNetworkStatusReader{}}
	if change != nil {
		change(&deps)
	}
	return sgFixture{t, store, provisioner, NewRouterWithDependencies(deps)}
}

// send returns the status, the error code (if any) and the response's data.
func (f sgFixture) send(method, path, body string) (int, string, any) {
	f.t.Helper()
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, httptest.NewRequest(method, "/api/v1/projects/platform"+path, strings.NewReader(body)))
	var response struct {
		Data  any `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			f.t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body.String())
		}
	}
	return rec.Code, response.Error.Code, response.Data
}

func (f sgFixture) expect(method, path, body string, status int, code string) any {
	f.t.Helper()
	gotStatus, gotCode, data := f.send(method, path, body)
	if gotStatus != status || gotCode != code {
		f.t.Errorf("%s %s %s: got %d %s, want %d %s", method, path, body, gotStatus, gotCode, status, code)
	}
	return data
}

// newRules adds two rules, so that undoing and applying cover more than one.
const newRules = `{"rules":[{"direction":"inbound","protocol":"tcp","portMin":22,"portMax":22,"remoteCidr":"0.0.0.0/0"},{"direction":"inbound","protocol":"icmp","remoteCidr":"0.0.0.0/0"}]}`

func TestSecurityGroupRoutes(t *testing.T) {
	f := newSGFixture(t, nil)
	if got := f.expect("GET", "/security-groups?networkId=platform-app", "", 200, "").([]any); len(got) != 2 {
		t.Errorf("list %v", got)
	}
	if got := f.expect("GET", "/security-groups?networkId=other", "", 200, "").([]any); len(got) != 0 {
		t.Errorf("list of another vpc %v", got)
	}
	detail := f.expect("GET", "/security-groups/sg-web", "", 200, "").(map[string]any)
	vms := detail["vms"].([]any)
	if detail["name"] != "web" || len(detail["rules"].([]any)) != 1 || vms[0].(map[string]any)["privateIp"] != "10.20.1.5" || vms[1].(map[string]any)["privateIp"] != "" {
		t.Errorf("detail %v", detail)
	}
	f.expect("GET", "/security-groups/missing", "", 404, "SECURITY_GROUP_NOT_FOUND")

	f.expect("POST", "/security-groups", `{"name":"db","networkId":"platform-app"}`, 201, "")
	if len(f.provisioner.appliedGroups) != 1 || f.provisioner.appliedGroups[0].ID != "sg-db" {
		t.Errorf("applied %v", f.provisioner.appliedGroups)
	}
	f.expect("POST", "/security-groups", `{"name":"db","networkId":"missing"}`, 404, "NETWORK_NOT_FOUND")
	f.expect("POST", "/security-groups", `{"name":"db"}`, 400, "INVALID_SECURITY_GROUP_REQUEST")
	f.expect("POST", "/security-groups", `{`, 400, "INVALID_JSON")

	f.expect("POST", "/security-groups/sg-web/rules", newRules, 201, "")
	if last := f.provisioner.appliedGroups[1]; last.ID != "sg-web" || len(last.Rules) != 3 {
		t.Errorf("the whole group must be applied, got %+v", last)
	}
	f.expect("POST", "/security-groups/missing/rules", newRules, 404, "SECURITY_GROUP_NOT_FOUND")
	f.expect("DELETE", "/security-groups/sg-web/rules/missing", "", 404, "SECURITY_GROUP_RULE_NOT_FOUND")
	f.expect("DELETE", "/security-groups/sg-web/rules/rule-1", "", 204, "")
	if last := f.provisioner.appliedGroups[2]; len(last.Rules) != 2 || last.Rules[0].ID != "rule-2" {
		t.Errorf("after deleting a rule %+v", last)
	}

	f.expect("DELETE", "/security-groups/sg-web", "", 204, "")
	if !reflect.DeepEqual(f.provisioner.deletedGroups, []string{"sg-web"}) {
		t.Errorf("deleted %v", f.provisioner.deletedGroups)
	}
	f.expect("DELETE", "/security-groups/sg-web", "", 404, "SECURITY_GROUP_NOT_FOUND")
}

func TestSecurityGroupStoreErrors(t *testing.T) {
	for _, tc := range []struct {
		err                error
		method, path, body string
		status             int
		code               string
	}{
		{storepkg.ErrSecurityGroupInvalid, "POST", "/security-groups", `{"name":"x","networkId":"platform-app"}`, 400, "INVALID_SECURITY_GROUP_REQUEST"},
		{storepkg.ErrSecurityGroupNameTaken, "POST", "/security-groups", `{"name":"x","networkId":"platform-app"}`, 409, "SECURITY_GROUP_NAME_TAKEN"},
		{storepkg.ErrSecurityGroupIsDefault, "DELETE", "/security-groups/sg-default", "", 409, "SECURITY_GROUP_IS_DEFAULT"},
		{storepkg.ErrSecurityGroupInUse, "DELETE", "/security-groups/sg-web", "", 409, "SECURITY_GROUP_IN_USE"},
		{storepkg.ErrSecurityGroupReferenced, "DELETE", "/security-groups/sg-web", "", 409, "SECURITY_GROUP_REFERENCED"},
		{fmt.Errorf("%w: ports", storepkg.ErrSecurityGroupRuleInvalid), "POST", "/security-groups/sg-web/rules", newRules, 400, "INVALID_SECURITY_GROUP_RULE"},
		{storepkg.ErrSecurityGroupRuleExists, "POST", "/security-groups/sg-web/rules", newRules, 409, "SECURITY_GROUP_RULE_EXISTS"},
		{errors.New("db down"), "POST", "/security-groups/sg-web/rules", newRules, 500, "SECURITY_GROUP_FAILED"},
	} {
		f := newSGFixture(t, nil)
		f.store.groupErr = tc.err
		f.expect(tc.method, tc.path, tc.body, tc.status, tc.code)
		if len(f.provisioner.appliedGroups)+len(f.provisioner.deletedGroups) != 0 {
			t.Errorf("%s: the cluster was changed", tc.code)
		}
	}
}

// When the cluster refuses a change, the database and the cluster both go back to what was there before.
func TestSecurityGroupOfAStoppingVMStays(t *testing.T) {
	for _, c := range []struct {
		reader stoppingVMReader
		status int
		code   string
	}{
		{stoppingVMReader{used: true}, 409, "SECURITY_GROUP_VM_STOPPING"},
		{stoppingVMReader{err: errors.New("no")}, 502, "SECURITY_GROUP_PROVISION_FAILED"},
	} {
		f := newSGFixture(t, func(d *Dependencies) { d.NetworkStatusReader = c.reader })
		f.expect("DELETE", "/security-groups/sg-web", "", c.status, c.code)
		if len(f.provisioner.deletedGroups) != 0 || f.store.groupIndex("platform", "sg-web") < 0 {
			t.Errorf("%s: the group was deleted", c.code)
		}
		// Neither does the VPC take its groups along.
		f.store.subnets = nil
		f.expect("DELETE", "/networks/platform-app", "", c.status, strings.Replace(c.code, "SECURITY_GROUP_VM", "NETWORK_VM", 1))
		if len(f.provisioner.deletedGroups) != 0 || len(f.store.networks) != 1 {
			t.Errorf("%s: the vpc was deleted", c.code)
		}
	}
}

func TestSecurityGroupChangesRollBack(t *testing.T) {
	fail := func(d *Dependencies) {
		d.NetworkProvisioner.(*recordingNetworkProvisioner).groupErr = errors.New("boom")
	}

	f := newSGFixture(t, fail)
	f.expect("POST", "/security-groups", `{"name":"db","networkId":"platform-app"}`, 502, "SECURITY_GROUP_PROVISION_FAILED")
	if len(f.store.groups) != 2 || !reflect.DeepEqual(f.provisioner.deletedGroups, []string{"sg-db"}) {
		t.Errorf("create: stored %v, deleted %v", f.store.groups, f.provisioner.deletedGroups)
	}

	for _, change := range [][3]string{{"POST", "/security-groups/sg-web/rules", newRules}, {"DELETE", "/security-groups/sg-web/rules/rule-1", ""}} {
		f = newSGFixture(t, fail)
		f.expect(change[0], change[1], change[2], 502, "SECURITY_GROUP_PROVISION_FAILED")
		applied := f.provisioner.appliedGroups
		if rules := f.store.groups[1].Rules; len(rules) != 1 || rules[0].ID != "rule-1" || len(applied) != 2 || !reflect.DeepEqual(applied[1].Rules, rules) {
			t.Errorf("%s rule: stored %v, applied %v", change[0], rules, applied)
		}
	}

	// The VM had no groups, from before security groups existed, and has none again.
	f = newSGFixture(t, fail)
	f.expect("PUT", "/vms/platform-vm/security-groups", `{"securityGroupIds":["sg-web"]}`, 502, "SECURITY_GROUP_PROVISION_FAILED")
	if len(f.store.vmGroups["platform-vm"]) != 0 || !reflect.DeepEqual(f.provisioner.vmGroups, [][]string{{"kloudia-sg-web"}, {}}) {
		t.Errorf("vm: stored %v, cluster %v", f.store.vmGroups, f.provisioner.vmGroups)
	}
}

// A client that hangs up must not stop a change half way: saved, but not written to the cluster.
func TestSecurityGroupChangeOutlivesItsClient(t *testing.T) {
	f := newSGFixture(t, nil)
	ctx, hangUp := context.WithCancel(context.Background())
	f.store.onAddRule = hangUp
	req := httptest.NewRequest("POST", "/api/v1/projects/platform/security-groups/sg-web/rules", strings.NewReader(newRules)).WithContext(ctx)
	f.router.ServeHTTP(httptest.NewRecorder(), req)
	if len(f.store.groups[1].Rules) != 3 || len(f.provisioner.appliedGroups) != 1 || f.provisioner.applyCtxErr != nil {
		t.Errorf("stored %v, applied %v, with a context that is %v", f.store.groups[1].Rules, f.provisioner.appliedGroups, f.provisioner.applyCtxErr)
	}
}

func TestVirtualMachineSecurityGroupRoutes(t *testing.T) {
	f := newSGFixture(t, nil)
	got := f.expect("PUT", "/vms/platform-vm/security-groups", `{"securityGroupIds":["sg-default","sg-web"]}`, 200, "").([]any)
	if len(got) != 2 || !reflect.DeepEqual(f.provisioner.vmGroups, [][]string{{"kloudia-sg-default", "kloudia-sg-web"}}) {
		t.Errorf("put %v, cluster %v", got, f.provisioner.vmGroups)
	}
	detail := f.expect("GET", "/vms/platform-vm", "", 200, "").(map[string]any)
	if groups := detail["securityGroups"].([]any); len(groups) != 2 {
		t.Errorf("vm detail %v", groups)
	}
	if groups, ok := f.expect("GET", "/vms/platform-pod", "", 200, "").(map[string]any)["securityGroups"].([]any); !ok || len(groups) != 0 {
		t.Errorf("a VM without groups must have an empty list, got %v", groups)
	}
	f.expect("PUT", "/vms/platform-vm/security-groups", `{"securityGroupIds":[]}`, 400, "SECURITY_GROUP_REQUIRED")
	f.expect("PUT", "/vms/platform-vm/security-groups", `{"securityGroupIds":["missing"]}`, 400, "INVALID_SECURITY_GROUP")
	f.expect("PUT", "/vms/platform-pod/security-groups", `{"securityGroupIds":["sg-web"]}`, 400, "INVALID_SECURITY_GROUP")
	f.expect("PUT", "/vms/missing/security-groups", `{"securityGroupIds":["sg-web"]}`, 404, "VM_NOT_FOUND")
}

func TestCreateVirtualMachinePassesSecurityGroups(t *testing.T) {
	f := newSGFixture(t, nil)
	f.expect("POST", "/vms", `{"name":"a","imageId":"i","machineTypeId":"small","subnetId":"platform-app-a","securityGroupIds":["sg-web"]}`, 201, "")
	if got := f.store.createInputs[0].SecurityGroupIDs; !reflect.DeepEqual(got, []string{"sg-web"}) {
		t.Errorf("groups %v", got)
	}
	f.expect("POST", "/vms", `{"name":"a","imageId":"i","machineTypeId":"small","subnetId":"platform-app-a","securityGroupIds":["unknown"]}`, 400, "INVALID_SECURITY_GROUP")
	f.expect("POST", "/vms", `{"name":"taken","imageId":"i","machineTypeId":"small"}`, 409, "VM_NAME_TAKEN")
}

func TestVPCCarriesItsSecurityGroups(t *testing.T) {
	f := newSGFixture(t, nil)
	f.expect("POST", "/networks", `{"name":"new","cidr":"10.30.0.0/16"}`, 201, "")
	if len(f.provisioner.appliedGroups) != 1 || f.provisioner.appliedGroups[0].NetworkID != "platform-new" {
		t.Errorf("a new vpc's default group: %v", f.provisioner.appliedGroups)
	}
	f.expect("DELETE", "/networks/platform-app", "", 204, "")
	if !reflect.DeepEqual(f.provisioner.deletedGroups, []string{"sg-default", "sg-web"}) {
		t.Errorf("deleted with the vpc: %v", f.provisioner.deletedGroups)
	}

	f = newSGFixture(t, func(d *Dependencies) {
		d.NetworkProvisioner.(*recordingNetworkProvisioner).groupErr = errors.New("boom")
	})
	f.expect("POST", "/networks", `{"name":"new","cidr":"10.30.0.0/16"}`, 502, "NETWORK_PROVISION_FAILED")
	if len(f.store.networks) != 1 || len(f.provisioner.deletedNetworks) != 1 || len(f.provisioner.deletedGroups) != 1 {
		t.Errorf("not rolled back: %v, deleted %v %v", f.store.networks, f.provisioner.deletedNetworks, f.provisioner.deletedGroups)
	}
}

func TestSecurityGroupsNeedVPCNetworking(t *testing.T) {
	f := newSGFixture(t, func(d *Dependencies) { d.VPCNetworkingUnavailable = true })
	f.expect("GET", "/security-groups", "", 200, "")
	f.expect("POST", "/security-groups", `{"name":"x","networkId":"platform-app"}`, 409, "VPC_NETWORKING_UNAVAILABLE")
	f.expect("POST", "/security-groups/sg-web/rules", newRules, 409, "VPC_NETWORKING_UNAVAILABLE")
	f.expect("PUT", "/vms/platform-vm/security-groups", `{"securityGroupIds":["sg-web"]}`, 409, "VPC_NETWORKING_UNAVAILABLE")
}
