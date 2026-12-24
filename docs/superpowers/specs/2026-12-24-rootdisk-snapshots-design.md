# 루트 디스크 스냅샷 설계 (스냅샷 C단계)

작성 2026-12-24. 기준 코드 origin/main `3a5f6c7`.

## 1. 목표와 이유

스냅샷은 A(볼륨 스냅샷, 스냅샷으로 볼륨 만들기, main `f146eb4`) → B(볼륨을 스냅샷으로 되돌리기, main `ad9f9e3`) → C 순서로 만든다. C는 가상 머신의 루트 디스크에 같은 일을 한다. 업데이트하다 망가진 가상 머신을 이전 시점으로 되돌리는 것이 쓰임이다.

설정해 둔 가상 머신을 템플릿으로 복제하는 일은 C에 넣지 않는다. 다른 플랫폼은 그 일을 "가상 머신으로 이미지 만들기"로 하고 스냅샷은 그 밑에서 쓴다(OpenStack `createImage`, AWS `CreateImage`; 조사 2026-12-24, 출처는 아래 표). 그래서 이미지 단계에서 업로드, ISO와 함께 만든다(사용자 결정 2026-12-24 "ㅇㅋ 그렇게 가자").

## 2. 범위

### 포함

- 가상 머신 상세의 새 탭 "스냅샷"에서 루트 디스크 스냅샷 뜨기. 가상 머신이 꺼져 있을 때만.
- 같은 탭에 그 가상 머신의 루트 디스크 스냅샷 목록.
- 꺼진 가상 머신을 그 가상 머신의 루트 디스크 스냅샷으로 되돌리기, 되돌리기 취소, 실패 표시. B와 같은 복사 후 바꿔 끼우기.
- 스냅샷 목록의 "원본" 열에 "web-01 · 루트 디스크". 스냅샷 상세에 "가상 머신을 이 시점으로 되돌리기".
- 루트 디스크 스냅샷으로 볼륨 만들기(A의 기능 그대로). 망가진 루트 디스크를 다른 가상 머신에 붙여 파일을 꺼내는 데 쓴다.

### 제외

- 스냅샷으로 가상 머신 만들기, 가상 머신으로 이미지 만들기(이미지 단계).
- 붙은 볼륨까지 한 번에 뜨기(KubeVirt VirtualMachineSnapshot). 볼륨은 볼륨 화면에서 따로 뜬다.
- 실행 중인 가상 머신의 스냅샷. A와 같은 이유다(NFS 드라이버가 tar로 묶는 동안 디스크를 멈추지 않는다, A 설계 3절).
- 다른 가상 머신의 루트 디스크 스냅샷으로 되돌리기.

### 하면 안 되는 것

- 되돌리기가 실패하거나 취소됐을 때 원래 루트 디스크를 잃는 것.
- 되돌리는 동안 가상 머신이 켜지는 것.

## 3. 다른 플랫폼

| 플랫폼 | 루트 디스크 되돌리기 | 출처 (확인 수준) |
|---|---|---|
| AWS EC2 | Replace root volume: 스냅샷으로 새 볼륨을 만들어 바꿔 끼운다. 옛 볼륨은 기본으로 남긴다. 실패하면 원래 볼륨이 붙은 채로 남는다 | [Replace root volume](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/replace-root.html) (원문 확인, B 설계 2절) |
| OpenStack | 템플릿 복제는 `createImage`. 볼륨 기반 루트면 볼륨마다 Cinder 스냅샷을 뜬다 | `openstack/nova@f965b100:nova/compute/api.py:3744,3777` (코드 확인) |
| KubeVirt | VM 복제는 임시 VirtualMachineSnapshot + Restore 후 스냅샷을 지운다 | `kubevirt/kubevirt@c39f3b69:pkg/virt-controller/watch/clone/clone.go:306-333,256-262` (코드 확인) |

가져온 것: 복사본으로 바꿔 끼우고 실패하면 원래 디스크를 두는 AWS 방식(B와 같음), 가상 머신을 꺼야 한다는 조건(KubeVirt 복원이 VM을 꺼야 하는 것과 같다, A 설계 4절).

## 4. 설계

### 4.1 데이터

- `snapshots`에 `source text not null default 'volume'`(`volume` 또는 `rootdisk`), `vm_id text`(null 가능), `vm_name text`를 더한다. 루트 디스크 스냅샷은 `source = 'rootdisk'`, `vm_id`와 `vm_name`을 채우고 `volume_id`, `volume_name`은 빈 문자열이다.
  - 원본 가상 머신이 지워져도 스냅샷은 남고 이름과 크기를 보여 준다(A의 볼륨 규칙과 같다).
  - **가상 머신을 지우면 그 스냅샷들의 `vm_id`를 NULL로 바꾼다(`vm_name`은 남긴다).** 가상 머신 ID는 프로젝트와 이름으로만 만들어져(`backend/internal/store/postgres.go:463` `makeVirtualMachineID`, 볼륨과 달리 난수가 없다) 같은 이름으로 다시 만든 가상 머신이 옛 스냅샷을 자기 것으로 보게 되기 때문이다. 화면에는 "web-01 (삭제됨) · 루트 디스크"로 나온다.
  - `size_bytes`는 루트 디스크 크기다. 이 스냅샷으로 만든 볼륨과 되돌린 디스크도 이 크기다.
  - 디스크 세대는 저장하지 않는다. 뜰 때 원본 PVC 이름을 정하는 데만 쓴다(볼륨 스냅샷의 `VolumeDiskGeneration`과 같다, `backend/internal/domain/snapshot.go:13-14`). 스냅샷으로 디스크를 만들 때 원본은 VolumeSnapshot이라 세대가 필요 없다(`backend/internal/kubevirt/volume.go:94-97`).
