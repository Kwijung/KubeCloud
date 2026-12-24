# 로드 밸런서 백엔드 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** VPC의 VM들로 TCP 연결을 나눠 보내는 로드 밸런서를 API로 만들고, 플로팅 IP로 외부에 열 수 있게 한다.

**Architecture:** DB가 정본이다. 로드 밸런서마다 VPC 서브넷만 가진 HAProxy 파드 하나를 고정 IP로 띄운다. 설정은 `ConfigMap`과 파드 어노테이션으로 전하고, 대상 상태는 파드 로그로 읽는다.

**Tech Stack:** Go 1.25, chi, pgx v5, client-go dynamic, kube-ovn 1.16.14, HAProxy 3.4.10

**Spec:** `docs/superpowers/specs/2026-12-23-load-balancer-design.md`

## Global Constraints

- 새 Go 의존성 없음. API 필드는 설계 5절 그대로.
- `algorithm`: `round_robin`(기본) / `least_connections` / `source_ip` → HAProxy `roundrobin` / `leastconn` / `source`.
- 리스너 1~10개, 리스너마다 대상 0~50개. 상태 확인 `check inter 5s fall 3 rise 2`.
- 이미지 기본값 `docker.io/library/haproxy:3.4.10-alpine`, 환경 변수 `KLOUDIA_LOAD_BALANCER_IMAGE`.
- 파드: root 아님(UID 99), 권한 상승 금지, capabilities 모두 제거, 서비스 계정 토큰 없음, 클러스터 파드 네트워크 없음.
- `pods/exec` 권한을 추가하지 않는다.
- 변경은 모두 VPC 잠금 안에서 `changeContext`로 한다.
- 커밋 끝: `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`

## Review Focus

1. 대상 VM을 지운다 → 클러스터의 VM보다 로드 밸런서 설정에서 먼저 빠진다. 설정 반영에 실패하면 VM을 지우지 않는다 (Task 3).
2. 로드 밸런서가 있는 서브넷에 플로팅 IP를 처음 붙인다 → `excludeIps`에서 로드 밸런서 주소가 사라지지 않는다 (Task 2).
3. API가 다시 뜬다 → `SyncSecurityGroups`가 로드 밸런서의 보안 그룹을 지우지 않는다 (Task 2).
4. 죽은 대상이 있는 상태에서 설정을 바꾼다 → 새 프로세스가 죽은 대상으로 보내지 않는다 (Task 4).
5. 대상이 모두 꺼져 있거나 대상이 없는 리스너 → 만들 수 있고, 설정이 유효하며, 접속은 끊긴다 (Task 2).

---

### Task 1: 도메인과 저장소

**Files:** Create `backend/internal/domain/load_balancer.go`, `load_balancer_test.go`, `backend/internal/store/load_balancer.go`, `load_balancer_test.go`; Modify `store/postgres.go`(스키마), `store/network.go`(DeleteSubnet), `store/floating_ip.go`

**Interfaces — Produces:**

```go
type LoadBalancer struct {
    ID, ProjectID, NetworkID, NetworkName, SubnetID, SubnetName, Name string
    PrivateIP string; Status string // Provisioning | Ready
    Listeners []LoadBalancerListener; FloatingIP *FloatingIPRef; CreatedAt time.Time
    OVNName string `json:"-"` // "kloudia-" + ID
}
type LoadBalancerListener struct {
    Port, TargetPort int; Algorithm string; AllowedCIDRs []string; Targets []LoadBalancerTarget
}
type LoadBalancerTarget struct {
    VMID, VMName, PrivateIP, Status string // healthy | unhealthy | unknown
    BlockedBySecurityGroup bool
}
type LoadBalancerListenerInput struct { Port, TargetPort int; Algorithm string; AllowedCIDRs, VMIDs []string }
func NormalizeListeners([]LoadBalancerListenerInput) ([]LoadBalancerListenerInput, error)
func (LoadBalancer) SecurityGroup() SecurityGroupDetail // 인바운드: 리스너 포트 × allowedCidrs, 아웃바운드: all 0.0.0.0/0
func InboundAllowed(groups []SecurityGroupDetail, source netip.Addr, port int) bool // 그룹이 없으면 true
const FloatingIPTargetLoadBalancer = "load_balancer"
```

