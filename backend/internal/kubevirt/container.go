package kubevirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/vldskj/fjord-cloud/backend/internal/domain"
)

// ErrContainerNotRunning is returned for logs or a shell of a container that has none now.
var ErrContainerNotRunning = errors.New("the container is not running")

const (
	containerIDLabel      = "fjord-cloud.io/container-id"
	containerSelector     = "app.kubernetes.io/component=container"
	generationAnnotation  = "fjord-cloud.io/generation"
	userContainer         = "main"
	containerLogLines     = int64(1000)
	containerGraceSeconds = int64(10)
)

// ContainerCluster runs containers as pods, each in a virtual machine of its own and with its only interface on
// a VPC subnet. None of its calls waits for a pod to start or to go.
type ContainerCluster struct {
	namespace string
	// networkNamespace is where the subnets' NetworkAttachmentDefinitions are.
	networkNamespace string
	runtimeClass     string
	dnsServers       []string
	vpcDNSAddress    string
	client           kubernetes.Interface
	exec             execFunc
}

// ContainerConfig is what NewContainerCluster needs to know of the installation.
type ContainerConfig struct {
	Namespace, NetworkNamespace, RuntimeClass string
	// DNSServers are given to every container; none gives those of the node.
	DNSServers []string
	// VPCDNSAddress is asked instead where the VPC has a DNS server.
	VPCDNSAddress string
}

func NewContainerCluster(cfg ContainerConfig, kubeconfigPath string) (*ContainerCluster, error) {
	rest, err := buildRESTConfig(kubeconfigPath)
	if err != nil {
		return nil, err
	}
	rest.QPS, rest.Burst = 50, 100
	client, err := kubernetes.NewForConfig(rest)
	if err != nil {
		return nil, err
	}
	cluster := newContainerCluster(cfg, client)
	cluster.exec = clusterExec(rest, client, cfg.Namespace)
	return cluster, nil
}

func newContainerCluster(cfg ContainerConfig, client kubernetes.Interface) *ContainerCluster {
	return &ContainerCluster{
		namespace: cfg.Namespace, networkNamespace: cfg.NetworkNamespace, runtimeClass: cfg.RuntimeClass,
		dnsServers: cfg.DNSServers, vpcDNSAddress: cfg.VPCDNSAddress, client: client,
	}
}

