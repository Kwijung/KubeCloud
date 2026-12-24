# 이미지 1: 가상 머신으로 이미지 만들기 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 루트 디스크 스냅샷(새로 뜨거나 기존 것)으로 프로젝트 이미지를 채워, 그 이미지로 가상 머신을 복제할 수 있게 한다.

**Architecture:** `images`에 원본 종류·형식·펌웨어·진행률 열을 더하고, 이미지 캐시 재조정기가 원본 종류별로 캐시 DataVolume의 `spec.source`를 고른다(스냅샷이면 `source.snapshot`). API는 스냅샷 ID나 가상 머신 ID를 받아 이미지를 만들고, 가상 머신이면 C단계 루트 디스크 스냅샷 흐름을 거친다. 이미지를 채우는 동안 원본 스냅샷 삭제를 막는다.

**Tech Stack:** Go(chi, pgx v5, client-go dynamic), CDI v1.66.1, React/Vite/TS(react-query, `frontend/src/ui`), Playwright.

**Spec:** `docs/superpowers/specs/2026-12-24-images-design.md` (6.1, 6.2, 6.4, 6.8, 6.9절). 업로드(6.3), ISO(6.5), Windows 구성(6.6), 화면 콘솔(6.7)은 뒤의 계획 2~4에서 한다.

## Global Constraints

- 화면 문구는 입력 형식, 못 하는 이유, 위험 경고만. 부차 설명을 넣지 않는다(`/Users/nathan/workspace/my_app/kloudia/DESIGN.md`, 저장소 밖, 커밋 금지).
- 화면 부품은 `frontend/src/ui`만 쓴다.
- 용어는 `docs/ui-glossary.md`(가상 머신, 이미지, 스냅샷, 루트 디스크).
- 새 DB 열은 기존 행이 지금 동작 그대로가 되는 기본값을 갖는다. 열을 NOT NULL에서 NULL 허용으로 바꾸지 않는다(옛 버전으로 되돌려도 읽혀야 한다). 되돌리기 점검 SQL을 `deploy/rollback-checks/`에 둔다.
- 커밋 메시지 끝: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- 저장소 시험: 같은 셸에서 `export FJORD_STORE_TEST_DATABASE_URL='postgres://postgres:pw@127.0.0.1:55439/kloudia?sslmode=disable'`(`store/machine_type_test.go:17`).
- 140.99를 쓰기 전에 CI 세션(`uds:/tmp/cc-socks/3405.sock`)에 알리고, origin/main을 합치고 푸시해 CI를 기다린 뒤 이 워크트리의 `scripts/kvirt.sh try`를 쓴다. 끝나면 `done`(절대 `--force` 아님).

## Review Focus

1. 이미지를 채우는 중에 원본 스냅샷을 지우는 요청 → `409 SNAPSHOT_IN_USE`로 거절. (Task 4 테스트)
2. 스냅샷이 아직 준비되지 않았을 때 "지금"으로 만든 이미지 → 캐시를 만들지 않고 `Pending`으로 기다린다. 실패한 스냅샷이면 이미지 `Failed`. (Task 3 테스트)
3. 10 GiB 루트 디스크 가상 머신으로 만든 이미지 → 같은 10 GiB 머신 타입으로 복제할 수 있어야 한다(최소 루트 디스크 = 원본 크기, 캐시도 정확히 10 GiB). (Task 2, 3 테스트)
4. 원본 가상 머신이나 스냅샷이 지워진 뒤에도 이미지 목록의 원본 칸이 비지 않는다(`source_name`). (Task 2 테스트)
5. 캐시 볼륨이 사라진 스냅샷 이미지 → 스냅샷이 있으면 다시 채우고, 없으면 `Failed`("이미지 데이터가 사라졌습니다"). URL 이미지는 지금처럼 다시 가져온다. (Task 3 테스트)

---

### Task 1: 이미지가 준비되기 전에 만든 가상 머신의 실패 원인 확인

스펙 6.9절. 원인을 모르므로 이 작업은 재현에서 시작한다.

**Files:**
- Modify(원인에 따라): `backend/internal/kubevirt/status_reader.go:233-252` (`importFailure`)
- Test: `backend/internal/kubevirt/status_reader_test.go`

