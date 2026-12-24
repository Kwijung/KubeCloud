package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/kloudia/kloudia/backend/internal/domain"
	"github.com/kloudia/kloudia/backend/internal/kubevirt"
	storepkg "github.com/kloudia/kloudia/backend/internal/store"
)

var (
	errLoadBalancerProvision = &apiError{http.StatusBadGateway, "LOAD_BALANCER_PROVISION_FAILED", "failed to apply the load balancer to the cluster"}
	errLoadBalancerBusy      = &apiError{http.StatusServiceUnavailable, "NETWORK_BUSY", "the vpc is busy; try again"}
	errSubnetNotFound        = &apiError{http.StatusNotFound, "SUBNET_NOT_FOUND", "subnet was not found"}
)

// loadBalancerError translates a store error; action says what failed, for the log.
func loadBalancerError(action string, err error) *apiError {
	switch {
	case errors.Is(err, storepkg.ErrNotFound):
		return &apiError{http.StatusNotFound, "LOAD_BALANCER_NOT_FOUND", "load balancer was not found"}
	case errors.Is(err, storepkg.ErrInvalidLoadBalancerName), errors.Is(err, domain.ErrInvalidListeners):
		return &apiError{http.StatusBadRequest, "INVALID_LOAD_BALANCER_REQUEST", err.Error()}
	case errors.Is(err, storepkg.ErrLoadBalancerTarget):
		return &apiError{http.StatusBadRequest, "INVALID_LOAD_BALANCER_TARGET", err.Error()}
	case errors.Is(err, storepkg.ErrLoadBalancerNameTaken):
		return &apiError{http.StatusConflict, "LOAD_BALANCER_NAME_TAKEN", err.Error()}
	case errors.Is(err, kubevirt.ErrNoLoadBalancerAddress):
		return &apiError{http.StatusConflict, "SUBNET_FULL", err.Error()}
	default:
		log.Printf("%s: %v", action, err)
		return &apiError{http.StatusInternalServerError, "LOAD_BALANCER_FAILED", "the load balancer request failed"}
	}
}

// loadBalancerRoutes serves load balancers. Each change holds the lock of the VPC, as the cluster is given a
// whole load balancer and a subnet's whole list of reserved addresses.
type loadBalancerRoutes struct {
	deps        Dependencies
	store       Store
	provisioner NetworkProvisioner
	locks       *vpcLocks
	// applied holds what was last written to the cluster for each load balancer ID, as appliedForm gives it.
	// There is no entry while that is unknown, such as after a failure.
	applied *sync.Map
}

func (s loadBalancerRoutes) register(router chi.Router) {
	const lbs = "/api/v1/projects/{projectID}/load-balancers"
	router.Get(lbs, s.list)
	router.Post(lbs, s.create)
	router.Get(lbs+"/{loadBalancerID}", s.get)
	router.Put(lbs+"/{loadBalancerID}/listeners", s.replaceListeners)
	router.Delete(lbs+"/{loadBalancerID}", s.delete)
}

// appliedForm is everything about a load balancer in the cluster that can change.
func appliedForm(lb domain.LoadBalancer) string {
	form, _ := json.Marshal(lb.Listeners) // plain values only, which always marshal
	return string(form)
}

// vmAddresses returns the addresses of a project's running VMs by VM ID.
func (s loadBalancerRoutes) vmAddresses(ctx context.Context, projectID string) (map[string]string, error) {
	if s.deps.NetworkStatusReader == nil {
		return nil, nil
	}
	return s.deps.NetworkStatusReader.VirtualMachineIPs(ctx, projectID)
}

func setTargetAddresses(lb domain.LoadBalancer, addresses map[string]string) {
	for _, l := range lb.Listeners {
		for i := range l.Targets {
			l.Targets[i].PrivateIP = addresses[l.Targets[i].VMID]
		}
	}
}

