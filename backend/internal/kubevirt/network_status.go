package kubevirt

import (
	"context"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

var (
	ovnVPCs     = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "vpcs"}
	ovnSubnets  = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "subnets"}
	deployments = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	corePods    = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

	ovnSecurityGroups = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "security-groups"}
	vmInstances       = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}
)

// VirtualMachineIPs returns the address kube-ovn gave each running VM of a project in its VPC, by VM ID. It is
// empty for one whose address cannot be told. A VM that is off or still starting is left out.
//
// The address comes from the VM's pod, not from the instance's status, which the guest agent has a say in, and
// not from kube-ovn's IP objects, which can outlive their pod.
func (r *StatusReader) VirtualMachineIPs(ctx context.Context, projectID string) (map[string]string, error) {
	if r == nil || r.client == nil {
		return nil, nil
	}
	list, err := r.client.Resource(vmInstances).Namespace(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "fjord-cloud.io/project=" + projectID})
	if err != nil {
		return nil, err
	}
	pods, err := r.client.Resource(corePods).Namespace(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "kubevirt.io=virt-launcher,fjord-cloud.io/project=" + projectID})
	if err != nil {
		return nil, err
	}
	podsOf := map[string][]unstructured.Unstructured{} // by the instance's UID
	for _, pod := range pods.Items {
		uid := pod.GetLabels()["kubevirt.io/created-by"]
		podsOf[uid] = append(podsOf[uid], pod)
	}
	ips := map[string]string{}
	for i := range list.Items {
		vmi := &list.Items[i]
		if vmi.GetDeletionTimestamp() != nil { // its address is about to be free, or another VM's
			continue
		}
		if phase, _, _ := unstructured.NestedString(vmi.Object, "status", "phase"); phase == "Running" {
			ips[vmi.GetName()] = assignedIP(vmi, podsOf[string(vmi.GetUID())])
		}
	}
	return ips, nil
}

// assignedIP is the address kube-ovn wrote on the pod a VM instance runs in, for the instance's first network.
// During a live migration there is a second pod, on another node.
func assignedIP(vmi *unstructured.Unstructured, pods []unstructured.Unstructured) string {
	networks, _, _ := unstructured.NestedSlice(vmi.Object, "spec", "networks")
	if len(networks) == 0 {
		return ""
	}
	first, _ := networks[0].(map[string]any)
	nad, _, _ := unstructured.NestedString(first, "multus", "networkName")
	namespace, name, ok := strings.Cut(nad, "/")
	if !ok { // not in a VPC
		return ""
	}
	node, _, _ := unstructured.NestedString(vmi.Object, "status", "nodeName")
	for i := range pods {
		if on, _, _ := unstructured.NestedString(pods[i].Object, "spec", "nodeName"); on != "" && on == node {
			if phase, _, _ := unstructured.NestedString(pods[i].Object, "status", "phase"); phase == "Running" {
				return pods[i].GetAnnotations()[fmt.Sprintf("%s.%s.ovn.kubernetes.io/ip_address", name, namespace)]
			}
		}
	}
	return ""
}

// SecurityGroupsInUse says whether a VM instance of a project, one that is shutting down included, still has any
// of the groups.
func (r *StatusReader) SecurityGroupsInUse(ctx context.Context, projectID string, groups []domain.SecurityGroup) (bool, error) {
	if r == nil || r.client == nil {
		return false, nil
	}
	list, err := r.client.Resource(vmInstances).Namespace(r.namespace).List(ctx, metav1.ListOptions{LabelSelector: "fjord-cloud.io/project=" + projectID})
	if err != nil {
		return false, err
	}
	for i := range list.Items {
		for key, value := range list.Items[i].GetAnnotations() {
			if !strings.HasSuffix(key, ".kubernetes.io/security_groups") {
				continue
			}
			attached := strings.Split(value, ",")
			if slices.ContainsFunc(groups, func(g domain.SecurityGroup) bool { return slices.Contains(attached, g.OVNName) }) {
				return true, nil
			}
		}
	}
	return false, nil
}

// instanceIP is the address of a VM instance's first interface as reported, for showing.
func instanceIP(vmi *unstructured.Unstructured) string {
	interfaces, _, _ := unstructured.NestedSlice(vmi.Object, "status", "interfaces")
	if len(interfaces) == 0 {
		return ""
	}
	first, _ := interfaces[0].(map[string]any)
	ip, _ := first["ipAddress"].(string)
	return ip
}

// GetNetworkStatus reads a VPC's kube-ovn Vpc. kube-ovn sets status.standby once the VPC's logical router and
// routes are in place and never sets it back; a Vpc it cannot set up has no error condition, it just stays not
// standby, so such a VPC shows Provisioning until it is deleted.
func (r *StatusReader) GetNetworkStatus(ctx context.Context, network domain.Network) (string, string, error) {
	if r == nil || r.client == nil {
		return network.Status, "", nil
	}
	vpc, err := r.client.Resource(ovnVPCs).Get(ctx, network.OVNVPCName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "Missing", "", nil
	}
	if err != nil {
		return network.Status, "", err
	}
	return vpcStatus(vpc), "", nil
}

