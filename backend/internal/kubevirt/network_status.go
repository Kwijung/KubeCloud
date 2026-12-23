package kubevirt

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kloudia/kloudia/backend/internal/domain"
)

var (
	ovnVPCs    = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "vpcs"}
	ovnSubnets = schema.GroupVersionResource{Group: "kubeovn.io", Version: "v1", Resource: "subnets"}
)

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
	return status, message, nil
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