- [ ] **Step 1: 140.99에서 재현.** CI 세션에 알리고 `kvirt.sh try` 없이 지금 배포된 main에서 한다: 공용 이미지를 하나 URL로 새로 등록(캐시 Importing)하고, 그 상태에서 바로 그 이미지로 가상 머신을 만든다. `FJORD_KUBECTL get events -n fjord-vms --field-selector involvedObject.name=<vm>-rootdisk -o yaml`로 이벤트의 `reason`, `involvedObject.kind`, `message`, `count`를 기록한다(결과를 `/private/tmp/claude-501/s/690326785710/scratchpad/images-6-9.log`에 저장). 실험 이미지와 가상 머신은 끝나고 지운다.
- [ ] **Step 2: 원인 판정을 ledger에 `Ruling:`으로 남긴다.** 이벤트가 `DataVolume`/`Error`이고 문구가 원본 PVC를 기다리는 것이면 짐작이 맞다. 아니면 찾은 원인을 적고 이 Task의 나머지 단계를 그 원인에 맞게 바꾼다.
- [ ] **Step 3: 실패 테스트 작성** (짐작이 맞을 때)

```go
func TestImportFailureIgnoresWaitingForCloneSource(t *testing.T) {
	events := []*unstructured.Unstructured{dataVolumeEvent("Error", "<Step 1에서 기록한 문구 그대로>", 1)}
	if got := importFailure(events); got != "" {
		t.Fatalf("importFailure = %q, want no failure while the clone source is coming", got)
	}
}
```

`dataVolumeEvent`가 테스트 파일에 없으면 같은 파일의 기존 이벤트 생성 도우미를 쓴다.

- [ ] **Step 4: 실행해 실패 확인** — `cd backend && go test ./internal/kubevirt -run TestImportFailureIgnoresWaitingForCloneSource -v` → FAIL.
- [ ] **Step 5: `importFailure`에서 원본을 기다리는 이벤트는 최종 실패로 보지 않게 고친다.** 판정은 Step 1의 문구에서 원본을 기다린다는 고정 부분(예: `waiting for it to appear`)으로 한다.
- [ ] **Step 6: 실행해 통과 확인** — `go test ./internal/kubevirt -v` → PASS.
- [ ] **Step 7: Commit** — `git commit -m "Keep a VM importing while its image's cache is still coming"`.

### Task 2: 이미지 데이터 열과 스냅샷 이미지 저장

**Files:**
- Modify: `backend/internal/store/postgres.go` (스키마 ALTER, 이미지 열 묶음 뒤)
- Modify: `backend/internal/store/image.go` (`imageSelectColumns`, `imageColumns`, `setMinRootDisk`, 새 함수)
- Modify: `backend/internal/domain/domain.go` (`Image`, `CreateImageInput`), `backend/internal/domain/image.go`
- Create: `deploy/rollback-checks/images-sources.sql`
- Test: `backend/internal/store/image_test.go`, `backend/internal/domain/image_test.go`

**Interfaces:**
- Produces:
  - `domain.Image`에 `SourceKind string json:"sourceKind"`(`url`/`upload`/`snapshot`), `SourceSnapshotID string json:"sourceSnapshotId,omitempty"`, `SourceName string json:"sourceName,omitempty"`, `Format string json:"format"`(`disk`/`iso`), `Firmware string json:"firmware"`(`bios`/`efi`), `Progress *int json:"progress,omitempty"`.
  - `domain.ImageSourceURL = "url"`, `ImageSourceUpload = "upload"`, `ImageSourceSnapshot = "snapshot"`, `ImageFormatDisk = "disk"`, `ImageFormatISO = "iso"`, `FirmwareBIOS = "bios"`, `FirmwareEFI = "efi"`.
  - `func (p *Postgres) CreateSnapshotImage(ctx context.Context, projectID string, input domain.CreateSnapshotImageInput) (domain.Image, error)`; `domain.CreateSnapshotImageInput{Name, OSType, Firmware string; Snapshot domain.Snapshot}`.
  - `func (p *Postgres) ListImagesFillingFrom(ctx context.Context, projectID, snapshotID string) ([]domain.Image, error)` — `source_snapshot_id = $2 AND cache_status IN ('Pending','Importing')`.
  - `func (p *Postgres) SetImageProgress(ctx context.Context, imageID string, progress *int) error`.
  - `func (p *Postgres) ImageFirmwareOfVM(ctx context.Context, projectID, vmID string) (osType, firmware string, err error)` — 가상 머신의 이미지에서 읽는다.

