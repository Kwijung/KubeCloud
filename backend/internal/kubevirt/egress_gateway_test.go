package kubevirt

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func nodeEgressProvisioner(applier Applier) *NetworkProvisioner {
	p := NewNetworkProvisioner("kloudia-vms", "ovn-vpc-external-network", applier)
	p.UseNodeEgress("gw:1", []string{"10.96.0.0/12", "169.254.0.0/16"}, []string{"10.0.0.2"})
	return p
}

func gatewayEnv(t *testing.T, deployment map[string]any) map[string]string {
	t.Helper()
	tmpl := deployment["spec"].(map[string]any)["template"].(map[string]any)
	container := tmpl["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	out := map[string]string{"image": container["image"].(string)}
	for _, e := range container["env"].([]any) {
		m := e.(map[string]any)
		out[m["name"].(string)] = m["value"].(string)
	}
	for k, v := range tmpl["metadata"].(map[string]any)["annotations"].(map[string]any) {
		out[k] = v.(string)
	}
	return out
}

func TestNodeEgressCreatePublicSubnetAppliesGatewayThenRoutes(t *testing.T) {
	applier := &recordingApplier{}
	p := nodeEgressProvisioner(applier)
	a := publicSubnet("a", "10.0.0.0/24", 0)
	b := publicSubnet("b", "10.0.2.0/24", 1)

	if err := p.CreateSubnet(context.Background(), "kloudia-vpc-x", b, []domain.Subnet{a, b}); err != nil {
		t.Fatalf("CreateSubnet: %v", err)
	}

	// No kube-ovn NAT gateway, EIP or SNAT rule: only the subnet, its NAD and the gateway Deployment.
	assertKinds(t, "applied", applier.resources, []string{"Subnet", "NetworkAttachmentDefinition", "Deployment"})
	gw := applier.resources[2]
	if name := gw["metadata"].(map[string]any)["name"]; name != "kloudia-vpc-x-egress" {
		t.Fatalf("gateway name = %v", name)
	}
	env := gatewayEnv(t, gw)
	// The gateway sits on the anchor (the oldest public subnet), at its last usable address.
	want := map[string]string{
		"image":                       "gw:1",
		"LAN_IP":                      "10.0.0.254",
		"LAN_GATEWAY":                 "10.0.0.1",
		"PUBLIC_CIDRS":                "10.0.0.0/24 10.0.2.0/24",
		"ROUTED_CIDRS":                "10.0.2.0/24",
		"BLOCKED_CIDRS":               "10.96.0.0/12 169.254.0.0/16",
		"DNS_SERVERS":                 "10.0.0.2",
		"k8s.v1.cni.cncf.io/networks": "kloudia-vms/kloudia-net-a",
		"kloudia-net-a.kloudia-vms.ovn.kubernetes.io/ip_address":  "10.0.0.254",
		"kloudia-net-a.kloudia-vms.ovn.kubernetes.io/mac_address": egressGatewayMAC("kloudia-vpc-x"),
	}
	for k, v := range want {
		if env[k] != v {
			t.Fatalf("%s = %q, want %q", k, env[k], v)
		}
	}
	if got := routesOf(t, applier.patchedResources[0]); len(got) != 2 || got[0] != "10.0.0.0/24->10.0.0.254" || got[1] != "10.0.2.0/24->10.0.0.254" {
		t.Fatalf("routes = %v", got)
	}
}

func TestNodeEgressPrivateSubnetHasNoGateway(t *testing.T) {
	applier := &recordingApplier{}
	p := nodeEgressProvisioner(applier)
	s := domain.Subnet{OVNSubnetName: "kloudia-subnet-p", NADName: "kloudia-net-p", CIDR: "10.0.3.0/24", Type: "private"}

	if err := p.CreateSubnet(context.Background(), "kloudia-vpc-x", s, nil); err != nil {
		t.Fatalf("CreateSubnet: %v", err)
	}
	assertKinds(t, "applied", applier.resources, []string{"Subnet", "NetworkAttachmentDefinition"})
	if len(applier.patchedResources) != 0 {
		t.Fatalf("private subnet must not touch VPC routes")
	}
}

func TestNodeEgressDeletePublicSubnetUpdatesGateway(t *testing.T) {
	applier := &recordingApplier{}
	p := nodeEgressProvisioner(applier)
	a := publicSubnet("a", "10.0.0.0/24", 0)
	b := publicSubnet("b", "10.0.2.0/24", 1)

	// Deleting the anchor moves the gateway to the next public subnet.
	if err := p.DeleteSubnet(context.Background(), "kloudia-vpc-x", a, []domain.Subnet{b}); err != nil {
		t.Fatalf("DeleteSubnet: %v", err)
	}
	assertKinds(t, "applied", applier.resources, []string{"Deployment"})
	env := gatewayEnv(t, applier.resources[0])
	if env["LAN_IP"] != "10.0.2.254" || env["PUBLIC_CIDRS"] != "10.0.2.0/24" || env["ROUTED_CIDRS"] != "" {
		t.Fatalf("gateway env = %v", env)
	}
	assertKinds(t, "deleted", applier.deletedResources, []string{"NetworkAttachmentDefinition", "Subnet"})
	if got := routesOf(t, applier.patchedResources[0]); len(got) != 1 || got[0] != "10.0.2.0/24->10.0.2.254" {
		t.Fatalf("routes = %v", got)
	}
}

func TestNodeEgressDeleteLastPublicSubnetRemovesGateway(t *testing.T) {
	applier := &recordingApplier{}
	p := nodeEgressProvisioner(applier)

	if err := p.DeleteSubnet(context.Background(), "kloudia-vpc-x", publicSubnet("a", "10.0.0.0/24", 0), nil); err != nil {
		t.Fatalf("DeleteSubnet: %v", err)
	}
	assertKinds(t, "deleted", applier.deletedResources, []string{"Deployment", "NetworkAttachmentDefinition", "Subnet"})
	if got := routesOf(t, applier.patchedResources[0]); got != nil {
		t.Fatalf("expected routes cleared, got %v", got)
	}
}

func TestNodeEgressDeleteNetworkRemovesGatewayThenVpc(t *testing.T) {
	applier := &recordingApplier{}
	p := nodeEgressProvisioner(applier)

	if err := p.DeleteNetwork(context.Background(), domain.Network{OVNVPCName: "kloudia-vpc-x"}); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
	assertKinds(t, "deleted", applier.deletedResources, []string{"Deployment", "VpcNatGateway", "Vpc"})
	if ns := applier.deletedResources[0]["metadata"].(map[string]any)["namespace"]; ns != "kloudia-vms" {
		t.Fatalf("gateway namespace = %v", ns)
	}
}

func TestEgressGatewayMACIsStableAndLocal(t *testing.T) {
	a, b := egressGatewayMAC("kloudia-vpc-x"), egressGatewayMAC("kloudia-vpc-x")
	if a != b || a[:3] != "02:" || len(a) != 17 {
		t.Fatalf("mac = %q, %q", a, b)
	}
	if egressGatewayMAC("kloudia-vpc-y") == a {
		t.Fatal("different VPCs should get different MACs")
	}
}

func TestPublicSubnetExcludesGatewayAddress(t *testing.T) {
	public := BuildSubnetResource("kloudia-vms", "kloudia-vpc-x", publicSubnet("a", "10.0.0.0/24", 0))
	excluded := public["spec"].(map[string]any)["excludeIps"]
	if ips, ok := excluded.([]any); !ok || len(ips) != 2 || ips[0] != "10.0.0.254" || ips[1] != "10.0.0.253" {
		t.Fatalf("public excludeIps = %#v", excluded)
	}
	private := publicSubnet("b", "10.0.1.0/24", 0)
	private.Type = "private"
	if _, ok := BuildSubnetResource("kloudia-vms", "kloudia-vpc-x", private)["spec"].(map[string]any)["excludeIps"]; ok {
		t.Fatal("private subnets need no excluded address")
	}
}

// A VPC whose kube-ovn Vpc is already gone (created while networking was off, or removed by hand) must still
// let its public subnets be deleted: there are no routes left to clear.
func TestDeletePublicSubnetToleratesMissingVpc(t *testing.T) {
	gone := apierrors.NewNotFound(schema.GroupResource{Group: "kubeovn.io", Resource: "vpcs"}, "kloudia-vpc-x")
	for name, p := range map[string]func(Applier) *NetworkProvisioner{
		"node": nodeEgressProvisioner,
		"eip": func(a Applier) *NetworkProvisioner {
			return NewNetworkProvisioner("kloudia-vms", "ovn-vpc-external-network", a)
		},
	} {
		t.Run(name, func(t *testing.T) {
			applier := &recordingApplier{patchErr: gone}
			if err := p(applier).DeleteSubnet(context.Background(), "kloudia-vpc-x", publicSubnet("a", "10.0.0.0/24", 0), nil); err != nil {
				t.Fatalf("DeleteSubnet: %v", err)
			}
			kinds := applier.deletedResources[len(applier.deletedResources)-2:]
			assertKinds(t, "deleted", kinds, []string{"NetworkAttachmentDefinition", "Subnet"})
		})
	}
}

func TestDeletePublicSubnetReportsOtherPatchErrors(t *testing.T) {
	applier := &recordingApplier{patchErr: errors.New("boom")}
	if err := nodeEgressProvisioner(applier).DeleteSubnet(context.Background(), "kloudia-vpc-x", publicSubnet("a", "10.0.0.0/24", 0), nil); err == nil {
		t.Fatal("expected the patch error")
	}
}

func TestDeletePublicSubnetOfMissingVpcAppliesNoGateway(t *testing.T) {
	gone := apierrors.NewNotFound(schema.GroupResource{Group: "kubeovn.io", Resource: "vpcs"}, "kloudia-vpc-x")
	applier := &recordingApplier{patchErr: gone}
	remaining := []domain.Subnet{publicSubnet("a", "10.0.0.0/24", 0)}
	if err := nodeEgressProvisioner(applier).DeleteSubnet(context.Background(), "kloudia-vpc-x", publicSubnet("b", "10.0.1.0/24", 1), remaining); err != nil {
		t.Fatalf("DeleteSubnet: %v", err)
	}
	if len(applier.resources) != 0 {
		t.Fatalf("applied %d resources for a missing vpc", len(applier.resources))
	}
	assertKinds(t, "deleted", applier.deletedResources, []string{"NetworkAttachmentDefinition", "Subnet"})
}
