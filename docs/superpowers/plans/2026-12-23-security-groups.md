# 보안 그룹 백엔드 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** VPC 서브넷 VM의 트래픽을 보안 그룹으로 제한하는 DB·API·kube-ovn 연동을 만든다.

**Architecture:** DB가 정본이다. 바꿀 때마다 그룹 전체를 kube-ovn `SecurityGroup`으로 적용하고, 실패하면 DB를 되돌린다. VM 연결은 VM 템플릿·VMI·launcher 파드의 어노테이션이다.

**Tech Stack:** Go 1.25, chi, pgx v5, client-go dynamic, kube-ovn 1.16.14, KubeVirt 1.9.1

**Spec:** `docs/superpowers/specs/2026-12-23-security-groups-design.md`

## Global Constraints

- 규칙은 `ipVersion: ipv4`, `priority: 1`, `policy: allow`만.
- 새 의존성 없음. API JSON 필드와 오류 코드는 설계 4절 그대로.
- 기존 VM은 업그레이드 뒤에도 그룹이 없어야 한다.

## Review Focus

- 서로를 참조하는 그룹이 있는 VPC 삭제 → 삭제된다 (작업 1).
- 규칙을 추가했는데 클러스터 반영 실패 → DB와 클러스터가 이전 상태 (작업 3).
- 그룹 없던 VM에 연결하다 실패 → 다시 그룹 없음 (작업 3).
- 꺼진 VM의 그룹 변경 → 성공하고 다음 부팅에 적용 (작업 2).
- `10.0.1.7/24`처럼 호스트 비트가 있는 CIDR → `10.0.1.0/24`로 저장하고 중복도 이 값으로 판정 (작업 1).

### Task 1: 도메인과 저장소

**Files:** Create `backend/internal/domain/security_group.go`, `backend/internal/store/security_group.go`, `security_group_test.go`; Modify `store/postgres.go`(스키마, CreateVirtualMachine), `store/network.go`(CreateNetwork, DeleteNetwork), `domain/domain.go`

**Produces:** `Postgres`의
`ListSecurityGroups(ctx, projectID, networkID) ([]SecurityGroup, error)`,
`GetSecurityGroup(ctx, projectID, id) (SecurityGroupDetail, error)`,
`ListAllSecurityGroups(ctx) ([]SecurityGroupDetail, error)`,
`CreateSecurityGroup(ctx, projectID, networkID, name, description) (SecurityGroupDetail, error)`,
`DeleteSecurityGroup(ctx, projectID, id) error`,
`AddSecurityGroupRule(ctx, projectID, id, SecurityGroupRuleInput) (SecurityGroupRule, error)`,
`DeleteSecurityGroupRule(ctx, projectID, id, ruleID) (SecurityGroupRule, error)`,
`RestoreSecurityGroupRule(ctx, id, SecurityGroupRule) error`,
`ListSecurityGroupVMs(ctx, projectID, id) ([]SecurityGroupVM, error)`,
`ListVirtualMachineSecurityGroups(ctx, projectID, vmID) ([]SecurityGroupRef, error)`,
`SetVirtualMachineSecurityGroups(ctx, projectID, vmID, ids) ([]SecurityGroupRef, error)`.
`VirtualMachineProvisioningPlan.SecurityGroups []SecurityGroupRef`, `CreateVirtualMachineInput.SecurityGroupIDs []string`.

- [ ] 실패하는 테스트: 규칙 검증 표, `default` 생성·기존 VPC 채우기·스키마 재적용, 중복 규칙, 삭제 거절(default/사용 중/참조), 서로 참조하는 VPC 삭제, VM 생성 시 `default` 자동 연결과 다른 VPC 그룹 거절
- [ ] 구현, `KLOUDIA_STORE_TEST_DATABASE_URL=... go test ./internal/store` 통과, 커밋

### Task 2: kube-ovn 연동

**Files:** Create `backend/internal/kubevirt/security_group.go`, `security_group_test.go`; Modify `manifest.go`, `dynamic_applier.go`, `provisioner.go`(Applier), `network_status.go`, `deploy/dev/kloudia.yaml`

**Produces:** `NetworkProvisioner`의 `ApplySecurityGroup(ctx, SecurityGroupDetail) error`, `DeleteSecurityGroup(ctx, SecurityGroup) error`, `SetVirtualMachineSecurityGroups(ctx, VirtualMachine, Subnet, []SecurityGroupRef) error`, `SyncSecurityGroups(ctx, list func(ctx) ([]SecurityGroupDetail, error)) error`; `StatusReader.VirtualMachineIPs(ctx, projectID) (map[string]string, error)`

- [ ] 실패하는 테스트: 매니페스트, VM 어노테이션, patch 순서(VM→VMI→파드), VMI 없음 허용, 그룹 0개면 키 제거(`nil`), 동기화가 DB에 없는 그룹만 삭제
- [ ] 구현, `go test ./internal/kubevirt` 통과, 커밋

### Task 3: API

**Files:** Create `backend/internal/httpapi/security_group_routes.go`, `security_group_test.go`; Modify `router.go`, `network_create.go`, `cmd/api/main.go`

**Consumes:** 작업 1·2의 메서드를 `Store`, `NetworkProvisioner`, `NetworkStatusReader` 인터페이스에 더한다.

- [ ] 실패하는 테스트: 설계 4절의 오류 코드, 규칙 추가·VM 연결 실패 시 되돌리기, VPC 생성 때 `default` 적용, VPC 삭제 때 그룹 정리
- [ ] 구현, `go test ./... -race`와 `go vet` 통과, 커밋

### Task 4: 클러스터 검증

**Files:** Create `backend/e2e/security_group_test.go`

- [ ] 설계 7절의 e2e 여섯 항목을 140.99에 배포해 통과, `data-qqw` 인터넷 접속 확인, 독립 리뷰, 커밋
