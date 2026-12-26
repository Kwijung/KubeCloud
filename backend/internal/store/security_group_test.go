package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

func ptr[T any](v T) *T { return &v }

func TestNormalizeSecurityGroupRule(t *testing.T) {
	group := ptr("sg-1")
	cases := []struct {
		name string
		in   domain.SecurityGroupRuleInput
		ok   bool
	}{
		{"tcp port", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", PortMin: ptr(80), PortMax: ptr(80), RemoteCIDR: ptr("0.0.0.0/0")}, true},
		{"udp range to a group", domain.SecurityGroupRuleInput{Direction: "outbound", Protocol: "udp", PortMin: ptr(1), PortMax: ptr(65535), RemoteGroupID: group}, true},
		{"icmp", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "icmp", RemoteCIDR: ptr("10.0.0.0/8")}, true},
		{"all", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteCIDR: ptr("10.0.0.0/8")}, true},
		{"direction", domain.SecurityGroupRuleInput{Direction: "in", Protocol: "all", RemoteGroupID: group}, false},
		{"protocol", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "sctp", RemoteGroupID: group}, false},
		{"tcp without ports", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", RemoteGroupID: group}, false},
		{"tcp with one port bound", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", PortMin: ptr(80), RemoteGroupID: group}, false},
		{"reversed range", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", PortMin: ptr(90), PortMax: ptr(80), RemoteGroupID: group}, false},
		{"port 0", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", PortMin: ptr(0), PortMax: ptr(80), RemoteGroupID: group}, false},
		{"port 65536", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", PortMin: ptr(1), PortMax: ptr(65536), RemoteGroupID: group}, false},
		{"icmp with ports", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "icmp", PortMin: ptr(1), PortMax: ptr(1), RemoteGroupID: group}, false},
		{"no peer", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all"}, false},
		{"two peers", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteCIDR: ptr("10.0.0.0/8"), RemoteGroupID: group}, false},
		{"bad cidr", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteCIDR: ptr("10.0.0.0/33")}, false},
		{"ipv6", domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteCIDR: ptr("::/0")}, false},
	}
	for _, tc := range cases {
		_, err := normalizeSecurityGroupRule(tc.in)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, ErrSecurityGroupRuleInvalid)) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	got, err := normalizeSecurityGroupRule(domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteCIDR: ptr("10.0.1.7/24")})
	if err != nil || *got.RemoteCIDR != "10.0.1.0/24" {
		t.Errorf("host bits: %v %v", got.RemoteCIDR, err)
	}
	// A bare address means that one host.
	got, err = normalizeSecurityGroupRule(domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteCIDR: ptr("10.0.1.7")})
	if err != nil || *got.RemoteCIDR != "10.0.1.7/32" {
		t.Errorf("bare address: %v %v", got.RemoteCIDR, err)
	}
}

// sgTestVPC makes a VPC with one subnet and removes everything in it afterwards.
func sgTestVPC(t *testing.T, db *Postgres, label string, octet int) (domain.Network, domain.Subnet) {
	t.Helper()
	ctx := context.Background()
	network, err := db.CreateNetwork(ctx, "platform", fmt.Sprintf("%s-%d", label, time.Now().UnixNano()), fmt.Sprintf("10.%d.0.0/16", octet))
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	subnet, err := db.CreateSubnet(ctx, "platform", network.ID, "a", fmt.Sprintf("10.%d.1.0/24", octet), "private", "")
	if err != nil {
		t.Fatalf("create subnet: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.pool.Exec(ctx, `DELETE FROM virtual_machines WHERE subnet_id = $1`, subnet.ID)
		_, _ = db.DeleteSubnet(ctx, "platform", subnet.ID, nil)
		_, _ = db.DeleteNetwork(ctx, "platform", network.ID, nil)
	})
	return network, subnet
}

func defaultGroup(t *testing.T, db *Postgres, networkID string) domain.SecurityGroupDetail {
	t.Helper()
	groups, err := db.ListSecurityGroups(context.Background(), "platform", networkID)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g.IsDefault {
			detail, err := db.GetSecurityGroup(context.Background(), "platform", g.ID)
			if err != nil {
				t.Fatal(err)
			}
			return detail
		}
	}
	t.Fatalf("no default group in %v", groups)
	return domain.SecurityGroupDetail{}
}

func sgTestDB(t *testing.T) *Postgres {
	t.Helper()
	db, _ := openStoreTestDB(t)
	if err := db.ApplySchema(context.Background()); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	return db
}

