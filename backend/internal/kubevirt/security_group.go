package kubevirt

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

const (
	managedByLabel = "app.kubernetes.io/managed-by"
	// loadBalancerGroupManager is managedByLabel on load balancers' groups. Versions from before load balancers
	// delete the "fjord" groups they do not know when they start, so after a rollback the load balancers would
	// be open to everyone.
	loadBalancerGroupManager = "fjord-load-balancer"
	// securityGroupSelector finds the users' groups and the load balancers'.
	securityGroupSelector = managedByLabel + " in (fjord, " + loadBalancerGroupManager + ")"
)

// BuildSecurityGroupResource builds a group's kube-ovn SecurityGroup. Every rule allows, so they all have the
// same priority. A VM with a group has everything else dropped, in both directions.
func BuildSecurityGroupResource(group domain.SecurityGroupDetail) map[string]any {
	ingress, egress := []any{}, []any{}
	for _, r := range group.Rules {
		rule := map[string]any{"ipVersion": "ipv4", "priority": int64(1), "policy": "allow", "protocol": r.Protocol}
		if r.RemoteCIDR != nil {
			rule["remoteType"], rule["remoteAddress"] = "address", *r.RemoteCIDR
		} else {
			rule["remoteType"], rule["remoteSecurityGroup"] = "securityGroup", r.RemoteGroupOVNName
		}
		if r.PortMin != nil && r.PortMax != nil {
			rule["portRangeMin"], rule["portRangeMax"] = int64(*r.PortMin), int64(*r.PortMax)
		}
		if r.Direction == "inbound" {
			ingress = append(ingress, rule)
		} else {
			egress = append(egress, rule)
		}
	}
	manager := "fjord"
	if group.OfLoadBalancer {
		manager = loadBalancerGroupManager
	}
	resource := securityGroupReference(group.OVNName)
	resource["metadata"].(map[string]any)["labels"] = map[string]any{
		managedByLabel:                     manager,
		"fjord-cloud.io/project":           group.ProjectID,
		"fjord-cloud.io/security-group-id": group.ID,
	}
	resource["spec"] = map[string]any{"ingressRules": ingress, "egressRules": egress}
	return resource
}

func securityGroupReference(name string) map[string]any {
	return map[string]any{"apiVersion": "kubeovn.io/v1", "kind": "SecurityGroup", "metadata": map[string]any{"name": name}}
}

// securityGroupAnnotations is the metadata that attaches groups to a VM's port on a subnet. It also turns on
// kube-ovn's port security, which drops what the VM sends or gets with a MAC or IP address other than its own:
// rules go by address, so a VM that took another's would pass for it. No groups gives nulls, which remove the
// annotations in a merge patch.
func securityGroupAnnotations(namespace string, subnet domain.Subnet, groups []domain.SecurityGroupRef) map[string]any {
	var value, portSecurity any
	if len(groups) > 0 {
		names := make([]string, len(groups))
		for i, g := range groups {
			names[i] = g.OVNName
		}
		value, portSecurity = strings.Join(names, ","), "true"
	}
	prefix := nadProvider(namespace, subnet) + ".kubernetes.io/"
	return map[string]any{"annotations": map[string]any{prefix + "security_groups": value, prefix + "port_security": portSecurity}}
}

// ApplySecurityGroup writes a group and all of its rules to the cluster.
func (p *NetworkProvisioner) ApplySecurityGroup(ctx context.Context, group domain.SecurityGroupDetail) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	return p.applier.Apply(ctx, BuildSecurityGroupResource(group))
}

func (p *NetworkProvisioner) DeleteSecurityGroup(ctx context.Context, group domain.SecurityGroup) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	return p.applier.Delete(ctx, securityGroupReference(group.OVNName))
}

// SetVirtualMachineSecurityGroups replaces the groups of a VM without restarting it. KubeVirt copies
// annotations from the VM to its instance and from there to the launcher pod only when it creates them, and
// kube-ovn reads the pod, so all three are patched. The VM goes first: a pod created in between then already
// has the new groups.
func (p *NetworkProvisioner) SetVirtualMachineSecurityGroups(ctx context.Context, vm domain.VirtualMachine, subnet domain.Subnet, groups []domain.SecurityGroupRef) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	metadata := securityGroupAnnotations(p.namespace, subnet, groups)
	if err := p.applier.Patch(ctx, map[string]any{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"metadata":   map[string]any{"name": vm.ID, "namespace": p.namespace},
		"spec":       map[string]any{"template": map[string]any{"metadata": metadata}},
	}); err != nil {
		return fmt.Errorf("patch vm: %w", err)
	}
	if err := p.applier.Patch(ctx, map[string]any{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachineInstance",
		"metadata":   map[string]any{"name": vm.ID, "namespace": p.namespace, "annotations": metadata["annotations"]},
	}); err != nil && !apierrors.IsNotFound(err) { // a VM that is off has no instance
		return fmt.Errorf("patch vm instance: %w", err)
	}
	if err := p.applier.PatchPods(ctx, p.namespace, "fjord-cloud.io/vm-id="+vm.ID, map[string]any{"metadata": metadata}); err != nil {
		return fmt.Errorf("patch launcher pod: %w", err)
	}
	return nil
}

// SyncSecurityGroups writes every group list returns to the cluster and deletes Fjord Cloud's groups it does not
// return. It goes on after a failure and returns all of them. The cluster is listed before the database: a
// group is saved before it is written to the cluster, so one created meanwhile is not taken for a leftover.
func (p *NetworkProvisioner) SyncSecurityGroups(ctx context.Context, list func(ctx context.Context) ([]domain.SecurityGroupDetail, error)) error {
	if p == nil || p.applier == nil {
		return errors.New("network applier is not configured")
	}
	existing, listErr := p.applier.ListSecurityGroups(ctx)
	groups, err := list(ctx)
	if err != nil {
		return err
	}
	errs := []error{listErr}
	known := map[string]bool{}
	for _, group := range groups {
		known[group.OVNName] = true
		if err := p.ApplySecurityGroup(ctx, group); err != nil {
			errs = append(errs, fmt.Errorf("apply %s: %w", group.OVNName, err))
		}
	}
	for _, name := range existing {
		if known[name] {
			continue
		}
		if err := p.applier.Delete(ctx, securityGroupReference(name)); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}
