package domain

import (
	"net/netip"
	"time"
)

// FloatingIPTargetVM is the target type of a floating IP attached to a virtual machine.
const FloatingIPTargetVM = "vm"

// FloatingIP is an external address of a project, attached 1:1 to a target in a VPC or to nothing.
type FloatingIP struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Address   string    `json:"address"`
	Status    string    `json:"status"` // Available (attached to nothing), Provisioning or Ready
	CreatedAt time.Time `json:"createdAt"`
	// Target is nil when the address is attached to nothing.
	Target *FloatingIPTarget `json:"target"`
}

type FloatingIPTarget struct {
	Type        string `json:"type"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	NetworkID   string `json:"networkId"`
	NetworkName string `json:"networkName"`
	PrivateIP   string `json:"privateIp"`
	// OVNName names this attachment's EIP and rule in the cluster. It comes from the address: kube-ovn reserves
	// an address for an EIP's name and may never let go of it, so another name could not use it again.
	OVNName string `json:"-"`
}

// FloatingIPRef names the floating IP attached to a target.
type FloatingIPRef struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

// FloatingIPNetwork is a VPC with its public subnets and attached floating IPs: all the cluster needs to
// route them.
type FloatingIPNetwork struct {
	Network       Network
	PublicSubnets []Subnet
	FloatingIPs   []FloatingIP
}

// IPRange is an inclusive range of IPv4 addresses.
type IPRange struct {
	First netip.Addr
	Last  netip.Addr
}