- `virtual_machines`에 B의 볼륨과 같은 네 열을 더한다: `root_disk_generation integer not null default 0`, `revert_disk integer not null default 0`, `reverting_to text`, `revert_error text`.
- API의 스냅샷: `volumeId`, `volumeName`은 그대로 두고 `vmId`, `vmName`을 더한다(빈 값은 생략). 가상 머신: `revertingTo`, `revertError`를 더하고 상태에 `Reverting`을 더한다.

### 4.2 클러스터 이름

- 루트 디스크 DataVolume/PVC: 세대 0은 지금처럼 `<vm-id>-rootdisk`, 세대 N은 `<vm-id>-rootdisk-r<N>`. 기존 가상 머신은 바뀌지 않는다.
- VirtualMachine 안의 디스크 이름(`rootdisk`)은 바뀌지 않는다. 바꿔 끼울 때 `spec.template.spec.volumes`의 `rootdisk` 항목이 가리키는 DataVolume 이름만 고친다.
- 상태 읽기, 가상 머신 삭제, 스냅샷 원본 PVC 이름은 모두 세대에서 이름을 만든다(지금은 `-rootdisk`로 고정, `backend/internal/kubevirt/status_reader.go:58,91`, `manifest.go:18,230`).

### 4.3 스냅샷 뜨기

`POST /snapshots {"name", "vmId"}` (볼륨은 지금처럼 `volumeId`; 둘 중 하나만).

- vm/<id> 잠금 안에서: 가상 머신이 있고, 되돌리는 중이 아니고, **꺼져 있어야** 한다. 꺼짐은 볼륨 스냅샷과 같은 `VirtualMachineHalted`로 판단한다: runStrategy가 `Halted`이고 VMI가 없음(`backend/internal/kubevirt/snapshot.go:123-142`). runStrategy가 `Always`면 VMI가 잠깐 없어도 KubeVirt가 다시 켜므로 꺼진 것이 아니다. 아니면 409 `VM_RUNNING`. 상태가 "중지됨"으로 보여도 VMI가 남아 있는 몇 초가 있다(실측 2026-12-24 140.99) — 화면 상태가 아니라 이 검사로 판단한다.
- 루트 디스크 DataVolume이 Succeeded여야 한다(이미지를 아직 가져오는 중이면 409 `VM_DISK_NOT_READY`). 클러스터에 가상 머신이 없으면(`VirtualMachineHalted`는 이 경우 참) 같은 409로 거절한다.
- VolumeSnapshot의 원본은 지금 세대의 루트 디스크 PVC.

### 4.4 스냅샷이 가상 머신을 잡는 동안

루트 디스크 스냅샷이 만드는 중이거나 실패했으면(A와 같은 규칙: 실패해도 tar가 돌고 있을 수 있다) 그 가상 머신의 시작, 되돌리기, 삭제를 409로 거절한다(`SNAPSHOT_IN_PROGRESS`, `SNAPSHOT_FAILED`). 볼륨에 대한 A의 `refuseWhileSnapshotting`과 같은 검사를 가상 머신에 둔다.

### 4.5 되돌리기

`POST /vms/{id}/revert {"snapshotId"}`, 취소는 `DELETE /vms/{id}/revert`. B의 볼륨 되돌리기와 같은 흐름이다.

1. 잠금 vm/<id> → snapshot/<sid>.
2. 조건: 스냅샷의 `vm_id`가 이 가상 머신(아니면 400 `SNAPSHOT_OF_OTHER_VM`; 지운 가상 머신의 스냅샷은 `vm_id`가 NULL이라 여기서 걸린다), 클러스터에서 Ready(409 `SNAPSHOT_NOT_READY`, 못 읽으면 503), 4.3과 같은 꺼짐 검사(409 `VM_RUNNING`), 되돌리는 중 아님(409 `VM_REVERTING`), 4.4의 검사.
3. `revert_disk`를 올리고 `reverting_to`를 적은 뒤 새 DataVolume(`-rootdisk-r<revert_disk>`, 원본은 스냅샷)을 만든다. 클러스터가 거부하면 502 `REVERT_FAILED`, `reverting_to`는 지우고 번호는 남긴다(B와 같음).
4. 가상 머신을 읽을 때(목록, 상세) 새 디스크 상태를 본다.
   - 성공: VirtualMachine의 `rootdisk` 볼륨을 새 DataVolume으로 고친다 → `root_disk_generation = revert_disk`, `reverting_to = NULL` → 옛 디스크를 지운다. VirtualMachine 수정이 실패하면 아무것도 바꾸지 않고 다음 읽기에서 다시 한다. 수정은 같은 값을 다시 써도 되는 동작이라 DB 갱신이 실패해도 다음 읽기에서 이어진다.
   - 실패: `revert_error`를 적고 새 디스크를 지운다. 가상 머신은 원래 디스크 그대로다.
   - 그 밖: 상태 `Reverting`, CDI가 기다리는 이유를 상태 메시지로 보여 준다.
