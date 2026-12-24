# 컨테이너 설계

작성일: 2026-12-24
상태: 2026-12-24 사용자 승인

## 1. 목표

가상 머신이나 쿠버네티스를 다루지 않고 이미지 하나를 VPC에 띄운다. 쓰는 방법은 가상 머신과 비슷하고, 화면에 Pod나 Kata 같은 말은 나오지 않는다.

- 범위: 이미지, 크기, 서브넷과 보안 그룹, 재시작 정책, 실행 명령, 환경 변수. 시작·중지·다시 시작·삭제, 로그, 콘솔. 플로팅 IP와 로드 밸런서 대상.
- 하지 않는 것: 한 단위에 컨테이너 여러 개, 복제본, 자동 확장, 볼륨, 비공개 레지스트리, 만든 뒤 크기·명령·환경 변수 바꾸기.
- 여러 개로 늘려 운영하려는 사용자는 이후의 관리형 쿠버네티스를 쓴다.

## 2. 방식

| 방식 | 장점 | 단점 |
|---|---|---|
| **A. kloudia가 Pod를 직접 관리 (추천)** | 재시작 정책 세 가지를 쿠버네티스가 그대로 처리한다. 중지와 시작이 Pod 삭제와 생성이라 단순하다 | 쫓겨나거나 노드가 죽은 Pod는 kloudia가 다시 만들어야 한다 |
| B. 복제본 1개짜리 Deployment | 사라진 Pod를 쿠버네티스가 다시 만든다 | 재시작 정책이 "항상"뿐이다([문서](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#pod-template)) |
| C. 작은 가상 머신을 띄우고 그 안에서 실행 | Kata가 필요 없다 | 게스트 OS와 실행기를 따로 관리해야 한다. 더 무겁고 느릴 것으로 추정한다. Kata가 VPC에 붙어서 필요가 없어졌다(9절) |

## 3. 정한 것

| 항목 | 결정 | 이유 |
|---|---|---|
| 격리 | 컨테이너마다 Kata 가상 머신 하나(`RuntimeClass`, QEMU) | 테넌트끼리 커널을 나눠 쓰지 않는다 |
| 네임스페이스 | `kloudia-containers`를 새로 만든다 | 콘솔에 `pods/exec`가 필요하다. `kloudia-vms`에는 특권 egress 파드가 있어 이 권한을 주지 않기로 했다(로드 밸런서 설계 6절) |
| 소속 | 서브넷 하나에 속하고 바꿀 수 없다. 서브넷은 필수다 | 가상 머신의 "기본 파드 네트워크"를 주면 테넌트 컨테이너가 클러스터 네트워크에 닿는다 |
| 주소 | 만들 때 사설 IP를 정해 DB에 저장하고, 지울 때까지 `excludeIps`로 예약한다. 고르는 방법은 로드 밸런서와 같다 | Pod를 지우면 kube-ovn이 주소를 바로 푼다(9절). [Azure](https://learn.microsoft.com/en-us/azure/container-instances/container-instances-stop-start)는 다시 시작하면 IP가 바뀔 수 있다 |
| 크기 | 0.25 vCPU/512MB, 0.5/1GB, 1/2GB, 2/4GB, 4/8GB 중에서 고르거나 직접 입력. 기본은 0.5/1GB | [Oracle](https://docs.oracle.com/en-us/iaas/Content/container-instances/container-instance-shapes.htm)은 vCPU와 메모리를 숫자로 받는다. 머신 타입은 루트 디스크를 포함해 그대로 쓸 수 없다 |
| 디스크 | 10GB로 고정하고 화면에 보여 준다 | 한도가 없으면 노드 디스크 전체가 보인다(9절). Oracle은 [15GB 고정](https://docs.oracle.com/en-us/iaas/Content/container-instances/container-instance-shapes.htm)이다 |
| 재시작 정책 | 항상(기본), 실패 시, 안 함 | [Azure](https://learn.microsoft.com/en-us/azure/container-instances/container-instances-restart-policy)와 [Oracle](https://docs.oracle.com/en-us/iaas/Content/container-instances/creating-a-container-instance.htm)이 같은 셋에 기본값도 같다 |
| 파일 | 중지하거나 다시 시작하면 사라진다 | [Azure](https://learn.microsoft.com/en-us/azure/container-instances/container-instances-stop-start)도 유지하지 않는다. 볼륨은 다음 버전이다 |
| 이미지 받기 | Pod를 만들 때마다 레지스트리에서 태그를 확인한다(`Always`) | `latest` 같은 태그를 바꾼 뒤 다시 시작하면 새 이미지가 뜬다. Azure와 같다. 레지스트리에 닿지 않으면 시작하지 못한다 |
| 설정 변경 | 이미지 주소, 보안 그룹, 플로팅 IP를 바꿀 수 있다. 나머지는 새로 만든다 | 이미지를 바꿀 수 있어야 IP를 유지한 채 새 버전을 배포한다. 보안 그룹은 실행 중에 적용된다(9절) |

## 4. 상태

| 화면 | API | 뜻 |
|---|---|---|
| 만드는 중 | `Creating` | 배치, 이미지 받기, 시작 전 |
| 실행 중 | `Running` | |
| 다시 시작하는 중 | `Restarting` | 끝난 뒤 재시작 정책에 따라 다시 뜨기를 기다린다. 종료 코드와 횟수를 함께 보여 준다 |
| 종료됨 | `Exited` | 재시작 정책에 따라 다시 띄우지 않는다. 종료 코드를 보여 준다 |
| 중지하는 중 | `Stopping` | 중지를 요청했고 아직 끝나지 않았다 |
| 중지됨 | `Stopped` | 사용자가 중지했다 |
| 오류 | `Error` | 이미지를 받지 못했거나, 놓을 노드가 없거나, 디스크 한도를 넘었다. 이유를 함께 보여 준다 |
| 삭제 중 | `Deleting` | |

- 이미지를 받지 못하면 쿠버네티스가 계속 다시 시도하므로, 받을 수 있게 되면 `Running`으로 바뀐다. Oracle은 이 상태를 [영구 실패](https://docs.oracle.com/en-us/iaas/Content/container-instances/overview-of-container-instances.htm)로 둔다.
- 메모리를 넘으면 안의 프로세스만 죽고 컨테이너는 살아 있을 수 있다(9절). 주 프로세스가 죽으면 재시작 정책을 따른다.

## 5. API

경로 앞에 `/api/v1/projects/{projectID}`가 붙는다.

| 메서드·경로 | 동작 |
|---|---|
| `GET /containers` | 목록 |
| `POST /containers` | 만들기 |
| `GET /containers/{id}` | 상세 |
| `POST /containers/{id}/start`, `/stop`, `/restart` | 시작, 중지, 다시 시작 |
| `PUT /containers/{id}/image` | 이미지 주소 교체. 중지 상태가 아니면 같은 IP로 다시 만든다 |
| `PUT /containers/{id}/security-groups` | 보안 그룹 교체 |
| `GET /containers/{id}/logs` | 지금 실행분의 로그. 마지막 1,000줄, `follow=1`이면 이어서 받는다 |
| `GET /containers/{id}/console/stream` | 셸(WebSocket) |
| `DELETE /containers/{id}` | 삭제 |

```jsonc
// POST
{"name": "web", "image": "nginx:1.27", "cpuMillis": 500, "memoryBytes": 1073741824,
 "subnetId": "...", "securityGroupIds": ["..."], "restartPolicy": "always",
 "command": ["nginx", "-g", "daemon off;"], "env": [{"name": "TZ", "value": "Asia/Seoul"}]}
```

- `restartPolicy`: `always` / `on_failure` / `never`.
- 이름은 가상 머신과 같은 규칙이고 프로젝트 안에서 겹칠 수 없다.
- 크기는 0.25~8 vCPU, 256MB~32GB다. 환경 변수는 100개까지다.
- `GET /health`에 `containers`를 더한다. `RuntimeClass`가 없거나 VPC 네트워킹이 꺼진 클러스터에서는 `false`이고 화면은 메뉴를 숨긴다. 스냅샷과 같은 방법이다.
- 환경 변수 값은 DB에 그대로 저장되고 API로 읽힌다. 로그인이 생기기 전에는 비밀번호를 넣지 않도록 화면에서 경고한다.

## 6. 클러스터 반영

- **Pod:** 이름은 `kloudia-ctr-<id>`다. 서비스 계정 토큰과 서비스 환경 변수를 넣지 않고, 특권·호스트 네트워크·호스트 경로를 쓰지 않는다. 네임스페이스에 Pod Security `baseline`을 강제한다. DNS는 가상 머신과 같은 서버를 쓴다. VPC 내부 DNS(다른 작업)가 들어오면 그것을 따른다.
- **네트워크:** 서브넷의 NAD를 기본 네트워크로 지정하고 IP·MAC·보안 그룹·`port_security`를 어노테이션으로 붙인다. 로드 밸런서와 같다. NAD는 `kloudia-vms`에 있어 네임스페이스를 넘어 참조한다(9절).
- **자원:** CPU와 메모리는 요청과 한도를 같게 둔다. `RuntimeClass`의 `overhead`는 메모리 320Mi, CPU 250m다([Kata 차트의 값](https://github.com/kata-containers/kata-containers/blob/4.5.0/tools/packaging/kata-deploy/helm-chart/kata-deploy/templates/runtimeclasses.yaml)).
- **중지·시작:** 중지는 DB에 원하는 상태를 적고 Pod를 지운다. 시작은 같은 주소로 다시 만든다. 다시 시작과 이미지 교체는 둘을 이어서 한다. 새 이미지를 받지 못하면 `Error`로 두고, 이전 이미지로 되돌리지 않는다.
- **다시 만들기:** API가 주기적으로 원하는 상태와 Pod를 비교한다. Pod가 없거나 쫓겨났으면 "항상"과 "실패 시"는 다시 만든다. "안 함"은 쫓겨난 경우 `Error`로 둔다. 같은 이유로 반복되면 간격을 늘린다(10초부터 5분까지).
- **응답 없는 노드:** 옛 Pod가 사라지기 전에는 새로 만들지 않는다. 같은 주소가 둘이 되지 않게 하려는 것이다. 로드 밸런서의 삭제와 같은 제약이다.
- **콘솔:** `pods/exec`로 `/bin/bash`를 열고 없으면 `/bin/sh`를 연다. 셸이 없는 이미지는 그 이유를 보여 준다. 여러 명이 동시에 열 수 있다.
- **로그:** `pods/log`로 읽는다. 중지하거나 다시 만들면 사라진다.
- **삭제:** 플로팅 IP와 로드 밸런서 대상에서 먼저 빼고, Pod가 사라진 뒤 주소를 푼다. 순서가 반대면 그 주소를 받은 다른 자원으로 트래픽이 간다.
- **동시성·실패:** VPC별 잠금 안에서 DB를 먼저 저장한다. 만들기와 보안 그룹 교체는 반영에 실패하면 되돌린다. 시작·중지·다시 시작·이미지 교체·삭제는 원하는 상태만 저장하고 바로 응답하며, 반영은 이어서 될 때까지 다시 시도한다.
- **`$` 문자:** 쿠버네티스는 명령과 환경 변수 값의 `$(이름)`과 `$$`를 바꾼다. 사용자가 적은 그대로 들어가도록 `$`를 `$$`로 적는다.

## 7. 다른 기능과의 접점

- **플로팅 IP:** 대상 종류에 `container`를 더한다. 퍼블릭 서브넷의 컨테이너에만 붙는다. 사설 IP로 연결하는 방식이라 규칙은 같다.
- **로드 밸런서:** 대상을 가상 머신이나 컨테이너로 고른다. 컨테이너 대상은 새 표에 저장하고, API의 리스너에 `containerIds`를 더한다.
- **보안 그룹:** 컨테이너도 그룹에 속한다. 그룹의 사용 수와 "막힘" 판정에 컨테이너를 포함한다.
- **서브넷·VPC:** 컨테이너가 있는 서브넷은 지울 수 없다.
- **내부 DNS:** 이름 목록이 가상 머신 전용이 아니게 만들고 있다(보안 그룹 세션, 2026-12-24).

## 8. 화면

메뉴는 컴퓨트 > 컨테이너이고 가상 머신과 이미지 사이에 둔다. 목록, 만들기, 상세(개요·로그·콘솔)를 디자인 캔버스에서 먼저 정한다. 용어표에 컨테이너, 이미지 주소, 재시작 정책, 상태를 추가한다.

## 9. 실험 결과

2026-12-24 14:09~14:18 KST, kvirt 클러스터의 kvm1(Rocky 9.8, containerd 2.4.3), Kata 4.5.0(runtime-rs, QEMU), kube-ovn 1.16.14. 임시 VPC 2개에 `nginx:1.27-alpine`을 띄웠다. 각 항목은 한 번씩 확인했고 임시 자원은 지웠다.

| 확인한 것 | 결과 |
|---|---|
| VPC 서브넷만 가진 Kata Pod가 지정한 IP로 뜬다 | 된다 |
| 같은 VPC의 Kata Pod, runc Pod와 서로 접속 | 된다 |
| 다른 VPC, 노드의 kubelet, API 서버의 서비스 IP로 접속 | 막힌다 |
| 실행 중인 Pod에 보안 그룹 어노테이션 추가 | 첫 확인(약 2초 뒤)에 적용돼 있었다 |
| 재시작 정책 `Always`·`OnFailure`·`Never` | 모두 기대대로다. 다시 시작해도 IP가 같다 |
| Pod를 지운다 | kube-ovn의 주소 기록이 바로 없어진다 |
| 같은 이름과 IP로 다시 만든다 | 11초 뒤 준비됐다(이미지가 노드에 있을 때) |
| 디스크 한도 300Mi에 900MB 쓰기 | 쫓겨나 `Failed`가 됐고 `Always`인데도 다시 뜨지 않았다. 로그도 읽지 못했다 |
| 디스크 한도 없음 | 컨테이너에 노드 디스크 전체(79GB)가 보인다 |
| 메모리 한도 256Mi 초과 | 안의 프로세스만 죽었다(종료 코드 137) |
| 셸 | 창 크기와 Ctrl+C가 전달된다 |
| 플로팅 IP(`IptablesFIPRule`) | 노드 172.31.50.30에서 200 응답 |
| 외부로 나가기 | 된다(NAT 게이트웨이 경유) |
| QEMU 메모리(RSS) | Pod마다 약 194MB |
| 다른 네임스페이스의 NAD, `baseline` 정책(14:31 추가 확인) | 지정한 IP·MAC으로 떴고 보안 그룹이 HTTP를 막고 ping을 통과시켰다 |
| containerd 재시작 | 1초. kvm1의 파드와 가상 머신은 재시작되지 않았다 |

확인하지 못한 것: 가상 머신과의 통신, 로드 밸런서 대상, 노드가 죽었을 때, 동시에 여러 개를 띄울 때.

## 10. 설치

- KVM이 되는 노드마다 Kata와 containerd 런타임 설정이 필요하고, 클러스터에 `RuntimeClass`와 `kloudia-containers` 네임스페이스가 필요하다.
- kvirt는 kvm1에 Kata 4.5.0이 설치돼 있다(`/opt/kata`, `/etc/containerd/conf.d/kata.toml`). 설정을 추가한 뒤 containerd를 재시작해야 한다.
- kvirt에서 KVM이 되는 노드는 kvm1 하나라, 이 노드가 멈추면 컨테이너도 모두 멈춘다.
