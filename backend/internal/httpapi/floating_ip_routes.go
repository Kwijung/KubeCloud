package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"

	"github.com/go-chi/chi/v5"
	"github.com/kloudia/kloudia/backend/internal/domain"
	storepkg "github.com/kloudia/kloudia/backend/internal/store"
)

var (
	errFloatingIPProvision = &apiError{http.StatusBadGateway, "FLOATING_IP_PROVISION_FAILED", "failed to attach the floating ip in the cluster"}
	errFloatingIPDetach    = &apiError{http.StatusBadGateway, "FLOATING_IP_DETACH_FAILED", "the cluster did not finish detaching the floating ip; try again"}
)

// floatingIPError translates a store error; action says what failed, for the log.
func floatingIPError(action string, err error) *apiError {
	switch {
	case errors.Is(err, storepkg.ErrNotFound):
		return &apiError{http.StatusNotFound, "FLOATING_IP_NOT_FOUND", "floating ip was not found"}
	case errors.Is(err, storepkg.ErrFloatingIPExhausted):
		return &apiError{http.StatusConflict, "FLOATING_IP_EXHAUSTED", err.Error()}
	case errors.Is(err, storepkg.ErrFloatingIPAttached):
		return &apiError{http.StatusConflict, "FLOATING_IP_ATTACHED", err.Error()}
	case errors.Is(err, storepkg.ErrTargetHasFloatingIP):
		return &apiError{http.StatusConflict, "TARGET_HAS_FLOATING_IP", err.Error()}
	case errors.Is(err, storepkg.ErrFloatingIPTargetGone):
		return &apiError{http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found"}
	default:
		log.Printf("%s: %v", action, err)
		return &apiError{http.StatusInternalServerError, "FLOATING_IP_FAILED", "the floating ip request failed"}
	}
}

// floatingIPsAvailable says whether addresses can be given out: a range is set and the external network they
// are on exists. When the cluster cannot be asked, it says yes and leaves the failure to attaching.
func floatingIPsAvailable(ctx context.Context, deps Dependencies) bool {
	if deps.VPCNetworkingUnavailable || len(deps.FloatingIPRanges) == 0 {
		return false
	}
	if deps.NetworkStatusReader == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, statusReadTimeout)
	defer cancel()
	ok, err := deps.NetworkStatusReader.HasExternalNetwork(ctx, deps.FloatingIPNetwork)
	if err != nil {
		log.Printf("look up external network %s: %v", deps.FloatingIPNetwork, err)
		return true
	}
	return ok
}

func refuseWithoutFloatingIPs(w http.ResponseWriter, r *http.Request, deps Dependencies) bool {
	if floatingIPsAvailable(r.Context(), deps) {
		return false
	}
	writeError(w, http.StatusConflict, "FLOATING_IPS_UNAVAILABLE", "this cluster has no floating ip range")
	return true
}

// floatingIPRoutes serves floating IPs. Attaching and detaching hold the lock of the target's VPC, because
// each rewrites all of the VPC's routes.
type floatingIPRoutes struct {
	deps        Dependencies
	store       Store
	provisioner NetworkProvisioner
	locks       *vpcLocks
}

func (s floatingIPRoutes) register(router chi.Router) {
	const ips = "/api/v1/projects/{projectID}/floating-ips"
	router.Get(ips, s.list)
	router.Post(ips, s.allocate)
	router.Delete(ips+"/{floatingIPID}", s.release)
	router.Put(ips+"/{floatingIPID}/target", s.attach)
	router.Delete(ips+"/{floatingIPID}/target", s.detach)
}

// withStatus marks the attached floating IPs whose NAT rule is in place as Ready.
func (s floatingIPRoutes) withStatus(ctx context.Context, ips []domain.FloatingIP) {
	attached := false
	for _, f := range ips {
		attached = attached || f.Target != nil
	}
	if !attached || s.deps.NetworkStatusReader == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, statusReadTimeout)
	defer cancel()
	ready, err := s.deps.NetworkStatusReader.ReadyFloatingIPs(ctx)
	if err != nil {
		log.Printf("read floating ip status: %v", err)
		return
	}
	for i := range ips {
		if ips[i].Target != nil && ready[ips[i].Target.OVNName] {
			ips[i].Status = "Ready"
		}
	}
}

