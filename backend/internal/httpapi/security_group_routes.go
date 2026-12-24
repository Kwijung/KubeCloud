package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

var errSecurityGroupProvision = &apiError{http.StatusBadGateway, "SECURITY_GROUP_PROVISION_FAILED", "failed to apply the change to the cluster; nothing was changed"}

// securityGroupError translates a store error; action says what failed, for the log.
func securityGroupError(action string, err error) *apiError {
	switch {
	case errors.Is(err, storepkg.ErrNotFound):
		return &apiError{http.StatusNotFound, "SECURITY_GROUP_NOT_FOUND", "security group was not found"}
	case errors.Is(err, storepkg.ErrSecurityGroupInvalid):
		return &apiError{http.StatusBadRequest, "INVALID_SECURITY_GROUP_REQUEST", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupNameTaken):
		return &apiError{http.StatusConflict, "SECURITY_GROUP_NAME_TAKEN", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupIsDefault):
		return &apiError{http.StatusConflict, "SECURITY_GROUP_IS_DEFAULT", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupInUse):
		return &apiError{http.StatusConflict, "SECURITY_GROUP_IN_USE", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupReferenced):
		return &apiError{http.StatusConflict, "SECURITY_GROUP_REFERENCED", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupUnknown):
		return &apiError{http.StatusBadRequest, "INVALID_SECURITY_GROUP", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupRuleInvalid):
		return &apiError{http.StatusBadRequest, "INVALID_SECURITY_GROUP_RULE", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupRuleExists):
		return &apiError{http.StatusConflict, "SECURITY_GROUP_RULE_EXISTS", err.Error()}
	case errors.Is(err, storepkg.ErrSecurityGroupRuleNotFound):
		return &apiError{http.StatusNotFound, "SECURITY_GROUP_RULE_NOT_FOUND", err.Error()}
	default:
		log.Printf("%s: %v", action, err)
		return &apiError{http.StatusInternalServerError, "SECURITY_GROUP_FAILED", "the security group request failed"}
	}
}

// securityGroupRoutes serves security groups. Each change holds the lock of the group's VPC: the cluster is
// given the whole group or the VM's whole group list, so of two changes at once the one written last could
// undo the other.
type securityGroupRoutes struct {
	deps        Dependencies
	store       Store
	provisioner NetworkProvisioner
	locks       *vpcLocks
}

func (s securityGroupRoutes) register(router chi.Router) {
	const groups = "/api/v1/projects/{projectID}/security-groups"
	router.Get(groups, s.list)
	router.Post(groups, s.create)
	router.Get(groups+"/{groupID}", s.get)
	router.Delete(groups+"/{groupID}", s.delete)
	router.Post(groups+"/{groupID}/rules", s.addRules)
	router.Delete(groups+"/{groupID}/rules/{ruleID}", s.deleteRule)
	router.Put("/api/v1/projects/{projectID}/vms/{vmID}/security-groups", s.setVirtualMachineGroups)
}

// changeTimeout bounds a change once it has started.
const changeTimeout = 30 * time.Second

// changeContext is the context to make a change in. It outlives the client: a request that stopped between
// the database and the cluster would leave a rule saved but not enforced, or deleted but still open.
func changeContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), changeTimeout)
}

// lock takes a VPC's lock, or answers 503 and returns nil.
func (s securityGroupRoutes) lock(w http.ResponseWriter, r *http.Request, networkID string) func() {
	unlock, err := s.locks.lock(r.Context(), networkID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again")
		return nil
	}
	return unlock
}

// lockGroup takes the lock of the VPC of the request's group and returns the group, or answers with an error
// and returns a nil unlock.
func (s securityGroupRoutes) lockGroup(w http.ResponseWriter, r *http.Request) (domain.SecurityGroupDetail, func()) {
	group, err := s.store.GetSecurityGroup(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "groupID"))
	if err != nil {
		securityGroupError("read security group", err).write(w)
		return domain.SecurityGroupDetail{}, nil
	}
	return group, s.lock(w, r, group.NetworkID)
}

// apply writes a group to the cluster as it is in the database now.
func (s securityGroupRoutes) apply(ctx context.Context, projectID, groupID string) error {
	group, err := s.store.GetSecurityGroup(ctx, projectID, groupID)
	if err != nil {
		return err
	}
	return s.provisioner.ApplySecurityGroup(ctx, group)
}

// applyOrUndo writes a changed group to the cluster. If that fails it undoes the change in the database and
// writes the group again, and answers 502.
func (s securityGroupRoutes) applyOrUndo(ctx context.Context, w http.ResponseWriter, group domain.SecurityGroupDetail, undo func(ctx context.Context) error) bool {
	err := s.apply(ctx, group.ProjectID, group.ID)
	if err == nil {
		return true
	}
	log.Printf("apply security group %s: %v", group.ID, err)
	// The change may have used up its time.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if err := undo(ctx); err != nil {
		log.Printf("undo change to security group %s: %v", group.ID, err)
	} else if err := s.apply(ctx, group.ProjectID, group.ID); err != nil {
		log.Printf("apply security group %s after undoing a change: %v", group.ID, err)
	}
	errSecurityGroupProvision.write(w)
	return false
}