// apply writes a load balancer, as just read from the database, to the cluster with its targets' current
// addresses. When those cannot be read it changes nothing: without them all targets would be cut off. The
// caller holds the lock of the VPC.
func (s loadBalancerRoutes) apply(ctx context.Context, lb domain.LoadBalancer) error {
	addresses, err := s.vmAddresses(ctx, lb.ProjectID)
	if err != nil {
		return err
	}
	setTargetAddresses(lb, addresses)
	subnet, ovnVPCName, err := s.place(ctx, lb)
	if err != nil {
		return err
	}
	s.applied.Delete(lb.ID)
	if err := s.provisioner.ApplyLoadBalancer(ctx, lb, subnet, ovnVPCName); err != nil {
		return err
	}
	s.applied.Store(lb.ID, appliedForm(lb))
	return nil
}

// place returns the subnet of a load balancer and the cluster name of its VPC.
func (s loadBalancerRoutes) place(ctx context.Context, lb domain.LoadBalancer) (domain.Subnet, string, error) {
	subnet, err := s.store.GetSubnet(ctx, lb.ProjectID, lb.SubnetID)
	if err != nil {
		return subnet, "", err
	}
	network, err := s.store.GetNetwork(ctx, lb.ProjectID, lb.NetworkID)
	return subnet, network.OVNVPCName, err
}

// remove deletes a load balancer from the cluster and then from the database, so what a failure leaves in the
// cluster still has a record to delete it by. The caller holds the lock of the VPC.
func (s loadBalancerRoutes) remove(ctx context.Context, lb domain.LoadBalancer) *apiError {
	subnet, ovnVPCName, err := s.place(ctx, lb)
	if err != nil {
		return loadBalancerError("read the subnet of "+lb.ID, errors.New(err.Error()))
	}
	s.applied.Delete(lb.ID)
	if err := s.provisioner.DeleteLoadBalancer(ctx, lb, subnet, ovnVPCName); err != nil {
		log.Printf("delete load balancer %s: %v", lb.ID, err)
		return &apiError{http.StatusBadGateway, errLoadBalancerProvision.code, "the cluster did not finish deleting the load balancer; try again"}
	}
	if err := s.store.DeleteLoadBalancer(ctx, lb.ProjectID, lb.ID); err != nil {
		return loadBalancerError("delete load balancer "+lb.ID, err)
	}
	return nil
}

// restoreListeners puts back the listeners of load balancers in the database, and then in the cluster as far as
// that works; the sync loop tries again later. It takes its own time, as the failed change may have used up
// its own. The caller holds the lock of the VPC.
func (s loadBalancerRoutes) restoreListeners(ctx context.Context, before ...domain.LoadBalancer) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	var restored []domain.LoadBalancer
	for _, old := range before {
		listeners := make([]domain.LoadBalancerListenerInput, len(old.Listeners))
		for i, l := range old.Listeners {
			listeners[i] = domain.LoadBalancerListenerInput{Port: l.Port, TargetPort: l.TargetPort, Algorithm: l.Algorithm, AllowedCIDRs: l.AllowedCIDRs}
			for _, t := range l.Targets {
				listeners[i].VMIDs = append(listeners[i].VMIDs, t.VMID)
			}
		}
		lb, err := s.store.ReplaceLoadBalancerListeners(ctx, old.ProjectID, old.ID, listeners)
		if err != nil {
			log.Printf("undo change to load balancer %s: %v", old.ID, err)
			continue
		}
		restored = append(restored, lb)
	}
	for _, lb := range restored {
		if err := s.apply(ctx, lb); err != nil {
			log.Printf("apply load balancer %s after undoing a change: %v", lb.ID, err)
		}
	}
}

// loadBalancerReads is how many load balancers' states are read at the same time.
const loadBalancerReads = 8

