package domain

import (
	"regexp"
	"strings"
)

// VPCDomain is the domain of a VPC's internal names. ICANN keeps .internal for private use, so it never becomes
// a public name.
const VPCDomain = "vpc.internal"

// VPCDNS is a VPC's DNS server: where its pod is, and whom it knows.
type VPCDNS struct {
	Network Network
	// Subnet is where the server's pod is, and PrivateIP its address there. Guests do not use that address but
	// one that is the same in every VPC, so the pod can move to another subnet.
	Subnet        Subnet
	PrivateIP     string
	PublicSubnets []Subnet
	// VMs are the VPC's VMs, running or not. Only their ID and Name are set.
	VMs []VirtualMachine
}

// DNSRecord gives a name in VPCDomain, without the domain, its address.
type DNSRecord struct {
	Name    string
	Address string
}

var notInDNSLabel = regexp.MustCompile(`[^a-z0-9-]+`)

// DNSLabels returns the name each VM gets in its VPC's DNS, by VM ID. A VM is left out when its name cannot be
// made into one, or when another VM has a better claim to it: one that is called just that, or else the one
// with the lower ID.
func DNSLabels(vms []VirtualMachine) map[string]string {
	holder := map[string]VirtualMachine{}
	for _, vm := range vms {
		label := dnsLabel(vm.Name)
		if label == "" {
			continue
		}
		other, taken := holder[label]
		exact, otherExact := vm.Name == label, other.Name == label
		if !taken || exact && !otherExact || exact == otherExact && vm.ID < other.ID {
			holder[label] = vm
		}
	}
	labels := make(map[string]string, len(holder))
	for label, vm := range holder {
		labels[vm.ID] = label
	}
	return labels
}

func dnsLabel(name string) string {
	label := strings.Trim(notInDNSLabel.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-"), "-")
	if len(label) > 63 {
		return ""
	}
	return label
}