`Postgres`: `ListLoadBalancers(ctx, projectID, networkID)`, `GetLoadBalancer(ctx, projectID, id)`, `CreateLoadBalancer(ctx, projectID, subnetID, name, privateIP string, []LoadBalancerListenerInput)`, `ReplaceLoadBalancerListeners(ctx, projectID, id, []LoadBalancerListenerInput)`, `DeleteLoadBalancer(ctx, projectID, id) error`, `ListLoadBalancersOfVM(ctx, projectID, vmID)`, `ListAllLoadBalancers(ctx)`, `ListSubnetLoadBalancerIPs(ctx, subnetID) ([]string, error)`, `RemoveLoadBalancerTarget(ctx, projectID, vmID) error`.
오류: `ErrLoadBalancerNameTaken`, `ErrLoadBalancerTarget`(없는 VM이거나 다른 VPC), `ErrInvalidListeners`, `ErrSubnetHasLoadBalancers`, `ErrLoadBalancerIPTaken`.

테이블: `load_balancers`(id `lb-<hex12>`, 이름은 VPC 안에서 대소문자 구분 없이 유일, `UNIQUE(subnet_id, private_ip)`, `subnet_id` FK는 삭제를 막음), `load_balancer_listeners`(`PRIMARY KEY(load_balancer_id, port)`, LB 삭제 시 cascade), `load_balancer_targets`(VM·리스너 삭제 시 cascade).

- [ ] **Step 1: 실패하는 테스트**
  - `TestNormalizeListeners`: 알고리즘 생략→`round_robin`, `allowedCidrs` 생략→`["0.0.0.0/0"]`, `10.0.0.7/24`→`10.0.0.0/24`, VM 중복 제거. 거절: 리스너 0개·11개, 포트 0·65536, 포트 중복, 모르는 알고리즘, IPv6 CIDR, 대상 51개.
  - `TestInboundAllowed`: 그룹 없음→true, `default`만→false, 해당 IP/32·포트→true, 다른 포트→false, 아웃바운드 규칙만→false, 두 그룹 중 하나가 허용→true.
  - 저장소: `TestLoadBalancerLifecycle`, `TestLoadBalancerRefusesVMOfAnotherVPC`, `TestDeleteSubnetRefusedWithLoadBalancer`, `TestDeletingVMRemovesItsTargets`, `TestAttachFloatingIPToLoadBalancer`(이름이 LB 이름으로 나오고, 없는 LB면 `ErrFloatingIPTargetGone`).
- [ ] **Step 2:** 실패 확인. 저장소 테스트는 podman으로 띄운 `postgres:16`에 `KLOUDIA_STORE_TEST_DATABASE_URL`을 준다.
- [ ] **Step 3:** 구현
- [ ] **Step 4:** `go test ./internal/domain ./internal/store` 통과(저장소 테스트가 건너뛰어지지 않았는지 `-v`로 확인), 커밋

### Task 2: 클러스터 반영

**Files:** Create `backend/internal/kubevirt/load_balancer.go`, `load_balancer_config.go`, `load_balancer_status.go`와 각 `_test.go`; Modify `network_manifest.go`(BuildSubnetResource), `network_provisioner.go`, `floating_ip.go`(excludeIps patch), `deploy/dev/kloudia.yaml`

**Interfaces:**
- Consumes: Task 1의 타입, `BuildSecurityGroupResource`, `nadProvider`, `Applier.{Apply,Patch,PatchPods,Delete,DeleteAndWait}`.
- Produces:

```go
func BuildLoadBalancerConfig(lb domain.LoadBalancer) string // Targets[].PrivateIP가 빈 대상은 뺀다
func BuildSubnetResource(namespace, ovnVPCName string, subnet domain.Subnet, reserved ...string) map[string]any
func (p *NetworkProvisioner) UseLoadBalancers(image string, ips func(ctx context.Context, subnetID string) ([]string, error))
func (p *NetworkProvisioner) ApplyLoadBalancer(ctx context.Context, lb domain.LoadBalancer, subnet domain.Subnet, ovnVPCName string) error
func (p *NetworkProvisioner) DeleteLoadBalancer(ctx context.Context, lb domain.LoadBalancer, subnet domain.Subnet, ovnVPCName string) error
func (r *StatusReader) SubnetAddresses(ctx context.Context, subnet domain.Subnet) (map[string]bool, error) // ips.kubeovn.io
func (r *StatusReader) LoadBalancerState(ctx context.Context, lb domain.LoadBalancer) (ready bool, targets map[string]string, err error) // key "포트/VM ID"
func PickLoadBalancerIP(subnet domain.Subnet, used map[string]bool) (string, error)
```

