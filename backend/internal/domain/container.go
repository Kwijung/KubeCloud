package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FloatingIPTargetContainer is the target type of a floating IP attached to a container.
const FloatingIPTargetContainer = "container"

const (
	RestartAlways    = "always"
	RestartOnFailure = "on_failure"
	RestartNever     = "never"
)

const (
	ContainerCreating   = "Creating"
	ContainerRunning    = "Running"
	ContainerRestarting = "Restarting"
	ContainerExited     = "Exited"
	ContainerStopping   = "Stopping"
	ContainerStopped    = "Stopped"
	ContainerError      = "Error"
	ContainerDeleting   = "Deleting"
)

// Reasons say why a container is in status Error.
const (
	ReasonImagePullFailed = "IMAGE_PULL_FAILED"
	ReasonStartFailed     = "START_FAILED"
	ReasonNoCapacity      = "NO_CAPACITY"
	ReasonDiskLimit       = "DISK_LIMIT"
	ReasonEvicted         = "EVICTED"
	ReasonLost            = "LOST"
)

const (
	// ContainerDiskBytes is the disk every container gets. What it writes there goes when it stops.
	ContainerDiskBytes = int64(10) << 30

	MinContainerCPUMillis   = 250
	MaxContainerCPUMillis   = 8000
	MinContainerMemoryBytes = int64(256) << 20
	MaxContainerMemoryBytes = int64(32) << 30

	maxContainerName     = 63
	maxContainerImage    = 512
	maxContainerEnv      = 100
	maxContainerArgs     = 100
	maxContainerTextSize = 64 << 10
)

// ErrInvalidContainer is returned for a malformed container; the wrapping error says what is wrong.
var ErrInvalidContainer = errors.New("invalid container")

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ContainerInput is a container as a caller describes it.
type ContainerInput struct {
	Name             string   `json:"name"`
	Image            string   `json:"image"`
	CPUMillis        int64    `json:"cpuMillis"`
	MemoryBytes      int64    `json:"memoryBytes"`
	SubnetID         string   `json:"subnetId"`
	SecurityGroupIDs []string `json:"securityGroupIds"`
	RestartPolicy    string   `json:"restartPolicy"`
	// Command replaces the image's entrypoint and arguments; empty keeps them.
	Command []string `json:"command"`
	Env     []EnvVar `json:"env"`
}

// Container runs one image on a subnet. It keeps its private IP until it is deleted.
type Container struct {
	ID            string   `json:"id"`
	ProjectID     string   `json:"projectId"`
	NetworkID     string   `json:"networkId"`
	NetworkName   string   `json:"networkName"`
	SubnetID      string   `json:"subnetId"`
	SubnetName    string   `json:"subnetName"`
	SubnetType    string   `json:"subnetType"`
	Name          string   `json:"name"`
	Image         string   `json:"image"`
	CPUMillis     int64    `json:"cpuMillis"`
	MemoryBytes   int64    `json:"memoryBytes"`
	DiskBytes     int64    `json:"diskBytes"`
	PrivateIP     string   `json:"privateIp"`
	RestartPolicy string   `json:"restartPolicy"`
	Command       []string `json:"command"`
	Env           []EnvVar `json:"env"`
	// SecurityGroups are the groups attached to it, always at least one.
	SecurityGroups []SecurityGroupRef `json:"securityGroups"`
	// FloatingIP is nil when none is attached.
	FloatingIP *FloatingIPRef `json:"floatingIp"`
	CreatedAt  time.Time      `json:"createdAt"`

	// The rest comes from SetState.
	Status string `json:"status"`
	// Reason is set in status Error. Message is the cluster's own wording, for looking a problem up.
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// ExitCode is that of the last run that ended, nil when none did since the container was last started.
	ExitCode     *int       `json:"exitCode"`
	RestartCount int        `json:"restartCount"`
	StartedAt    *time.Time `json:"startedAt"`
	FinishedAt   *time.Time `json:"finishedAt"`

	// Stopped says that the user wants it stopped.
	Stopped bool `json:"-"`
	// Deleting is set once deleting was requested. Such a container cannot be changed any more.
	Deleting bool `json:"-"`
	// Generation goes up when the container has to start afresh. A pod of an older one is replaced.
	Generation int `json:"-"`
	// Launched says that this generation has had a pod.
	Launched bool `json:"-"`
	// Ended is the exit code this generation finished with, nil when it has not. The pod may be gone since.
	Ended *int `json:"-"`
}