// Available says whether the cluster can run containers.
func (c *ContainerCluster) Available(ctx context.Context) (bool, error) {
	if _, err := c.client.NodeV1().RuntimeClasses().Get(ctx, c.runtimeClass, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	_, err := c.client.CoreV1().Namespaces().Get(ctx, c.namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func containerPodName(id string) string { return "fjord-" + id }

// literal keeps Kubernetes from replacing $(NAME) and $$ in a command or environment value.
func literal(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func (c *ContainerCluster) buildPod(container domain.Container, subnet domain.Subnet, vpcDNS bool) *corev1.Pod {
	name := containerPodName(container.ID)
	prefix := nadProvider(c.networkNamespace, subnet) + ".kubernetes.io/"
	annotations := map[string]string{
		"v1.multus-cni.io/default-network": c.networkNamespace + "/" + subnet.NADName,
		prefix + "ip_address":              container.PrivateIP,
		prefix + "mac_address":             fixedMAC(name),
		generationAnnotation:               strconv.Itoa(container.Generation),
	}
	for key, value := range securityGroupAnnotations(c.networkNamespace, subnet, container.SecurityGroups)["annotations"].(map[string]any) {
		if value, ok := value.(string); ok {
			annotations[key] = value
		}
	}
	size := corev1.ResourceList{
		corev1.ResourceCPU:              *resource.NewMilliQuantity(container.CPUMillis, resource.DecimalSI),
		corev1.ResourceMemory:           *resource.NewQuantity(container.MemoryBytes, resource.BinarySI),
		corev1.ResourceEphemeralStorage: *resource.NewQuantity(domain.ContainerDiskBytes, resource.BinarySI),
	}
	main := corev1.Container{
		Name: userContainer, Image: container.Image, ImagePullPolicy: corev1.PullAlways,
		Resources: corev1.ResourceRequirements{Requests: size, Limits: size},
	}
	for _, part := range container.Command {
		main.Command = append(main.Command, literal(part))
	}
	for _, e := range container.Env {
		main.Env = append(main.Env, corev1.EnvVar{Name: e.Name, Value: literal(e.Value)})
	}
	no, grace := false, containerGraceSeconds
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: c.namespace, Annotations: annotations,
			Labels: map[string]string{
				managedByLabel: "fjord", "app.kubernetes.io/component": "container",
				"fjord-cloud.io/project": container.ProjectID, containerIDLabel: container.ID,
			},
		},
		Spec: corev1.PodSpec{
			RuntimeClassName:              &c.runtimeClass,
			Hostname:                      container.ID,
			RestartPolicy:                 kubernetesRestartPolicy[container.RestartPolicy],
			TerminationGracePeriodSeconds: &grace,
			AutomountServiceAccountToken:  &no,
			EnableServiceLinks:            &no,
			// The cluster's DNS service is out of a VPC's reach.
			DNSPolicy:  corev1.DNSDefault,
			Containers: []corev1.Container{main},
		},
	}
	if vpcDNS {
		pod.Spec.DNSPolicy, pod.Spec.DNSConfig = corev1.DNSNone, &corev1.PodDNSConfig{Nameservers: []string{c.vpcDNSAddress}, Searches: []string{domain.VPCDomain}}
	} else if len(c.dnsServers) > 0 {
		pod.Spec.DNSPolicy, pod.Spec.DNSConfig = corev1.DNSNone, &corev1.PodDNSConfig{Nameservers: c.dnsServers}
	}
	return pod
}

var kubernetesRestartPolicy = map[string]corev1.RestartPolicy{
	domain.RestartAlways:    corev1.RestartPolicyAlways,
	domain.RestartOnFailure: corev1.RestartPolicyOnFailure,
	domain.RestartNever:     corev1.RestartPolicyNever,
}

// CreatePod starts a container that has no pod. vpcDNS says whether its VPC has a DNS server.
func (c *ContainerCluster) CreatePod(ctx context.Context, container domain.Container, subnet domain.Subnet, vpcDNS bool) error {
	if addr, err := netip.ParseAddr(container.PrivateIP); err != nil || !addr.Is4() {
		return fmt.Errorf("container %s has invalid address %q", container.ID, container.PrivateIP)
	}
	if len(container.SecurityGroups) == 0 { // it would be open to the whole VPC
		return fmt.Errorf("container %s has no security group", container.ID)
	}
	_, err := c.client.CoreV1().Pods(c.namespace).Create(ctx, c.buildPod(container, subnet, vpcDNS), metav1.CreateOptions{})
	return err
}

// DeletePod asks for a container's pod to go. It is no error when there is none.
func (c *ContainerCluster) DeletePod(ctx context.Context, id string) error {
	err := c.client.CoreV1().Pods(c.namespace).Delete(ctx, containerPodName(id), metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// SetSecurityGroups replaces the groups of a container that runs, without restarting it.
func (c *ContainerCluster) SetSecurityGroups(ctx context.Context, id string, subnet domain.Subnet, groups []domain.SecurityGroupRef) error {
	if len(groups) == 0 {
		return fmt.Errorf("container %s has no security group", id)
	}
	patch, err := json.Marshal(map[string]any{"metadata": securityGroupAnnotations(c.networkNamespace, subnet, groups)})
	if err != nil {
		return err
	}
	_, err = c.client.CoreV1().Pods(c.namespace).Patch(ctx, containerPodName(id), types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) { // its next pod gets them from the database
		return nil
	}
	return err
}

// Pod returns a container's pod, nil when it has none.
func (c *ContainerCluster) Pod(ctx context.Context, id string) (*domain.ContainerPod, error) {
	pod, err := c.client.CoreV1().Pods(c.namespace).Get(ctx, containerPodName(id), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	state := containerPod(pod)
	return &state, nil
}

// Pods returns the pods of a project's containers by container ID, or of all projects when projectID is empty.
func (c *ContainerCluster) Pods(ctx context.Context, projectID string) (map[string]*domain.ContainerPod, error) {
	selector := containerSelector
	if projectID != "" {
		selector += ",fjord-cloud.io/project=" + projectID
	}
	list, err := c.client.CoreV1().Pods(c.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	pods := make(map[string]*domain.ContainerPod, len(list.Items))
	for i := range list.Items {
		state := containerPod(&list.Items[i])
		pods[list.Items[i].Labels[containerIDLabel]] = &state
	}
	return pods, nil
}

// containerPod reads what matters from a pod.
func containerPod(pod *corev1.Pod) domain.ContainerPod {
	generation, _ := strconv.Atoi(pod.Annotations[generationAnnotation])
	p := domain.ContainerPod{Generation: generation, Terminating: pod.DeletionTimestamp != nil}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse && condition.Reason == corev1.PodReasonUnschedulable {
			p.Unschedulable = condition.Message
		}
	}
	if len(pod.Status.ContainerStatuses) > 0 {
		status := pod.Status.ContainerStatuses[0]
		p.Restarts = int(status.RestartCount)
		ended := status.State.Terminated
		if ended == nil {
			ended = status.LastTerminationState.Terminated
		} else {
			policy := domain.Container{RestartPolicy: domainRestartPolicy(pod.Spec.RestartPolicy)}
			p.Finished = !policy.RestartsAfter(int(ended.ExitCode))
		}
		if ended != nil {
			p.Exit = &domain.ContainerExit{Code: int(ended.ExitCode), Message: exitMessage(ended), FinishedAt: ended.FinishedAt.Time}
		}
		if waiting := status.State.Waiting; waiting != nil {
			p.Waiting, p.Message = waiting.Reason, runtimeMessage(waiting.Message)
		}
		if running := status.State.Running; running != nil {
			p.Running = true
			p.StartedAt = timePointer(running.StartedAt)
		} else if ended != nil {
			p.StartedAt = timePointer(ended.StartedAt)
		}
	}
	// The kubelet gives a reason only when it ended the pod itself. A pod that has failed without ever running its
	// container was ended too.
	if pod.Status.Phase == corev1.PodFailed && (pod.Status.Reason != "" || !p.Finished) {
		p.Failed, p.Running, p.Finished = true, false, false
		p.FailureReason, p.Message = pod.Status.Reason, pod.Status.Message
	}
	return p
}

func timePointer(t metav1.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t.Time
}

func domainRestartPolicy(policy corev1.RestartPolicy) string {
	for name, value := range kubernetesRestartPolicy {
		if value == policy {
			return name
		}
	}
	return domain.RestartAlways
}

// exitMessage is what is worth telling about an exit besides its code, such as OOMKilled.
func exitMessage(ended *corev1.ContainerStateTerminated) string {
	reason := ended.Reason
	if reason == "Completed" || reason == "Error" {
		reason = ""
	}
	return strings.Trim(reason+": "+strings.TrimSpace(runtimeMessage(ended.Message)), ": ")
}

// agentMessage finds what went wrong in an error of Kata, which wraps it in stack traces:
// ... Status { code: INTERNAL, message: \"the file /app was not found\\n\\nStack backtrace: ...
var agentMessage = regexp.MustCompile(`message: \\*"(.+?)(?:\\+n|\\*")`)

func runtimeMessage(text string) string {
	if found := agentMessage.FindStringSubmatch(text); found != nil {
		return found[1]
	}
	text, _, _ = strings.Cut(text, "Stack backtrace:")
	return strings.TrimSpace(text)
}

// Logs returns the last lines of a container's current run, and with follow what comes after them until the
// container ends or ctx does.
func (c *ContainerCluster) Logs(ctx context.Context, id string, follow bool) (io.ReadCloser, error) {
	lines := containerLogLines
	stream, err := c.client.CoreV1().Pods(c.namespace).GetLogs(containerPodName(id), &corev1.PodLogOptions{
		Container: userContainer, TailLines: &lines, Follow: follow,
	}).Stream(ctx)
	// The kubelet refuses the logs of a container that has not started yet as a bad request.
	if apierrors.IsNotFound(err) || apierrors.IsBadRequest(err) {
		return nil, fmt.Errorf("%w: %v", ErrContainerNotRunning, err)
	}
	return stream, err
}