func (s securityGroupRoutes) list(w http.ResponseWriter, r *http.Request) {
	groups, err := s.store.ListSecurityGroups(r.Context(), chi.URLParam(r, "projectID"), r.URL.Query().Get("networkId"))
	if err != nil {
		securityGroupError("list security groups", err).write(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": groups})
}

func (s securityGroupRoutes) get(w http.ResponseWriter, r *http.Request) {
	projectID, groupID := chi.URLParam(r, "projectID"), chi.URLParam(r, "groupID")
	group, err := s.store.GetSecurityGroup(r.Context(), projectID, groupID)
	if err != nil {
		securityGroupError("read security group", err).write(w)
		return
	}
	vms, err := s.store.ListSecurityGroupVMs(r.Context(), projectID, groupID)
	if err != nil {
		securityGroupError("list security group VMs", err).write(w)
		return
	}
	containers, err := s.store.ListSecurityGroupContainers(r.Context(), projectID, groupID)
	if err != nil {
		securityGroupError("list security group containers", err).write(w)
		return
	}
	if len(vms) > 0 && s.deps.NetworkStatusReader != nil {
		ctx, cancel := context.WithTimeout(r.Context(), statusReadTimeout)
		defer cancel()
		ips, err := s.deps.NetworkStatusReader.VirtualMachineIPs(ctx, projectID)
		if err != nil { // the rest of the group is still useful
			log.Printf("read VM addresses of %s: %v", projectID, err)
		}
		for i := range vms {
			vms[i].PrivateIP = ips[vms[i].ID]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": struct {
		domain.SecurityGroupDetail
		VMs        []domain.SecurityGroupVM `json:"vms"`
		Containers []domain.SecurityGroupVM `json:"containers"`
	}{group, vms, containers}})
}

func (s securityGroupRoutes) create(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutVPCNetworking(w, s.deps) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	var request struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		NetworkID   string `json:"networkId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	if strings.TrimSpace(request.Name) == "" || request.NetworkID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_SECURITY_GROUP_REQUEST", "name and networkId are required")
		return
	}
	unlock := s.lock(w, r, request.NetworkID)
	if unlock == nil {
		return
	}
	defer unlock()
	if _, err := s.store.GetNetwork(r.Context(), projectID, request.NetworkID); errors.Is(err, storepkg.ErrNotFound) {
		writeError(w, http.StatusNotFound, "NETWORK_NOT_FOUND", "network was not found")
		return
	}
	ctx, cancel := changeContext(r)
	defer cancel()
	group, err := s.store.CreateSecurityGroup(ctx, projectID, request.NetworkID, request.Name, request.Description)
	if err != nil {
		securityGroupError("create security group", err).write(w)
		return
	}
	if err := s.provisioner.ApplySecurityGroup(ctx, group); err != nil {
		log.Printf("apply security group %s: %v", group.ID, err)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
		defer cancel()
		if err := s.store.DeleteSecurityGroup(ctx, projectID, group.ID); err != nil {
			log.Printf("roll back security group %s: %v", group.ID, err)
		}
		deleteSecurityGroupResources(ctx, s.provisioner, []domain.SecurityGroup{group.SecurityGroup})
		errSecurityGroupProvision.write(w)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": group})
}

// refuseWhileVMStops answers 409 with code and returns true while an instance still has one of the groups. A
// deleted VM runs on for a while as it shuts down, and without its groups its ports would be open until then.
func refuseWhileVMStops(ctx context.Context, w http.ResponseWriter, deps Dependencies, projectID string, groups []domain.SecurityGroup, code, message string) bool {
	if deps.NetworkStatusReader == nil || len(groups) == 0 {
		return false
	}
	used, err := deps.NetworkStatusReader.SecurityGroupsInUse(ctx, projectID, groups)
	if err != nil {
		log.Printf("look for VM instances of security groups: %v", err)
		errSecurityGroupProvision.write(w)
		return true
	}
	if used {
		writeError(w, http.StatusConflict, code, message)
	}
	return used
}

func (s securityGroupRoutes) delete(w http.ResponseWriter, r *http.Request) {
	group, unlock := s.lockGroup(w, r)
	if unlock == nil {
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	// Read it again: a VM may have been deleted while this waited for the lock.
	group, err := s.store.GetSecurityGroup(ctx, group.ProjectID, group.ID)
	if err != nil {
		securityGroupError("read security group", err).write(w)
		return
	}
	if group.VMCount == 0 && refuseWhileVMStops(ctx, w, s.deps, group.ProjectID, []domain.SecurityGroup{group.SecurityGroup},
		"SECURITY_GROUP_VM_STOPPING", "a deleted virtual machine that used this group is still shutting down; try again shortly") {
		return
	}
	if err := s.store.DeleteSecurityGroup(ctx, group.ProjectID, group.ID); err != nil {
		securityGroupError("delete security group", err).write(w)
		return
	}
	deleteSecurityGroupResources(ctx, s.provisioner, []domain.SecurityGroup{group.SecurityGroup})
	w.WriteHeader(http.StatusNoContent)
}

// addRules adds the request's rules together: a refused one leaves the group as it was.
func (s securityGroupRoutes) addRules(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutVPCNetworking(w, s.deps) {
		return
	}
	var request struct {
		Rules []domain.SecurityGroupRuleInput `json:"rules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	group, unlock := s.lockGroup(w, r)
	if unlock == nil {
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	rules, err := s.store.AddSecurityGroupRules(ctx, group.ProjectID, group.ID, request.Rules)
	if err != nil {
		securityGroupError("add security group rules", err).write(w)
		return
	}
	if !s.applyOrUndo(ctx, w, group, func(ctx context.Context) error {
		var errs []error
		for _, rule := range rules {
			_, err := s.store.DeleteSecurityGroupRule(ctx, group.ProjectID, group.ID, rule.ID)
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": rules})
}

func (s securityGroupRoutes) deleteRule(w http.ResponseWriter, r *http.Request) {
	group, unlock := s.lockGroup(w, r)
	if unlock == nil {
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	rule, err := s.store.DeleteSecurityGroupRule(ctx, group.ProjectID, group.ID, chi.URLParam(r, "ruleID"))
	if err != nil {
		securityGroupError("delete security group rule", err).write(w)
		return
	}
	if !s.applyOrUndo(ctx, w, group, func(ctx context.Context) error {
		return s.store.RestoreSecurityGroupRule(ctx, group.ID, rule)
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s securityGroupRoutes) setVirtualMachineGroups(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutVPCNetworking(w, s.deps) {
		return
	}
	projectID, vmID := chi.URLParam(r, "projectID"), chi.URLParam(r, "vmID")
	var request struct {
		SecurityGroupIDs []string `json:"securityGroupIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	if len(request.SecurityGroupIDs) == 0 {
		writeError(w, http.StatusBadRequest, "SECURITY_GROUP_REQUIRED", "a virtual machine needs at least one security group")
		return
	}
	vm, err := s.store.GetVirtualMachine(r.Context(), projectID, vmID)
	if err != nil {
		writeError(w, http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found")
		return
	}
	if vm.SubnetID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_SECURITY_GROUP", "security groups apply only to virtual machines on a vpc subnet")
		return
	}
	subnet, err := s.store.GetSubnet(r.Context(), projectID, vm.SubnetID)
	if err != nil {
		log.Printf("read subnet %s of VM %s: %v", vm.SubnetID, vmID, err)
		writeError(w, http.StatusInternalServerError, "SUBNET_LOOKUP_FAILED", "failed to look up subnet")
		return
	}
	unlock := s.lock(w, r, subnet.NetworkID)
	if unlock == nil {
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	before, err := s.store.ListVirtualMachineSecurityGroups(ctx, projectID, vmID)
	if err != nil {
		securityGroupError("list VM security groups", err).write(w)
		return
	}
	groups, err := s.store.SetVirtualMachineSecurityGroups(ctx, projectID, vmID, request.SecurityGroupIDs)
	if errors.Is(err, storepkg.ErrNotFound) {
		writeError(w, http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found")
		return
	}
	if err != nil {
		securityGroupError("set VM security groups", err).write(w)
		return
	}
	if err := s.provisioner.SetVirtualMachineSecurityGroups(ctx, vm, subnet, groups); err != nil {
		log.Printf("apply security groups of VM %s: %v", vmID, err)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
		defer cancel()
		ids := make([]string, len(before))
		for i, g := range before {
			ids[i] = g.ID
		}
		if _, err := s.store.SetVirtualMachineSecurityGroups(ctx, projectID, vmID, ids); err != nil {
			log.Printf("undo security groups of VM %s: %v", vmID, err)
		} else if err := s.provisioner.SetVirtualMachineSecurityGroups(ctx, vm, subnet, before); err != nil {
			log.Printf("apply security groups of VM %s after undoing a change: %v", vmID, err)
		}
		errSecurityGroupProvision.write(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": groups})
}

// applyNetworkSecurityGroups writes a new VPC's groups, its default one, to the cluster.
func applyNetworkSecurityGroups(ctx context.Context, store Store, provisioner NetworkProvisioner, network domain.Network) error {
	groups, err := store.ListSecurityGroups(ctx, network.ProjectID, network.ID)
	if err != nil {
		return err
	}
	for _, g := range groups {
		group, err := store.GetSecurityGroup(ctx, network.ProjectID, g.ID)
		if err != nil {
			return err
		}
		if err := provisioner.ApplySecurityGroup(ctx, group); err != nil {
			return err
		}
	}
	return nil
}

// deleteSecurityGroupResources removes groups already deleted from the database from the cluster. A failure is
// only logged: no VM uses them, and the API deletes leftovers when it starts.
func deleteSecurityGroupResources(ctx context.Context, provisioner NetworkProvisioner, groups []domain.SecurityGroup) {
	for _, g := range groups {
		if err := provisioner.DeleteSecurityGroup(ctx, g); err != nil {
			log.Printf("delete security group %s resources: %v", g.ID, err)
		}
	}
}