// addState fills in what the database does not know: the status, the targets' addresses and states, and
// whether their security groups let the load balancer in. What cannot be read is left out.
func (s loadBalancerRoutes) addState(ctx context.Context, projectID string, lbs []domain.LoadBalancer) {
	if len(lbs) == 0 {
		return
	}
	s.markBlocked(ctx, projectID, lbs)
	reader := s.deps.NetworkStatusReader
	if reader == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, statusReadTimeout)
	defer cancel()
	var addresses map[string]string
	var addressErr error
	states := make([]map[string]string, len(lbs))
	var wg sync.WaitGroup
	wg.Go(func() { addresses, addressErr = s.vmAddresses(ctx, projectID) })
	slots := make(chan struct{}, loadBalancerReads)
	for i := range lbs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ready, targets, err := reader.LoadBalancerState(ctx, lbs[i])
			if err != nil {
				log.Printf("read state of load balancer %s: %v", lbs[i].ID, err)
			}
			if ready {
				lbs[i].Status = "Ready"
			}
			states[i] = targets
		})
	}
	wg.Wait()
	if addressErr != nil {
		log.Printf("read VM addresses of %s: %v", projectID, addressErr)
	}
	for i, lb := range lbs {
		setTargetAddresses(lb, addresses)
		for _, l := range lb.Listeners {
			for j := range l.Targets {
				t := &l.Targets[j]
				state := states[i][strconv.Itoa(l.Port)+"/"+t.VMID]
				// The state may be from before the VM went off.
				if state != "" && (t.PrivateIP != "" || addressErr != nil) {
					t.Status = state
				}
			}
		}
	}
}

// markBlocked marks the targets whose security groups refuse the load balancer. It is only a warning, so when
// the groups cannot be read it logs that and leaves the rest unmarked.
func (s loadBalancerRoutes) markBlocked(ctx context.Context, projectID string, lbs []domain.LoadBalancer) {
	groups := map[string]domain.SecurityGroupDetail{}
	vmGroups := map[string][]domain.SecurityGroupDetail{}
	groupsOf := func(vmID string) ([]domain.SecurityGroupDetail, error) {
		if known, ok := vmGroups[vmID]; ok {
			return known, nil
		}
		refs, err := s.store.ListVirtualMachineSecurityGroups(ctx, projectID, vmID)
		if err != nil {
			return nil, err
		}
		var details []domain.SecurityGroupDetail
		for _, ref := range refs {
			group, ok := groups[ref.ID]
			if !ok {
				if group, err = s.store.GetSecurityGroup(ctx, projectID, ref.ID); err != nil {
					return nil, err
				}
				groups[ref.ID] = group
			}
			details = append(details, group)
		}
		vmGroups[vmID] = details
		return details, nil
	}
	for _, lb := range lbs {
		source, err := netip.ParseAddr(lb.PrivateIP)
		if err != nil {
			log.Printf("load balancer %s: %v", lb.ID, err)
			continue
		}
		for _, l := range lb.Listeners {
			for i := range l.Targets {
				attached, err := groupsOf(l.Targets[i].VMID)
				if err != nil {
					log.Printf("read security groups of VM %s: %v", l.Targets[i].VMID, err)
					return
				}
				l.Targets[i].BlockedBySecurityGroup = !domain.InboundAllowed(attached, source, l.TargetPort)
			}
		}
	}
}

// write answers with one load balancer and its state.
func (s loadBalancerRoutes) write(w http.ResponseWriter, r *http.Request, status int, lb domain.LoadBalancer) {
	lbs := []domain.LoadBalancer{lb}
	s.addState(r.Context(), lb.ProjectID, lbs)
	writeJSON(w, status, map[string]any{"data": lbs[0]})
}

func (s loadBalancerRoutes) list(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	lbs, err := s.store.ListLoadBalancers(r.Context(), projectID, r.URL.Query().Get("networkId"))
	if err != nil {
		loadBalancerError("list load balancers", err).write(w)
		return
	}
	s.addState(r.Context(), projectID, lbs)
	writeJSON(w, http.StatusOK, map[string]any{"data": lbs})
}

func (s loadBalancerRoutes) get(w http.ResponseWriter, r *http.Request) {
	lb, err := s.store.GetLoadBalancer(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "loadBalancerID"))
	if err != nil {
		loadBalancerError("read load balancer", err).write(w)
		return
	}
	s.write(w, r, http.StatusOK, lb)
}

