package kubevirt

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

func testVPCDNS() domain.VPCDNS {
	a := publicSubnet("a", "10.0.0.0/24", 0)
	a.Gateway = "10.0.0.1"
	return domain.VPCDNS{Network: domain.Network{ID: "platform-x", ProjectID: "platform", OVNVPCName: "kloudia-vpc-x"},
		Subnet: a, PrivateIP: "10.0.0.252", PublicSubnets: []domain.Subnet{a}}
}

func TestVPCDNSData(t *testing.T) {
	web, db := domain.DNSRecord{Name: "web", Address: "10.0.0.5"}, domain.DNSRecord{Name: "db", Address: "10.0.1.7"}
	data := VPCDNSData("198.18.0.53", []string{"1.1.1.1", "8.8.8.8"}, []domain.DNSRecord{web, db})
	if !reflect.DeepEqual(data, VPCDNSData("198.18.0.53", []string{"1.1.1.1", "8.8.8.8"}, []domain.DNSRecord{db, web})) {
		t.Error("the order of the records changes the data")
	}
	if want := "10.0.1.7 db.vpc.internal\n10.0.0.5 web.vpc.internal\n"; data["hosts"] != want {
		t.Errorf("hosts %q", data["hosts"])
	}
	if !strings.HasSuffix(data["zone"], "\ndb IN A 10.0.1.7\nweb IN A 10.0.0.5\n") {
		t.Errorf("zone\n%s", data["zone"])
	}
	if !strings.Contains(data["Corefile"], "forward . 1.1.1.1 8.8.8.8 {") {
		t.Errorf("Corefile\n%s", data["Corefile"])
	}
	other := VPCDNSData("198.18.0.53", nil, []domain.DNSRecord{web})
	soa := func(zone string) string { return strings.Split(zone, "\n")[2] }
	if soa(other["zone"]) == soa(data["zone"]) {
		t.Error("the serial stays when the records change")
	}
	if !strings.Contains(other["Corefile"], "forward . /etc/resolv.conf {") {
		t.Errorf("Corefile\n%s", other["Corefile"])
	}
}

func TestVPCDNSInCluster(t *testing.T) {
	ctx := context.Background()
	applier := &recordingApplier{}
	p := NewNetworkProvisioner("kloudia-vms", "external", applier)
	p.UseNodeEgress("image", nil, nil)
	d := testVPCDNS()
	saved := d.PrivateIP
	p.UseLoadBalancers("haproxy", func(context.Context, string) ([]string, error) {
		return []string{"10.0.0.9", saved}, nil
	})
	p.UseVPCDNSLookup(func(_ context.Context, vpc string) (string, error) {
		if vpc != "kloudia-vpc-x" {
			t.Errorf("looked up %s", vpc)
		}
		return saved, nil
	})
	if err := p.ApplyVPCDNS(ctx, d, nil); err == nil {
		t.Error("applied without an image")
	}
	p.UseVPCDNS("coredns", "tools", "198.18.0.53", nil)
	if err := p.ApplyVPCDNS(ctx, d, []domain.DNSRecord{{Name: "web", Address: "10.0.0.5"}}); err != nil {
		t.Fatal(err)
	}
	if got := names(applier.resources); !slices.Contains(got, "ConfigMap/kloudia-vpc-x-dns") || !slices.Contains(got, "Deployment/kloudia-vpc-x-dns") {
		t.Errorf("applied %v", got)
	}
	if len(applier.patchedPods) != 1 || applier.patchedPods[0].selector != "kloudia.io/dns-network-id=platform-x" {
		t.Errorf("announced to %v", applier.patchedPods)
	}
	vpcRoutes := func() map[string]any { return routes(t, applier.patchedResources[len(applier.patchedResources)-1]) }
	dnsRoute := []any{"10.0.0.252", vpcDNSPolicyPriority}
	if got := vpcRoutes(); !reflect.DeepEqual(got["ip4.dst == 198.18.0.53"], dnsRoute) || len(got) != 2 {
		t.Errorf("routes %v", got)
	}
	// Other writers of the routes keep it, also in a VPC without a public subnet.
	if err := p.patchEgressRoutes(ctx, "kloudia-vpc-x", nil); err != nil {
		t.Fatal(err)
	}
	if got := vpcRoutes(); !reflect.DeepEqual(got, map[string]any{"ip4.dst == 198.18.0.53": dnsRoute}) {
		t.Errorf("routes without a public subnet %v", got)
	}

	applier.calls = nil
	if err := p.DeleteVPCDNS(ctx, d); err != nil {
		t.Fatal(err)
	}
	if want := []string{"delete and wait Deployment/kloudia-vpc-x-dns", "delete ConfigMap/kloudia-vpc-x-dns"}; !slices.Equal(applier.calls, want) {
		t.Errorf("delete: %v", applier.calls)
	}
	if err := p.ReleaseVPCDNS(ctx, d); err != nil {
		t.Fatal(err)
	}
	for _, r := range applier.patchedResources[len(applier.patchedResources)-2:] {
		if kindOf(r) == "Vpc" && len(routes(t, r)) != 1 {
			t.Errorf("released routes %v", routes(t, r))
		}
		if kindOf(r) == "Subnet" && strings.Contains(fmt.Sprint(r["spec"]), d.PrivateIP) {
			t.Errorf("address still reserved: %v", r["spec"])
		}
	}
}

