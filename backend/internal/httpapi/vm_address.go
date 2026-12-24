package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/netip"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	"github.com/vldskj/fjord-cloud/backend/internal/kubevirt"
)

var errPrivateIPInUse = &apiError{http.StatusConflict, "PRIVATE_IP_IN_USE", "the private ip is already in use"}

// reservePrivateIP reserves the address the user chose for a new VM, or says why the VM cannot have it. The caller
// holds the lock of the subnet's VPC.
func reservePrivateIP(ctx context.Context, deps Dependencies, store Store, provisioner NetworkProvisioner, subnet domain.Subnet, ip string) *apiError {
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
	if err := provisioner.ReserveAddress(ctx, subnet, ip); err != nil {
		releasePrivateIP(ctx, provisioner, subnet, ip)
		if errors.Is(err, kubevirt.ErrAddressInUse) {
			return errPrivateIPInUse
		}
		log.Printf("reserve %s in subnet %s: %v", ip, subnet.ID, err)
		return &apiError{http.StatusBadGateway, "VM_PROVISION_FAILED", "failed to reserve the private ip"}
	}
	return nil
}

// releasePrivateIP gives an address back, also when the client has gone. A failure is only logged: the subnet's
// next VMs then do not get the address by themselves, but it can still be chosen.
func releasePrivateIP(ctx context.Context, provisioner NetworkProvisioner, subnet domain.Subnet, ip string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if err := provisioner.ReleaseAddress(ctx, subnet, ip); err != nil {
		log.Printf("give back %s in subnet %s: %v", ip, subnet.ID, err)
	}
}

// chosenAddressRelease looks up the address the user chose for a VM and returns what gives it back once the VM's
// record, which has it, is deleted.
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
	if err != nil {
		log.Printf("read the private ip of vm %s: %v", vm.ID, err)
		return func() {}
	}
	return func() { releasePrivateIP(ctx, provisioner, subnet, ip) }
}
