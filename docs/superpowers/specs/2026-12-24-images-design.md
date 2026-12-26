# 이미지 단계 설계: 가상 머신으로 이미지 만들기, 파일 업로드, ISO 설치

작성 2026-12-24. 기준 코드 origin/main `58ce46a`. 화면 시안은 [캔버스](https://claude.ai/artifact/PjGL1uiFwBktxZqrqWCRTU)의 이미지, 가상 머신 만들기, 가상 머신 상세, 스냅샷 상세에 있다.

## 1. 목표와 이유

사용자는 가상 머신 하나를 설정해 두고, 그것을 이미지로 만들어 여러 대를 복제해 쓰려 한다. 그 첫 가상 머신을 ISO로 설치하는 사람도 많다. Windows도 그렇게 준비한다(사용자 2026-12-24: "윈도우도 포함. 리눅스도 iso로 말아서 준비하는 사람도 많더라고?").

지금은 이미지를 http(s) URL로만 등록한다. 등록하면 CDI가 그 URL을 이미지마다 캐시 DataVolume 하나로 가져오고, 가상 머신은 그 캐시를 복제한다(`backend/internal/kubevirt/image_cache.go:29-80`, `manifest.go:224-230`). 이 단계에서 이미지를 얻는 길을 셋으로 늘린다. 순서는 사용자가 정했다.

1. 가상 머신으로 이미지 만들기
2. 이미지 파일 업로드
3. ISO 설치(Linux, Windows)

## 2. 사용자 결정 (2026-12-24)

| 항목 | 결정 |
|---|---|
| 1 | 루트 디스크 스냅샷을 먼저 뜨고, 그 스냅샷으로 이미지를 채운다("1-B"). 스냅샷 상세에서도 "이미지로 만들기"를 한다 |
| 2 | 브라우저 → 우리 API → 클러스터 안 `cdi-uploadproxy`로 흘려 보낸다. 이어 올리기는 없다("2-A") |
| 3 | Windows 루트 디스크는 virtio. virtio-win 드라이버 ISO는 따로 내장하지 않고, 다른 ISO처럼 이미지로 등록해 두 번째 CD-ROM으로 고른다("윈도우도 iso든 뭐든 이미지 등록으로 할 수 있으면 안되나") |

## 3. 범위

### 포함

- 가상 머신 상세의 `이미지로 만들기`. 시점은 "지금"(루트 디스크 스냅샷을 새로 뜸)이나 그 가상 머신의 기존 루트 디스크 스냅샷이다. "지금"은 가상 머신이 꺼져 있을 때만 된다.
- 루트 디스크 스냅샷 상세의 `이미지로 만들기`.
- 이미지 등록 창의 `파일 업로드`. 진행률은 이미지 목록의 상태 열에 보인다.
- 이미지 형식 "디스크"와 "설치 ISO". `.iso`로 끝나는 파일이나 URL은 설치 ISO다.
- 가상 머신 만들기의 "ISO에서 설치" 탭. 설치 ISO, OS(Linux/Windows), Windows이면 드라이버 ISO(선택)를 고른다. 루트 디스크는 머신 타입 크기의 빈 디스크다.
- 가상 머신 상세 볼륨 탭의 CD-ROM 줄과 `빼기`. 가상 머신이 꺼져 있을 때만 된다.
- 화면 콘솔(VNC). 지금 콘솔은 시리얼 텍스트뿐이다(`backend/internal`, `frontend/src`에서 "vnc" 검색 0건, 2026-12-24). Windows 설치 화면과 대부분의 Linux 설치 ISO 부트 메뉴는 그래픽이라 화면 콘솔이 있어야 설치할 수 있다.
- OS가 Windows인 가상 머신의 펌웨어와 장치 구성(6.4절). 이미지로 복제한 Windows 가상 머신도 같은 구성으로 뜬다.

### 제외

- 업로드 이어 올리기, 업로드 크기 상한 설정 화면.
- 실행 중인 가상 머신의 "지금" 시점 이미지. 스냅샷 C단계와 같은 이유다(NFS 드라이버가 tar로 묶는 동안 디스크를 멈추지 않는다, `docs/superpowers/specs/2026-12-24-snapshots-design.md` 3절).
- 볼륨 스냅샷으로 이미지 만들기. 부팅 디스크가 아니다.
- 실행 중 CD-ROM 빼기(hotplug). 7.3절.
- 무인 설치(응답 파일, sysprep). Tekton `windows-efi-installer`가 하는 일이다(kubevirt-tekton-tasks@53e9cd4 `release/pipelines/windows-efi-installer/windows-efi-installer.yaml`).
- 이미지 내보내기(다운로드).

### 하면 안 되는 것

- 만드는 중인 이미지의 원본 스냅샷이 지워져 이미지가 반쯤 채워지는 것.
- 업로드가 끊긴 이미지가 "준비됨"이 되는 것.
- 설치를 마친 Windows 가상 머신과, 그것으로 만든 이미지에서 복제한 가상 머신의 펌웨어가 달라 부팅이 안 되는 것.

## 4. 다른 플랫폼

확인 수준: 코드 = 공개 저장소를 받아 읽음(`/private/tmp/claude-501/s/690326785710/scratchpad/peers`, 2026-12-24, 실행하지 않음), 원문 = 문서를 직접 읽음, 실측 = 140.99에서 확인.

| 주제 | 다른 플랫폼 | 출처 (확인 수준) |
|---|---|---|
| 가상 머신 → 이미지 | Nova는 인스턴스에서 이미지를 만든다 | nova@f965b10 `nova/compute/api.py:3744,3777`, 허용 상태 `:3580-3583` (코드) |
| | Harvester는 볼륨을 CDI 복제로 이미지로 내보내고, 그 볼륨을 쓰는 파드가 있으면 거절한다 | harvester@939ee7e8 `pkg/image/cdi/cdi.go:302-359`, `pkg/api/volume/handler.go:113-123` (코드) |
| | CDI는 복제 원본이 쓰이는 동안 조용히 기다린다 | containerized-data-importer@c8129be0 `pkg/controller/clone/common.go:95-108` (코드) |
| 업로드 | Harvester는 multipart를 자기 API로 받아 UploadTokenRequest로 토큰을 받고 `cdi-uploadproxy`로 흘려 보낸다. qcow2는 앞 1024바이트에서 가상 크기를 읽는다 | harvester `pkg/image/cdi/upload.go:83-227` (코드) |
| | CDI 업로드 토큰은 5분, 프록시는 이어 올리기가 없다 | CDI `pkg/apiserver/apiserver.go:229`, `uploadserver.go:332-343` (코드) |
| | CDI는 gz/zst/xz를 풀고, qcow2/vmdk/vdi/vhd/vhdx를 변환하고, ISO는 raw로 그대로 둔다 | CDI `pkg/importer/format-readers.go:159-198` (코드) |
| | Glance 업로드 상한 1 TiB | glance@6e78561 `glance/common/config.py:447` (코드) |
| ISO | Harvester는 ISO를 이미지 라벨로 구분하고, ISO 디스크를 SATA CD-ROM으로 만든다 | harvester-ui-extension@e5253f3 `labels-annotations.js:55-56`, `mixins/harvester-vm/index.js:519-521` (코드) |
| | KubeVirt는 virtio CD-ROM을 거절한다. common-templates 검증 규칙은 CD-ROM 버스로 SATA만 허용한다 | kubevirt@c39f3b6 `pkg/storage/admitters/disks.go:194-200`, common-templates@7e01a3d `templates/windows11.tpl.yaml:71-76` (코드) |
| | Tekton Windows 설치: 설치 ISO는 SATA CD-ROM bootOrder 2, 빈 루트 디스크는 virtio bootOrder 1, virtio-win은 두 번째 SATA CD-ROM | kubevirt-tekton-tasks@53e9cd4 `windows-efi-installer.yaml:184-258` (코드) |
| | Harvester는 ISO PVC를 가상 머신마다 복제해 붙이고, 꺼낼 때 볼륨만 빼고 그 PVC를 지운다 | harvester `pkg/data/template.go:1066-1082`, `pkg/api/vm/handler.go:425-498` (코드) |
| | Nova는 disk_format iso를 CD-ROM 루트로 붙인다 | nova `nova/virt/libvirt/blockinfo.py:433-439` (코드) |
| Windows 구성 | Windows 11/2022/2025: EFI 상태 보존, TPM 보존, Secure Boot, SMM. Hyper-V 기능 묶음, 종료 유예 3600초 | common-instancetypes@acc0bf2 `preferences/windows/11/kustomization.yaml:11-14`, `preferences/components/hyperv/hyperv.yaml:7-35`, `preferences/windows/base/kustomization.yaml:10-19` (코드) |
| | EFI를 켜면 secureBoot를 비워도 Secure Boot로 보고 SMM을 요구한다 | kubevirt@c3d1909(v1.9.1) `pkg/virt-api/webhooks/validating-webhook/admitters/vmi-create-admitter.go:1462-1464,1480-1483` (코드) |
| | 보존 TPM/EFI는 VM마다 10Mi PVC를 만들고, `vmStateStorageClass` → kubevirt 기본 → k8s 기본 순으로 클래스를 고른다 | kubevirt v1.9.1 `pkg/storage/backend-storage/backend-storage.go:53,412-436,514` (코드) |
| | Hyper-V 기능마다 노드 선택자 `hyperv.node.kubevirt.io/<기능>`이 붙는다 | kubevirt v1.9.1 `pkg/virt-controller/services/nodeselectorrenderer.go:204-218` (코드) |
| 화면 콘솔 | KubeVirt는 `virtualmachineinstances/vnc` 하위 리소스를 웹소켓으로 연다. Harvester 화면은 `@novnc/novnc` 1.7.0을 쓴다 | kubevirt v1.9.1 `pkg/virt-api/api.go:356`, harvester-ui-extension `package.json:10` (코드) |
| virtio-win | 드라이버 소스는 BSD-3-Clause. Windows 10 이상 드라이버는 Microsoft attestation 서명(WHQL 아님) | [LICENSE](https://raw.githubusercontent.com/virtio-win/kvm-guest-drivers-windows/master/LICENSE), [virtio-win-pkg-scripts README](https://raw.githubusercontent.com/virtio-win/virtio-win-pkg-scripts/master/README.md) (원문) |
| | stable 주소는 0.1.302 ISO(877,373,440바이트)로 넘어간다 | `curl -sIL https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso`, 2026-12-24 (실측) |

140.99 실측(2026-12-24, `kvirt-kubectl get nodes -o json`, `get storageprofile kvirt`; 설치가 바뀌기 전 값이라 구현 전에 다시 본다):

- `kvirt-worker-kvm1`에 Hyper-V 라벨 12개(base, frequencies, ipi, reenlightenment, reset, runtime, synic, synic2, synictimer, time, tlbflush, vpindex), `kvirt-worker-7nzvkx`에는 0개.
- StorageProfile `kvirt`는 ReadWriteMany, Filesystem.

## 5. 접근

### 5.1 고려한 것

| 기능 | 안 | 장단 | 결정 |
|---|---|---|---|
| VM → 이미지 | A. 루트 디스크 PVC를 바로 복제 | 단계가 하나. 실행 중이면 CDI가 조용히 기다린다(위 표) | |
| | B. 루트 디스크 스냅샷을 뜨고 스냅샷으로 캐시를 채움 | C단계 코드를 그대로 쓴다. 실행 중이어도 기존 스냅샷으로 만들 수 있다 | 사용자 선택 |
| 업로드 | A. 브라우저 → 우리 API → `cdi-uploadproxy` | 인증과 프로젝트 확인을 우리 API에서 한다. 이어 올리기 없음 | 사용자 선택 |
| | B. 브라우저가 업로드 프록시로 바로 | 프록시를 밖에 열어야 한다 | |
| | C. 객체 저장소에 먼저 올리고 URL로 가져오기 | 저장소가 하나 더 필요하다 | |
| Windows 디스크 | virtio / SATA | virtio가 빠르다. 설치 중에 viostor 드라이버를 한 번 불러와야 한다 | virtio (사용자) |
| 드라이버 ISO | 내장 containerDisk / 이미지 등록 | 내장은 등록이 필요 없지만 KubeVirt가 테스트용이라 설명한다(kubevirt `containerimages/container-disk-images.md:2`) | 이미지 등록 (사용자) |

## 6. 설계

### 6.1 이미지 데이터

`images`에 열을 더한다. 기존 행은 기본값으로 지금과 같이 동작한다.

| 열 | 값 | 뜻 |
|---|---|---|
| `source_kind` | `url`(기본) / `upload` / `snapshot` | 원본 종류. 화면의 "원본" 열 |
| `source_snapshot_id` | 스냅샷 ID 또는 NULL | `snapshot`일 때. 화면은 스냅샷 이름과 그 가상 머신 이름을 보여 준다(스냅샷이 지워져도 남게 이름을 같이 저장: `source_name`) |
| `source_name` | 문자열 | `upload`이면 파일 이름, `snapshot`이면 "스냅샷 이름 (가상 머신 이름)" |
| `format` | `disk`(기본) / `iso` | 설치 ISO 여부 |
| `firmware` | `bios`(기본) / `efi` | 이 이미지로 만든 가상 머신의 펌웨어. 기존 행은 모두 `bios`라 지금 동작 그대로다. URL·업로드 등록은 OS가 Windows일 때 창에서 고르고(기본 UEFI), Linux는 `bios`. 스냅샷 이미지는 원본 가상 머신의 펌웨어를 물려받고 바꿀 수 없다 |
| `progress` | 0-100 또는 NULL | 업로드와 채우기 진행률. CDI DataVolume `status.progress`에서 읽는다(Harvester `pkg/image/cdi/cdi.go:76-129`와 같은 방식) |

형식(`format`)은 등록 창에서 고른다. 파일 이름이나 URL 경로가 `.iso`로 끝나면 "설치 ISO"를 기본으로 채운다(서명된 다운로드 주소처럼 접미사가 없는 경우를 위해 고를 수 있게 둔다).

`source_url`은 `url`일 때만 채운다. 상태(`status`)는 지금의 Importing/Ready/Failed에 `Uploading`을 더한다. 업로드가 끝나 CDI가 변환하는 동안은 Importing이다.

### 6.2 캐시 DataVolume의 원본

`BuildImageCacheDataVolume`(`image_cache.go:33-67`)이 원본 종류에 따라 `spec.source`를 고른다.

| 종류 | `spec.source` | 크기 |
|---|---|---|
| url | `http.url` (지금과 같음) | qcow2는 헤더의 가상 크기(`imageprobe.go:35-63`). 디스크가 아니면 `HEAD`의 Content-Length(ISO와 raw). 둘 다 없으면 지금처럼 크기를 모른 채 등록하고 캐시하지 않는다 |
| upload | `upload: {}` | 업로드 시작 요청에 담긴 크기(6.3절) |
| snapshot | `snapshot: {namespace, name: SnapshotName(id)}` (C단계 `rootdisk.go:64`와 같은 형태) | 스냅샷의 원본 루트 디스크 크기 |

지금 재조정 코드는 캐시가 사라지면 URL에서 다시 가져온다(`image_cache.go:156-163`). 업로드와 스냅샷 이미지는 다시 가져올 원본이 없을 수 있다. 그래서 그 둘은 캐시가 사라지면 `Failed`("이미지 데이터가 사라졌습니다")로 둔다. 스냅샷이 아직 있으면 다시 채운다.

캐시 DataVolume 주석의 `imageSourceAnnotation`은 URL 이미지면 주소 그대로, 다른 원본이면 "종류:원본"이다(`upload:<이미지 ID>`, `snapshot:<스냅샷 ID>`). URL 이미지에 접두어를 붙이지 않는 것은 이전 버전이 만든 캐시가 그대로 맞게 하려는 것이고, URL은 http(s)로만 시작해 다른 원본과 겹치지 않는다. 같은 이름의 옛 캐시를 구별하는 용도는 그대로다.

### 6.3 업로드

API 두 개.

1. `POST /api/v1/projects/{projectID}/images` (관리자는 `/api/v1/admin/images`)에 `{"name","osType","source":"upload","fileName","fileBytes","header"}`. `header`는 브라우저가 `File.slice(0, 32)`로 읽은 앞 32바이트(base64)다.
   - qcow2 머리면 가상 크기를 거기서 읽는다(`imageprobe`의 qcow2 해석을 바이트 함수로 빼서 같이 쓴다). 아니면 `fileBytes`가 크기다.
   - 업로드 형식은 qcow2, raw(`.img`, `.raw`), ISO만 받는다. 압축 파일과 vmdk/vdi/vhd/vhdx는 업로드 전에 크기를 알 수 없어 받지 않는다(CDI 업로드 DataVolume은 크기를 먼저 정해야 한다). URL 등록은 지금처럼 CDI가 처리하는 형식을 다 받는다.
   - 이미지를 `Uploading`으로 저장하고, 캐시 DataVolume(`source.upload`)을 만들고, 이미지를 돌려준다.
2. `PUT /api/v1/projects/{projectID}/images/{imageID}/upload`에 파일 본문을 그대로(`Content-Type: application/octet-stream`).
   - 이미지가 `Uploading`이고 아직 업로드가 시작되지 않았을 때만 받는다(동시에 두 번 올리기 거절, `409 IMAGE_UPLOAD_BUSY`).
   - DataVolume이 `UploadReady`가 될 때까지 최대 60초 기다린다(Harvester와 같은 값, `upload.go`).
   - `upload.cdi.kubevirt.io/v1beta1` `UploadTokenRequest`로 토큰을 받아(`containerized-data-importer-api/pkg/apis/upload/v1beta1/types.go:26`) 클러스터 안 `cdi-uploadproxy` 서비스의 `/v1beta1/upload`로 본문을 흘려 보낸다. 본문의 앞 32바이트가 1단계의 `header`와 다르면 끊고 실패로 둔다.
   - 브라우저 연결이 끊기거나 프록시가 오류를 내면 이미지를 `Failed`("업로드가 끊겼습니다")로 두고 캐시 DataVolume을 지운다. 다시 올리려면 이미지를 지우고 새로 등록한다.
   - 업로드 진행률은 우리 API가 흘려 보낸 바이트로 센다(CDI 진행률은 업로드 중에 오르지 않는다). 다 보낸 뒤에는 DataVolume이 Succeeded가 될 때까지 Importing으로 둔다.
- 백엔드 재시작으로 끊긴 업로드: 시작 후 재조정이 `Uploading`인데 흘려 보내는 요청이 없는 이미지를 `Failed`로 바꾼다. 요청이 살아 있는지는 프로세스 안의 표로 안다(백엔드는 한 벌이다).
- 앞단: 140.99의 CloudiA LB 465는 L4 TCP다(2026-12-22 사용자 승인으로 만든 설정, 메모리 `cloudia-kvirt-cluster.md`). 웹 컨테이너의 nginx(`frontend/nginx.conf`)는 기본이 본문 1 MiB 상한(`client_max_body_size 1m`)이고 본문을 다 받은 뒤 넘긴다(`proxy_request_buffering on`) ([core 모듈](https://nginx.org/en/docs/http/ngx_http_core_module.html#client_max_body_size), [proxy 모듈](https://nginx.org/en/docs/http/ngx_http_proxy_module.html#proxy_request_buffering), 2026-12-24 원문 확인). 업로드 경로(`location ~ ^/api/v1/.*/images/[^/]+/upload$`)에만 `client_max_body_size 0; proxy_request_buffering off; proxy_read_timeout 24h;`를 둔다.
- 업로드 크기 상한: 설정값 `FJORD_IMAGE_UPLOAD_MAX_BYTES`, 기본 1 TiB(Glance 기본과 같음). 넘으면 1단계에서 `413 IMAGE_TOO_LARGE`.
- 화면: 업로드를 시작하면 창을 닫고 목록 상태에 "업로드 중 63%"를 보여 준다. 업로드가 진행 중인 동안 목록 위에 "업로드가 끝날 때까지 이 탭을 닫지 마세요". 브라우저 안에서 다른 화면으로 가도 업로드는 이어지게 업로드 요청은 화면 부품 밖(전역 상태)에서 들고 있는다.

### 6.4 가상 머신으로 이미지 만들기

API: `POST /api/v1/projects/{projectID}/images`에 `{"name","osType","source":"snapshot","snapshotId"}` 또는 `{"name","osType","source":"vm","vmId"}`.

- `snapshotId`: 그 프로젝트의 루트 디스크 스냅샷(`source = 'rootdisk'`)이고 사용 가능이어야 한다. 아니면 `409 SNAPSHOT_NOT_READY` / `400 SNAPSHOT_NOT_ROOT_DISK`.
- `vmId`: C단계의 `createRootDiskSnapshot` 검사(`vm_revert_routes.go`: 꺼짐, 되돌리는 중 아님, 루트 디스크 준비됨)를 그대로 거쳐 스냅샷을 새로 뜬다. 스냅샷 이름은 `<이미지 이름>-<YYYYMMDD-HHMM>`. 이미지는 `Importing`, 캐시는 스냅샷이 준비될 때까지 `Pending`으로 기다린다.
- OS와 펌웨어는 원본 가상 머신의 것을 물려받는다. OS는 창에서 바꿀 수 있지만 펌웨어는 바꾸지 않는다(설치된 디스크의 부트 방식은 바뀌지 않는다).
- 최소 루트 디스크는 스냅샷의 원본 루트 디스크 크기다.
- 이미지를 채우는 동안 그 스냅샷 삭제를 거절한다(`409 SNAPSHOT_IN_USE`, "이 스냅샷으로 이미지를 만드는 중입니다"). C단계의 `ListVMsRevertingTo` 검사 옆에 둔다. 다 채운 뒤에는 스냅샷을 지워도 이미지는 남는다(CDI 복제가 끝난 별도 볼륨이다).
- 원본 가상 머신이 지워져도 이미지는 남는다. 화면의 원본은 저장한 `source_name`을 보여 준다.

### 6.5 ISO 설치

가상 머신 만들기 요청에 `"boot": {"iso": "<이미지 ID>", "driverIso": "<이미지 ID 또는 빈값>", "osType": "linux|windows"}`를 더한다. `imageId` 대신 쓴다.

- 설치 ISO와 드라이버 ISO는 `format = 'iso'`이고 준비된 이미지여야 한다.
- 루트 디스크: 머신 타입(또는 직접 입력) 크기의 빈 DataVolume(`source.blank`). bootOrder 1, virtio.
- 설치 ISO: 이미지 캐시를 복제한 DataVolume `<vm>-cdrom-0`을 SATA CD-ROM으로, bootOrder 2. 드라이버 ISO는 `<vm>-cdrom-1`, bootOrder 없음. 가상 머신마다 복제하는 것은 RWO 스토리지에서도 여러 가상 머신이 같은 ISO를 쓰게 하려는 것이다(Harvester와 같음).
- cloud-init을 붙이지 않는다. 화면의 "접속 계정" 묶음은 ISO 탭에서 숨긴다.
- 루트 디스크가 bootOrder 1이라 설치가 끝나면 ISO를 빼지 않아도 디스크로 부팅한다(Tekton과 같음).
- `virtual_machines.image_id`(NOT NULL, `store/postgres.go:93`)에는 설치 ISO의 ID를 넣는다. 열을 NULL 허용으로 바꾸지 않아 옛 버전으로 되돌려도 읽힌다. 가상 머신 목록과 상세의 이미지 칸은 "ISO 설치: <이름>"으로 보인다.
- 가상 머신에 `os_type`, `firmware`, `driver_iso_image_id`를 더한다. 이미지 기반 가상 머신은 이미지의 값을 복사해 둔다(기존 행은 이미지에서 채운다). 펌웨어와 이후 "이미지로 만들기"의 기본값은 이 열을 본다. ISO 가상 머신의 펌웨어는 Windows면 `efi`, Linux면 `bios`.
- CD-ROM을 빼도 `image_id`는 그대로 둔다("어디서 설치했는지"). 그래서 그 가상 머신이 있는 동안 설치 ISO 이미지는 지울 수 없다. 드라이버 ISO는 빼면 `driver_iso_image_id`를 비운다.

CD-ROM 빼기: `DELETE /api/v1/projects/{projectID}/vms/{vmID}/cdroms/{0|1}`. 가상 머신이 꺼져 있을 때만(`409 VM_RUNNING`). VirtualMachine에서 그 디스크와 볼륨을 빼고 DataVolume을 지우고, 기록한 ISO 이미지 ID를 비운다. 꺼진 상태에서만 하므로 RestartRequired가 생기지 않는다.

### 6.6 OS가 Windows인 가상 머신

펌웨어가 `efi`인 가상 머신은 EFI(Secure Boot, 상태 보존), SMM, TPM(상태 보존)을 켠다. 여기에 OS가 Windows이면 Hyper-V 기능, 시계, 태블릿, 종료 유예를 더한다. `osType = windows`인 이미지나 ISO로 만든 가상 머신은 `BuildResources`(`manifest.go:17-111`)에서 다음을 더한다. 값은 common-instancetypes Windows 11 설정(4절 표)을 따른다.

- `firmware.bootloader.efi: {secureBoot: true, persistent: true}`, `features.smm.enabled: true`, `devices.tpm: {persistent: true}`.
- `features.hyperv`: relaxed, vapic, vpindex, spinlocks 8191, synic, synictimer(direct), tlbflush, frequencies, reenlightenment, ipi, runtime, reset. `clock`: utc, hpet 끔, pit delay, rtc catchup, hyperv 타이머.
- `devices.inputs`: USB 태블릿(VNC 마우스 위치가 맞게).
- `terminationGracePeriodSeconds: 3600`.
- 디스크는 virtio, 네트워크는 지금처럼 virtio.

배포 설정: KubeVirt CR에 `spec.configuration.vmStateStorageClass`를 둔다. 값은 설치마다 다르므로 설치 스크립트의 변수로 둔다(140.99는 `kvirt`). 비어 있고 k8s 기본 클래스도 없으면 Windows 가상 머신 만들기가 KubeVirt에서 거절된다. 이때 오류를 가상 머신 상태 메시지로 보여 준다.

Linux는 지금 구성(BIOS) 그대로다. 펌웨어는 OS가 아니라 이미지와 가상 머신의 `firmware` 열이 정한다. 그래서 설치한 가상 머신과 그 이미지로 복제한 가상 머신의 펌웨어가 같고, 이미 등록된 이미지(모두 `bios`)로 만드는 가상 머신도 지금과 같다.

### 6.7 화면 콘솔

- 백엔드: 지금 시리얼 콘솔 중계(`kubevirt/console_streamer.go`)와 같은 방식으로 `virtualmachineinstances/vnc` 웹소켓을 중계하는 경로 `GET /api/v1/projects/{projectID}/vms/{vmID}/vnc`.
- 화면: 가상 머신 상세 콘솔 탭에 "화면"과 "시리얼"을 둔다. 화면은 noVNC(`@novnc/novnc`)를 쓴다. 라이선스는 들이기 전에 원문으로 확인한다. 화면 부품 규칙(`frontend/src/ui`만)은 화면 표시 위젯이 아니라 버튼과 탭에 대한 것이므로, noVNC는 콘솔 표시용 라이브러리로 들인다. Ctrl+Alt+Del 보내기 버튼을 둔다.
- ISO로 만든 가상 머신은 콘솔 탭의 기본을 "화면"으로 한다. Windows 설치 ISO는 부팅할 때 키 입력을 기다리므로 만들기 화면에 경고 한 줄을 둔다(캔버스).

### 6.8 화면

캔버스에 그린 대로 한다. 요약:

- 이미지 목록: 열 "OS", "형식"(디스크/설치 ISO), "원본"(URL/파일/스냅샷). 상태에 "업로드 중 N%", "만드는 중 N%".
- 등록 창: `URL` / `파일 업로드`를 고른다. 업로드의 형식 안내는 "qcow2, raw, iso". 예시 이미지에 virtio-win을 더한다.
- 가상 머신 상세: 머리글 `이미지로 만들기`. 볼륨 탭의 CD-ROM 줄과 `빼기`.
- 스냅샷 상세: 루트 디스크 스냅샷에만 `이미지로 만들기`.
- 가상 머신 만들기: 이미지 묶음에 탭 "디스크 이미지" / "ISO에서 설치".

### 6.9 이미지가 준비되기 전에 만든 가상 머신

CI 세션이 2026-12-24 새 설치 직후, 기본 이미지를 받는 중에 만든 가상 머신이 실패로 보였다고 알려 왔다(메시지 "PVC ... does not exist, waiting for it to appear", TestSecurityGroups에서 한 번). 원인은 확인하지 못했다.

- 짐작: `importFailure`(`status_reader.go:233-252`)는 DataVolume의 `Error` 이벤트를 모두 최종 실패로 본다. 복제 원본이 아직 없을 때 나오는 이벤트도 그 이유로 실패가 됐을 수 있다. CDI 저장소(c8129be0)의 `*.go`에서는 그 문구를 찾지 못했다.
- 이 단계에서 업로드와 스냅샷 이미지를 더하면 같은 상황이 늘어난다. 그래서 첫 작업에서 재현하고 원인을 확인한 뒤 고친다. 재현 방법: 캐시가 Importing인 이미지로 가상 머신을 만든다.

## 7. 검토한 위험

1. **Secure Boot와 attestation 서명 드라이버.** Windows 10 이상용 virtio-win 드라이버는 attestation 서명이라 Windows 11과 2022/2025 클라이언트·서버에서 Secure Boot로 로드되는지는 실제 설치로 확인해야 한다. 안 되면 Windows Server만 Secure Boot를 끄는 길이 있다(`secureBoot: false`를 명시하면 SMM 요구도 사라진다). 구현 중 140.99에서 Windows 11 ISO로 확인한다(평가판을 구할 수 있는지는 확인하지 않았다).
2. **Hyper-V 라벨.** 라벨이 없는 노드에는 Windows 가상 머신이 올라가지 않는다. 140.99는 kvm1에만 있다. 가상 머신 상태가 오래 "예약 중"이면 그 이유를 보여 준다(지금 상태 읽기가 이 이유를 보여 주는지는 구현 때 확인).
3. **실행 중 CD-ROM 빼기를 하지 않는 이유.** 실행 중에 빼려면 처음부터 hotpluggable 볼륨으로 붙여야 하고, 아니면 RestartRequired가 된다(kubevirt v1.9.1 `pkg/storage/types/volume.go:33-45`, `pkg/virt-controller/watch/vm/vm.go:2951-2995`). 쓰는 흐름이 "설치 → 중지 → 이미지로 만들기"라 꺼진 상태에서만 해도 된다.
4. **업로드 중 백엔드 배포.** main이 자동 배포되면 업로드가 끊긴다. 끊긴 업로드는 실패로 보이고 다시 올려야 한다(이어 올리기 없음).
5. **BitLocker·장치 암호화.** 보존 TPM은 가상 머신마다 따로라 스냅샷과 이미지에 따라가지 않는다(kubevirt v1.9.1 `backend-storage.go:514`). 설치한 Windows에 장치 암호화가 켜져 있으면 복제한 가상 머신이 복구 키를 요구할 수 있다(확인 못 함). 손 시험에서 확인하고, 그렇다면 이미지로 만들기 창에 Windows일 때 경고 한 줄을 넣는다.
6. **네트워크 드라이버.** Windows 설치 중에는 virtio 네트워크 드라이버가 없다. 드라이버 ISO의 `NetKVM`을 설치 화면에서 같이 불러오거나 설치 뒤 `virtio-win-gt-x64.msi`를 실행한다(Tekton 응답 파일이 msi를 실행한다, `configmaps/windows-efi-installer-configmaps.yaml:150`). 안내는 사용자 문서에 쓴다.

## 8. 시험

- Go 단위 시험: 캐시 DataVolume 원본 세 가지, Windows 매니페스트, ISO 가상 머신 매니페스트(부팅 순서, SATA CD-ROM, cloud-init 없음), CD-ROM 빼기 거절(실행 중), 업로드 머리 검사(qcow2 크기, 머리 불일치), 스냅샷 삭제 거절(이미지 채우는 중), 업로드 동시 시작 거절, 끊긴 업로드 실패 처리.
- 저장소 시험: 새 열 기본값, 기존 행 호환.
- Playwright(140.99): (1) 꺼진 CirrOS 가상 머신으로 이미지 만들기 → 그 이미지로 가상 머신 만들기 → 부팅 로그 확인. (2) CirrOS qcow2 파일 업로드 → 가상 머신 만들기. (3) 작은 Linux ISO(예: Alpine virt ISO)로 ISO 설치 가상 머신 만들기 → 화면 콘솔이 열리는지 → 중지 → CD-ROM 빼기.
- 손으로(140.99): Windows 11 ISO + virtio-win으로 설치, 이미지로 만들기, 복제해 부팅. 7절 1번 확인.

## 9. 빌더에게 맡기는 것

- 화면 문구의 세부. DESIGN 규칙(입력 형식, 못 하는 이유, 위험 경고만)을 따른다.
- 진행률을 읽는 주기. 지금 캐시 재조정 주기를 그대로 쓴다.
- 업로드 요청을 백엔드에서 흘려 보낼 때의 버퍼 크기.
