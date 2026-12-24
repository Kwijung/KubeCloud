package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func validContainer() ContainerInput {
	return ContainerInput{Name: " web ", Image: " nginx:1.27 ", CPUMillis: 500, MemoryBytes: 1 << 30, SubnetID: "s"}
}

func TestNormalizeContainerInput(t *testing.T) {
	got, err := NormalizeContainerInput(validContainer())
	if err != nil || got.Name != "web" || got.Image != "nginx:1.27" || got.RestartPolicy != "always" || got.Command == nil || got.Env == nil {
		t.Fatalf("defaults: %+v %v", got, err)
	}
	many := func(n int) (env []EnvVar) {
		for i := range n {
			env = append(env, EnvVar{Name: fmt.Sprintf("V%d", i)})
		}
		return env
	}
	good := map[string]func(*ContainerInput){
		"smallest":      func(c *ContainerInput) { c.CPUMillis, c.MemoryBytes = 250, 256<<20 },
		"largest":       func(c *ContainerInput) { c.CPUMillis, c.MemoryBytes = 8000, 32<<30 },
		"100 variables": func(c *ContainerInput) { c.Env = many(100) },
		"empty argument and newline": func(c *ContainerInput) {
			c.Command, c.Env = []string{"sh", "-c", "", "a\nb"}, []EnvVar{{"A.b-c_1", "x\ny $(Z) $$"}}
		},
		"digest": func(c *ContainerInput) { c.Image = "ghcr.io/a/b@sha256:" + strings.Repeat("a", 64) },
	}
	for name, change := range good {
		in := validContainer()
		change(&in)
		if _, err := NormalizeContainerInput(in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]func(*ContainerInput){
		"no name":             func(c *ContainerInput) { c.Name = "  " },
		"long name":           func(c *ContainerInput) { c.Name = strings.Repeat("가", 64) },
		"control in name":     func(c *ContainerInput) { c.Name = "a\nb" },
		"no image":            func(c *ContainerInput) { c.Image = " " },
		"space in image":      func(c *ContainerInput) { c.Image = "nginx 1.27" },
		"url as image":        func(c *ContainerInput) { c.Image = "https://ghcr.io/a/b" },
		"no subnet":           func(c *ContainerInput) { c.SubnetID = "" },
		"cpu below":           func(c *ContainerInput) { c.CPUMillis = 249 },
		"cpu above":           func(c *ContainerInput) { c.CPUMillis = 8001 },
		"memory below":        func(c *ContainerInput) { c.MemoryBytes = 256<<20 - 1 },
		"memory above":        func(c *ContainerInput) { c.MemoryBytes = 32<<30 + 1 },
		"policy":              func(c *ContainerInput) { c.RestartPolicy = "Always" },
		"empty program":       func(c *ContainerInput) { c.Command = []string{" "} },
		"nul in command":      func(c *ContainerInput) { c.Command = []string{"a\x00"} },
		"nul in value":        func(c *ContainerInput) { c.Env = []EnvVar{{"A", "\x00"}} },
		"variable name":       func(c *ContainerInput) { c.Env = []EnvVar{{"1A", ""}} },
		"variable with equal": func(c *ContainerInput) { c.Env = []EnvVar{{"A=B", ""}} },
		"variable twice":      func(c *ContainerInput) { c.Env = []EnvVar{{"A", "1"}, {"A", "2"}} },
		"101 variables":       func(c *ContainerInput) { c.Env = many(101) },
		"too much text":       func(c *ContainerInput) { c.Env = []EnvVar{{"A", strings.Repeat("x", 64<<10)}} },
	}
	for name, change := range bad {
		in := validContainer()
		change(&in)
		if _, err := NormalizeContainerInput(in); !errors.Is(err, ErrInvalidContainer) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNormalizeContainerInputLeavesItsArgument(t *testing.T) {
	in := validContainer()
	in.Command = []string{"a"}
	out, _ := NormalizeContainerInput(in)
	out.Command[0] = "b"
	if !slices.Equal(in.Command, []string{"a"}) || in.Name != " web " {
		t.Errorf("changed its argument: %+v", in)
	}
}

func TestContainerState(t *testing.T) {
	now := time.Now()
	exit := func(code int) *ContainerExit { return &ContainerExit{Code: code, Message: "m", FinishedAt: now} }
	running := Container{Generation: 2, Launched: true, RestartPolicy: RestartAlways}
	with := func(change func(*Container)) Container { c := running; change(&c); return c }
	never := with(func(c *Container) { c.RestartPolicy = RestartNever })
	for _, test := range []struct {
		name           string
		c              Container
		pod            *ContainerPod
		status, reason string
		exit           int // -1 for none
	}{
		{"new", with(func(c *Container) { c.Launched = false }), nil, "Creating", "", -1},
		{"scheduled", running, &ContainerPod{Generation: 2, Waiting: "ContainerCreating"}, "Creating", "", -1},
		{"runs", running, &ContainerPod{Generation: 2, Running: true, StartedAt: &now}, "Running", "", -1},
		{"runs again", running, &ContainerPod{Generation: 2, Running: true, Restarts: 3, Exit: exit(1)}, "Running", "", 1},
		{"waits to run again", running, &ContainerPod{Generation: 2, Waiting: "CrashLoopBackOff", Exit: exit(1)}, "Restarting", "", 1},
		{"just ended", running, &ContainerPod{Generation: 2, Exit: exit(0)}, "Restarting", "", 0},
		{"ended for good", never, &ContainerPod{Generation: 2, Exit: exit(3), Finished: true}, "Exited", "", 3},
		{"no such image", running, &ContainerPod{Generation: 2, Waiting: "ImagePullBackOff", Message: "x"}, "Error", ReasonImagePullFailed, -1},
		{"bad image name", running, &ContainerPod{Generation: 2, Waiting: "InvalidImageName"}, "Error", ReasonImagePullFailed, -1},
		{"cannot start", running, &ContainerPod{Generation: 2, Waiting: "CreateContainerError"}, "Error", ReasonStartFailed, -1},
		{"no node", running, &ContainerPod{Generation: 2, Unschedulable: "0/3 nodes"}, "Error", ReasonNoCapacity, -1},
		{"disk full", running, &ContainerPod{Generation: 2, Failed: true, Message: "Pod ephemeral local storage usage exceeds"}, "Error", ReasonDiskLimit, -1},
		{"evicted", never, &ContainerPod{Generation: 2, Failed: true, Message: "node was low on memory"}, "Error", ReasonEvicted, -1},
		{"node disk full", running, &ContainerPod{Generation: 2, Failed: true, Message: "The node was low on resource: ephemeral-storage. "}, "Error", ReasonEvicted, -1},
		{"ended, pod gone since", with(func(c *Container) { c.RestartPolicy, c.Ended = RestartNever, new(int) }), nil, "Exited", "", 0},
		{"ended, pod goes", with(func(c *Container) { c.Ended = new(int) }), &ContainerPod{Generation: 2, Terminating: true}, "Exited", "", 0},
		{"pod gone, runs again", running, nil, "Creating", "", -1},
		{"pod gone, never", never, nil, "Error", ReasonLost, -1},
		{"not launched, never", with(func(c *Container) { c.Launched, c.RestartPolicy = false, RestartNever }), nil, "Creating", "", -1},
		{"restart asked", running, &ContainerPod{Generation: 1, Running: true}, "Restarting", "", -1},
		{"old pod stops", running, &ContainerPod{Generation: 2, Running: true, Terminating: true}, "Restarting", "", -1},
		{"stops", with(func(c *Container) { c.Stopped = true }), &ContainerPod{Generation: 2, Running: true}, "Stopping", "", -1},
		{"stopped", with(func(c *Container) { c.Stopped = true }), nil, "Stopped", "", -1},
		{"deleting", with(func(c *Container) { c.Stopped, c.Deleting = true, true }), &ContainerPod{Generation: 2, Running: true}, "Deleting", "", -1},
	} {
		c := test.c
		c.Reason, c.RestartCount = "stale", 9
		c.SetState(test.pod)
		code := -1
		if c.ExitCode != nil {
			code = *c.ExitCode
		}
		if c.Status != test.status || c.Reason != test.reason || code != test.exit {
			t.Errorf("%s: %s %q exit %d", test.name, c.Status, c.Reason, code)
		}
		if c.Reason == ReasonImagePullFailed && c.Message != "" {
			t.Errorf("%s: tells what the registry said", test.name)
		}
		if test.pod == nil && c.RestartCount != 0 {
			t.Errorf("%s: kept the old restart count", test.name)
		}
	}
}