type createLoadBalancerRequest struct {
	Name      string                             `json:"name"`
	SubnetID  string                             `json:"subnetId"`
	Listeners []domain.LoadBalancerListenerInput `json:"listeners"`
}

func (s loadBalancerRoutes) create(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutVPCNetworking(w, s.deps) {
		return
	}
	var request createLoadBalancerRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	if strings.TrimSpace(request.Name) == "" || request.SubnetID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_LOAD_BALANCER_REQUEST", "name and subnetId are required")
		return
	}
	if _, err := domain.NormalizeListeners(request.Listeners); err != nil {
		loadBalancerError("check listeners", err).write(w)
		return
	}
	lb, apiErr := s.createLocked(r, request)
	if apiErr != nil {
		apiErr.write(w)
		return
	}
	s.write(w, r, http.StatusCreated, lb)
}

// createLocked makes a load balancer under the lock of its VPC, which it releases before returning.
func (s loadBalancerRoutes) createLocked(r *http.Request, request createLoadBalancerRequest) (domain.LoadBalancer, *apiError) {
	none := domain.LoadBalancer{}
	projectID := chi.URLParam(r, "projectID")
	subnet, err := s.store.GetSubnet(r.Context(), projectID, request.SubnetID)
	if errors.Is(err, storepkg.ErrNotFound) {
		return none, errSubnetNotFound
	}
	if err != nil {
		return none, loadBalancerError("read subnet "+request.SubnetID, err)
	}
	unlock, err := s.locks.lock(r.Context(), subnet.NetworkID)
	if err != nil {
		return none, errLoadBalancerBusy
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	// Read again under the lock: the subnet may have been deleted, or made again with another range.
	subnet, err = s.store.GetSubnet(ctx, projectID, request.SubnetID)
	if errors.Is(err, storepkg.ErrNotFound) {
		return none, errSubnetNotFound
	}
	if err != nil {
		return none, loadBalancerError("read subnet "+request.SubnetID, err)
	}
	privateIP, apiErr := s.pickAddress(ctx, subnet)
	if apiErr != nil {
		return none, apiErr
	}
	lb, err := s.store.CreateLoadBalancer(ctx, projectID, subnet.ID, request.Name, privateIP, request.Listeners)
	if err != nil {
		return none, loadBalancerError("create load balancer", err)
	}
	if err := s.apply(ctx, lb); err != nil {
		log.Printf("apply new load balancer %s: %v", lb.ID, err)
		// The change may have used up its time.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
		defer cancel()
		if apiErr := s.remove(ctx, lb); apiErr != nil {
			log.Printf("roll back load balancer %s: %s", lb.ID, apiErr.message)
		}
		return none, errLoadBalancerProvision
	}
	return lb, nil
}

// pickAddress picks a free private IP. A load balancer whose pod is not up is known only to the database.
func (s loadBalancerRoutes) pickAddress(ctx context.Context, subnet domain.Subnet) (string, *apiError) {
	used := map[string]bool{}
	if s.deps.NetworkStatusReader != nil {
		inCluster, err := s.deps.NetworkStatusReader.SubnetAddresses(ctx, subnet)
		if err != nil {
			log.Printf("read addresses in use in subnet %s: %v", subnet.ID, err)
			return "", errLoadBalancerProvision
		}
		for ip := range inCluster {
			used[ip] = true
		}
	}
	saved, err := s.store.ListSubnetLoadBalancerIPs(ctx, subnet.ID)
	if err != nil {
		return "", loadBalancerError("list load balancer addresses of "+subnet.ID, err)
	}
	for _, ip := range saved {
		used[ip] = true
	}
	ip, err := kubevirt.PickLoadBalancerIP(subnet, used)
	if err != nil {
		return "", loadBalancerError("pick an address in "+subnet.ID, err)
	}
	return ip, nil
}

// lock takes the lock of the VPC of the request's load balancer and returns the load balancer as it is then.
func (s loadBalancerRoutes) lock(r *http.Request) (domain.LoadBalancer, func(), *apiError) {
	projectID, id := chi.URLParam(r, "projectID"), chi.URLParam(r, "loadBalancerID")
	lb, err := s.store.GetLoadBalancer(r.Context(), projectID, id)
	if err != nil {
		return lb, nil, loadBalancerError("read load balancer", err)
	}
	unlock, err := s.locks.lock(r.Context(), lb.NetworkID)
	if err != nil {
		return lb, nil, errLoadBalancerBusy
	}
	if lb, err = s.store.GetLoadBalancer(r.Context(), projectID, id); err != nil {
		unlock()
		return lb, nil, loadBalancerError("read load balancer", err)
	}
	return lb, unlock, nil
}

func (s loadBalancerRoutes) replaceListeners(w http.ResponseWriter, r *http.Request) {
	if refuseWithoutVPCNetworking(w, s.deps) {
		return
	}
	var request struct {
		Listeners []domain.LoadBalancerListenerInput `json:"listeners"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	lb, apiErr := s.replaceLocked(r, request.Listeners)
	if apiErr != nil {
		apiErr.write(w)
		return
	}
	s.write(w, r, http.StatusOK, lb)
}

// replaceLocked replaces listeners under the lock of the VPC, which it releases before returning.
func (s loadBalancerRoutes) replaceLocked(r *http.Request, listeners []domain.LoadBalancerListenerInput) (domain.LoadBalancer, *apiError) {
	before, unlock, apiErr := s.lock(r)
	if apiErr != nil {
		return before, apiErr
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	lb, err := s.store.ReplaceLoadBalancerListeners(ctx, before.ProjectID, before.ID, listeners)
	if err != nil {
		return lb, loadBalancerError("replace listeners of "+before.ID, err)
	}
	if err := s.apply(ctx, lb); err != nil {
		log.Printf("apply load balancer %s: %v", lb.ID, err)
		s.restoreListeners(ctx, before)
		return lb, errLoadBalancerProvision
	}
	return lb, nil
}

// delete detaches the floating IP first: once the address is free, the floating IP would lead to whatever
// gets it next. Every step can be repeated, so after a failure deleting again finishes the job.
func (s loadBalancerRoutes) delete(w http.ResponseWriter, r *http.Request) {
	lb, unlock, apiErr := s.lock(r)
	if apiErr != nil {
		apiErr.write(w)
		return
	}
	defer unlock()
	ctx, cancel := changeContext(r)
	defer cancel()
	if apiErr := detachFloatingIPOf(ctx, s.store, s.provisioner, lb.ProjectID, domain.FloatingIPTargetLoadBalancer, lb.ID); apiErr != nil {
		apiErr.write(w)
		return
	}
	if apiErr := s.remove(ctx, lb); apiErr != nil {
		apiErr.write(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// removeVM takes a VM that is about to be deleted out of the load balancers: its address may be given to
// another VM, which would then get their traffic. If that fails, everything is as before. Otherwise the caller
// runs restore when the VM stays after all. The caller holds the lock of the VPC throughout.
func (s loadBalancerRoutes) removeVM(ctx context.Context, vm domain.VirtualMachine) (restore func(), apiErr *apiError) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	before, err := s.store.ListLoadBalancersOfVM(ctx, vm.ProjectID, vm.ID)
	if err != nil {
		return nil, loadBalancerError("list load balancers of "+vm.ID, err)
	}
	if len(before) == 0 {
		return func() {}, nil
	}
	restore = func() { s.restoreListeners(ctx, before...) }
	if err := s.store.RemoveLoadBalancerTarget(ctx, vm.ProjectID, vm.ID); err != nil {
		return nil, loadBalancerError("remove "+vm.ID+" from load balancers", err)
	}
	for _, old := range before {
		lb, err := s.store.GetLoadBalancer(ctx, old.ProjectID, old.ID)
		if err == nil {
			err = s.apply(ctx, lb)
		}
		if err != nil {
			log.Printf("remove %s from load balancer %s: %v", vm.ID, old.ID, err)
			restore()
			return nil, errLoadBalancerProvision
		}
	}
	return restore, nil
}
