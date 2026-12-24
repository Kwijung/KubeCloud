# 루트 디스크 스냅샷 구현 계획

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 꺼진 가상 머신의 루트 디스크 스냅샷을 뜨고, 그 스냅샷으로 가상 머신을 되돌리거나 볼륨을 만든다.

**Architecture:** A의 CSI VolumeSnapshot과 B의 복사 후 바꿔 끼우기를 루트 디스크에 쓴다. 루트 디스크 DataVolume 이름에 세대를 붙이고(`<vm>-rootdisk[-r<N>]`), 바꿔 끼울 때 VirtualMachine의 `rootdisk` 볼륨이 가리키는 DataVolume을 고친다. 되돌리기 마무리는 가상 머신을 읽을 때(B의 `settleReverts`처럼) 한다.

**Tech Stack:** Go(chi, pgx v5, client-go dynamic), React/Vite/TS(react-query, `frontend/src/ui`), Playwright.

**Spec:** `docs/superpowers/specs/2026-12-24-rootdisk-snapshots-design.md`

## Global Constraints

- 꺼짐 판단은 `StatusReader.VirtualMachineHalted`(runStrategy `Halted` 그리고 VMI 없음). 화면 상태로 판단하지 않는다.
- 루트 디스크 이름: 세대 0 `<vm-id>-rootdisk`, 세대 N `<vm-id>-rootdisk-r<N>`. VirtualMachine 안의 디스크·볼륨 이름 `rootdisk`는 그대로.
- 가상 머신 삭제 시 그 루트 디스크 스냅샷의 `vm_id`를 NULL로(`vm_name` 유지).
- 잠금 순서 vm/ → volume/ → snapshot/ (공유 `vpcLocks`).
- 오류 코드: `VM_RUNNING`, `VM_DISK_NOT_READY`, `VM_REVERTING`, `VM_NOT_REVERTING`, `SNAPSHOT_OF_OTHER_VM`, `SNAPSHOT_NOT_READY`, `SNAPSHOT_STATE_UNKNOWN`, `SNAPSHOT_IN_PROGRESS`, `SNAPSHOT_FAILED`, `SNAPSHOT_IN_USE`, `REVERT_FAILED`, `REVERT_CANCEL_FAILED`.
- 화면 문구: DESIGN.md [정함 12-23] — 입력 형식, 못 하는 이유, 위험 경고만. 부품은 `frontend/src/ui`만.
- store 시험은 같은 셸에서 `export KLOUDIA_STORE_TEST_DATABASE_URL='postgres://postgres:pw@127.0.0.1:55439/kloudia?sslmode=disable'` 후 실행(없으면 조용히 건너뛴다).

## Review Focus

1. 같은 이름으로 다시 만든 가상 머신 — 옛 스냅샷으로 되돌리기가 400 `SNAPSHOT_OF_OTHER_VM`, 탭에 옛 스냅샷이 안 보인다. (Task 1·3 시험)
2. runStrategy `Always`인데 VMI가 없는 가상 머신(막 시작, 이미지 가져오는 중) — 뜨기·되돌리기 409. (Task 3 시험)
3. 되돌리는 중 시작·삭제 — 409 `VM_REVERTING`; 끝난 뒤에는 켜지고 새 디스크로 부팅. (Task 3 시험, e2e)
4. VirtualMachine 수정 실패 후 다음 읽기 — DB 세대는 그대로, 다시 시도해 마무리. (Task 3 시험)
5. 실행 중인 가상 머신에 스냅샷을 뜨는 중(Creating) 시작 — 409 `SNAPSHOT_IN_PROGRESS`. (Task 3 시험)

---

### Task 1: store — 루트 디스크 스냅샷과 가상 머신 되돌리기 기록

**Files:**
- Modify: `backend/internal/store/postgres.go` (스키마, `vmSelectColumns`, `scanVirtualMachine`, `DeleteVirtualMachine`)
- Modify: `backend/internal/store/snapshot.go`, `backend/internal/domain/snapshot.go`, `backend/internal/domain/domain.go`
- Create: `backend/internal/store/vm_revert.go`, `backend/internal/store/vm_revert_test.go`