func vpcStatus(vpc *unstructured.Unstructured) string {
	if standby, _, _ := unstructured.NestedBool(vpc.Object, "status", "standby"); standby {
		return "Ready"
	}
	return "Provisioning"
}

// GetSubnetStatus reads a subnet's kube-ovn Subnet. kube-ovn sets its Ready condition once the logical switch
// is in place, and sets Ready false with the reason when that fails.
func (r *StatusReader) GetSubnetStatus(ctx context.Context, subnet domain.Subnet) (string, string, error) {
	if r == nil || r.client == nil {
		return subnet.Status, "", nil
	}
	ovnSubnet, err := r.client.Resource(ovnSubnets).Get(ctx, subnet.OVNSubnetName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "Missing", "", nil
	}
	if err != nil {
		return subnet.Status, "", err
	}
	status, message := subnetStatus(ovnSubnet)
	if status == "Ready" && subnet.Type == "public" {
		return r.egressGatewayStatus(ctx, subnet.NetworkID)
	}
	return status, message, nil
}

// egressGatewayStatus is the state of a VPC's node egress gateway, which a public subnet needs to get out. A
// VPC without one (the eip egress mode) is Ready here; its NAT gateway is kube-ovn's to report.
func (r *StatusReader) egressGatewayStatus(ctx context.Context, networkID string) (string, string, error) {
	selector := metav1.ListOptions{LabelSelector: "app.kubernetes.io/component=egress-gateway,fjord-cloud.io/network-id=" + networkID}
	list, err := r.client.Resource(deployments).Namespace(r.namespace).List(ctx, selector)
	if err != nil {
		return "Ready", "", err
	}
	if len(list.Items) == 0 {
		return "Ready", "", nil
	}
	deployment := list.Items[0]
	conditions, _, _ := unstructured.NestedSlice(deployment.Object, "status", "conditions")
	for _, item := range conditions {
		condition, _ := item.(map[string]any)
		message, _ := condition["message"].(string)
		switch {
		case condition["type"] == "ReplicaFailure" && condition["status"] == "True":
			return "Failed", "egress gateway: " + message, nil
		case condition["type"] == "Progressing" && condition["status"] == "False":
			return "Failed", "egress gateway: " + message, nil
		}
	}
	if available, _, _ := unstructured.NestedInt64(deployment.Object, "status", "availableReplicas"); available > 0 {
		if updated, _, _ := unstructured.NestedInt64(deployment.Object, "status", "updatedReplicas"); updated > 0 {
			return "Ready", "", nil
		}
	}
	pods, err := r.client.Resource(corePods).Namespace(r.namespace).List(ctx, selector)
	if err != nil {
		return "Provisioning", "", err
	}
	for _, pod := range pods.Items {
		statuses, _, _ := unstructured.NestedSlice(pod.Object, "status", "containerStatuses")
		for _, item := range statuses {
			waiting, ok, _ := unstructured.NestedMap(item.(map[string]any), "state", "waiting")
			if !ok {
				continue
			}
			switch reason, _ := waiting["reason"].(string); reason {
			case "CrashLoopBackOff", "ErrImagePull", "ImagePullBackOff", "CreateContainerConfigError", "CreateContainerError", "InvalidImageName":
				message, _ := waiting["message"].(string)
				return "Failed", fmt.Sprintf("egress gateway: %s %s", reason, message), nil
			}
		}
	}
	return "Provisioning", "", nil
}

// subnetStatus is Ready when the Ready condition is true, Failed when it is false with a message (an error
// kube-ovn recorded), and Provisioning otherwise (no condition yet, or waiting without an error).
func subnetStatus(subnet *unstructured.Unstructured) (string, string) {
	conditions, _, _ := unstructured.NestedSlice(subnet.Object, "status", "conditions")
	for _, item := range conditions {
		condition, ok := item.(map[string]any)
		if !ok || condition["type"] != "Ready" {
			continue
		}
		if condition["status"] == "True" {
			return "Ready", ""
		}
		// Unknown ("Not Observed") is how kube-ovn seeds the condition, not an error.
		if message, _ := condition["message"].(string); condition["status"] == "False" && message != "" {
			return "Failed", message
		}
	}
	return "Provisioning", ""
}

// HasExternalNetwork says whether the kube-ovn Subnet of the external network NAT gateways attach to exists.
func (r *StatusReader) HasExternalNetwork(ctx context.Context, name string) (bool, error) {
	if r == nil || r.client == nil {
		return true, nil
	}
	_, err := r.client.Resource(ovnSubnets).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}
