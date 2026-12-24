# 스냅샷 A단계 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 볼륨에서 스냅샷을 뜨고, 스냅샷으로 새 볼륨을 만들고, 스냅샷을 지울 수 있게 한다(API와 화면).

**Architecture:** 스냅샷은 DB 행 + CSI VolumeSnapshot(`<id>-snapshot`, 네임스페이스 `kloudia-vms`). 복원은 DataVolume `source.snapshot`. "뜨는 중" 판단은 행의 `ready_at`이 비었을 때만 클러스터를 읽는다. 잠금은 기존 `vmLocks`(`vpcLocks`)에 키 `vm/<id>` → `volume/<id>` → `snapshot/<id>` 순서로 잡는다.

**Tech Stack:** Go(chi, pgx v5, client-go dynamic), React/TS(react-query), Playwright

**Spec:** `docs/superpowers/specs/2026-12-24-snapshots-design.md`

## Global Constraints

- 스냅샷 상태: `Creating`, `Ready`, `Failed`, `Missing`. 화면: 만드는 중, 사용 가능, 오류, 클러스터에 없음.
- 뜨기 허용: 볼륨이 떼어져 있고 `Available`, 또는 붙은 VM이 `runStrategy: Halted`이고 VMI 없음(볼륨 상태 `InUse`). 그 밖 409 `VOLUME_IN_USE`.
- 뜨는 중에는 그 볼륨이 붙은 VM 시작, 그 볼륨 붙이기, 그 볼륨 삭제를 409 `SNAPSHOT_IN_PROGRESS`. 클러스터를 못 읽으면 503 `SNAPSHOT_STATE_UNKNOWN`(`ready_at` 빈 스냅샷이 있을 때만).
- 복원: 스냅샷이 `Ready`일 때만(아니면 409 `SNAPSHOT_NOT_READY`). 크기는 원래 볼륨 크기. `sizeGiB`가 0도 아니고 원래 GiB와도 다르면 400 `SNAPSHOT_SIZE_FIXED`.
- 스냅샷 삭제: 그 스냅샷으로 만드는 중(`Creating`)인 볼륨이 있으면 409 `SNAPSHOT_IN_USE`. Missing은 지우면 성공.
- 이름 규칙 `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`, 프로젝트 안 중복 409 `SNAPSHOT_NAME_TAKEN`. ID `<project>-<name>-<6hex>`.
- 레이블 `kloudia.io/snapshot=<sha256(id)[:12]>`, 주석 `kloudia.io/snapshot-id=<id>`. 클래스는 설정 `KLOUDIA_SNAPSHOT_CLASS`(빈 값이면 필드 없음).
- 화면에 스토리지 클래스·VolumeSnapshotClass·NFS 경로를 보이지 않는다. UI 부품은 `frontend/src/ui`만. 사용자에게 하는 답은 한국어.
- 커밋 끝: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`
- 140.99 배포 전에 플로팅 IP 세션(`uds:/tmp/cc-socks/1534.sock`)에 묻는다. 배포는 rollout restart만. 배포 전에 origin/main을 합친다. 이미지는 워커 172.31.50.39와 .40 양쪽에 넣는다(imagePullPolicy Never, 2026-12-24 그 세션 알림).

## Review Focus

1. 실행 중(또는 `Always`인데 VMI만 잠깐 없는) VM에 붙은 볼륨의 스냅샷 → 409 → Task 3 `TestVirtualMachineHalted`, Task 4 `TestSnapshotRefusesVolumeOnRunningVM`
2. 뜨는 중 VM 시작 → 409, 클러스터를 못 읽으면 503, 다 끝난 뒤엔 클러스터 실패와 관계없이 시작 → Task 4 `TestStartGuardedBySnapshot`
3. 클러스터가 VolumeSnapshot 만들기를 거부하면 행이 남지 않음 → Task 4 `TestCreateSnapshotRollsBackOnClusterFailure`
4. 원래 볼륨을 지운 뒤에도 스냅샷이 목록에 남고 볼륨으로 만들어짐 → Task 2 `TestSnapshotOutlivesVolume`, Task 4 `TestCreateVolumeFromSnapshotOfDeletedVolume`
5. 스냅샷 삭제와 그 스냅샷으로 볼륨 만들기가 겹쳐도 만드는 중인 볼륨의 원본이 사라지지 않음 → Task 4 `TestDeleteSnapshotRefusedWhileVolumeCreating`(잠금 `snapshot/<id>`)

---

### Task 1: 캔버스

**Files:** 캔버스 artifact `b80fbc28-1970-4903-811f-f65116590e27`(기준 `1798008351-39c4`)

- 스냅샷 목록(A안, 기본 버튼 대신 안내 문구 "스냅샷은 볼륨 상세에서 뜹니다"), 스냅샷 상세(+ "이 스냅샷으로 볼륨 만들기" 창), 볼륨 상세 추가분("스냅샷 뜨기" 버튼·막힌 이유·스냅샷 표·뜨기 창), 볼륨 삭제 창 "스냅샷 N개는 남습니다", 대시보드 카드, 사이드바 "스냅샷" 활성.
- [ ] `read_artifact` → `edit_version`으로 추가 → 사용자에게 링크 보고(멈추지 않음). API를 바꿔야 하면 스펙 5.5를 고치고 보고.

### Task 2: 저장(도메인, 표, store)

**Files:** Create `backend/internal/domain/snapshot.go`, `backend/internal/store/snapshot.go`, `snapshot_test.go`; Modify `store/postgres.go`(스키마), `store/volume.go`, `domain/volume.go`

**Interfaces:**
- `domain.Snapshot{ID, ProjectID, Name, VolumeID, VolumeName string; SizeBytes int64; StoredBytes int64 (json "storedBytes,omitempty"); Status, StatusMessage string (omitempty); ReadyAt *time.Time (json "-"); CreatedAt time.Time}`
- `domain.Volume.SourceSnapshotID string json:"sourceSnapshotId,omitempty"`; `domain.CreateVolumeInput.SnapshotID string json:"snapshotId,omitempty"`
- 표 `snapshots(id PK, project_id FK projects ON DELETE CASCADE, name, volume_id text NOT NULL(외래 키 없음: 볼륨이 지워져도 남음), volume_name, size_bytes, ready_at timestamptz NULL, created_at, UNIQUE(project_id,name))`, 색인 `volume_id`. `volumes`에 `source_snapshot_id text NULL`.
- `(*Postgres) CreateSnapshot(ctx, projectID, name string, v domain.Volume) (domain.Snapshot, error)` — `ErrSnapshotNameInvalid`, `ErrSnapshotNameTaken`
- `ListSnapshots(ctx, projectID)`, `ListSnapshotsOfVolume(ctx, projectID, volumeID)`, `ListUnreadySnapshotsOfVolumes(ctx, projectID string, volumeIDs []string)`, `GetSnapshot(ctx, projectID, id)` — `ErrSnapshotNotFound`
- `MarkSnapshotReady(ctx, id string) error` — `ready_at = now()` (이미 있으면 그대로)
- `DeleteSnapshot(ctx, projectID, id string, clusterDelete func(domain.Snapshot) error) error` — 볼륨 삭제와 같은 FOR UPDATE 방식
- `CreateVolumeFromSnapshot(ctx, projectID, name string, s domain.Snapshot) (domain.Volume, error)` — 크기 `s.SizeBytes`, `source_snapshot_id`
- `ListVolumesFromSnapshot(ctx, projectID, snapshotID string) ([]domain.Volume, error)`

- [ ] 실패 시험: `TestSnapshotNameRules`(잘못된 이름, 중복 409용 오류), `TestSnapshotOutlivesVolume`(볼륨 삭제 뒤 `GetSnapshot`의 VolumeName·SizeBytes 그대로), `TestMarkSnapshotReadyKeepsFirstTime`, `TestListUnreadySnapshotsOfVolumes`, `TestCreateVolumeFromSnapshot`(크기·SourceSnapshotID, `ListVolumesFromSnapshot`) → 실행(DB: 요약의 podman Postgres, `KLOUDIA_STORE_TEST_DATABASE_URL`) → 구현 → 통과 → 커밋

### Task 3: 클러스터(매니페스트, 상태)

**Files:** Create `backend/internal/kubevirt/snapshot.go`, `snapshot_test.go`; Modify `kubevirt/volume.go`(복원 source), `dynamic_applier.go`(GVR), `provisioner.go`(`SetSnapshotClass`), `config/config.go`(`SnapshotClass` ← `KLOUDIA_SNAPSHOT_CLASS`)

**Interfaces:**
- `SnapshotName(id string) string` = `id+"-snapshot"`
- `BuildVolumeSnapshot(namespace, className string, s domain.Snapshot) map[string]any` — `snapshot.storage.k8s.io/v1` VolumeSnapshot, `spec.source.persistentVolumeClaimName = VolumeDataVolumeName(s.VolumeID)`
- `BuildVolumeDataVolume`: `v.SourceSnapshotID != ""`면 `source.snapshot{namespace, name: SnapshotName(v.SourceSnapshotID)}`, 아니면 `blank`
- `(*Provisioner) CreateSnapshot(ctx, s) error`, `DeleteSnapshot(ctx, s) error`(없으면 성공)
- 상태 상수 `SnapshotCreating/Ready/Failed/Missing`, `type SnapshotState{Status, Message string; StoredBytes int64}`
- `(*StatusReader) SnapshotStates(ctx, []domain.Snapshot) (map[string]SnapshotState, error)` — 레이블 `kloudia.io/snapshot`로 한 번 나열. 없음→Missing, `status.error.message`→Failed, `readyToUse`→Ready(+`restoreSize`를 StoredBytes로), 그 밖 Creating
- `(*StatusReader) VirtualMachineHalted(ctx, vmID string) (bool, error)` — `spec.runStrategy == "Halted"` 이고 VMI 없음. VM이 클러스터에 없으면 true
- `(*StatusReader) SnapshotsSupported(ctx) (bool, error)` — volumesnapshots 목록(limit 1)이 리소스 없음(404)이면 false

- [ ] 실패 시험: `TestBuildVolumeSnapshot`(이름·레이블·주석·클래스 유무), `TestBuildVolumeDataVolumeFromSnapshot`, `TestSnapshotStateTable`, `TestVirtualMachineHalted`(Halted+VMI 없음 true / Always+VMI 없음 false / Halted+VMI 있음 false / VM 없음 true), fake dynamic client → 구현 → `go test ./internal/kubevirt ./internal/config` → 커밋

### Task 4: API

**Files:** Create `backend/internal/httpapi/snapshot_routes.go`, `snapshot_routes_test.go`; Modify `router.go`(Store·Provisioner 인터페이스, noop, `Dependencies.SnapshotStateReader`, VM 시작, health), `volume_routes.go`(만들기·붙이기·떼기·삭제), `cmd/api/main.go`, `deploy/dev/kloudia.yaml`(RBAC `snapshot.storage.k8s.io` `volumesnapshots` get/list/watch/create/delete, 환경 변수 자리)

**Interfaces:**
- `SnapshotStateReader { SnapshotStates; VirtualMachineHalted; SnapshotsSupported }` (Task 3 시그니처). nil이면 스냅샷 경로는 503 `SNAPSHOTS_UNAVAILABLE`, health `snapshots:false`
- `snapshotBusy(ctx, store, reader, projectID string, volumeIDs []string) (bool, error)` — 빈 `ready_at` 행만 읽고, Ready를 보면 `MarkSnapshotReady`
- 경로 `GET/POST /snapshots`, `GET/DELETE /snapshots/{id}`. 오류 `INVALID_SNAPSHOT_NAME`(400), `SNAPSHOT_NAME_TAKEN`(409), `SNAPSHOT_NOT_FOUND`(404), `VOLUME_NOT_FOUND`(404), `VOLUME_IN_USE`(409), `SNAPSHOT_IN_PROGRESS`(409), `SNAPSHOT_NOT_READY`(409), `SNAPSHOT_IN_USE`(409), `SNAPSHOT_SIZE_FIXED`(400), `SNAPSHOT_STATE_UNKNOWN`(503), `SNAPSHOT_PROVISION_FAILED`/`SNAPSHOT_DELETE_FAILED`(502)
- 뜨기: (붙었으면 `vm/`) → `volume/` 잠금 → 다시 읽기 → 규칙 → 행 → VolumeSnapshot(실패 시 행 삭제, 502) → 201
- 볼륨 만들기 `snapshotId`: `snapshot/` 잠금 → Ready 확인 → `CreateVolumeFromSnapshot` → DataVolume(실패 시 행 삭제) → vmId 있으면 지금처럼 붙이기
- 스냅샷 삭제: `snapshot/` 잠금 → 그 스냅샷에서 만든 볼륨 중 `Creating` 있으면 409(볼륨 상태를 못 읽으면 503) → store 삭제(콜백에서 클러스터 삭제)
- VM 시작: `vm/` 잠금 → 붙은 볼륨들 `snapshotBusy`. 붙이기·볼륨 삭제: `volume/` 잠금 → `snapshotBusy`. 떼기: `volume/` 잠금만.

- [ ] 실패 시험: `TestSnapshotRoutesHappyPath`, `TestSnapshotRefusesVolumeOnRunningVM`(+꺼진 VM은 201, 떼어진 `Creating` 볼륨은 409), `TestCreateSnapshotRollsBackOnClusterFailure`, `TestStartGuardedBySnapshot`, `TestAttachAndDeleteGuardedBySnapshot`, `TestCreateVolumeFromSnapshotRules`(Ready 아님 409, 크기 다름 400, 같은 크기·0은 201, DataVolume source 확인), `TestCreateVolumeFromSnapshotOfDeletedVolume`, `TestDeleteSnapshotRefusedWhileVolumeCreating`, `TestDeleteMissingSnapshot`, `TestSnapshotsUnavailableWithoutReader`(health 포함) → 구현 → `go vet ./... && go test ./...`, 경합 시험은 `-race` → 커밋

### Task 5: 화면

**Files:** Create `frontend/src/pages/SnapshotList.tsx`, `SnapshotDetail.tsx`, `snapshotParts.tsx`(상태 배지, 뜨기 창, 볼륨 만들기 창, 막힌 이유 함수 `snapshotBlockReason(volume, vm)`); Modify `api.ts`(`Snapshot` 타입, `snapshots/snapshot/createSnapshot/deleteSnapshot`, `createVolume`에 `snapshotId`, health `snapshots`), `app/queries.ts`(`keys.snapshots`, `useSnapshots`, Creating이면 `BUSY_REFRESH_MS`), `App.tsx`, `app/Layout.tsx`(PlannedItem → NavItem, `snapshots:false`면 그대로 예정), `VolumeDetail.tsx`, `VolumeList.tsx`(삭제 창 스냅샷 개수), `Dashboard.tsx`, `i18n.ts`, `docs/ui-glossary.md`

- 캔버스(Task 1)와 같게. 뜨기 기본 이름 `<볼륨 이름>-<YYYYMMDD-HHmm>`. 오류 코드마다 `error<CODE>` 문구.
- [ ] `npm run build`(tsc -b) 통과 → 커밋

### Task 6: e2e, 설치 안내, 클러스터 확인

**Files:** Create `frontend/e2e/snapshots.spec.ts`, 설치 안내(`deploy/dev/` 옆 문서, 스냅샷 CRD·컨트롤러 v8.4.0·`csi-nfs-snapclass`)

- e2e: 볼륨 만들기(API) → 상세에서 스냅샷 뜨기 → 사용 가능 → 스냅샷 상세에서 볼륨 만들기 → 사용 가능 → 스냅샷 삭제 → 정리(`afterAll`).
- [ ] 다른 세션에 클러스터가 비었는지 묻고 배포(요약의 절차) → imageID 확인 → e2e 전체 통과
- [ ] RBAC로 복원이 되는지(kloudia-api 서비스 계정으로 `source.snapshot` DataVolume Succeeded) 확인. 안 되면 필요한 권한을 더하고 Ruling.
- [ ] kvm1이 돌아왔으면: 볼륨에 파일 쓰기 → VM 중지 → 스냅샷 → 복원 볼륨을 VM에 붙여 md5 비교. 아니면 미확인으로 보고.
- [ ] 커밋

### 마무리

- [ ] 전체 리뷰(새 리뷰어, 가장 좋은 모델) → Critical/Important 한 번에 고침 → 사용자에게 병합·푸시 여부 묻기