// ContainerPod is what the cluster says about a container's pod.
type ContainerPod struct {
	Generation  int
	Terminating bool
	// Failed is set when the pod was ended from outside, by an eviction for example, and will not run again.
	Failed        bool
	FailureReason string
	// Unschedulable is why no node takes the pod, empty when one did.
	Unschedulable string
	// Waiting is why the container does not run yet, or not any more, such as ImagePullBackOff.
	Waiting string
	Message string
	Running bool
	// StartedAt is when the current run began.
	StartedAt *time.Time
	// Exit is the last run that ended. Finished says that no other follows it.
	Exit     *ContainerExit
	Finished bool
	Restarts int
}

type ContainerExit struct {
	Code       int
	Message    string
	FinishedAt time.Time
}

// envName is what Kubernetes takes as an environment variable name.
var envName = regexp.MustCompile(`^[-._a-zA-Z][-._a-zA-Z0-9]*$`)

// NormalizeContainerImage checks an image address as far as a registry does not have to.
func NormalizeContainerImage(image string) (string, error) {
	image = strings.TrimSpace(image)
	if image == "" || len(image) > maxContainerImage || !utf8.ValidString(image) ||
		strings.ContainsFunc(image, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", fmt.Errorf("%w: image must be an image address of at most %d characters, such as nginx:1.27", ErrInvalidContainer, maxContainerImage)
	}
	if strings.Contains(image, "://") {
		return "", fmt.Errorf("%w: image is an address without http:// or https://, such as ghcr.io/acme/api:2.4.0", ErrInvalidContainer)
	}
	return image, nil
}