열(`postgres.go`, `ADD COLUMN IF NOT EXISTS`):

| 열 | 정의 |
|---|---|
| `source_kind` | `text NOT NULL DEFAULT 'url'` |
| `source_snapshot_id` | `text` |
| `source_name` | `text NOT NULL DEFAULT ''` |
| `format` | `text NOT NULL DEFAULT 'disk'` |
| `firmware` | `text NOT NULL DEFAULT 'bios'` |
| `progress` | `integer` |
| `min_root_disk_bytes` | `bigint` — 있으면 `virtual_size_bytes`에서 계산한 값 대신 쓴다 |

- [ ] **Step 1: 실패 테스트 작성** (`store/image_test.go`)

```go
func TestCreateSnapshotImageNeedsExactlyTheSnapshotSize(t *testing.T) {
	// 10 GiB 루트 디스크 스냅샷 → 최소 루트 디스크와 캐시가 정확히 10 GiB
	img := createSnapshotImage(t, db, "platform", "web-base", snapshotOfSize(10<<30, "web-01-0900", "web-01"))
	if *img.MinRootDiskBytes != 10<<30 { t.Fatalf("min root disk %d", *img.MinRootDiskBytes) }
	if domain.ImageCacheBytes(*img.MinRootDiskBytes) != 10<<30 { t.Fatal("cache must be 10 GiB") }
	if img.Status != "Importing" || img.CacheStatus != domain.ImageCachePending { t.Fatalf("%s/%s", img.Status, img.CacheStatus) }
	if img.SourceKind != "snapshot" || img.SourceName != "web-01-0900 (web-01)" || img.SourceURL != "" { t.Fatalf("%+v", img) }
}

func TestImageSourceNameOutlivesTheSnapshot(t *testing.T) {
	// 스냅샷 행을 지운 뒤에도 GetImage의 SourceName이 남는다
}

func TestExistingImagesKeepURLDiskBIOS(t *testing.T) {
	// 새 열 없이 넣은 행(직접 INSERT) → SourceKind "url", Format "disk", Firmware "bios"
}

func TestListImagesFillingFromOnlyCountsUnfinished(t *testing.T) {
	// Pending, Importing → 나옴; Ready, Failed → 안 나옴; 다른 스냅샷 → 안 나옴
}
```

- [ ] **Step 2: 실행해 실패 확인** — `cd backend && go test ./internal/store -run 'SnapshotImage|SourceName|KeepURLDisk|FillingFrom' -v` → 컴파일 실패.
- [ ] **Step 3: 열, 도메인 필드, 저장 함수 구현.** `CreateSnapshotImage`는 `createImage`와 같은 이름 중복 검사를 하고, `virtual_size_bytes = min_root_disk_bytes = Snapshot.SizeBytes`, `status = 'Importing'`, `cache_status = 'Pending'`, `cache_volume = ImageCacheVolumeName(id)`, `source_url = ''`로 넣는다. `setMinRootDisk`는 `min_root_disk_bytes`가 있으면 그것을 쓴다. 기존 `CreateImage`는 `source_kind='url'`과 요청의 `format`, `firmware`(빈 값이면 `disk`, `bios`)를 넣는다.
- [ ] **Step 4: 되돌리기 점검 SQL** `deploy/rollback-checks/images-sources.sql`: 옛 버전이 잘못 쓰게 될 행을 찾는다 — `SELECT id, name FROM images WHERE source_kind <> 'url' OR format <> 'disk' OR firmware <> 'bios';` (기존 파일들의 머리 주석 형식을 따른다).
- [ ] **Step 5: 실행해 통과 확인** — `go test ./internal/store ./internal/domain -v` → PASS (DB 환경 변수로 건너뜀 0).
- [ ] **Step 6: Commit** — `git commit -m "Record where an image comes from, its format and firmware"`.

