package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

func TestNormalizeListeners(t *testing.T) {
	ok := func() LoadBalancerListenerInput {
		return LoadBalancerListenerInput{Port: 80, TargetPort: 8080}
	}
	got, err := NormalizeListeners([]LoadBalancerListenerInput{
		{Port: 80, TargetPort: 8080, AllowedCIDRs: []string{"10.0.0.7/24", "10.0.0.0/24", " 192.168.1.5 "}, VMIDs: []string{"a", "b", "a"}},
		{Port: 443, TargetPort: 8443, Algorithm: AlgorithmSourceIP},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Algorithm != AlgorithmRoundRobin || got[1].Algorithm != AlgorithmSourceIP {
		t.Errorf("algorithms: %q %q", got[0].Algorithm, got[1].Algorithm)
	}
	if strings.Join(got[0].AllowedCIDRs, ",") != "10.0.0.0/24,192.168.1.5/32" || strings.Join(got[1].AllowedCIDRs, ",") != "0.0.0.0/0" {
		t.Errorf("cidrs: %v %v", got[0].AllowedCIDRs, got[1].AllowedCIDRs)
	}
	if strings.Join(got[0].VMIDs, ",") != "a,b" || got[1].VMIDs == nil || len(got[1].VMIDs) != 0 {
		t.Errorf("vm ids: %v %v", got[0].VMIDs, got[1].VMIDs)
	}

	many := func(n int) []LoadBalancerListenerInput {
		var l []LoadBalancerListenerInput
		for i := 0; i < n; i++ {
			l = append(l, LoadBalancerListenerInput{Port: 1000 + i, TargetPort: 80})
		}
		return l
	}
	vms := make([]string, 51)
	for i := range vms {
		vms[i] = string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	with := func(f func(*LoadBalancerListenerInput)) []LoadBalancerListenerInput {
		in := ok()
		f(&in)
		return []LoadBalancerListenerInput{in}
	}
	if _, err := NormalizeListeners(many(10)); err != nil {
		t.Errorf("ten listeners: %v", err)
	}
	cidrs := func(n int) []string {
		var l []string
		for i := 0; i < n; i++ {
			l = append(l, fmt.Sprintf("10.%d.0.0/16", i))
		}
		return l
	}
	if _, err := NormalizeListeners(with(func(in *LoadBalancerListenerInput) { in.AllowedCIDRs = append(cidrs(20), cidrs(20)...) })); err != nil {
		t.Errorf("twenty cidrs, repeated: %v", err)
	}
	if _, err := NormalizeListeners(with(func(in *LoadBalancerListenerInput) { in.VMIDs = vms[:50] })); err != nil {
		t.Errorf("fifty targets: %v", err)
	}
	bad := map[string][]LoadBalancerListenerInput{
		"none":              nil,
		"eleven":            many(11),
		"port 0":            with(func(in *LoadBalancerListenerInput) { in.Port = 0 }),
		"port 65536":        with(func(in *LoadBalancerListenerInput) { in.Port = 65536 }),
		"target port 0":     with(func(in *LoadBalancerListenerInput) { in.TargetPort = 0 }),
		"target port 65536": with(func(in *LoadBalancerListenerInput) { in.TargetPort = 65536 }),
		"same port twice":   {ok(), ok()},
		"unknown algorithm": with(func(in *LoadBalancerListenerInput) { in.Algorithm = "random" }),
		"ipv6 cidr":         with(func(in *LoadBalancerListenerInput) { in.AllowedCIDRs = []string{"::/0"} }),
		"bad cidr":          with(func(in *LoadBalancerListenerInput) { in.AllowedCIDRs = []string{"10.0.0.0/33"} }),
		"21 cidrs":          with(func(in *LoadBalancerListenerInput) { in.AllowedCIDRs = cidrs(21) }),
		"51 targets":        with(func(in *LoadBalancerListenerInput) { in.VMIDs = vms }),
		"empty vm id":       with(func(in *LoadBalancerListenerInput) { in.VMIDs = []string{""} }),
	}
	for name, in := range bad {
		if _, err := NormalizeListeners(in); !errors.Is(err, ErrInvalidListeners) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func inboundTCP(cidr string, port int) SecurityGroupRule {
	return SecurityGroupRule{Direction: "inbound", Protocol: "tcp", PortMin: &port, PortMax: &port, RemoteCIDR: &cidr}
}

func TestInboundAllowed(t *testing.T) {
	source := netip.MustParseAddr("10.0.1.9")
	self := "sg-default"
	defaultGroup := SecurityGroupDetail{Rules: []SecurityGroupRule{
		{Direction: "inbound", Protocol: "all", RemoteGroupID: &self},
		{Direction: "outbound", Protocol: "all", RemoteCIDR: new(string)},
	}}
	open := SecurityGroupDetail{Rules: []SecurityGroupRule{inboundTCP("10.0.1.9/32", 8080)}}
	outboundOnly := SecurityGroupDetail{Rules: []SecurityGroupRule{{Direction: "outbound", Protocol: "tcp", PortMin: new(int), PortMax: new(int)}}}
	all := "10.0.0.0/16"
	allPorts := SecurityGroupDetail{Rules: []SecurityGroupRule{{Direction: "inbound", Protocol: "all", RemoteCIDR: &all}}}
	cases := []struct {
		name   string
		groups []SecurityGroupDetail
		port   int
		want   bool
	}{
		{"no groups", nil, 8080, true},
		{"default only", []SecurityGroupDetail{defaultGroup}, 8080, false},
		{"the address and port", []SecurityGroupDetail{open}, 8080, true},
		{"another port", []SecurityGroupDetail{open}, 8081, false},
		{"outbound rules only", []SecurityGroupDetail{outboundOnly}, 0, false},
		{"one of two groups", []SecurityGroupDetail{defaultGroup, open}, 8080, true},
		{"all protocols from the range", []SecurityGroupDetail{allPorts}, 22, true},
	}
	for _, tc := range cases {
		if got := InboundAllowed(tc.groups, source, tc.port); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
	if InboundAllowed([]SecurityGroupDetail{{Rules: []SecurityGroupRule{inboundTCP("10.0.2.0/24", 8080)}}}, source, 8080) {
		t.Error("another source range must not match")
	}
}

func TestLoadBalancerSecurityGroup(t *testing.T) {
	lb := LoadBalancer{ID: "lb-1", ProjectID: "p", NetworkID: "n", Name: "web", OVNName: "kloudia-lb-1", Listeners: []LoadBalancerListener{
		{Port: 80, AllowedCIDRs: []string{"0.0.0.0/0"}},
		{Port: 443, AllowedCIDRs: []string{"10.0.0.0/8", "192.168.0.0/16"}},
	}}
	g := lb.SecurityGroup()
	if g.OVNName != "kloudia-lb-1" || g.NetworkID != "n" || g.InboundRuleCount != 3 || g.OutboundRuleCount != 1 || len(g.Rules) != 4 {
		t.Fatalf("group %+v", g)
	}
	for _, port := range []int{80, 443} {
		if !InboundAllowed([]SecurityGroupDetail{g}, netip.MustParseAddr("192.168.1.1"), port) {
			t.Errorf("port %d must be open to 192.168.1.1", port)
		}
	}
	if InboundAllowed([]SecurityGroupDetail{g}, netip.MustParseAddr("172.16.0.1"), 443) {
		t.Error("443 is limited to its cidrs")
	}
	// The pod of one that is being deleted may still run; without rules nothing gets in or out.
	lb.Status = LoadBalancerDeleting
	if g := lb.SecurityGroup(); len(g.Rules) != 0 || g.OVNName != "kloudia-lb-1" {
		t.Errorf("group while deleting %+v", g)
	}
}

func TestLoadBalancerJSON(t *testing.T) {
	raw, err := json.Marshal(LoadBalancer{Listeners: []LoadBalancerListener{{Port: 80, TargetPort: 8080, AllowedCIDRs: []string{}, Targets: []LoadBalancerTarget{}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"networkName"`, `"subnetName"`, `"privateIp"`, `"floatingIp"`, `"targetPort"`, `"allowedCidrs":[]`, `"targets":[]`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("%s missing from %s", key, raw)
		}
	}
	raw, _ = json.Marshal(LoadBalancerTarget{VMID: "v", VMName: "n", BlockedBySecurityGroup: true})
	for _, key := range []string{`"vmId"`, `"vmName"`, `"privateIp"`, `"status"`, `"blockedBySecurityGroup":true`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("%s missing from %s", key, raw)
		}
	}
}
