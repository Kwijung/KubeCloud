# Containers Backend Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Users run a single image in their VPC through the API: create, start, stop, restart, change image, logs, shell, floating IP and load balancer target.

**Architecture:** The database holds what a user wants (`desired`, `generation`, `deleting`). Requests save that and return; `ContainerSync` brings the cluster there in short steps that never wait for a pod, each under the VPC lock. Status is derived from the record and the pod by one pure function.

**Tech Stack:** Go, chi, pgx, client-go (typed clientset, `remotecommand`), gorilla/websocket, kube-ovn, Kata.

**Spec:** `docs/superpowers/specs/2026-12-24-container-design.md`

## Global Constraints

- Pods are in `kloudia-containers` (`KLOUDIA_CONTAINER_NAMESPACE`), named `kloudia-ctr-<id>`, runtime class `kata-qemu` (`KLOUDIA_CONTAINER_RUNTIME_CLASS`). NADs stay in `kloudia-vms`.
- No service account token, service links, privileged mode, host network or host paths. Namespace enforces Pod Security `baseline`.
- 250–8000 mCPU, 256 MiB–32 GiB, requests = limits, disk 10 GiB fixed, up to 100 environment variables.
- `restartPolicy`: `always` (default) / `on_failure` / `never`. Statuses: `Creating` `Running` `Restarting` `Exited` `Stopping` `Stopped` `Error` `Deleting`.
- Image pull policy `Always`. Grace period 10 seconds.
- The old pod is gone before a new one is created. The address is freed only after the pod is gone.
- Deleting takes the container off its floating IP and load balancers first.
- New tables only, no change to existing ones, so that `scripts/db-tables.sh` notices a rollback.
- Lock order: VPC lock, then database rows subnet → network → container.

## Review Focus

- `$` in a command or environment value (`pa$$word`, `$(HOME)`): the container gets it exactly as typed. Kubernetes expands both.
- A container deleted, stopped or changed while its old pod is still stopping: never two pods, never an old image left running.
- A load balancer listener changed by a client that only knows `vmIds`: container targets are replaced as the request says, and undoing a failed change brings them back.
- A pod evicted over and over: the wait between pods grows from 10 seconds to 5 minutes, and a request by the user skips it.
- A browser that disappears without closing the console: the shell's stream ends within a minute.

## Files

| File | Responsibility |
|---|---|
| `backend/internal/domain/container.go` | types, `NormalizeContainerInput`, `Container.SetState` |
| `backend/internal/store/container.go` | tables `containers`, `container_security_groups`, `load_balancer_container_targets` |
| `backend/internal/kubevirt/container.go` | pod manifest, pod reading, create/delete, groups, logs |
| `backend/internal/kubevirt/container_console.go` | shell over WebSocket |
| `backend/internal/httpapi/container_routes.go` | requests |
| `backend/internal/httpapi/container_sync.go` | loop and single step |
| `deploy/dev/kloudia.yaml`, `deploy/kvirt/containers.yaml` | namespace, RBAC; runtime class |
| `backend/e2e/container_test.go` | cluster test |

---

### Task 1: Domain

**Files:** Create `internal/domain/container.go`, `container_test.go`.

**Produces:**

```go
type EnvVar struct{ Name, Value string }            // json name, value
type ContainerInput struct { Name, Image string; CPUMillis, MemoryBytes int64; SubnetID string; SecurityGroupIDs []string; RestartPolicy string; Command []string; Env []EnvVar }
func NormalizeContainerInput(in ContainerInput) (ContainerInput, error) // wraps ErrInvalidContainer
func NormalizeContainerImage(image string) (string, error)
type Container struct { ... Desired string /* running|stopped */; Deleting, Launched bool; Generation int; PodName string } // the last five json:"-"
type ContainerPod struct { Generation int; Terminating bool; Phase, Reason, Message string; Unschedulable string; Waiting *ContainerWaiting; Running *time.Time; Exit, LastExit *ContainerExit; Restarts int }
func (c *Container) SetState(pod *ContainerPod)     // nil: no pod
```

- [ ] Tests: defaults and every limit of `NormalizeContainerInput` (NUL bytes, duplicate and malformed variable names, 101 variables, image with a space); a table for `SetState` with one row per line of the spec's status table, plus old generation, evicted under each policy, and lost under `never`.
- [ ] Implement, `go test ./internal/domain`, commit.

`SetState`: deleting → `Deleting`; desired stopped → `Stopping` with a pod, `Stopped` without; no pod → `Error`/`LOST` when launched and `never`, else `Creating`; terminating or older generation → `Restarting`; pod reason set and phase `Failed` → `Error`/`DISK_LIMIT` or `EVICTED`; unschedulable → `Error`/`NO_CAPACITY`; waiting on image reasons → `Error`/`IMAGE_PULL_FAILED`; on create/config reasons → `Error`/`START_FAILED`; `CrashLoopBackOff` or an exit the policy restarts → `Restarting`; other exit → `Exited`; running → `Running`.

### Task 2: Store

**Files:** Create `internal/store/container.go`, `container_test.go`. Modify `postgres.go` (schema), `network.go` (`ErrSubnetHasContainers`), `load_balancer.go`, `floating_ip.go`, `security_group.go`, `domain/load_balancer.go`, `domain/security_group.go`.