func TestSetVirtualMachineDNS(t *testing.T) {
	ctx := context.Background()
	applier := &recordingApplier{vm: testVMSpec()}
	p := NewProvisioner("kloudia-vms", "sc", applier)
	p.SetVPCDNSAddress("198.18.0.53")
	vm := domain.VirtualMachine{ID: "platform-web-01"}
	dns := func() (any, any) {
		spec := applier.vm["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		return spec["dnsPolicy"], spec["dnsConfig"]
	}
	if err := p.SetVirtualMachineDNS(ctx, vm, true); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"nameservers": []any{"198.18.0.53"}, "searches": []any{"vpc.internal"}}
	if policy, config := dns(); policy != "None" || !reflect.DeepEqual(config, want) {
		t.Errorf("on: %v %v", policy, config)
	}
	// Without outside servers the VM is as if never changed.
	if err := p.SetVirtualMachineDNS(ctx, vm, false); err != nil {
		t.Fatal(err)
	}
	if policy, config := dns(); policy != nil || config != nil {
		t.Errorf("off: %v %v", policy, config)
	}
	p.SetSubnetDNSServers([]string{"1.1.1.1"})
	if err := p.SetVirtualMachineDNS(ctx, vm, false); err != nil {
		t.Fatal(err)
	}
	if _, config := dns(); !reflect.DeepEqual(config, map[string]any{"nameservers": []any{"1.1.1.1"}}) {
		t.Errorf("off with servers: %v", config)
	}
}

// Records reach a running server; anything else it reads only when it starts.
func TestVPCDNSRestartsForCorefileOnly(t *testing.T) {
	template := func(upstream string, records ...domain.DNSRecord) any {
		p := NewNetworkProvisioner("kloudia-vms", "external", &recordingApplier{})
		p.UseVPCDNS("coredns", "tools", "198.18.0.53", []string{upstream})
		if err := p.ApplyVPCDNS(context.Background(), testVPCDNS(), records); err != nil {
			t.Fatal(err)
		}
		for _, r := range p.applier.(*recordingApplier).resources {
			if kindOf(r) == "Deployment" {
				return r["spec"].(map[string]any)["template"]
			}
		}
		t.Fatal("no deployment")
		return nil
	}
	before := template("1.1.1.1")
	if !reflect.DeepEqual(before, template("1.1.1.1", domain.DNSRecord{Name: "web", Address: "10.0.0.5"})) {
		t.Error("a record restarts the server")
	}
	if reflect.DeepEqual(before, template("8.8.8.8")) {
		t.Error("another upstream server does not")
	}
}