**Interfaces:**
- Produces:
  - `domain.Snapshot`: `Source string json:"source"` (`domain.SnapshotSourceVolume="volume"`, `domain.SnapshotSourceRootDisk="rootdisk"`), `VMID string json:"vmId,omitempty"`, `VMName string json:"vmName,omitempty"`, `VMDiskGeneration int json:"-"`.
  - `domain.VirtualMachine`: `RootDiskGeneration int json:"-"`, `RevertDisk int json:"-"`, `RevertingTo string json:"revertingTo,omitempty"`, `RevertError string json:"revertError,omitempty"`.
  - `(*Postgres) CreateRootDiskSnapshot(ctx, projectID, name string, vm domain.VirtualMachine) (domain.Snapshot, error)` — size = `vm.RootDiskBytes`, `VMDiskGeneration = vm.RootDiskGeneration`.
  - `(*Postgres) ListSnapshotsOfVM(ctx, projectID, vmID string) ([]domain.Snapshot, error)`
  - `(*Postgres) ListUnreadySnapshotsOfVM(ctx, projectID, vmID string) ([]domain.Snapshot, error)`
  - `(*Postgres) StartVMRevert(ctx, projectID, vmID, snapshotID string, clusterCreate func(domain.VirtualMachine) error) (domain.VirtualMachine, error)` — B의 `StartRevert`와 같은 번호 규칙(거부되어도 번호 유지).
  - `(*Postgres) FinishVMRevert(ctx, projectID, vmID string, disk int) (domain.VirtualMachine, error)` — 옛 가상 머신(옛 세대) 반환.
  - `(*Postgres) EndVMRevert(ctx, projectID, vmID string, disk int, message string) error`
  - `(*Postgres) ListVMsRevertingTo(ctx, projectID, snapshotID string) ([]domain.VirtualMachine, error)`
  - `ErrVMReverting`, `ErrVMRevertChanged`; `ErrVMNotFound`는 기존 `ErrNotFound`.

- [ ] **Step 1: 실패하는 시험** — `TestRootDiskSnapshotRecordsVM`(source rootdisk, vmId/vmName, size=RootDiskBytes, volumeId ""), `TestDeletingVMUnlinksItsSnapshots`(삭제 후 vm_id "" · vm_name 유지, 같은 이름 새 가상 머신의 `ListSnapshotsOfVM`이 비어 있음), `TestVMRevertSwapsDiskOnFinish`(Start → RevertDisk 1, RevertingTo; Finish(1) → RootDiskGeneration 1), `TestVMRevertKeepsNumberWhenClusterRefuses`(거부 후 RevertingTo "", RevertDisk 1; 다음 시작 2), `TestVMRevertEndAndRetry`(End(1,"x") → RevertError "x"; End(stale 0) → ErrVMRevertChanged), `TestVMRevertRefusesTwice`(되돌리는 중 Start → ErrVMReverting).
- [ ] **Step 2:** `go test ./internal/store/ -run 'RootDisk|VMRevert|DeletingVM'` → 컴파일 실패/FAIL.
- [ ] **Step 3:** 구현. 스키마: `ALTER TABLE snapshots ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT 'volume', ADD COLUMN IF NOT EXISTS vm_id text, ADD COLUMN IF NOT EXISTS vm_name text NOT NULL DEFAULT ''`, 인덱스 `snapshots_vm_id`; `ALTER TABLE virtual_machines ADD COLUMN IF NOT EXISTS root_disk_generation integer NOT NULL DEFAULT 0, revert_disk integer NOT NULL DEFAULT 0, reverting_to text, revert_error text`. `DeleteVirtualMachine`은 같은 트랜잭션에서 `UPDATE snapshots SET vm_id = NULL WHERE project_id=$1 AND vm_id=$2`.
- [ ] **Step 4:** store 전체 시험 PASS(환경 변수 설정, SKIP 0).
- [ ] **Step 5:** 커밋 "Record root disk snapshots and VM reverts".

### Task 2: kubevirt — 세대별 루트 디스크

**Files:**
- Modify: `backend/internal/kubevirt/manifest.go`, `provisioner.go`, `status_reader.go`, `snapshot.go`, `volume.go`(스냅샷 원본 이름만)
- Create: `backend/internal/kubevirt/rootdisk.go`, `backend/internal/kubevirt/rootdisk_test.go`