정한 것:
- `PickLoadBalancerIP`는 위에서부터 고른다. 마지막 두 주소와 게이트웨이를 피한다. kube-ovn이 아래에서부터 나눠 주므로 충돌이 적다.
- 적용 순서: `excludeIps` patch → 보안 그룹 → `ConfigMap` → `Deployment` → 파드 어노테이션 `kloudia.io/config-hash`. 해시를 `Deployment` 템플릿에 넣지 않는다(파드가 다시 떠서 끊긴다).
- 삭제 순서: `Deployment` → 파드가 사라질 때까지 대기 → `ConfigMap` → 보안 그룹 → `excludeIps`에서 제거.
- HAProxy 관리 소켓은 `ipv4@127.0.0.1:9999`. 이미지에 유닉스 소켓용 도구가 없고 busybox `nc`는 있다. 다시 읽히기 직전에 `show servers state`를 파일로 저장하고 설정에 `server-state-file`과 `load-server-state-from-file global`을 넣는다.
- 파드는 5초마다 `show stat`에서 서버 줄을 `KLB <포트>/<VM ID> <UP|DOWN|...>` 형식으로 출력한다. 읽는 쪽은 로그 마지막 200줄에서 키마다 가장 나중 값을 쓴다. `UP`으로 시작→`healthy`, `DOWN`으로 시작→`unhealthy`, 그 외→`unknown`.
- RBAC: `kloudia-vms` Role에 `configmaps`(get, list, create, update, patch, delete), ClusterRole `kubeovn.io`에 `ips`(get, list).

- [ ] **Step 1: 실패하는 테스트**
  - `TestLoadBalancerConfigAlgorithms`(세 값의 `balance` 줄), `TestLoadBalancerConfigWithoutTargets`(서버 줄 없이 `listen` 블록만), `TestLoadBalancerDeploymentIsConfined`(위 제약의 보안 필드와 kube-ovn 어노테이션, `hostNetwork` 없음)
  - `TestAttachFloatingIPKeepsLoadBalancerAddresses`, `TestApplyLoadBalancerOrder`, `TestDeleteLoadBalancerWaitsForPod`, `TestPickLoadBalancerIP`(/28에서 끝 두 주소·게이트웨이·사용 중 제외, 꽉 차면 오류), `TestParseLoadBalancerState`(다시 읽힌 뒤의 마지막 값 사용)
  - `TestSyncSecurityGroupsKeepsLoadBalancerGroups`: `list`가 `LoadBalancer.SecurityGroup()`을 함께 돌려주면 지워지지 않는다.
- [ ] **Step 2:** 실패 확인 → **Step 3:** 구현 → **Step 4:** `go test ./internal/kubevirt` 통과, 만든 설정을 `podman run --rm haproxy:3.4.10-alpine haproxy -c`로 검사, 커밋

### Task 3: API와 맞추기 루프

**Files:** Create `backend/internal/httpapi/load_balancer_routes.go`, `load_balancer_test.go`; Modify `router.go`(인터페이스, VM·서브넷 삭제), `floating_ip_routes.go`, `config/config.go`, `cmd/api/main.go`, `docs/superpowers/specs/2026-12-23-floating-ip-design.md`(대상 종류)

**Interfaces:**
- Consumes: Task 1·2의 메서드를 `Store`, `NetworkProvisioner`, `NetworkStatusReader` 인터페이스에 더한다(noop 포함).
- Produces: 설계 5절의 경로 다섯 개. `floatingIPRoutes.publicVM`을 `publicTarget(ctx, projectID, kind, id) (floatingTarget, *apiError)`로 바꾼다. `type floatingTarget struct { ID string; Subnet domain.Subnet; PrivateIP string }`.