### Task 3: 캐시를 스냅샷에서 채우기

**Files:**
- Modify: `backend/internal/kubevirt/image_cache.go` (`BuildImageCacheDataVolume`, `reconcileImage`, `ImageCacheStore`, `NewImageCache`)
- Modify: `backend/cmd/api/main.go:54`
- Test: `backend/internal/kubevirt/image_cache_test.go`

**Interfaces:**
- Consumes: Task 2의 `Image.SourceKind`, `SourceSnapshotID`, `SetImageProgress`.
- Produces:
  - `type ImageSnapshotSource interface { SnapshotState(ctx context.Context, projectID, snapshotID string) (exists bool, ready bool, failed bool, err error) }` — `NewImageCache`의 마지막 인자. main에서 store + `SnapshotStateReader`로 만든다.
  - 캐시 주석 `imageSourceAnnotation` 값: `url:<주소>` / `snapshot:<스냅샷 ID>` (`func imageSourceKey(image domain.Image) string`). 옛 캐시(주석이 맨 URL)는 `url:` 없이도 같은 것으로 본다.

- [ ] **Step 1: 실패 테스트 작성**

```go
func TestSnapshotImageCacheClonesTheSnapshot(t *testing.T) {
	dv := BuildImageCacheDataVolume("fjord-vms", "kvirt", "ReadWriteMany", snapshotImage("snap-1", 10<<30))
	// spec.source == {"snapshot": {"namespace": "fjord-vms", "name": SnapshotName("snap-1")}}
	// spec.pvc.resources.requests.storage == "10Gi"
}
func TestSnapshotImageWaitsForItsSnapshot(t *testing.T)        // ready=false → DataVolume 없음, 상태 Pending 그대로
func TestSnapshotImageFailsWhenItsSnapshotFailed(t *testing.T) // failed=true → Status "Failed", 메시지 비어 있지 않음
func TestLostSnapshotImageCacheRefillsFromTheSnapshot(t *testing.T) // Ready + PVC 없음 + 스냅샷 있음 → Pending
func TestLostSnapshotImageCacheFailsWithoutTheSnapshot(t *testing.T) // Ready + PVC 없음 + 스냅샷 없음 → Failed, "이미지 데이터가 사라졌습니다"
func TestImageCacheRecordsProgress(t *testing.T)               // DV status.progress "42.5%" → SetImageProgress(42)
func TestOldURLCacheAnnotationStillMatches(t *testing.T)       // 주석이 맨 URL인 DV를 지우지 않는다
```

- [ ] **Step 2: 실행해 실패 확인** — `go test ./internal/kubevirt -run 'SnapshotImage|LostSnapshot|Progress|OldURLCache' -v` → FAIL.
- [ ] **Step 3: 구현.** `Pending`에서 스냅샷 이미지는 `SnapshotState`를 묻고: 없거나 실패면 `fail(...)`, 준비 전이면 그대로 둔다, 준비되면 지금처럼 적용한다. `Ready`인데 PVC가 없을 때 스냅샷 이미지는 스냅샷이 있으면 `Pending`, 없으면 `fail("이미지 데이터가 사라졌습니다")` — 이 경우 `Status`가 Ready여도 `Failed`로 바꾼다(다시 받을 URL이 없다). `Importing` 중에는 DV `status.progress`를 정수로 읽어 바뀌었을 때만 `SetImageProgress`. 끝나면(`ready()`) 진행률을 NULL로.
- [ ] **Step 4: 실행해 통과 확인** — `go test ./internal/kubevirt ./cmd/... -v` → PASS, `go build ./...` 성공.
- [ ] **Step 5: Commit** — `git commit -m "Fill an image's cache from a root disk snapshot"`.

### Task 4: 이미지 만들기 API와 스냅샷 삭제 막기