**Interfaces:**
- Consumes: Task 1 domain 필드.
- Produces:
  - `RootDiskName(vmID string, generation int) string`
  - `BuildRootRevertDataVolume(namespace, storageClass string, vm domain.VirtualMachine) map[string]any` — 이름 `RootDiskName(vm.ID, vm.RevertDisk)`, source `snapshot{namespace, name: SnapshotName(vm.RevertingTo)}`, 크기 `vm.RootDiskBytes`, 라벨 `kloudia.io/vm-id`.
  - `(*Provisioner) CreateRootRevertDisk(ctx, vm) error`, `DeleteRootDisk(ctx, vm, generation int) error`(DV와 PVC), `UseRootDisk(ctx, vm, generation int) error`(MutateVirtualMachine으로 `rootdisk` 볼륨의 `dataVolume.name` 교체; 이미 같으면 아무것도 안 함).
  - `DeleteVirtualMachine`은 VirtualMachine 후 0..max(RootDiskGeneration, RevertDisk)의 루트 디스크를 모두 지운다.
  - `BuildVolumeSnapshot`: `s.Source == rootdisk`이면 원본 `RootDiskName(s.VMID, s.VMDiskGeneration)`.
  - `type RootDiskState struct { Ready bool; Revert, Message string; StaleDisks []int }`; `(*StatusReader) RootDiskStates(ctx, vms []domain.VirtualMachine) (map[string]RootDiskState, error)` — 라벨 `kloudia.io/vm-id`가 있는 DataVolume을 한 번 나열. Ready = 지금 세대 DV Succeeded. 되돌리는 중이면 `RevertDisk` DV로 Revert/Message(B의 `revertState`와 같은 규칙).
  - 상태 읽기(`GetVirtualMachineStatus`, `GetVirtualMachineDetail`)는 `RootDiskName(vm.ID, vm.RootDiskGeneration)`.
- [ ] **Step 1: 실패하는 시험** — `TestRootDiskNames`(0 → `-rootdisk`, 2 → `-rootdisk-r2`), `TestBuildResourcesUsesGeneration`(RootDiskGeneration 1이면 DV와 VM 볼륨이 `-rootdisk-r1`), `TestRootSnapshotSourceFollowsGeneration`, `TestBuildRootRevertDataVolume`(RevertDisk 3 → `-rootdisk-r3`, source snapshot `<sid>-snapshot`), `TestDeleteVirtualMachineRemovesEveryRootDisk`(gen 1, revert 2 → DV/PVC 0,1,2), `TestUseRootDiskSwapsVolume`(fake mutate: rootdisk 볼륨만 바뀜, 다른 볼륨 그대로), `TestRootDiskStates`(Ready, 되돌리는 중 Succeeded/Failed/대기+메시지, stale 세대).
- [ ] **Step 2:** `go test ./internal/kubevirt/` → FAIL.
- [ ] **Step 3:** 구현. 세대 이름 해석은 B의 `claimGeneration`과 같은 방식(`<vm>-rootdisk-r<N>` 역변환)으로 `rootDiskGeneration(vmID, name) (int, bool)`.
- [ ] **Step 4:** `go test ./internal/kubevirt/` PASS.
- [ ] **Step 5:** 커밋 "Name root disks by generation and swap them".

### Task 3: httpapi — 뜨기, 잡기, 되돌리기

**Files:**
- Modify: `backend/internal/httpapi/router.go`(Store/Provisioner/SnapshotStateReader 인터페이스, noop, VM 목록·상세·시작·삭제), `snapshot_routes.go`(생성 `vmId`, 삭제 시 `ListVMsRevertingTo`)
- Create: `backend/internal/httpapi/vm_revert_routes.go`, `backend/internal/httpapi/vm_revert_routes_test.go`

**Interfaces:**
- Consumes: Task 1, Task 2.
- Produces: `POST /api/v1/projects/{p}/snapshots {"name","vmId"}`; `POST/DELETE /api/v1/projects/{p}/vms/{id}/revert`; `refuseWhileRootSnapshotting(w, r, store, reader, projectID, vmID) bool`; `settleVMReverts(ctx, store, provisioner, reader, locks, projectID, vms) (map[string]kubevirt.RootDiskState, bool)`; VM 상태 `Reverting`(되돌리는 중이면 목록·상세 `status`).
- 규칙(설계 4.3–4.5):
  - 뜨기: vm/ 잠금, 가상 머신 다시 읽기, `RevertingTo != ""` → 409 `VM_REVERTING`, `VirtualMachineHalted` 거짓 → 409 `VM_RUNNING`(읽기 실패 503 `VM_STATUS_UNAVAILABLE`), `RootDiskStates[id].Ready` 거짓 → 409 `VM_DISK_NOT_READY`.
  - 시작·삭제·되돌리기 앞에 `refuseWhileRootSnapshotting`; 시작·삭제는 되돌리는 중이면 409 `VM_REVERTING`.
  - 되돌리기 성공 마무리 순서: `UseRootDisk(vm, RevertDisk)` → `FinishVMRevert` → `DeleteRootDisk(old, old.RootDiskGeneration)`. `UseRootDisk` 실패면 아무것도 바꾸지 않는다.