**Produces:**

```go
CreateContainer(ctx, projectID, privateIP string, in domain.ContainerInput) (domain.Container, error)
ListContainers(ctx, projectID, networkID string) ([]domain.Container, error)
ListAllContainers(ctx) ([]domain.Container, error)
GetContainer(ctx, projectID, id string) (domain.Container, error)
SetContainerDesired(ctx, projectID, id, desired string, renew bool) (domain.Container, error) // renew: next generation
SetContainerImage(ctx, projectID, id, image string) (domain.Container, error)                 // next generation
SetContainerSecurityGroups(ctx, projectID, id string, groupIDs []string) ([]domain.SecurityGroupRef, error)
MarkContainerLaunched(ctx, id string, generation int) error
MarkContainerDeleting(ctx, projectID, id string) error
DeleteContainer(ctx, projectID, id string) error
ListLoadBalancersOfContainer / RemoveLoadBalancerContainer
ListSubnetReservedIPs(ctx, subnetID string) ([]string, error) // replaces ListSubnetLoadBalancerIPs
domain.LoadBalancerTarget.ContainerID, .ContainerName, .ID(); LoadBalancerListenerInput.ContainerIDs
domain.SecurityGroup.ContainerCount; ListSecurityGroupContainers
```

- [ ] Tests against Postgres: lifecycle; name taken ignoring case; group of another VPC refused; subnet, group deletion refused while used; a deleting container cannot be changed, targeted or given a floating IP; targets of both kinds round-trip through replace; reserved addresses hold both kinds.
- [ ] Implement, run with podman Postgres, commit.

### Task 3: Cluster

**Files:** Create `internal/kubevirt/container.go`, `container_console.go` and tests. Modify `load_balancer.go` (`ReserveSubnetIP`, `ReleaseSubnetIP`), `load_balancer_config.go`, `load_balancer_status.go`, `config.go`.

**Produces:**

```go
func NewContainerCluster(cfg ContainerConfig, kubeconfigPath string) (*ContainerCluster, error)
Available(ctx) (bool, error)
Pods(ctx, projectID string) (map[string]domain.ContainerPod, error) // all projects when empty
Pod(ctx, id string) (*domain.ContainerPod, error)
CreatePod(ctx, c domain.Container, subnet domain.Subnet) error
DeletePod(ctx, id string) error // does not wait; gone is no error
SetSecurityGroups(ctx, id string, subnet domain.Subnet, groups []domain.SecurityGroupRef) error
Logs(ctx, id string, follow bool) (io.ReadCloser, error)
StreamConsole(w, r, id string) error
```

- [ ] Tests: manifest (security fields, `$` escaping, annotations with the NAD's namespace, no groups never happens), pod to `ContainerPod` for the JSON seen on the cluster, fake clientset for the rest, a console over a fake executor (resize message, close on no shell).
- [ ] Implement, commit.

Console: binary messages are keystrokes and output, a text message `{"cols":80,"rows":24}` is a resize. It runs `/bin/sh -c 'command -v bash >/dev/null && exec bash; exec sh'`. Close code 4404 when the image has no shell. Ping every 20 seconds, gone after 50.

### Task 4: API and loop

**Files:** Create `internal/httpapi/container_routes.go`, `container_sync.go` and tests. Modify `router.go`, `load_balancer_routes.go`, `load_balancer_sync.go`, `floating_ip_routes.go`, `security_group_routes.go`, `cmd/api/main.go`.

**Consumes:** Tasks 1–3. **Produces:** the spec's endpoints; `httpapi.NewServer(deps) (http.Handler, *LoadBalancerSync, *ContainerSync)`.

- [ ] Tests with fakes: create picks a free address and rolls back when the cluster refuses it; stop, start, restart and image change go through "old pod gone, then new pod"; delete order (floating IP, targets, pod, address, record); failures at each step leave a state the loop finishes; backoff; groups undone on failure; logs and console refused without a running pod; health.
- [ ] Implement, commit.

One step, under the VPC lock, on a freshly read record: deleting → delete pod, or when gone release the address and delete the record; stopped → delete pod; running → delete a pod that is finished by eviction (not `never`) or of an older generation; create one when there is none, unless launched and `never`. A request wakes the loop for its container, which repeats the step every second until settled or a minute has passed.

### Task 5: Deployment and cluster test

**Files:** `deploy/dev/kloudia.yaml`, `deploy/kvirt/containers.yaml`, `deploy/kvirt/kustomization.yaml`, `backend/e2e/container_test.go`, `README`/docs that list settings.

- [ ] RBAC: ClusterRole gains `runtimeclasses` get; Role in `kloudia-containers` with pods get/list/create/patch/delete, `pods/log` get, `pods/exec` get/create.
- [ ] e2e: create, reach it from a VM and back, load balancer with a container target, `$` in a variable, restart keeps the address, image change, wrong image → `Error` → right image → `Running`, shell with resize, logs follow, stop/start, delete frees the address. Floating IP when the cluster has a range.
- [ ] `scripts/kvirt.sh try` on 140.99, run the new test and the existing load balancer, floating IP and security group tests, `done`.