5. 되돌리는 동안 시작은 409 `VM_REVERTING`. 삭제도 거절한다(먼저 취소).
6. 쓰지도 만들지도 않는 루트 디스크 세대는 읽을 때 가상 머신 잠금 안에서 다시 확인한 뒤 지운다(B의 볼륨과 같음). 가상 머신을 지우면 0번부터 `max(root_disk_generation, revert_disk)`번까지 모두 지운다.
7. 스냅샷은 그 스냅샷으로 되돌리는 가상 머신이 있는 동안 지울 수 없다(409 `SNAPSHOT_IN_USE`).

### 4.6 스냅샷으로 볼륨 만들기

A와 같다. 원본 PVC 이름만 루트 디스크 세대에서 만든다. 만든 볼륨은 일반 볼륨이다.

### 4.7 화면

캔버스 [VMDetail, SnapshotList, SnapshotDetail](https://claude.ai/artifact/PjGL1uiFwBktxZqrqWCRTU) (2026-12-24 수정).

- 가상 머신 상세에 탭 "스냅샷". 카드 머리글 "루트 디스크 스냅샷 (N)", 오른쪽에 `스냅샷으로 되돌리기`, 맨 끝에 `스냅샷 뜨기`(강조). 실행 중이면 둘 다 막고 머리글 아래에 "가상 머신을 중지한 뒤 할 수 있습니다". 되돌리는 중이면 `되돌리기 취소`.
- 머리글의 상태 배지 "되돌리는 중", 실패하면 화면 위에 경고 "되돌리지 못했습니다: <이유>". 되돌리는 동안 `시작`은 막는다.
- 되돌리기 창: 제목 "가상 머신 web-01 되돌리기", 스냅샷 고르기(사용 가능한 것만, 최신 순), 경고 "루트 디스크에 <시각> 이후 쓴 데이터는 사라집니다". 버튼 `되돌리기`(위험).
- 스냅샷 목록 "원래 볼륨" 열을 "원본"으로. 루트 디스크 스냅샷은 "web-01 · 루트 디스크", 가상 머신 상세로 연결.
- 스냅샷 상세: 원본 행, `가상 머신을 이 시점으로 되돌리기`(실행 중이면 막고 이유).

### 4.8 이전 버전으로 내릴 때

`deploy/rollback-checks/rootdisk-snapshots.sql`:

```sql
SELECT 'vm', id FROM virtual_machines WHERE root_disk_generation > 0 OR revert_disk > 0 OR reverting_to IS NOT NULL
UNION ALL
SELECT 'snapshot', id FROM snapshots WHERE source <> 'volume';
```

이전 API는 `-rootdisk`만 알아 되돌린 가상 머신의 디스크를 못 찾고, 루트 디스크 스냅샷을 원본 볼륨이 없는 볼륨 스냅샷으로 본다.

## 5. 시험

- store: 루트 디스크 스냅샷 기록, 되돌리기 시작/마침/끝내기/취소 후 재시도(B와 같은 번호 규칙), 실행 중·되돌리는 중 거절.
- kubevirt: 세대별 이름, 상태 읽기가 세대를 따른다, 바꿔 끼우기 패치, 삭제가 모든 세대를 지운다, 남은 세대 찾기.
- httpapi: 뜨기 조건(VMI 남은 경우 포함), 4.4 잡기, 되돌리기 성공/실패/취소/거절, 시작·삭제 거절, 스냅샷 삭제 거절.
- e2e(140.99): 가상 머신을 만들고 끈 뒤 화면에서 스냅샷 → 켜서 파일을 바꾸고 끔 → 화면에서 되돌리기 → 켜서 파일이 스냅샷 시점인지(md5). 루트 디스크 스냅샷으로 볼륨을 만들어 다른 가상 머신에 붙여 md5.

## 6. 빌더에게 남기는 것

- 가상 머신을 지울 때 루트 디스크 PVC까지 지울지는 지금 코드(DataVolume만 지움, `backend/internal/kubevirt/manifest.go:216-233`)와 B의 `DeleteVolumeDisk`(DataVolume과 PVC 둘 다)를 맞춰 정한다. 세대별로 지우게 되므로 B와 같이 둘 다 지운다.

- 탭 안 표의 빈 상태 문구, 버튼 아이콘.
- VirtualMachine 수정 방법(merge patch 또는 JSON patch). 다른 필드를 덮지 않으면 된다.
