package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/netip"

	"github.com/kloudia/kloudia/backend/internal/domain"
	"github.com/kloudia/kloudia/backend/internal/kubevirt"
)

var errPrivateIPInUse = &apiError{http.StatusConflict, "PRIVATE_IP_IN_USE", "the private ip is already in use"}

// checkPrivateIP says what keeps a new VM from having the address the user chose. The caller holds the lock of
// the subnet's VPC.
func checkPrivateIP(ctx context.Context, deps Dependencies, store Store, subnet domain.Subnet, ip string) *apiError {
	addr, err := netip.ParseAddr(ip)
	// String, as the address is compared and stored as text.
	if err != nil || addr.String() != ip || !kubevirt.CanBeVMAddress(subnet, addr) {
		return &apiError{http.StatusBadRequest, "INVALID_PRIVATE_IP", "privateIp must be an address of the subnet that is not its gateway's or reserved"}
	}
	used, err := usedAddresses(ctx, deps, store, subnet)
	if errors.Is(err, errSubnetAddresses) {
		log.Print(err)
		return &apiError{http.StatusBadGateway, "VM_PROVISION_FAILED", "failed to read the addresses in use"}
	}
	if err != nil {
		log.Printf("read reserved addresses of subnet %s: %v", subnet.ID, err)
		return &apiError{http.StatusInternalServerError, "VM_CREATE_FAILED", "failed to create virtual machine"}
	}
	if used[ip] {
		return errPrivateIPInUse
	}
	return nil
}

// chosenAddressRelease looks up the address the user chose for a VM and returns what gives it back once the VM's
// record, which has it, is deleted. A failure is only logged: it costs the subnet one address until something
// else writes the subnet's reserved ones.
func chosenAddressRelease(ctx context.Context, store Store, provisioner NetworkProvisioner, vm domain.VirtualMachine) func() {
	if vm.SubnetID == "" {
		return func() {}
	}
	ip, err := store.GetChosenPrivateIP(ctx, vm.ID)
	if err == nil && ip == "" {
		return func() {}
	}
	var subnet domain.Subnet
	if err == nil {
		subnet, err = store.GetSubnet(ctx, vm.ProjectID, vm.SubnetID)
	}
	return func() {
		if err == nil {
			err = provisioner.ReleaseAddress(ctx, subnet, ip)
		}
		if err != nil {
			log.Printf("give back the private ip of vm %s: %v", vm.ID, err)
		}
	}
}