- [ ] **Step 1: 실패하는 시험** — `TestRootSnapshotNeedsAStoppedVM`(running/Always+VMI 없음 → 409 VM_RUNNING, 디스크 미준비 → VM_DISK_NOT_READY, halted → 201 source rootdisk), `TestRootSnapshotHoldsTheVM`(Creating → 시작·삭제·되돌리기 409 SNAPSHOT_IN_PROGRESS, Failed → SNAPSHOT_FAILED), `TestVMRevertFinishesOnRead`(Succeeded → UseRootDisk(1) → gen 1 → 옛 디스크 0 삭제; 두 번째 되돌리기 → gen 2, 디스크 1 삭제), `TestVMRevertRetriesWhenSwapFails`(UseRootDisk 오류 → gen 0 유지, 다음 GET에서 마무리), `TestVMRevertFailureKeepsDisk`, `TestVMRevertCancel`, `TestVMRevertRefusals`(다른 가상 머신·삭제된 가상 머신의 스냅샷 400, 볼륨 스냅샷 400, 실행 중 409, 두 번 409), `TestStartAndDeleteRefusedWhileReverting`, `TestSnapshotDeleteRefusedWhileVMRevertsToIt`, `TestVolumeFromRootSnapshot`(크기 = 루트 디스크).
- [ ] **Step 2:** `go test ./internal/httpapi/` → FAIL.
- [ ] **Step 3:** 구현. 가짜 store·provisioner·reader는 기존 `fakeCatalogStore`, `recordingProvisioner`, 스냅샷 시험 환경(`newSnapEnv`)을 넓힌다.
- [ ] **Step 4:** `go vet ./... && go test -count=1 ./...` PASS(store 환경 변수 설정).
- [ ] **Step 5:** `deploy/rollback-checks/rootdisk-snapshots.sql`(설계 4.8 질의)을 넣고 커밋 "Take root disk snapshots and revert stopped VMs to them".

### Task 4: 화면

**Files:**
- Modify: `frontend/src/api.ts`, `frontend/src/i18n.ts`, `frontend/src/pages/VMDetail.tsx`, `SnapshotList.tsx`, `SnapshotDetail.tsx`, `snapshotParts.tsx`, `frontend/src/app/queries.ts`, `docs/ui-glossary.md`
- Create: `frontend/src/pages/vmSnapshotsTab.tsx`

**Interfaces:**
- Consumes: Task 3 API.
- Produces: `api.ts` — `Snapshot.source`, `vmId?`, `vmName?`; `VirtualMachine.revertingTo?`, `revertError?`; `createRootDiskSnapshot(projectId, vmId, name)`, `revertVirtualMachine(projectId, vmId, snapshotId)`, `cancelVMRevert(projectId, vmId)`.
- 캔버스 VMDetail/SnapshotList/SnapshotDetail(2026-12-24)대로:
  - VM 상세 탭 `snapshots`("스냅샷"): 카드 "루트 디스크 스냅샷 (N)", `스냅샷으로 되돌리기`, `스냅샷 뜨기`(강조), 막힌 이유 한 줄, 되돌리는 중 `되돌리기 취소`. 되돌리기 창은 B의 `RevertDialog`를 가상 머신에도 쓸 수 있게 넓힌다(제목 "가상 머신 {name} 되돌리기", 경고 "루트 디스크에 {time} 이후 쓴 데이터는 사라집니다").
  - 머리글 상태 "되돌리는 중", 실패 경고, 되돌리는 동안 `시작` 막기. 되돌리는 동안 VM 질의는 주기적으로 다시 읽는다.
  - 스냅샷 목록 "원본" 열: 루트 디스크면 "{vm} · 루트 디스크"(삭제됐으면 "(삭제됨)"), 가상 머신 상세 링크.
  - 스냅샷 상세: 원본 행, `가상 머신을 이 시점으로 되돌리기`(가상 머신 없음·실행 중이면 막고 이유).
- [ ] **Step 1:** 구현.
- [ ] **Step 2:** `npm run build` 성공.
- [ ] **Step 3:** 커밋 "Root disk snapshots on the VM page".

### Task 5: e2e

**Files:**
- Create: `frontend/e2e/rootdisk.spec.ts`

- [ ] **Step 1:** 시험: API로 CirrOS 가상 머신 생성(cloudInit 포함), 끄고 `VirtualMachineHalted`가 참이 될 때까지 기다린다 → 화면 "스냅샷" 탭에서 스냅샷 뜨기 → 사용 가능까지 대기 → 실행 중일 때 뜨기 버튼이 막히는 것 확인(시작 후) → 다시 끈 뒤 화면에서 되돌리기 → 되돌리는 중 시작이 막힘 → 상태가 중지됨으로 돌아옴 → 스냅샷과 가상 머신 정리.
- [ ] **Step 2:** 140.99에서 실행(다른 세션 순서 확인 후 `kvirt.sh try`).
- [ ] **Step 3:** 커밋 "e2e: revert a VM's root disk".