// NormalizeContainerInput validates a container and fills its defaults. It returns a new value.
func NormalizeContainerInput(in ContainerInput) (ContainerInput, error) {
	invalid := func(format string, args ...any) (ContainerInput, error) {
		return ContainerInput{}, fmt.Errorf("%w: %s", ErrInvalidContainer, fmt.Sprintf(format, args...))
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maxContainerName || !plainText(in.Name) || strings.ContainsFunc(in.Name, unicode.IsControl) {
		return invalid("name must be 1 to %d characters", maxContainerName)
	}
	var err error
	if in.Image, err = NormalizeContainerImage(in.Image); err != nil {
		return ContainerInput{}, err
	}
	if in.SubnetID == "" {
		return invalid("subnetId is required")
	}
	if in.CPUMillis < MinContainerCPUMillis || in.CPUMillis > MaxContainerCPUMillis {
		return invalid("cpuMillis must be %d to %d", MinContainerCPUMillis, MaxContainerCPUMillis)
	}
	if in.MemoryBytes < MinContainerMemoryBytes || in.MemoryBytes > MaxContainerMemoryBytes {
		return invalid("memoryBytes must be %d to %d", MinContainerMemoryBytes, MaxContainerMemoryBytes)
	}
	switch in.RestartPolicy {
	case "":
		in.RestartPolicy = RestartAlways
	case RestartAlways, RestartOnFailure, RestartNever:
	default:
		return invalid("restartPolicy must be %s, %s or %s", RestartAlways, RestartOnFailure, RestartNever)
	}
	if len(in.Command) > maxContainerArgs {
		return invalid("command takes at most %d parts", maxContainerArgs)
	}
	size := 0
	for _, part := range in.Command {
		if !plainText(part) {
			return invalid("command must be text")
		}
		size += len(part)
	}
	if len(in.Command) > 0 && strings.TrimSpace(in.Command[0]) == "" {
		return invalid("command must begin with a program")
	}
	in.Command = append([]string{}, in.Command...)
	if len(in.Env) > maxContainerEnv {
		return invalid("env takes at most %d variables", maxContainerEnv)
	}
	seen := map[string]bool{}
	for _, e := range in.Env {
		if !envName.MatchString(e.Name) {
			return invalid("%q is not a valid environment variable name", e.Name)
		}
		if seen[e.Name] {
			return invalid("environment variable %s is given twice", e.Name)
		}
		seen[e.Name] = true
		if !plainText(e.Value) {
			return invalid("the value of %s must be text", e.Name)
		}
		size += len(e.Name) + len(e.Value)
	}
	if size > maxContainerTextSize {
		return invalid("command and env together take at most %d KB", maxContainerTextSize>>10)
	}
	in.Env = append([]EnvVar{}, in.Env...)
	return in, nil
}

// plainText says whether the database and a process's environment can hold s.
func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// RestartsAfter says whether the restart policy runs the container again after it ended with code.
func (c Container) RestartsAfter(code int) bool {
	return c.RestartPolicy == RestartAlways || c.RestartPolicy == RestartOnFailure && code != 0
}

// Current says whether a pod is the one that should run now.
func (c Container) Current(pod *ContainerPod) bool {
	return pod != nil && !pod.Terminating && pod.Generation == c.Generation
}

// SetState fills in the status and what belongs to it from the container's pod, nil when it has none.
func (c *Container) SetState(pod *ContainerPod) {
	c.Reason, c.Message, c.ExitCode, c.RestartCount, c.StartedAt, c.FinishedAt = "", "", nil, 0, nil, nil
	fail := func(reason, message string) { c.Status, c.Reason, c.Message = ContainerError, reason, message }
	switch {
	case c.Deleting:
		c.Status = ContainerDeleting
		return
	case c.Stopped:
		c.Status = ContainerStopped
		if pod != nil {
			c.Status = ContainerStopping
		}
		return
	case c.Ended != nil && !c.Current(pod): // its pod is gone or goes
		code := *c.Ended
		c.Status, c.ExitCode = ContainerExited, &code
		return
	case pod == nil && c.Launched && c.RestartPolicy == RestartNever:
		fail(ReasonLost, "")
		return
	case pod == nil:
		c.Status = ContainerCreating
		return
	case !c.Current(pod):
		c.Status = ContainerRestarting
		return
	}
	c.RestartCount, c.StartedAt = pod.Restarts, pod.StartedAt
	if pod.Exit != nil {
		code, finished := pod.Exit.Code, pod.Exit.FinishedAt
		c.ExitCode, c.FinishedAt = &code, &finished
	}
	switch {
	case pod.Failed:
		reason := ReasonEvicted
		// "The node was low on resource: ephemeral-storage" is about the disk of the node.
		if strings.Contains(pod.Message, "ephemeral") && !strings.HasPrefix(pod.Message, "The node was low") {
			reason = ReasonDiskLimit
		}
		fail(reason, pod.Message)
	case pod.Running:
		c.Status = ContainerRunning
	case pod.Finished:
		c.Status = ContainerExited
		c.Message = pod.Exit.Message
	case pod.Unschedulable != "":
		fail(ReasonNoCapacity, pod.Unschedulable)
	case imagePullReasons[pod.Waiting]:
		// Without the message: it tells what the node got from any address given as an image.
		fail(ReasonImagePullFailed, "")
	case startReasons[pod.Waiting]:
		fail(ReasonStartFailed, pod.Message)
	case pod.Exit != nil:
		c.Status = ContainerRestarting
		c.Message = pod.Exit.Message
	default:
		c.Status = ContainerCreating
	}
}

var (
	imagePullReasons = map[string]bool{"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true, "ImageInspectError": true, "ErrImageNeverPull": true, "RegistryUnavailable": true}
	startReasons     = map[string]bool{"CreateContainerConfigError": true, "CreateContainerError": true, "RunContainerError": true, "PreCreateHookError": true}
)
