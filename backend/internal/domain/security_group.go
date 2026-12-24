package domain

import "time"

// SecurityGroup is a set of allow rules for VMs on the subnets of one VPC. It stays in that VPC: rules that
// name a group match its VMs by IP address, and addresses repeat across VPCs.
type SecurityGroup struct {
	ID                string    `json:"id"`
	ProjectID         string    `json:"projectId"`
	NetworkID         string    `json:"networkId"`
	NetworkName       string    `json:"networkName"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	IsDefault         bool      `json:"isDefault"`
	OVNName           string    `json:"-"`
	InboundRuleCount  int       `json:"inboundRuleCount"`
	OutboundRuleCount int       `json:"outboundRuleCount"`
	VMCount           int       `json:"vmCount"`
	ContainerCount    int       `json:"containerCount"`
	CreatedAt         time.Time `json:"createdAt"`
	// OfLoadBalancer is set for the group Fjord Cloud makes for a load balancer.
	OfLoadBalancer bool `json:"-"`
}

// SecurityGroupDetail is a group with its rules, all that is needed to write it to the cluster.
type SecurityGroupDetail struct {
	SecurityGroup
	Rules []SecurityGroupRule `json:"rules"`
}

// SecurityGroupRule allows traffic in one direction. Its peer is either a CIDR or a group in the same VPC.
type SecurityGroupRule struct {
	ID        string `json:"id"`
	Direction string `json:"direction"` // inbound | outbound
	Protocol  string `json:"protocol"`  // tcp | udp | icmp | all
	// PortMin and PortMax are set for tcp and udp only.
	PortMin         *int    `json:"portMin"`
	PortMax         *int    `json:"portMax"`
	RemoteCIDR      *string `json:"remoteCidr"`
	RemoteGroupID   *string `json:"remoteGroupId"`
	RemoteGroupName *string `json:"remoteGroupName"`
	// RemoteGroupOVNName is the peer group's name in the cluster.
	RemoteGroupOVNName string    `json:"-"`
	Description        string    `json:"description"`
	CreatedAt          time.Time `json:"createdAt"`
}

type SecurityGroupRuleInput struct {
	Direction     string  `json:"direction"`
	Protocol      string  `json:"protocol"`
	PortMin       *int    `json:"portMin"`
	PortMax       *int    `json:"portMax"`
	RemoteCIDR    *string `json:"remoteCidr"`
	RemoteGroupID *string `json:"remoteGroupId"`
	Description   string  `json:"description"`
}

// SecurityGroupRef names a group attached to a VM.
type SecurityGroupRef struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	OVNName string `json:"-"`
}

// SecurityGroupVM is a VM or container a group is attached to.
type SecurityGroupVM struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	SubnetID   string `json:"subnetId"`
	SubnetName string `json:"subnetName"`
	// PrivateIP is empty while the VM is off or its address cannot be read.
	PrivateIP      string             `json:"privateIp"`
	SecurityGroups []SecurityGroupRef `json:"securityGroups"`
}