func TestPostgresDefaultSecurityGroup(t *testing.T) {
	db := sgTestDB(t)
	ctx := context.Background()
	network, _ := sgTestVPC(t, db, "sgdef", 41)

	check := func(g domain.SecurityGroupDetail) {
		t.Helper()
		if g.Name != "default" || g.NetworkName != network.Name || g.InboundRuleCount != 1 || g.OutboundRuleCount != 1 || len(g.Rules) != 2 {
			t.Fatalf("default group: %+v", g)
		}
		for _, r := range g.Rules {
			switch r.Direction {
			case "inbound":
				if r.Protocol != "all" || r.RemoteGroupID == nil || *r.RemoteGroupID != g.ID || r.RemoteGroupOVNName != g.OVNName || *r.RemoteGroupName != "default" {
					t.Errorf("inbound rule: %+v", r)
				}
			case "outbound":
				if r.Protocol != "all" || r.RemoteCIDR == nil || *r.RemoteCIDR != "0.0.0.0/0" {
					t.Errorf("outbound rule: %+v", r)
				}
			}
		}
	}
	first := defaultGroup(t, db, network.ID)
	check(first)
	if err := db.DeleteSecurityGroup(ctx, "platform", first.ID); !errors.Is(err, ErrSecurityGroupIsDefault) {
		t.Fatalf("delete default: %v", err)
	}

	// Rules the user removed stay removed when the schema is applied again.
	if _, err := db.DeleteSecurityGroupRule(ctx, "platform", first.ID, first.Rules[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatal(err)
	}
	if again := defaultGroup(t, db, network.ID); again.ID != first.ID || len(again.Rules) != 1 {
		t.Fatalf("schema reapplied: %+v", again)
	}

	// A VPC from before security groups gets its default group from the schema.
	if _, err := db.pool.Exec(ctx, `DELETE FROM security_group_rules WHERE security_group_id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM security_groups WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.ApplySchema(ctx); err != nil {
		t.Fatal(err)
	}
	check(defaultGroup(t, db, network.ID))
}

func TestPostgresSecurityGroupLifecycle(t *testing.T) {
	db := sgTestDB(t)
	ctx := context.Background()
	network, _ := sgTestVPC(t, db, "sglife", 42)
	other, _ := sgTestVPC(t, db, "sgother", 43)

	web, err := db.CreateSecurityGroup(ctx, "platform", network.ID, " 웹 서버 ", "front")
	if err != nil {
		t.Fatal(err)
	}
	if web.Name != "웹 서버" || web.IsDefault || web.NetworkID != network.ID || len(web.Rules) != 1 || web.Rules[0].Direction != "outbound" || web.OutboundRuleCount != 1 {
		t.Fatalf("created %+v", web)
	}
	for name, want := range map[string]error{"웹 서버": ErrSecurityGroupNameTaken, "Default": ErrSecurityGroupNameTaken, "  ": ErrSecurityGroupInvalid} {
		if _, err := db.CreateSecurityGroup(ctx, "platform", network.ID, name, ""); !errors.Is(err, want) {
			t.Errorf("create %q: %v", name, err)
		}
	}
	if _, err := db.CreateSecurityGroup(ctx, "platform", "missing", "x", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing vpc: %v", err)
	}
	if _, err := db.CreateSecurityGroup(ctx, "data", network.ID, "x", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("vpc of another project: %v", err)
	}

	in := domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", PortMin: ptr(22), PortMax: ptr(22), RemoteCIDR: ptr("10.42.1.9/24"), Description: "ssh"}
	rule, err := addTestRule(db, ctx, "platform", web.ID, in)
	if err != nil || *rule.RemoteCIDR != "10.42.1.0/24" || rule.Description != "ssh" {
		t.Fatalf("add rule: %+v %v", rule, err)
	}
	in.RemoteCIDR = ptr("10.42.1.0/24")
	if _, err := addTestRule(db, ctx, "platform", web.ID, in); !errors.Is(err, ErrSecurityGroupRuleExists) {
		t.Errorf("same rule again: %v", err)
	}
	if _, err := addTestRule(db, ctx, "data", web.ID, in); !errors.Is(err, ErrNotFound) {
		t.Errorf("group of another project: %v", err)
	}
	foreign := defaultGroup(t, db, other.ID)
	for _, id := range []string{foreign.ID, "sg-missing"} {
		if _, err := addTestRule(db, ctx, "platform", web.ID, domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteGroupID: &id}); !errors.Is(err, ErrSecurityGroupRuleInvalid) {
			t.Errorf("peer %s: %v", id, err)
		}
	}

	// Rules added together keep their order, and one refused rule keeps all of them out.
	icmp := domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "icmp", RemoteCIDR: ptr("0.0.0.0/0")}
	udp := domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "udp", PortMin: ptr(53), PortMax: ptr(53), RemoteCIDR: ptr("0.0.0.0/0")}
	bad := domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "tcp", RemoteCIDR: ptr("0.0.0.0/0")}
	for _, tc := range []struct {
		inputs []domain.SecurityGroupRuleInput
		want   error
	}{
		{[]domain.SecurityGroupRuleInput{icmp, bad}, ErrSecurityGroupRuleInvalid},
		{[]domain.SecurityGroupRuleInput{icmp, in}, ErrSecurityGroupRuleExists},
		{[]domain.SecurityGroupRuleInput{icmp, icmp}, ErrSecurityGroupRuleExists},
		{nil, ErrSecurityGroupRuleInvalid},
		{make([]domain.SecurityGroupRuleInput, maxSecurityGroupRulesAdded+1), ErrSecurityGroupRuleInvalid},
	} {
		if _, err := db.AddSecurityGroupRules(ctx, "platform", web.ID, tc.inputs); !errors.Is(err, tc.want) {
			t.Errorf("add %d rules: %v, want %v", len(tc.inputs), err, tc.want)
		}
	}
	if got, _ := db.GetSecurityGroup(ctx, "platform", web.ID); got.InboundRuleCount != 1 {
		t.Errorf("a refused list left rules behind: %+v", got.Rules)
	}
	both, err := db.AddSecurityGroupRules(ctx, "platform", web.ID, []domain.SecurityGroupRuleInput{udp, icmp})
	if err != nil || len(both) != 2 || both[0].Protocol != "udp" || !both[0].CreatedAt.Before(both[1].CreatedAt) {
		t.Fatalf("add two rules: %+v %v", both, err)
	}
	for _, r := range both {
		if _, err := db.DeleteSecurityGroupRule(ctx, "platform", web.ID, r.ID); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := db.DeleteSecurityGroupRule(ctx, "platform", web.ID, rule.ID)
	if err != nil || removed.ID != rule.ID {
		t.Fatalf("delete rule: %+v %v", removed, err)
	}
	for _, id := range []string{rule.ID, "not-a-uuid"} {
		if _, err := db.DeleteSecurityGroupRule(ctx, "platform", web.ID, id); !errors.Is(err, ErrSecurityGroupRuleNotFound) {
			t.Errorf("delete rule %s: %v", id, err)
		}
	}
	if err := db.RestoreSecurityGroupRule(ctx, web.ID, removed); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.GetSecurityGroup(ctx, "platform", web.ID); len(got.Rules) != 2 || got.InboundRuleCount != 1 {
		t.Fatalf("restored: %+v", got)
	}

	// web and db reference each other: neither goes alone, but the VPC takes both with it.
	dbGroup, err := db.CreateSecurityGroup(ctx, "platform", network.ID, "db", "")
	if err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{web.ID: dbGroup.ID, dbGroup.ID: web.ID} {
		if _, err := addTestRule(db, ctx, "platform", from, domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteGroupID: &to}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DeleteSecurityGroup(ctx, "platform", web.ID); !errors.Is(err, ErrSecurityGroupReferenced) {
		t.Errorf("delete referenced: %v", err)
	}
	solo, _ := db.CreateSecurityGroup(ctx, "platform", network.ID, "solo", "")
	if _, err := addTestRule(db, ctx, "platform", solo.ID, domain.SecurityGroupRuleInput{Direction: "inbound", Protocol: "all", RemoteGroupID: &solo.ID}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteSecurityGroup(ctx, "platform", solo.ID); err != nil {
		t.Errorf("delete a group that only references itself: %v", err)
	}
	if err := db.DeleteSecurityGroup(ctx, "platform", solo.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete twice: %v", err)
	}

	all, err := db.ListAllSecurityGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, g := range all {
		seen[g.ID] = len(g.Rules)
	}
	if seen[web.ID] != 3 || seen[dbGroup.ID] != 2 || seen[foreign.ID] != 2 {
		t.Errorf("all groups: %v", seen)
	}

	subnets, _ := db.ListSubnets(ctx, "platform", network.ID)
	if _, err := db.DeleteSubnet(ctx, "platform", subnets[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteNetwork(ctx, "platform", network.ID, nil); err != nil {
		t.Fatalf("delete vpc with groups that reference each other: %v", err)
	}
	if left, _ := db.ListSecurityGroups(ctx, "platform", network.ID); len(left) != 0 {
		t.Errorf("groups left: %v", left)
	}
}

func TestPostgresVirtualMachineSecurityGroups(t *testing.T) {
	db := sgTestDB(t)
	ctx := context.Background()
	network, subnet := sgTestVPC(t, db, "sgvm", 44)
	other, _ := sgTestVPC(t, db, "sgvmo", 45)
	def := defaultGroup(t, db, network.ID)
	foreign := defaultGroup(t, db, other.ID)
	web, err := db.CreateSecurityGroup(ctx, "platform", network.ID, "web", "")
	if err != nil {
		t.Fatal(err)
	}
	create := func(name, subnetID string, groups ...string) (domain.VirtualMachineProvisioningPlan, error) {
		return db.CreateVirtualMachine(ctx, "platform", domain.CreateVirtualMachineInput{
			Name: name + network.Name, ImageID: "platform-cirros", MachineTypeID: "small", SubnetID: subnetID, SecurityGroupIDs: groups,
		})
	}
	ids := func(refs []domain.SecurityGroupRef) string {
		out := ""
		for _, r := range refs {
			out += r.Name + ","
		}
		return out
	}

	plan, err := create("a", subnet.ID)
	if err != nil || ids(plan.SecurityGroups) != "default," || plan.SecurityGroups[0].OVNName != def.OVNName {
		t.Fatalf("no groups asked: %+v %v", plan.SecurityGroups, err)
	}
	if _, err := create("a", subnet.ID, web.ID); !errors.Is(err, ErrVirtualMachineNameTaken) {
		t.Errorf("same VM name again: %v", err)
	}
	if got, _ := db.ListVirtualMachineSecurityGroups(ctx, "platform", plan.VirtualMachine.ID); ids(got) != "default," {
		t.Errorf("a refused create changed the VM's groups: %v", got)
	}
	if got, err := create("b", subnet.ID, web.ID, def.ID, web.ID); err != nil || ids(got.SecurityGroups) != "default,web," {
		t.Fatalf("two groups, one repeated: %+v %v", got.SecurityGroups, err)
	}
	if _, err := create("c", subnet.ID, foreign.ID); !errors.Is(err, ErrSecurityGroupUnknown) {
		t.Errorf("group of another vpc: %v", err)
	}
	if _, err := create("c", "", def.ID); !errors.Is(err, ErrSecurityGroupUnknown) {
		t.Errorf("groups without a subnet: %v", err)
	}
	if _, err := db.GetVirtualMachine(ctx, "platform", "platform-c"+network.Name); err == nil {
		t.Error("a refused VM was saved")
	}

	vms, err := db.ListSecurityGroupVMs(ctx, "platform", def.ID)
	if err != nil || len(vms) != 2 || vms[0].SubnetName != "a" || ids(vms[0].SecurityGroups) != "default," || ids(vms[1].SecurityGroups) != "default,web," {
		t.Fatalf("vms of default: %+v %v", vms, err)
	}
	if got, _ := db.GetSecurityGroup(ctx, "platform", def.ID); got.VMCount != 2 || got.InboundRuleCount != 1 {
		t.Errorf("counts: %+v", got)
	}
	if err := db.DeleteSecurityGroup(ctx, "platform", web.ID); !errors.Is(err, ErrSecurityGroupInUse) {
		t.Errorf("delete attached: %v", err)
	}

	vmID := plan.VirtualMachine.ID
	if got, err := db.SetVirtualMachineSecurityGroups(ctx, "platform", vmID, []string{web.ID}); err != nil || ids(got) != "web," {
		t.Fatalf("set: %+v %v", got, err)
	}
	if _, err := db.SetVirtualMachineSecurityGroups(ctx, "platform", vmID, []string{def.ID, foreign.ID}); !errors.Is(err, ErrSecurityGroupUnknown) {
		t.Errorf("set foreign: %v", err)
	}
	if got, _ := db.ListVirtualMachineSecurityGroups(ctx, "platform", vmID); ids(got) != "web," {
		t.Errorf("a refused change was saved: %v", got)
	}
	// Rolling back a VM from before security groups leaves it with none.
	if got, err := db.SetVirtualMachineSecurityGroups(ctx, "platform", vmID, nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("set none: %#v %v", got, err)
	}
	if _, err := db.SetVirtualMachineSecurityGroups(ctx, "platform", "missing", []string{def.ID}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing vm: %v", err)
	}
	if err := db.DeleteVirtualMachine(ctx, "platform", "platform-b"+network.Name); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteSecurityGroup(ctx, "platform", web.ID); err != nil {
		t.Errorf("delete after its VM is gone: %v", err)
	}
}

func addTestRule(db *Postgres, ctx context.Context, projectID, groupID string, in domain.SecurityGroupRuleInput) (domain.SecurityGroupRule, error) {
	rules, err := db.AddSecurityGroupRules(ctx, projectID, groupID, []domain.SecurityGroupRuleInput{in})
	if err != nil {
		return domain.SecurityGroupRule{}, err
	}
	return rules[0], nil
}