**Files:**
- Modify: `backend/internal/httpapi/image_routes.go` (`createImage`에 `source` 분기)
- Modify: `backend/internal/httpapi/vm_revert_routes.go` (`createRootDiskSnapshot`에서 공용 부분 분리)
- Modify: `backend/internal/httpapi/snapshot_routes.go:366` 근처 (삭제 검사)
- Modify: `backend/internal/httpapi/router.go` (Store 인터페이스에 Task 2 함수)
- Test: `backend/internal/httpapi/image_test.go`, `backend/internal/httpapi/snapshot_routes_test.go`

**Interfaces:**
- Consumes: Task 2 `CreateSnapshotImage`, `ListImagesFillingFrom`, `ImageFirmwareOfVM`.
- Produces:
  - `POST /api/v1/projects/{projectID}/images` 본문 `{"name","osType","source":"snapshot","snapshotId"}` 또는 `{"name","osType","source":"vm","vmId"}`. `source`가 없거나 `"url"`이면 지금 동작.
  - `func takeRootDiskSnapshot(w http.ResponseWriter, r *http.Request, store Store, provisioner Provisioner, reader SnapshotStateReader, projectID, name, vmID string) (domain.Snapshot, bool)` — 잠금 없이 검사·생성·롤백까지. `createRootDiskSnapshot`과 이미지 경로가 같이 쓴다(잠금은 호출하는 쪽이 `vm/<id>`로 잡는다).
  - 오류 코드: `400 SNAPSHOT_NOT_ROOT_DISK`, `409 SNAPSHOT_NOT_READY`, `404 SNAPSHOT_NOT_FOUND`, `400 INVALID_IMAGE_SOURCE`(source가 다른 값이거나 둘 다/둘 다 없음), 가상 머신 경로는 C단계 코드 그대로(`VM_RUNNING`, `VM_REVERTING` 등).
- 관리자 경로 `/api/v1/admin/images`는 `url`만 받는다(스냅샷은 프로젝트 것이다).

- [ ] **Step 1: 실패 테스트 작성**

```go
func TestCreateImageFromRootSnapshot(t *testing.T)          // 201, sourceKind "snapshot", firmware = 원본 가상 머신 이미지의 펌웨어
func TestCreateImageFromVolumeSnapshotIsRefused(t *testing.T) // 400 SNAPSHOT_NOT_ROOT_DISK
func TestCreateImageFromUnreadySnapshotIsRefused(t *testing.T) // 409 SNAPSHOT_NOT_READY
func TestCreateImageFromRunningVMIsRefused(t *testing.T)    // 409 VM_RUNNING, 스냅샷도 이미지도 남지 않음
func TestCreateImageFromVMTakesASnapshotFirst(t *testing.T) // 201, 스냅샷 이름 "<이미지 이름>-YYYYMMDD-HHMM", 이미지 SourceSnapshotID = 그 스냅샷
func TestCreateImageFromVMRollsBackWhenImageNameTaken(t *testing.T) // 409 IMAGE_NAME_TAKEN, 새 스냅샷은 지워짐
func TestDeleteSnapshotRefusedWhileAnImageFillsFromIt(t *testing.T) // 409 SNAPSHOT_IN_USE, 메시지에 이미지 이름
```

이미지 이름 중복은 스냅샷을 뜨기 전에 먼저 검사하고(`GetImageByName` 또는 같은 쿼리), 그래도 경쟁으로 실패하면 새 스냅샷을 지운다.

- [ ] **Step 2: 실행해 실패 확인** — `go test ./internal/httpapi -run 'CreateImageFrom|WhileAnImageFills' -v` → FAIL.
- [ ] **Step 3: 구현.** 스냅샷 상태는 `withSnapshotState`(snapshot_routes.go)로 읽어 `Status == kubevirt.SnapshotReady`("Ready", `kubevirt/snapshot.go:19`)인지 본다.
- [ ] **Step 4: 실행해 통과 확인** — `go test ./... ` (DB 환경 변수 포함) → PASS.
- [ ] **Step 5: Commit** — `git commit -m "Make an image from a VM or one of its root disk snapshots"`.

### Task 5: 화면

