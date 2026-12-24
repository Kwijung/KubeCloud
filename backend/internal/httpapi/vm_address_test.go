package httpapi

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func (s *fakeCatalogStore) GetChosenPrivateIP(_ context.Context, vmID string) (string, error) {
	return s.chosenIPs[vmID], nil
}

func (p *recordingNetworkProvisioner) ReserveAddress(_ context.Context, subnet domain.Subnet, ip string) error {
	p.addressCalls = append(p.addressCalls, "reserve "+subnet.ID+" "+ip)
	return nil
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
		} else if len(f.np.addressCalls)+len(f.vms.plans) != 0 {
			t.Errorf("%s: refused but written: %v", ip, f.np.addressCalls)
		}
	}
	if rec := f.do("POST", "/vms", `{"name":"web","imageId":"i","machineTypeId":"small","privateIp":"10.0.0.7"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("without a subnet: %d", rec.Code)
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