func (s floatingIPRoutes) list(w http.ResponseWriter, r *http.Request) {
	ips, err := s.store.ListFloatingIPs(r.Context(), chi.URLParam(r, "projectID"))
	if err != nil {
		floatingIPError("list floating ips", err).write(w)
		return
	}
	s.withStatus(r.Context(), ips)
	writeJSON(w, http.StatusOK, map[string]any{"data": ips})
}

func (s floatingIPRoutes) allocate(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutFloatingIPs(w, r, s.deps) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	f, err := s.store.AllocateFloatingIP(r.Context(), projectID, s.deps.FloatingIPRanges)
	if errors.Is(err, storepkg.ErrNotFound) {
		writeError(w, http.StatusNotFound, "PROJECT_NOT_FOUND", "project was not found")
		return
	}
	if err != nil {
		floatingIPError("allocate floating ip", err).write(w)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": f})
}

func (s floatingIPRoutes) release(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ReleaseFloatingIP(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "floatingIPID")); err != nil {
		floatingIPError("release floating ip", err).write(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s floatingIPRoutes) attach(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutFloatingIPs(w, r, s.deps) {
		return
	}
	projectID, id := chi.URLParam(r, "projectID"), chi.URLParam(r, "floatingIPID")
	var request struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	if request.Type != domain.FloatingIPTargetVM || request.ID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_FLOATING_IP_TARGET", "type must be vm and id is required")
		return
	}
	if _, err := s.store.GetFloatingIP(r.Context(), projectID, id); err != nil {
		floatingIPError("read floating ip", err).write(w)
		return
	}
	vm, subnet, apiErr := s.publicVM(r.Context(), projectID, request.ID)
	if apiErr != nil {
		apiErr.write(w)
		return
	}
	unlock, err := s.locks.lock(r.Context(), subnet.NetworkID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again")
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	// Read again under the lock: the VM may have been deleted and made again elsewhere with the same ID.
	lockedNetwork := subnet.NetworkID
	if vm, subnet, apiErr = s.publicVM(ctx, projectID, request.ID); apiErr != nil {
		apiErr.write(w)
		return
	}
	if subnet.NetworkID != lockedNetwork {
		writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the virtual machine was just replaced; try again")
		return
	}
	network, err := s.store.GetNetwork(ctx, projectID, subnet.NetworkID)
	if err != nil {
		floatingIPError("read network "+subnet.NetworkID, errors.New(err.Error())).write(w)
		return
	}
	privateIP := ""
	if s.deps.NetworkStatusReader != nil {
		addresses, err := s.deps.NetworkStatusReader.VirtualMachineIPs(ctx, projectID)
		if err != nil {
			log.Printf("read VM addresses of %s: %v", projectID, err)
		}
		privateIP = addresses[vm.ID]
	}
	if !inSubnet(privateIP, subnet) {
		writeError(w, http.StatusConflict, "TARGET_ADDRESS_UNKNOWN", "the virtual machine has no address yet; start it and try again")
		return
	}
	publicSubnets, err := publicSubnetsOf(ctx, s.store, subnet, "")
	if err != nil {
		floatingIPError("list public subnets of "+network.ID, err).write(w)
		return
	}
	f, err := s.store.AttachFloatingIP(ctx, projectID, id, domain.FloatingIPTarget{Type: request.Type, ID: vm.ID, NetworkID: network.ID, PrivateIP: privateIP})
	if err != nil {
		floatingIPError("attach floating ip", err).write(w)
		return
	}
	if err := s.provisioner.AttachFloatingIP(ctx, network.OVNVPCName, f, publicSubnets); err != nil {
		log.Printf("attach floating ip %s to %s: %v", f.Address, vm.ID, err)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
		defer cancel()
		// If this fails too, the record stays attached: what is left in the cluster has an owner to detach it.
		if apiErr := detachFloatingIP(ctx, s.store, s.provisioner, f); apiErr != nil {
			log.Printf("undo attaching floating ip %s: %s", f.Address, apiErr.message)
		}
		errFloatingIPProvision.write(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": f})
}

func (s floatingIPRoutes) detach(w http.ResponseWriter, r *http.Request) {
	projectID, id := chi.URLParam(r, "projectID"), chi.URLParam(r, "floatingIPID")
	f, err := s.store.GetFloatingIP(r.Context(), projectID, id)
	if err != nil {
		floatingIPError("read floating ip", err).write(w)
		return
	}
	if f.Target != nil {
		unlock, err := s.locks.lock(r.Context(), f.Target.NetworkID)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again")
			return
		}
		defer unlock()
		ctx, cancel := changeContext(r)
		defer cancel()
		networkID := f.Target.NetworkID
		// Read again under the lock. If it moved to another VPC meanwhile, this lock is the wrong one.
		if f, err = s.store.GetFloatingIP(ctx, projectID, id); err != nil {
			floatingIPError("read floating ip", err).write(w)
			return
		}
		if f.Target != nil && f.Target.NetworkID != networkID {
			writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the floating ip was just attached elsewhere; try again")
			return
		}
		if f.Target != nil {
			if apiErr := detachFloatingIP(ctx, s.store, s.provisioner, f); apiErr != nil {
				apiErr.write(w)
				return
			}
			f.Target, f.Status = nil, "Available"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": f})
}

// publicVM returns a VM and its subnet, which must be public.
func (s floatingIPRoutes) publicVM(ctx context.Context, projectID, vmID string) (domain.VirtualMachine, domain.Subnet, *apiError) {
	vm, err := s.store.GetVirtualMachine(ctx, projectID, vmID)
	if err != nil {
		return vm, domain.Subnet{}, &apiError{http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found"}
	}
	notPublic := &apiError{http.StatusConflict, "TARGET_NOT_PUBLIC", "a floating ip needs a target on a public subnet"}
	if vm.SubnetID == "" {
		return vm, domain.Subnet{}, notPublic
	}
	subnet, err := s.store.GetSubnet(ctx, projectID, vm.SubnetID)
	if err != nil {
		return vm, subnet, floatingIPError("read subnet "+vm.SubnetID, errors.New(err.Error()))
	}
	if subnet.Type != "public" {
		return vm, subnet, notPublic
	}
	return vm, subnet, nil
}

func inSubnet(address string, subnet domain.Subnet) bool {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	prefix, err := netip.ParsePrefix(subnet.CIDR)
	return err == nil && prefix.Contains(ip)
}

// detachFloatingIP detaches an attached floating IP. The caller holds the lock of its VPC. The cluster goes
// first and the database only once it is done, so the record never says a floating IP is free while it still
// leads somewhere. After a failure the record stays, and detaching again finishes the job.
func detachFloatingIP(ctx context.Context, store Store, provisioner NetworkProvisioner, f domain.FloatingIP) *apiError {
	network, err := store.GetNetwork(ctx, f.ProjectID, f.Target.NetworkID)
	if err != nil {
		return floatingIPError("read network "+f.Target.NetworkID, errors.New(err.Error()))
	}
	publicSubnets, err := publicSubnetsOf(ctx, store, domain.Subnet{ProjectID: f.ProjectID, NetworkID: network.ID, Type: "public"}, "")
	if err != nil {
		return floatingIPError("list public subnets of "+network.ID, err)
	}
	if err := provisioner.DetachFloatingIP(ctx, network.OVNVPCName, f, publicSubnets); err != nil {
		log.Printf("detach floating ip %s from %s: %v", f.Address, f.Target.ID, err)
		return errFloatingIPDetach
	}
	if err := store.DetachFloatingIP(ctx, f.ProjectID, f.ID); err != nil {
		return floatingIPError("detach floating ip", err)
	}
	return nil
}

// lockForDelete takes the lock of the VPC a VM is in and detaches its floating IP, which must happen before
// the VM goes: its address may be given to another VM, which the floating IP would then lead to. The caller
// releases the lock once the VM is deleted.
func (s floatingIPRoutes) lockForDelete(ctx context.Context, vm domain.VirtualMachine) (func(), *apiError) {
	if vm.SubnetID == "" {
		return func() {}, nil
	}
	subnet, err := s.store.GetSubnet(ctx, vm.ProjectID, vm.SubnetID)
	if err != nil {
		return nil, floatingIPError("read subnet "+vm.SubnetID, errors.New(err.Error()))
	}
	unlock, err := s.locks.lock(ctx, subnet.NetworkID)
	if err != nil {
		return nil, &apiError{http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again"}
	}
	f, err := s.store.GetFloatingIPOfTarget(ctx, vm.ProjectID, domain.FloatingIPTargetVM, vm.ID)
	if errors.Is(err, storepkg.ErrNotFound) {
		return unlock, nil
	}
	if err != nil {
		unlock()
		return nil, floatingIPError("read the floating ip of "+vm.ID, err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if apiErr := detachFloatingIP(ctx, s.store, s.provisioner, f); apiErr != nil {
		unlock()
		return nil, apiErr
	}
	return unlock, nil
}