**Files:**
- Modify: `frontend/src/api.ts:68-80,442-444` (`Image` 타입, `CreateImageRequest`)
- Modify: `frontend/src/pages/Images.tsx`, `frontend/src/pages/imageParts.tsx`
- Modify: `frontend/src/pages/VMDetail.tsx`, `frontend/src/pages/SnapshotDetail.tsx`
- Create: `frontend/src/pages/makeImageDialog.tsx`
- Modify: `frontend/src/i18n.ts`, `docs/ui-glossary.md`

**Interfaces:**
- Consumes: Task 4 API.
- Produces: `MakeImageDialog({ projectId, vm?: VirtualMachine, snapshot?: Snapshot, onClose })` — `vm`이면 시점 고르기(지금 + 그 가상 머신의 준비된 루트 디스크 스냅샷), `snapshot`이면 시점 없음.

캔버스(이미지, 가상 머신 상세, 스냅샷 상세)대로:
- 이미지 목록 열: 이름, OS, 형식(디스크/설치 ISO), 클러스터 준비, 가상 크기, 쓰는 가상 머신, 원본. 원본 칸은 굵은 종류(`URL`/`파일`/`스냅샷`) + `sourceUrl` 또는 `sourceName`. 상태가 Importing이고 `progress`가 있으면 "만드는 중 N%"(스냅샷), "가져오는 중 N%"(URL).
- 가상 머신 상세 머리글 `이미지로 만들기`(삭제 왼쪽). 되돌리는 중이면 비활성, 툴팁 "되돌리는 동안은 할 수 없습니다".
- 창: 이름(기본 `<가상 머신 이름>-image`, 도움말 "소문자, 숫자, 하이픈"), 시점(기본: 꺼져 있으면 "지금 (스냅샷을 새로 뜸)", 켜져 있으면 가장 최근 스냅샷), OS(원본 기본). 켜져 있고 "지금"이면 "가상 머신을 중지한 뒤 할 수 있습니다", `만들기` 비활성.
- 스냅샷 상세: `source === "rootdisk"`일 때만 `이미지로 만들기`. 창은 이름, OS, 최소 루트 디스크(읽기 전용).
- 만든 뒤 이미지 목록으로 이동.

- [ ] **Step 1:** 위 화면 구현.
- [ ] **Step 2:** `cd frontend && npm run build` → 성공, 타입 오류 0.
- [ ] **Step 3: Commit** — `git commit -m "Add 이미지로 만들기 to VM and snapshot pages"`.

### Task 6: 클러스터 시험

**Files:**
- Create: `frontend/e2e/images.spec.ts`

- [ ] **Step 1: 시험 작성.** `rootdisk.spec.ts`의 도우미(`stopped()`, API 폴링)를 따른다. 흐름: CirrOS 가상 머신 만들기 → 중지(vmiPhase "" 대기) → 가상 머신 상세 `이미지로 만들기`(시점 "지금") → 이미지 목록에서 원본 "스냅샷 …" 확인 → API로 이미지 Ready 대기 → 그 이미지로 같은 머신 타입의 가상 머신 만들기 → Running과 부팅 로그의 `login:` 확인 → 원본 스냅샷 삭제가 이미지를 채우는 동안 409인지는 Go 테스트가 맡는다. 끝에 만든 가상 머신, 이미지, 스냅샷을 모두 지운다.
- [ ] **Step 2:** CI 세션에 알림 → origin/main 합치기 → 푸시 → CI 통과 대기 → `FJORD_KUBECTL=/Users/nathan/workspace/my_app/kloudia/kvirt-kubectl ./scripts/kvirt.sh try` (이 워크트리의 스크립트).
- [ ] **Step 3:** `FJORD_UI_URL=http://192.168.140.99 npx playwright test e2e/images.spec.ts` → PASS. 전체 시험도 돌려 결과를 ledger에 적는다.
- [ ] **Step 4:** 되돌리기 점검 SQL을 140.99 DB에서 돌려 시험 뒤 빈 결과인지 확인. `kvirt.sh done`. 동료 세션(FIP/SG `uds:/tmp/cc-socks/1534.sock`, LB/컨테이너 `uds:/tmp/cc-socks/71940.sock`, CI)에 알림.
- [ ] **Step 5: Commit** — `git commit -m "Test making an image from a VM on a cluster"`.
