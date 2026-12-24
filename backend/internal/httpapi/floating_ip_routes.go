package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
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
	if !slices.Contains([]string{domain.FloatingIPTargetVM, domain.FloatingIPTargetLoadBalancer, domain.FloatingIPTargetContainer}, request.Type) || request.ID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_FLOATING_IP_TARGET", "type must be vm, load_balancer or container and id is required")
		return
	}
	if _, err := s.store.GetFloatingIP(r.Context(), projectID, id); err != nil {
		floatingIPError("read floating ip", err).write(w)
		return
	}
	target, apiErr := s.publicTarget(r.Context(), projectID, request.Type, request.ID)
	if apiErr != nil {
		apiErr.write(w)
		return
	}
	unlock, err := s.locks.lock(r.Context(), target.Subnet.NetworkID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again")
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	// Read again under the lock: the target may be gone, or a VM made again elsewhere with the same ID.
	lockedNetwork := target.Subnet.NetworkID
	if target, apiErr = s.publicTarget(ctx, projectID, request.Type, request.ID); apiErr != nil {
		apiErr.write(w)
		return
	}
	subnet := target.Subnet
	if subnet.NetworkID != lockedNetwork {
		writeError(w, http.StatusServiceUnavailable, "NETWORK_BUSY", "the target was just replaced; try again")
		return
	}
	network, err := s.store.GetNetwork(ctx, projectID, subnet.NetworkID)
	if err != nil {
		floatingIPError("read network "+subnet.NetworkID, errors.New(err.Error())).write(w)
		return
	}
	privateIP := target.PrivateIP
	if request.Type == domain.FloatingIPTargetVM && s.deps.NetworkStatusReader != nil {
		addresses, err := s.deps.NetworkStatusReader.VirtualMachineIPs(ctx, projectID)
		if err != nil {
			log.Printf("read VM addresses of %s: %v", projectID, err)
		}
		privateIP = addresses[target.ID]
	}
	if !inSubnet(privateIP, subnet) {
		writeError(w, http.StatusConflict, "TARGET_ADDRESS_UNKNOWN", "the target has no known address in its subnet; if it is a virtual machine, start it and try again")
		return
	}
	publicSubnets, err := publicSubnetsOf(ctx, s.store, subnet, "")
	if err != nil {
		floatingIPError("list public subnets of "+network.ID, err).write(w)
		return
	}
	f, err := s.store.AttachFloatingIP(ctx, projectID, id, domain.FloatingIPTarget{Type: request.Type, ID: target.ID, NetworkID: network.ID, PrivateIP: privateIP})
	if err != nil {
		floatingIPError("attach floating ip", err).write(w)
		return
	}
	if err := s.provisioner.AttachFloatingIP(ctx, network.OVNVPCName, f, publicSubnets); err != nil {
		log.Printf("attach floating ip %s to %s: %v", f.Address, target.ID, err)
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

// floatingTarget is what a floating IP can be attached to. A VM's PrivateIP is empty: only the cluster knows it.
type floatingTarget struct {
	ID        string
	Subnet    domain.Subnet
	PrivateIP string
}

// publicTarget returns a VM, load balancer or container, whose subnet must be public.
func (s floatingIPRoutes) publicTarget(ctx context.Context, projectID, kind, id string) (floatingTarget, *apiError) {
	target := floatingTarget{ID: id}
	var subnetID string
	switch kind {
	case domain.FloatingIPTargetLoadBalancer:
		lb, err := s.store.GetLoadBalancer(ctx, projectID, id)
		if err != nil {
			return target, loadBalancerError("read load balancer "+id, err)
		}
		if lb.Status == domain.LoadBalancerDeleting {
			return target, loadBalancerError("attach to "+id, storepkg.ErrLoadBalancerDeleting)
		}
		subnetID, target.PrivateIP = lb.SubnetID, lb.PrivateIP
	case domain.FloatingIPTargetContainer:
		c, err := s.store.GetContainer(ctx, projectID, id)
		if err != nil {
			return target, containerError("read container "+id, err)
		}
		if c.Deleting {
			return target, containerError("attach to "+id, storepkg.ErrContainerDeleting)
		}
		subnetID, target.PrivateIP = c.SubnetID, c.PrivateIP
	default:
		vm, err := s.store.GetVirtualMachine(ctx, projectID, id)
		if err != nil {
			return target, &apiError{http.StatusNotFound, "VM_NOT_FOUND", "virtual machine was not found"}
		}
		subnetID = vm.SubnetID
	}
	notPublic := &apiError{http.StatusConflict, "TARGET_NOT_PUBLIC", "a floating ip needs a target on a public subnet"}
	if subnetID == "" {
		return target, notPublic
	}
	subnet, err := s.store.GetSubnet(ctx, projectID, subnetID)
	if err != nil {
		return target, floatingIPError("read subnet "+subnetID, errors.New(err.Error()))
	}
	if subnet.Type != "public" {
		return target, notPublic
	}
	target.Subnet = subnet
	return target, nil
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

// detachFloatingIPOf detaches the floating IP of a target, if it has one. The caller holds the lock of its VPC.
func detachFloatingIPOf(ctx context.Context, store Store, provisioner NetworkProvisioner, projectID, kind, id string) *apiError {
	f, err := store.GetFloatingIPOfTarget(ctx, projectID, kind, id)
	if errors.Is(err, storepkg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return floatingIPError("read the floating ip of "+id, err)
	}
	return detachFloatingIP(ctx, store, provisioner, f)
}

// lockForDelete takes the lock of the VPC a VM is in, takes the VM out of its load balancers and detaches its
// floating IP. Both must happen before the VM goes: its address may be given to another VM, which they would
// then lead to. The caller releases the lock once the VM is deleted; if deleting it fails, it first calls
// keepVM, which puts the VM back into its load balancers.
func (s floatingIPRoutes) lockForDelete(ctx context.Context, vm domain.VirtualMachine, loadBalancers loadBalancerRoutes) (unlock, keepVM func(), apiErr *apiError) {
	if vm.SubnetID == "" {
		return func() {}, func() {}, nil
	}
	subnet, err := s.store.GetSubnet(ctx, vm.ProjectID, vm.SubnetID)
	if err != nil {
		return nil, nil, floatingIPError("read subnet "+vm.SubnetID, errors.New(err.Error()))
	}
	unlock, err = s.locks.lock(ctx, subnet.NetworkID)
	if err != nil {
		return nil, nil, &apiError{http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again"}
	}
	keepVM, apiErr = loadBalancers.removeTarget(ctx, vm.ProjectID, vm.ID, s.store.ListLoadBalancersOfVM, s.store.RemoveLoadBalancerTarget)
	if apiErr != nil {
		unlock()
		return nil, nil, apiErr
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if apiErr := detachFloatingIPOf(ctx, s.store, s.provisioner, vm.ProjectID, domain.FloatingIPTargetVM, vm.ID); apiErr != nil {
		keepVM()
		unlock()
		return nil, nil, apiErr
	}
	return unlock, keepVM, nil
}
