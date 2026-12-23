# 볼륨 2단계 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 1단계의 저장·클러스터 코드 위에 볼륨 API와 화면(캔버스 `1798008351-39c4` 기준)을 붙여, 콘솔에서 볼륨을 만들고 붙이고 떼고 지울 수 있게 한다.

**Architecture:** 볼륨 상태는 DB 행 + DataVolume + VMI `status.volumeStatus`로 계산한다(목록 요청마다 DataVolume·VMI를 한 번씩 나열). API는 `/api/v1/projects/{projectID}/volumes`. 화면은 기존 목록 A안 부품(`ListCard`, `useSelection`, `BulkDeleteDialog`)을 재사용한다.

**Tech Stack:** Go(chi, client-go dynamic), React/TS(react-query), Playwright

**Spec:** `docs/superpowers/specs/2026-12-23-volumes-design.md` (특히 5.3, 5.4, "2단계에서 꼭 지킬 것")

## Global Constraints

- API 상태 값: `Creating`, `Available`, `Attaching`, `InUse`, `Detaching`, `Failed`, `Missing`. 화면 문구: 만드는 중, 사용 가능, 붙이는 중, 사용 중, 떼는 중, 오류, 클러스터에 없음.
- 붙이기는 `Available`일 때만. 떼기는 언제나. 삭제는 붙어 있지 않을 때만(store 콜백 안에서 클러스터 삭제).
- 크기 1–1024 GiB, VM당 8개. 테넌트 화면에 스토리지 클래스·PVC·DataVolume 이름을 보이지 않는다.
- UI 부품은 직접 만든 것(`frontend/src/ui`)만 쓴다.
- 커밋 끝: `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`

## Review Focus

1. 떼는 중인 볼륨(옛 VMI에 남음)을 다른 VM에 붙이면 거부 → Task 5 `TestVolumeStatesDetachingWhileOldVMIHoldsIt`, Task 6 `TestAttachRefusesVolumeNotAvailable`
2. VM 만들기가 클러스터에서 실패하면 그 요청으로 만든 볼륨이 남지 않음 → Task 6 `TestCreateVMWithVolumesRollsBackOnProvisionFailure`
3. 붙이기가 클러스터에서 실패하면 DB도 떨어진 상태로 돌아감 → Task 6 `TestAttachRollsBackOnClusterFailure`
4. VM 만들기 요청의 볼륨이 9개 이상이거나 이름이 겹치면 아무것도 만들지 않고 400 → Task 6 `TestCreateVMRejectsBadVolumeList`
5. 클러스터에 DataVolume이 없는 볼륨은 `Missing`이고 지울 수 있음 → Task 5, Task 6 `TestDeleteMissingVolume`

---

### Task 5: 볼륨 상태 계산

**Files:** Create `backend/internal/kubevirt/volume_status.go`, `volume_status_test.go`

**Interfaces:**
- Produces: `(*StatusReader) VolumeStates(ctx, volumes []domain.Volume) (map[string]VolumeState, error)`, `type VolumeState struct{ Status, Message string }`. DataVolume과 VMI를 네임스페이스에서 한 번씩 나열한다. `volumeState(v, dv, vmis)` 순수 함수로 계산.
- 규칙: DV 없음→Missing; DV phase `Failed`→Failed(+메시지); Succeeded 아님→Creating; 붙음(vm_id): 그 VM의 VMI가 있으면 volumeStatus에서 `volumeDiskName`이 phase `Ready`→InUse, 있는데 Ready 아님→Attaching(메시지에 reason/message, `Failed`류면 Failed), 없음→Attaching; VMI 없음→InUse. 안 붙음: 어떤 VMI의 volumeStatus에 남아 있으면 Detaching, 아니면 Available.

- [ ] 실패하는 표 시험 `TestVolumeStateTable`, `TestVolumeStatesDetachingWhileOldVMIHoldsIt`(fake dynamic client) → 구현 → `go test ./internal/kubevirt` → 커밋

### Task 6: 볼륨 API

**Files:** Create `backend/internal/httpapi/volume_routes.go`, `volume_routes_test.go`; Modify `router.go`(Store/Provisioner/StatusReader 인터페이스, VM 만들기), `domain/volume.go`(`DevicePath string json:"devicePath,omitempty"`), `cmd/api/main.go`(VolumeStateReader 연결)

