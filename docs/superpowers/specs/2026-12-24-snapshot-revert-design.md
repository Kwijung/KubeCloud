# 스냅샷 설계 B: 볼륨을 스냅샷으로 되돌리기

작성 2026-12-24. 기준 코드 origin/main `f146eb4`. A 설계는 `2026-12-24-snapshots-design.md`.
진행 방식: 사용자가 순서와 방법을 맡김("니가 판단해서 진행시켜", 2026-12-24). 이 문서의 결정은 모두 Claude의 판단이다.

## 1. 목표

볼륨을 그 볼륨의 스냅샷 시점으로 되돌린다. 볼륨 ID, 이름, 게스트 안 장치 경로는 그대로다. 스냅샷 이후에 쓴 데이터는 사라진다.

## 2. 다른 플랫폼 (2026-12-24 조사, 서브에이전트가 원문·코드를 읽음)

| 플랫폼 | 되돌리기 | 조건 | 실패하면 | 근거 |
|---|---|---|---|---|
| OpenStack Cinder | 제자리 되돌리기(`os-revert`, 3.40) | 가장 최근 스냅샷만, 볼륨 `available`(떼어 둠), 크기 같음. 볼륨 `reverting`, 스냅샷 `restoring` | 볼륨 `error`. 드라이버가 허용하면 미리 뜬 안전 스냅샷이 남음(NFS·RBD는 안 뜸) | `cinder@2b9ca942:cinder/api/v3/volumes.py:257-280`, `cinder/volume/api.py:394-410`, `cinder/volume/manager.py:1083-1227`, [API ref](https://docs.openstack.org/api-ref/block-storage/v3/index.html) |
| Horizon | 되돌리기 화면 없음(스냅샷 행 동작은 볼륨 만들기·삭제 등) | | | `horizon@aa4cedf6:openstack_dashboard/dashboards/project/snapshots/tables.py:243-247`, `grep -rniE revert` 범위: openstack_dashboard |
| AWS EBS | 제자리 없음. 새 볼륨을 만들어 바꿔 붙임. 루트 디스크는 Replace root volume(새 볼륨으로 바꿔 끼움, 옛 볼륨은 기본으로 남김, 실패하면 원래 볼륨이 붙은 채로 남음) | | | [EBS 복원](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-restoring-volume.html), [Replace root volume](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/replace-root.html) |
| GCP·Azure | 문서상 새 디스크를 만들고 바꿔 붙임 | | | [GCP](https://docs.cloud.google.com/compute/docs/disks/restore-snapshot), [Azure](https://learn.microsoft.com/en-us/azure/virtual-machines/snapshot-copy-managed-disk) (읽은 두 쪽 범위에서 제자리 복원 언급 없음) |
| KubeVirt VirtualMachineRestore | 기본은 새 이름의 PVC를 만들고 VM이 그것을 가리키게 바꿈. `InPlace`는 원래 PVC를 먼저 지움 | VMI가 없어야 함 | `InPlace`는 자동 되돌림 없음(코드에서 찾지 못함, 추정) | `kubevirt@c3d19093:pkg/storage/snapshot/restore.go:146-167,533-568,659-674` |
| Proxmox VE | "Rollback", 확인 문구 "… Current state will be lost." VM을 멈추고 잠금 | ZFS는 가장 최근 스냅샷만 | | `pve-manager@ca3bcb0f:www/manager6/tree/SnapshotTree.js:262-278`, `pve-storage@3ac027fd:src/PVE/Storage/ZFSPoolPlugin.pm:678-703` |

CSI 표준에는 되돌리기가 없다(`container-storage-interface/spec@ec99a840:spec.md:50`). 우리 NFS 드라이버는 스냅샷 tar를 새 볼륨에 푸는 것만 한다(`csi-driver-nfs@d2aaf7c7:pkg/nfs/controllerserver.go:537,566-575`).

가져온 것:
- 떼어 둔 볼륨만 되돌린다(Cinder `available`, KubeVirt VMI 없음).
- 되돌리는 동안 볼륨을 `되돌리는 중`으로 잠근다(Cinder `reverting`).
- 새 디스크를 만들고 다 되면 바꿔 끼운다. 실패하면 원래 디스크가 그대로 남는다(AWS Replace root volume, KubeVirt 기본 정책).
- 확인 창에 "스냅샷 이후 데이터는 사라진다"를 쓴다(Proxmox).

가져오지 않은 것:
- "가장 최근 스냅샷만": Cinder·ZFS는 저장소가 스냅샷을 이어 붙여 두기 때문이다. 우리 스냅샷은 각자 완전한 tar라 어느 것으로 되돌려도 다른 스냅샷이 망가지지 않는다(추정: 복원 경로가 tar 풀기뿐이라는 코드 근거).
- Cinder처럼 실패 시 `error`: 원래 디스크가 남으므로 볼륨은 사용 가능으로 돌아간다.

## 3. 범위

포함:
- 볼륨 상세의 `스냅샷으로 되돌리기`(스냅샷 고르기, 기본은 가장 최근 사용 가능 스냅샷).
- 스냅샷 상세의 `볼륨을 이 시점으로 되돌리기`.
- 되돌리는 중 상태와 `되돌리기 취소`.
- 실패하면 볼륨 상세에 이유를 보여 준다.

제외: 붙어 있는 볼륨(멈춘 VM 포함) 되돌리기, 루트 디스크(C), 되돌리기 전 자동 안전 스냅샷(사용자가 먼저 뜨면 된다).

## 4. 설계

### 4.1 디스크 세대

- 볼륨 표에 `disk_generation`(쓰는 디스크), `revert_disk`(되돌리기가 마지막으로 잡은 디스크 번호), `reverting_to`(되돌리는 스냅샷 ID), `revert_error`를 더한다. 앞의 둘은 `integer not null default 0`.
- 볼륨의 DataVolume 이름: 세대 0은 지금처럼 `<id>-volume`, 세대 N은 `<id>-volume-r<N>`. 기존 볼륨은 바뀌지 않는다.
- 되돌리기를 시작할 때마다 `revert_disk`를 하나 올린다. 클러스터가 시작을 거부해도 그 번호는 쓴 것으로 남긴다(클러스터가 디스크를 만든 뒤 실패를 돌려줄 수 있어서). 취소하거나 실패한 시도의 디스크(지워지는 중일 수 있음)를 다음 시도가 다시 쓰지 않는다.
- 마치기·끝내기는 스냅샷이 아니라 디스크 번호로 시도를 가리킨다. 상태를 읽은 뒤 취소하고 다시 되돌려도, 옛 시도의 결과가 새 시도를 마치지 않는다.
- 붙이기, 상태 읽기, 스냅샷 원본, 삭제는 모두 현재 세대 이름을 쓴다. 장치 경로와 디스크 이름은 볼륨 ID에서 나오므로 그대로다.

### 4.2 흐름

1. `POST /volumes/{id}/revert {"snapshotId"}`. VM 잠금 없이 `volume/<id>` 다음 `snapshot/<sid>` 잠금.
2. 조건: 스냅샷이 이 볼륨의 것(아니면 400 `SNAPSHOT_OF_OTHER_VOLUME`), 클러스터에서 Ready(아니면 409 `SNAPSHOT_NOT_READY`, 못 읽으면 503), 볼륨이 사용 가능(붙어 있으면 409 `VOLUME_ATTACHED`, 다른 상태면 409 `VOLUME_NOT_AVAILABLE`), 이 볼륨에 뜨는 중이거나 실패한 스냅샷이 없음(409 `SNAPSHOT_IN_PROGRESS`·`SNAPSHOT_FAILED`; 그 스냅샷이 옛 디스크를 읽고 있을 수 있다).
3. 표에 `reverting_to`를 적고 `revert_error`를 비운 뒤, 세대 N+1 DataVolume을 스냅샷에서 만든다. 클러스터가 거부하면 표를 되돌리고 502 `REVERT_FAILED`.
4. 상태를 읽을 때(목록·상세 새로고침) 세대 N+1 DataVolume을 본다.
   - Succeeded: 잠금 안에서 세대를 N+1로 올리고 `reverting_to`를 비운 뒤 세대 N을 지운다. 지우기 실패는 로그만 남긴다(공간만 낭비).
   - Failed: 세대 N+1을 지우고 `reverting_to`를 비우고 `revert_error`에 이유를 적는다. 볼륨은 세대 N 그대로 사용 가능.
   - 그 밖: 상태 `Reverting`. CDI가 기다리는 이유(조건 메시지)를 상태 메시지로 보여 준다. 스냅샷이 클러스터에서 사라지면 CDI는 실패로 바꾸지 않고 기다리기만 하므로(`cdi@c8129be:pkg/controller/datavolume/snapshot-clone-controller.go:343-354`, 리뷰어가 코드 확인) 사용자가 취소해야 한다.
   - 쓰지도 만들지도 않는 디스크(옛 디스크 지우기가 실패했거나, 거부된 시작이 남긴 디스크)는 같은 읽기에서 볼륨 잠금 안에서 다시 확인한 뒤 지운다.
   - 볼륨을 지우면 0번부터 `max(disk_generation, revert_disk)`번까지 모든 디스크를 지운다.
5. `DELETE /volumes/{id}/revert`(취소): 세대 N+1을 지우고 `reverting_to`를 비운다.

### 4.3 막는 것

- 되돌리는 중: 붙이기·삭제·스냅샷 뜨기·다시 되돌리기는 409(상태가 사용 가능이 아니므로 기존 검사로 막힌다. 삭제는 `deletable`에 `Reverting`이 없음을 시험으로 확인).
- 되돌리는 중인 스냅샷은 지울 수 없다(409 `SNAPSHOT_IN_USE`).

### 4.4 화면

- 볼륨 상세 머리글: `스냅샷으로 되돌리기` 버튼. 붙어 있으면 비활성 + 이유 "가상 머신에서 뗀 뒤 되돌릴 수 있습니다", 사용 가능한 스냅샷이 없으면 "사용 가능한 스냅샷이 없습니다".
- 창: 스냅샷 고르기(이름·뜬 시각), 경고 한 줄 "{시각} 이후에 쓴 데이터는 사라집니다.", 버튼 `되돌리기`(위험 색).
- 되돌리는 중: 상태 표시 `되돌리는 중`, 머리글에 `되돌리기 취소`.
- 실패: 볼륨 상세 위에 경고 "되돌리지 못했습니다: {이유}. 볼륨은 그대로입니다."
- 스냅샷 상세: `볼륨을 이 시점으로 되돌리기`(원래 볼륨이 있을 때만, 같은 창).
- 문구 규칙(DESIGN.md): 부차 설명 없음. 남기는 것은 못 하는 이유와 위험 경고.

## 5. 시험

- 단위: 이름 세대, 조건별 오류 코드, 성공·실패·취소 후 세대와 DataVolume, 되돌리는 중 삭제·붙이기·스냅샷 삭제 거부.
- 클러스터(140.99, 다른 세션 확인 후): 볼륨에 파일 쓰기 → 스냅샷 → 파일 바꾸기 → 되돌리기 → 붙여서 md5가 스냅샷 때 값인지 확인. A에서 못 한 "스냅샷으로 만든 볼륨의 md5"도 같이 본다.
- 가장 긴 볼륨 ID로 세대 이름이 CDI에서 통과하는지 확인(추정: DataVolume 이름 제한 253자 안).
- e2e: 볼륨 상세에서 되돌리기 → 되돌리는 중 → 사용 가능.

## 6. 이전 버전으로 되돌릴 때 (배포)

되돌리기가 없는 이전 API는 볼륨 디스크를 늘 `<id>-volume`으로 찾는다(origin/main `f146eb4`: `backend/internal/kubevirt/volume.go:16-18`). 그래서 이 기능으로 한 번이라도 되돌린 볼륨(`disk_generation > 0`)이나 되돌리는 중인 볼륨(`reverting_to IS NOT NULL`)이 남은 채 이전 API로 내리면, 아래 일이 생긴다(코드 읽기로 확인, 실측 아님).

- (되돌린 볼륨) 상태는 `클러스터에 없음`으로 보인다(이름이 맞는 DataVolume이 없다, `volume_status.go`의 `volumeState`가 `nil`이면 Missing).
- 그 볼륨을 붙이면 VM spec이 없는 `<id>-volume`을 가리켜 핫플러그가 실패한다.
- 그 볼륨을 지우면 `<id>-volume`이 없어 지운 것으로 치고 표의 행만 지운다. 실제 디스크 `<id>-volume-r<N>`은 클러스터에 남는다(데이터는 남지만 콘솔에서 닿을 수 없다).
- 되돌린 볼륨으로 스냅샷을 뜨면 없는 PVC를 원본으로 가리켜 스냅샷이 끝나지 않는다.
- 되돌리는 중인 볼륨(`disk_generation = 0`)은 이전 API에서 사용 가능으로 보이고 붙이거나 지울 수 있다. 지우면 만들던 `-r<N>` 디스크가 남는다.
- 거부된 시작이나 지우기 실패로 남은 디스크(`-r<N>`)는 이전 API가 모른다.
- 되돌리지 않은 볼륨(`disk_generation = 0`, `reverting_to IS NULL`, `revert_disk = 0`)은 영향이 없다. 더한 열은 이전 API가 읽지 않는다.

그래서 이전 버전으로 내리기 전에 다음을 확인한다.

```sql
SELECT id, name, disk_generation, revert_disk, reverting_to FROM volumes
WHERE disk_generation > 0 OR revert_disk > 0 OR reverting_to IS NOT NULL;
```

- 결과가 없으면 그대로 내려도 된다.
- 결과가 있으면 내리지 않는 것이 기본이다. 꼭 내려야 하면, 사용자에게 알린 뒤 그 볼륨을 새 API로 지우거나(데이터 삭제), 되돌리는 중이면 먼저 취소한다. PVC 이름은 바꿀 수 없어 `-r<N>` 디스크를 `<id>-volume`으로 옮기는 방법은 없다(쿠버네티스 PVC 이름은 바꿀 수 없음, 새로 만들어 복사해야 함).
- 시험 클러스터에서는 시험으로 만든 볼륨을 모두 지운 뒤 내린다.
