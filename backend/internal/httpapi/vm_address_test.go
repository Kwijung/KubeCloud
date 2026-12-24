package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
)

func (s *fakeCatalogStore) GetChosenPrivateIP(_ context.Context, vmID string) (string, error) {
	return s.chosenIPs[vmID], nil
}

func (p *recordingNetworkProvisioner) ReserveAddress(_ context.Context, subnet domain.Subnet, ip string) error {
	p.addressCalls = append(p.addressCalls, "reserve "+subnet.ID+" "+ip)
	return p.reserveErr
}

func (p *recordingNetworkProvisioner) ReleaseAddress(_ context.Context, subnet domain.Subnet, ip string) error {
	p.addressCalls = append(p.addressCalls, "release "+subnet.ID+" "+ip)
	return nil
}

func TestCreateVirtualMachineWithPrivateIP(t *testing.T) {
	f := newDNSFixture("a")
	f.sync.round(context.Background()) // the DNS server takes 10.0.0.252
	subnet := f.store.subnets[0]
	for ip, want := range map[string]struct {
		status int
		code   string
	}{
		"10.0.0.7":   {http.StatusCreated, ""},
		"10.0.0.1":   {http.StatusBadRequest, "INVALID_PRIVATE_IP"}, // the gateway
		"10.0.0.0":   {http.StatusBadRequest, "INVALID_PRIVATE_IP"},
		"10.0.0.255": {http.StatusBadRequest, "INVALID_PRIVATE_IP"},
		"10.0.1.7":   {http.StatusBadRequest, "INVALID_PRIVATE_IP"},
		"10.0.0":     {http.StatusBadRequest, "INVALID_PRIVATE_IP"},
		"::a00:7":    {http.StatusBadRequest, "INVALID_PRIVATE_IP"},
		"10.0.0.252": {http.StatusConflict, "PRIVATE_IP_IN_USE"},
		"10.0.0.66":  {http.StatusConflict, "PRIVATE_IP_IN_USE"}, // the store knows of another VM
	} {
		f.store.createdPlan = domain.VirtualMachineProvisioningPlan{
			VirtualMachine: domain.VirtualMachine{ID: "platform-web", ProjectID: "platform"}, Subnet: &subnet, PrivateIP: ip}
		f.np.addressCalls, f.vms.plans, f.store.createInputs = nil, nil, nil
		rec := f.do("POST", "/vms", `{"name":"web","imageId":"i","machineTypeId":"small","subnetId":"a","privateIp":" `+ip+` "}`)
		if rec.Code != want.status || !strings.Contains(rec.Body.String(), want.code) {
			t.Errorf("%s: %d %s", ip, rec.Code, rec.Body)
		}
		if created := want.status == http.StatusCreated; created {
			if !slices.Equal(f.np.addressCalls, []string{"reserve a " + ip}) || len(f.vms.plans) != 1 || f.store.createInputs[0].PrivateIP != ip {
				t.Errorf("%s: calls %v, plans %v", ip, f.np.addressCalls, f.vms.plans)
			}
		} else if len(f.vms.plans) != 0 || ip != "10.0.0.66" && len(f.np.addressCalls) != 0 || slices.Contains(f.np.addressCalls, "release a "+ip) {
			t.Errorf("%s: refused, calls %v, plans %v", ip, f.np.addressCalls, f.vms.plans)
		}
	}
	if rec := f.do("POST", "/vms", `{"name":"web","imageId":"i","machineTypeId":"small","privateIp":"10.0.0.7"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("without a subnet: %d", rec.Code)
	}
}

// Whatever stops the VM, its address and volumes do not stay behind.
func TestFailedCreateReleasesPrivateIP(t *testing.T) {
	for _, c := range []struct {
		name       string
		reserveErr error
		vm         string
		status     int
	}{
		{"given to a pod meanwhile", kubevirt.ErrAddressInUse, "web", http.StatusConflict},
		{"cluster away", errors.New("no"), "web", http.StatusBadGateway},
		{"name taken", nil, "taken", http.StatusConflict},
	} {
		f := newDNSFixture("a")
		f.np.reserveErr = c.reserveErr
		rec := f.do("POST", "/vms", `{"name":"`+c.vm+`","imageId":"i","machineTypeId":"small","subnetId":"a","privateIp":"10.0.0.7","volumes":[{"name":"d","sizeGiB":1}]}`)
		if rec.Code != c.status || len(f.vms.plans) != 0 || len(f.store.volumes) != 0 ||
			!slices.Equal(f.np.addressCalls, []string{"reserve a 10.0.0.7", "release a 10.0.0.7"}) {
			t.Errorf("%s: %d %s, calls %v, volumes %v", c.name, rec.Code, rec.Body, f.np.addressCalls, f.store.volumes)
		}
	}
}

func TestDeleteVirtualMachineReleasesItsPrivateIP(t *testing.T) {
	f := newDNSFixture("a")
	f.store.vms = []domain.VirtualMachine{
		{ID: "platform-web", ProjectID: "platform", Name: "web", SubnetID: "a"},
		{ID: "platform-any", ProjectID: "platform", Name: "any", SubnetID: "a"},
	}
	f.store.chosenIPs = map[string]string{"platform-web": "10.0.0.7"}
	for _, id := range []string{"platform-any", "platform-web"} {
		if rec := f.do("DELETE", "/vms/"+id, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body)
		}
	}
	if !slices.Equal(f.np.addressCalls, []string{"release a 10.0.0.7"}) {
		t.Errorf("calls %v", f.np.addressCalls)
	}
}