| 코드 | 상태 | 경우 |
|---|---|---|
| `INVALID_LOAD_BALANCER_REQUEST` | 400 | 이름·서브넷 없음, 리스너 검증 실패 |
| `INVALID_LOAD_BALANCER_TARGET` | 400 | VM이 없거나 다른 VPC에 있음 |
| `LOAD_BALANCER_NOT_FOUND`, `SUBNET_NOT_FOUND` | 404 | |
| `LOAD_BALANCER_NAME_TAKEN` | 409 | |
| `SUBNET_FULL` | 409 | 남은 주소 없음 |
| `SUBNET_HAS_LOAD_BALANCERS` | 409 | 서브넷 삭제 |
| `LOAD_BALANCER_PROVISION_FAILED` | 502 | 반영 실패. DB를 되돌린다. VM 삭제에서도 나오며 VM은 남는다 |

- 만들기: 주소 고르기 → DB → 반영. 반영에 실패하면 클러스터 자원과 DB 행을 지운다.
- 리스너 교체 실패: 이전 리스너를 저장하고 다시 반영한다.
- VM 삭제: 기존 `lockForDelete` 안에서 `RemoveLoadBalancerTarget` → 해당 로드 밸런서 반영 → VM 삭제.
- 맞추기 루프: 시작할 때 한 번, 그 뒤 15초마다 모든 로드 밸런서의 대상 IP를 읽고, 만든 설정이 마지막에 적용한 것과 다를 때만 VPC 잠금 안에서 반영한다. IP를 읽지 못한 주기에는 아무것도 바꾸지 않는다.

- [ ] **Step 1: 실패하는 테스트:** `TestLoadBalancerRoutes`(정상 흐름과 표의 오류 코드), `TestLoadBalancerCreateFailureLeavesNothing`, `TestReplaceListenersFailureRestores`, `TestDeletingVMRemovesItFromLoadBalancersFirst`(호출 순서), `TestDeletingVMStopsWhenLoadBalancerUpdateFails`, `TestDeletingLoadBalancerDetachesFloatingIPFirst`, `TestFloatingIPAttachesToLoadBalancer`, `TestFloatingIPRefusesPrivateLoadBalancer`(`TARGET_NOT_PUBLIC`), `TestReconcileSkipsWhenAddressesUnreadable`
- [ ] **Step 2:** 실패 확인 → **Step 3:** 구현 → **Step 4:** `go test ./... -race`, `go vet ./...` 통과, 커밋

### Task 4: 클러스터 검증

**Files:** Create `backend/e2e/load_balancer_test.go`; Modify `README.md`, `docs/ui-glossary.md`(리스너, 대상)

kvirt는 다른 세션도 쓴다. 배포와 e2e 전에 `platform-` 임시 자원이 없는지 확인하고, `origin/main`을 합친 뒤 배포한다.

- [ ] **Step 1:** e2e `TestLoadBalancer`: 퍼블릭 서브넷에 VM 2대(대상 포트 22)
  1. `default` 그룹만 있으면 `blockedBySecurityGroup: true`이고 `unhealthy`. 규칙을 더하면 `healthy`.
  2. 세 알고리즘으로 각각 바꿔 접속된다. `source_ip`는 10번 모두 같은 VM으로 간다.
  3. VM 한 대를 끄고 리스너를 바꾼 직후부터 10번 접속이 모두 성공한다(Review Focus 4).
  4. 파드를 지우면 같은 IP로 돌아온다.
  5. 플로팅 IP를 붙이면 VPC 밖에서 접속된다. `allowedCidrs`를 다른 대역으로 바꾸면 막힌다.
  6. VM을 지우면 대상에서 빠지고, 로드 밸런서를 지우면 자원·예약 주소·IP 기록이 남지 않는다.
- [ ] **Step 2:** 배포, e2e 통과, 기존 보안 그룹·플로팅 IP e2e도 통과, `data-qqw`가 그대로인지 확인
- [ ] **Step 3:** 독립 리뷰, 지적 반영, 커밋

화면은 이 계획에 없다. 캔버스에서 디자인을 정한 뒤 따로 계획한다.