**Interfaces:**
- `Dependencies.VolumeStateReader` (`VolumeStates`), nil이면 상태를 `Available`/`InUse`로 DB에서만 정함.
- Provisioner 인터페이스에 `CreateVolume, DeleteVolume, AttachVolume, DetachVolume` 추가(noop 포함).
- 경로: `GET /volumes`, `POST /volumes {name,sizeGiB,vmId?}`, `GET /volumes/{id}`, `DELETE /volumes/{id}`, `POST /volumes/{id}/attach {vmId}`, `POST /volumes/{id}/detach`. 응답 볼륨에 status, statusMessage, 붙어 있으면 devicePath(`kubevirt.VolumeDevicePath`).
- 오류 코드: `INVALID_VOLUME_NAME`(400), `VOLUME_SIZE_OUT_OF_RANGE`(400), `VOLUME_NAME_TAKEN`(409), `VOLUME_NOT_FOUND`(404), `VM_NOT_FOUND`(404, 붙이기 대상), `VOLUME_ATTACHED`(409), `VOLUME_ATTACHED_ELSEWHERE`(409), `VOLUME_LIMIT_REACHED`(409), `VOLUME_NOT_AVAILABLE`(409, 상태 포함), `VOLUME_PROVISION_FAILED`/`VOLUME_ATTACH_FAILED`/`VOLUME_DETACH_FAILED`/`VOLUME_DELETE_FAILED`(502).
- 만들기: 행 → DataVolume(실패 시 행 삭제, 502) → vmId 있으면 붙이기(실패 시 볼륨은 남기고 502 `VOLUME_ATTACH_FAILED`).
- 붙이기: 상태 `Available` 아니면 409 → store.AttachVolume → provisioner.AttachVolume(실패 시 store.DetachVolume, 502).
- 떼기: 붙어 있지 않으면 204 → provisioner.DetachVolume → store.DetachVolume.
- VM 만들기: `volumes: [{name,sizeGiB}]` ≤8, 이름 중복 없음, 각 이름·크기 검사를 먼저(400 `INVALID_VOLUME_REQUEST`). 순서: 볼륨 행+DV → store VM → store 붙이기 → provisioner VM(plan.Volumes). 어느 단계든 실패하면 만든 볼륨을 떼고 지운다(VM 행은 지금처럼 남김).

- [ ] fake store/provisioner로 실패 시험(Review Focus 2–5 포함, `TestVolumeRoutesHappyPath`) → 구현 → `go test ./...` → 커밋

### Task 7: 화면

**Files:** Create `frontend/src/pages/VolumeList.tsx`, `VolumeDetail.tsx`, `volumeParts.tsx`(상태 배지, 붙이기·떼기 대화 상자, 안내 블록); Modify `api.ts`, `app/queries.ts`(`useVolumes`, 바쁜 상태 4초 갱신), `App.tsx`(경로 `volumes`, `volumes/:volumeId`), `app/Layout.tsx`(메뉴 활성), `pages/VMDetail.tsx`(볼륨 탭), `pages/VMCreate.tsx`(볼륨 추가), `pages/Dashboard.tsx`(볼륨 카드), `i18n.ts`(ko/en), `docs/ui-glossary.md`

- 캔버스 그대로: 목록 A안, 만들기 대화 상자(이름·크기·붙일 VM 선택), 일괄 삭제는 붙은 볼륨 건너뜀, 상세의 떼기 경고, VM 볼륨 탭(루트 디스크 줄+볼륨 표+장치 경로+펼침 안내+복사 버튼), VM 만들기 볼륨 줄(최대 8).
- [ ] `npx tsc --noEmit -p .`, `npm run build` 통과 → 커밋

### Task 8: 배포와 e2e

- [ ] `frontend/e2e/volumes.spec.ts`: 볼륨 만들기 → 목록에 보임 → VM에 붙이기 → VM 볼륨 탭에 장치 경로 → 떼기 → 삭제. 실제 클러스터(140.99)에서.
- [ ] api·web 이미지 빌드·배포, 게스트 안에서 `lsblk`로 붙은 볼륨 확인, e2e 전체 통과 → 커밋
