# 볼륨 1단계 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 볼륨의 클러스터 동작을 실측으로 확정하고, 캔버스 화면, `volumes` 표와 저장 코드, 매니페스트·프로비저너 코드까지 만든다. 끝나면 멈추고 캔버스 화면을 사용자에게 확인받는다.

**Architecture:** 볼륨 = 빈 CDI DataVolume 하나 + `volumes` 표 한 행. 붙이기·떼기는 VirtualMachine 정의의 `disks`/`volumes`에 `hotpluggable: true` 쌍을 넣고 빼는 읽기-고치기-쓰기(충돌 시 재시도)다. HTTP 경로와 화면 코드는 2단계에서 화면 확정 후 붙인다.

**Tech Stack:** Go(pgx, client-go dynamic), KubeVirt v1.9.1, CDI v1.66.1, Claude Design 캔버스(artifact `b80fbc28-1970-4903-811f-f65116590e27`)

**Spec:** `docs/superpowers/specs/2026-12-23-volumes-design.md`

## Global Constraints

- 크기는 GiB 정수, 1~1024 GiB. 가상 머신 한 대에 볼륨 최대 8개.
- 볼륨 이름 규칙은 가상 머신 이름과 같고, 프로젝트 안에서 유일하다.
- 볼륨 DataVolume에 가상 머신 ownerReference를 걸지 않는다. 가상 머신 삭제가 볼륨을 지우면 안 된다.
- 스토리지 클래스와 접근 모드는 루트 디스크와 같은 설정(`KLOUDIA_KUBEVIRT_STORAGE_CLASS`, `KLOUDIA_KUBEVIRT_DISK_ACCESS_MODE`)을 쓴다.
- 클러스터에 없는 DataVolume·VirtualMachine(NotFound)은 삭제·떼기에서 성공으로 본다.
- 테넌트 화면에 스토리지 클래스, PVC, DataVolume 이름을 보이지 않는다.
- 커밋 끝: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`

## Review Focus

1. 같은 가상 머신에 두 볼륨을 거의 동시에 붙이면 둘 다 정의에 남아야 한다(배열 덮어쓰기 금지) → Task 4 `TestMutateVirtualMachineRetriesOnConflict`
2. 붙어 있는 볼륨을 지우려 하면 거부되고 DataVolume은 남아야 한다 → Task 3 `TestDeleteAttachedVolumeIsRefused`
3. 가상 머신을 지우면 붙은 볼륨은 남고 떨어진 상태가 된다 → Task 3 `TestDeletingVMDetachesItsVolumes`, Task 4 `TestDeleteVirtualMachineLeavesVolumes`
4. 같은 볼륨을 두 번 떼거나, 가상 머신 정의가 없을 때 떼기는 오류 없이 끝나야 한다 → Task 4 `TestDetachVolumeIsIdempotent`, `TestDetachVolumeFromMissingVM`
5. 9번째 볼륨 붙이기, 다른 프로젝트의 가상 머신에 붙이기는 거부 → Task 3 `TestAttachVolumeLimitAndProject`

---

### Task 1: 클러스터 실측 — 핫플러그와 게스트 장치 경로

**Files:**
- Modify: `docs/superpowers/specs/2026-12-23-volumes-design.md` (5.2 절에 실측 결과 추가)
- Scratch: `/private/tmp/claude-501/s/690326785710/scratchpad/volspike/` (매니페스트, 출력)

**Interfaces:**
- Produces: 정해진 `bus` 값, `serial` 형식, 게스트 장치 경로 패턴(예 `/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_<serial>`). Task 4의 `volumeSerial`, `AttachVolumeToSpec`가 이 값을 쓴다.

- [ ] **Step 1:** kvirt 클러스터(`scratchpad/s.sh`)의 `kloudia-vms` 네임스페이스에 1Gi 빈 DataVolume `zz-volspike`를 만든다(`source: {blank: {}}`, storageClassName `kvirt`). `kubectl get dv zz-volspike` 가 `Succeeded`.
- [ ] **Step 2:** 실행 중인 시험용 Ubuntu 가상 머신 하나(없으면 API로 `zz-volspike-vm` 생성)의 VirtualMachine 정의에 `disks`에 `{name: spikevol, serial: volspike01, disk: {bus: scsi}}`, `volumes`에 `{name: spikevol, dataVolume: {name: zz-volspike, hotpluggable: true}}`를 `kubectl edit`/`patch --type json`으로 넣는다. 기대: VMI `status.volumeStatus`에 `spikevol` phase `Ready`.
- [ ] **Step 3:** `scratchpad/guestcmd.py`로 게스트에서 `lsblk -o NAME,SIZE,SERIAL; ls -l /dev/disk/by-id/` 실행. 기대: 1G 디스크와 serial을 담은 by-id 링크. 링크 이름을 기록한다.
- [ ] **Step 4:** 같은 실험을 `bus: virtio`로 반복해 by-id 이름을 비교하고, 둘 중 하나를 고른다(기준: 경로가 serial만으로 정해질 것). serial 최대 길이도 확인한다(긴 값 넣고 잘리는지).
- [ ] **Step 5:** 정의에서 쌍을 빼고 VMI에서 사라지는지(떼기), 가상 머신을 중지한 상태에서 넣고 시작하면 붙는지, 가상 머신을 지웠을 때 `zz-volspike`가 남는지 확인한다.
- [ ] **Step 6:** 결과(날짜, 명령, 출력 요약, 고른 bus·serial·경로)를 설계 문서 5.2 절에 적고, 시험 리소스를 지운다.
- [ ] **Step 7:** Commit `docs: record volume hotplug measurements`

### Task 2: 캔버스 화면

**Files (캔버스 `project/`):**
- Create: `VolumeList.dc.html`, `VolumeDetail.dc.html`
- Modify: `VMDetail.dc.html`(볼륨 탭), `VMCreate.dc.html`(볼륨 추가), `Dashboard.dc.html`(볼륨 카드), `parts/Sidebar.dc.html`(볼륨 메뉴 활성), `canvas.json`(보드 추가)

**Interfaces:**
- Consumes: Task 1의 장치 경로 패턴(안내 문구에 쓴다).
- Produces: 2단계 API의 필드 목록(화면에 나온 값만).

- [ ] **Step 1:** `VolumeList`: 2026-12-23 목록 방식(카드 머리 "볼륨 (N)", 설명, 오른쪽 `삭제`·`볼륨 만들기`, 검색 줄, 체크 표). 열: 이름(상세 링크), 상태 배지, 크기, 붙은 가상 머신(링크 또는 —), 만든 시각. 만들기 대화 상자(이름, 크기 GiB, 선택: 붙일 가상 머신). 일괄 삭제 창은 붙어 있는 볼륨을 "가상 머신 web-01에 붙어 있음 · 건너뜀"으로.
- [ ] **Step 2:** `VolumeDetail`: 정보(크기, 상태, 만든 시각), 붙은 가상 머신, `붙이기`/`떼기`, 떼기 확인 창의 "게스트 안에서 먼저 언마운트하세요".
- [ ] **Step 3:** `VMDetail` 볼륨 탭: 루트 디스크 한 줄 + 붙은 볼륨 표(이름, 크기, 상태, 게스트 장치 경로, 떼기), `볼륨 붙이기` 대화 상자(사용 가능한 볼륨 고르기 / 새로 만들기), 펼침 안내("포맷하기 전까지 `df`에 나오지 않습니다. `lsblk`로 확인하세요." + 복사용 `mkfs.ext4`·`mkdir`·`mount`·`/etc/fstab` 줄 + "포맷은 처음 한 번만" 경고).
- [ ] **Step 4:** `VMCreate`: "볼륨" 단원에 `볼륨 추가`(이름, 크기) 줄 여러 개, 최대 8. `Dashboard`: 볼륨 수·총 용량 카드. `Sidebar`: 볼륨을 예정에서 실제 메뉴로.
- [ ] **Step 5:** 각 파일 스크립트 문법 검사(`node --check`), `publish_files`(patch)로 반영.

### Task 3: 도메인과 저장

**Files:**
- Create: `backend/internal/domain/volume.go`, `backend/internal/store/volume.go`, `backend/internal/store/volume_test.go`
- Modify: `backend/internal/store/postgres.go`(스키마, `DeleteVirtualMachine`)

**Interfaces:**
- Produces:
  - `domain.Volume{ID, ProjectID, Name string; SizeBytes int64; VMID string /* "" = 떨어짐 */; Status string; StatusMessage string; CreatedAt time.Time}` (json camelCase, `vmId` omitempty)
  - `domain.CreateVolumeInput{Name string; SizeGiB int}`
  - 상수 `domain.VolumeMinGiB = 1`, `domain.VolumeMaxGiB = 1024`, `domain.MaxVolumesPerVM = 8`
  - 오류 `store.ErrVolumeNameTaken`, `ErrVolumeNotFound`, `ErrVolumeAttached`, `ErrVolumeSizeOutOfRange`, `ErrVolumeLimitReached`, `ErrVolumeOtherVM`
  - `(*Postgres) CreateVolume(ctx, projectID string, in domain.CreateVolumeInput) (domain.Volume, error)` — id = `makeVirtualMachineID(projectID, name)`와 같은 규칙
  - `ListVolumes(ctx, projectID) ([]domain.Volume, error)`, `GetVolume(ctx, projectID, id) (domain.Volume, error)`
  - `DeleteVolume(ctx, projectID, id) error` — vm_id가 있으면 `ErrVolumeAttached`
  - `AttachVolume(ctx, projectID, volumeID, vmID string) error` — 한 트랜잭션에서 볼륨 행 잠그고 검사(같은 프로젝트 VM 존재, 다른 VM에 붙음 → `ErrVolumeOtherVM`, 같은 VM이면 그대로 성공, VM의 볼륨 수 ≥ 8 → `ErrVolumeLimitReached`)
  - `DetachVolume(ctx, projectID, volumeID) error` — vm_id를 null로(이미 null이어도 성공)
  - `ListVolumesOfVM(ctx, projectID, vmID) ([]domain.Volume, error)`

- [ ] **Step 1: 실패하는 시험** (`KLOUDIA_STORE_TEST_DATABASE_URL`, 로컬 `podman run postgres:16`으로 띄움)
  - `TestCreateVolumeChecksNameAndSize`: 0과 1025 GiB → `ErrVolumeSizeOutOfRange`, 같은 이름 두 번 → `ErrVolumeNameTaken`, 정상은 `SizeBytes == 20<<30`
  - `TestAttachVolumeLimitAndProject`: 다른 프로젝트 VM → `ErrVolumeNotFound` 또는 VM 없음 오류, 8개 붙인 VM에 9번째 → `ErrVolumeLimitReached`, 다른 VM에 붙은 볼륨 → `ErrVolumeOtherVM`
  - `TestDeleteAttachedVolumeIsRefused`: 붙은 볼륨 삭제 → `ErrVolumeAttached`, 떼고 나면 삭제 성공
  - `TestDeletingVMDetachesItsVolumes`: `DeleteVirtualMachine` 후 볼륨 행이 남고 `VMID == ""`
- [ ] **Step 2:** `go test ./internal/store -run Volume` 실패 확인
- [ ] **Step 3:** 스키마: `volumes(id text PK, project_id text NOT NULL REFERENCES projects ON DELETE CASCADE, name text NOT NULL, size_bytes bigint NOT NULL CHECK (size_bytes > 0), vm_id text REFERENCES virtual_machines(id) ON DELETE SET NULL, created_at timestamptz NOT NULL DEFAULT now(), UNIQUE(project_id, name))` + `vm_id` 인덱스. `ON DELETE SET NULL`이 "가상 머신 삭제 → 떨어짐"을 맡는다. 위 메서드 구현.
- [ ] **Step 4:** 시험 통과, `go test ./...` 통과
- [ ] **Step 5:** Commit `Store volumes and their VM attachments`

### Task 4: 매니페스트와 프로비저너

**Files:**
- Create: `backend/internal/kubevirt/volume.go`, `backend/internal/kubevirt/volume_test.go`, `backend/internal/kubevirt/dynamic_applier_mutate_test.go`
- Modify: `backend/internal/kubevirt/provisioner.go`(Applier에 메서드 추가), `backend/internal/kubevirt/dynamic_applier.go`, `backend/internal/kubevirt/provisioner_test.go`(`recordingApplier`), `backend/internal/kubevirt/manifest.go`(`VirtualMachineProvisioningPlan.Volumes` 반영)
- Modify: `backend/internal/domain/domain.go`(`VirtualMachineProvisioningPlan`에 `Volumes []Volume`)

**Interfaces:**
- Consumes: Task 1의 bus·serial 규칙, Task 3의 `domain.Volume`
- Produces:
  - `VolumeDataVolumeName(volumeID string) string` = `volumeID + "-volume"`
  - `volumeSerial(volumeID string) string` — Task 1에서 정한 길이 안, volumeID에서 결정적으로
  - `BuildVolumeDataVolume(namespace, storageClass, accessMode string, v domain.Volume) map[string]any` — `source.blank`, 크기 `v.SizeBytes`, 라벨 `kloudia.io/project`, `kloudia.io/volume`
  - `AttachVolumeToSpec(vm map[string]any, v domain.Volume) bool` / `DetachVolumeFromSpec(vm map[string]any, volumeID string) bool` — 디스크·볼륨 이름 `vol-` + 짧은 해시, 이미 있으면/없으면 false(변경 없음)
  - Applier 새 메서드 `MutateVirtualMachine(ctx, namespace, name string, mutate func(vm map[string]any) (changed bool)) error` — Get→mutate→Update를 `retry.RetryOnConflict`로, VM NotFound면 `ErrVirtualMachineNotFound` 반환
  - `(*Provisioner) CreateVolume(ctx, v domain.Volume) error`, `DeleteVolume(ctx, v domain.Volume) error`(NotFound 성공), `AttachVolume(ctx, vmID string, v domain.Volume) error`, `DetachVolume(ctx, vmID string, volumeID string) error`(VM NotFound면 nil)
  - `CreateVirtualMachine`는 `plan.Volumes`를 처음부터 정의에 넣는다(`AttachVolumeToSpec`).

- [ ] **Step 1: 실패하는 시험**
  - `TestBuildVolumeDataVolumeIsBlank`: `source == {blank: {}}`, `storage == "20Gi"`, storageClassName·accessModes 전달, ownerReferences 없음
  - `TestAttachVolumeToSpecAddsHotpluggablePair`: disks에 `{name, serial, disk.bus=<Task1 값>}`, volumes에 `{dataVolume: {name: "<id>-volume", hotpluggable: true}}`; 두 번째 호출은 false이고 쌍이 하나
  - `TestDetachVolumeIsIdempotent`: 뗀 뒤 쌍 없음, 다시 떼면 false, rootdisk·cloudinitdisk 그대로
  - `TestMutateVirtualMachineRetriesOnConflict`: fake dynamic client에서 첫 Update가 Conflict → 재시도 후 두 볼륨 모두 남음(`dynamic_applier_conflict_test.go` 방식)
  - `TestDetachVolumeFromMissingVM`: `MutateVirtualMachine`이 `ErrVirtualMachineNotFound` → `DetachVolume` nil
  - `TestDeleteVirtualMachineLeavesVolumes`: `DeleteVirtualMachine`이 지우는 리소스는 VM과 `<vm>-rootdisk`뿐
  - `TestBuildResourcesAttachesPlanVolumes`: plan에 볼륨 2개 → 정의에 hotpluggable 쌍 2개
- [ ] **Step 2:** `go test ./internal/kubevirt -run 'Volume|Mutate'` 실패 확인
- [ ] **Step 3:** 위 시그니처 구현
- [ ] **Step 4:** `go test ./...`, `go vet ./...` 통과
- [ ] **Step 5:** Commit `Build volume DataVolumes and hotplug them into VMs`

### 멈춤 지점

Task 1~4가 끝나면 사용자에게 캔버스 링크와 실측 결과를 보이고 화면을 확인받는다. 확인 뒤 2단계 계획(API, 화면 코드, Playwright·e2e)을 쓴다.
