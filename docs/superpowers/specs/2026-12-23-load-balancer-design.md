# 로드 밸런서 설계

작성일: 2026-12-23
상태: 2026-12-23 사용자 승인. 실험(9절)을 마쳤다.

## 1. 목표

VPC 서브넷에 있는 여러 VM으로 TCP 연결을 나눠 보내고, 응답하지 않는 VM은 뺀다. 이후 컨테이너의 외부 노출과 관리형 쿠버네티스의 `LoadBalancer` 서비스가 이 기능을 쓴다.

- 범위: TCP 리스너, 대상 VM, 상태 확인, 내부용·외부용.
- 하지 않는 것: HTTP 경로 라우팅, TLS 인증서, UDP, 세션 유지, 자동 확장, VPC 밖의 대상.
- 외부용은 플로팅 IP를 붙인 로드 밸런서다. 화면은 별도 작업이다.

## 2. 방식

| 방식 | 장점 | 단점 |
|---|---|---|
| **A. 로드 밸런서마다 HAProxy 파드 (추천)** | HTTP·TLS로 넓힐 수 있다. 플로팅 IP와 보안 그룹을 VM과 같은 방식으로 붙일 수 있다 | 파드 자원이 든다. 파드가 다시 뜨는 동안 끊긴다 |
| B. kube-ovn 내장 LB (`SwitchLBRule`) | 파드가 없다. 사용자 VPC(`kube-ovn@1f127ff:pkg/controller/switch_lb_rule.go:101-112`)와 상태 확인(`pkg/controller/endpoint_slice.go:114-124,267-269`)을 코드에서 지원한다 | 연결 단위 분산이라 HTTP·TLS로 넓힐 수 없다. 우리 kube-ovn은 LB 기능을 끄고 설치해 클러스터 설정을 바꿔야 한다. 외부 주소와 보안 그룹을 붙이는 방법을 따로 찾아야 한다 |

OpenStack Octavia도 전용 프록시 방식이고 HAProxy를 쓴다(`octavia@3a4942c:octavia/common/jinja/haproxy/combined_listeners/templates/`).

## 3. 정한 것

| 항목 | 결정 | 이유 |
|---|---|---|
| 소속 | 서브넷 하나에 속하고 바꿀 수 없다. 대상은 같은 VPC의 VM이면 된다 | 사설 IP가 서브넷에 묶인다 |
| 주소 | 만들 때 사설 IP를 하나 정해 DB에 저장하고 지울 때까지 유지한다 | 사용자와 플로팅 IP가 이 주소를 가리킨다. 이미 쓰는 주소와 서브넷의 마지막 사용 가능 주소 2개(NAT·플로팅 IP 게이트웨이용)는 피한다 |
| 네트워크 | 파드는 VPC 서브넷만 갖는다. 클러스터 파드 네트워크에는 붙이지 않는다 | 프록시가 뚫려도 클러스터 쪽으로 나갈 길이 없다 |
| 개수 | 파드 1개. 죽으면 같은 IP로 다시 띄운다 | Octavia도 기본값은 1대(`SINGLE`)다(`octavia@3a4942c:octavia/common/config.py:518-524`). 2대 구성은 IP를 넘겨주는 장치가 필요해 나중에 한다 |
| 분산 | 리스너마다 라운드 로빈(기본)·최소 연결·소스 IP 중에서 고르고, 나중에 바꿀 수 있다. HAProxy의 `roundrobin`·`leastconn`·`source`로 옮긴다. 가중치는 나중에 한다 | Octavia도 이 셋을 이렇게 옮긴다(`octavia@3a4942c:octavia/common/jinja/haproxy/combined_listeners/jinja_cfg.py:42-46`) |
| 상태 확인 | 대상 포트에 TCP 접속. 5초 간격, 3번 실패하면 제외, 2번 성공하면 복귀 | 값은 고정한다 |
| 대상이 보는 클라이언트 주소 | 로드 밸런서의 사설 IP | 원본 주소 전달(PROXY protocol)은 대상 앱도 지원해야 해서 나중에 한다 |

## 4. 보안 그룹

- 로드 밸런서마다 전용 그룹을 자동으로 만든다. 인바운드는 리스너 포트만 `allowedCidrs`(기본 `0.0.0.0/0`)에서 허용하고, 아웃바운드는 모두 허용한다. Octavia도 리스너 포트와 `allowed_cidrs`로 규칙을 만든다(`octavia@3a4942c:octavia/network/drivers/neutron/allowed_address_pairs.py:188-225`).
- 사용자의 보안 그룹 목록에는 보이지 않는다.
- **주의:** `SyncSecurityGroups`는 `managed-by: kloudia` 라벨이 있는데 DB 목록에 없는 그룹을 API가 뜰 때 지운다(`backend/internal/kubevirt/security_group.go`). 로드 밸런서 그룹도 그 목록에 넣어야 한다.
- 대상 VM의 그룹은 자동으로 고치지 않는다. 대상의 규칙이 로드 밸런서 IP에서 대상 포트로 오는 연결을 허용하지 않으면 API가 그 대상에 `blockedBySecurityGroup: true`를 돌려주고, 화면이 경고한다.

## 5. API

경로 앞에 `/api/v1/projects/{projectID}`가 붙는다.

| 메서드·경로 | 동작 |
|---|---|
| `GET /load-balancers?networkId=` | 목록 |
| `POST /load-balancers` | 만들기 |
| `GET /load-balancers/{id}` | 상세: 리스너, 대상, 대상별 상태 |
| `PUT /load-balancers/{id}/listeners` | 리스너와 대상을 통째로 교체 |
| `DELETE /load-balancers/{id}` | 삭제 |

```jsonc
// POST
{"name": "web", "subnetId": "...",
 "listeners": [{"port": 80, "targetPort": 8080, "algorithm": "round_robin", "allowedCidrs": ["0.0.0.0/0"], "vmIds": ["...", "..."]}]}
```

- `algorithm`: `round_robin`(생략하면 이 값) / `least_connections` / `source_ip`.
- 리스너는 1~10개이고 포트가 겹칠 수 없다. 리스너마다 대상은 0~50개다.
- 대상 상태: `healthy` / `unhealthy` / `unknown`(꺼진 VM이거나 아직 확인 전).
- 로드 밸런서가 있는 서브넷은 지울 수 없다(409). VM을 지우면 대상에서도 빠진다.
- VPC 네트워킹이 없는 클러스터에서는 만들 수 없다(기존 `VPC_NETWORKING_UNAVAILABLE`).

## 6. 클러스터 반영

- **자원:** `Deployment`(복제본 1, `Recreate`), HAProxy 설정이 든 `ConfigMap`, 전용 `SecurityGroup`. 모두 `kloudia-vms`에 두되 `SecurityGroup`은 클러스터 범위다.
- **네트워크:** 서브넷의 NAD를 파드의 기본 네트워크로 지정하고, IP·MAC·보안 그룹·`port_security`를 kube-ovn 어노테이션으로 붙인다. MAC을 고정하는 이유는 egress 게이트웨이와 같다(`backend/internal/kubevirt/egress_gateway.go`).
- **주소 예약:** 로드 밸런서의 사설 IP를 kube-ovn `Subnet`의 `excludeIps`에 넣는다. 넣지 않으면 파드가 다시 뜨는 사이 새 VM이 그 주소를 받을 수 있다. `excludeIps`는 목록 전체를 쓰므로, 게이트웨이 주소를 쓰는 기존 코드(`BuildSubnetResource`, `AttachFloatingIP`)도 로드 밸런서 주소를 함께 넣어야 한다.
- **VM 삭제:** VM을 지우기 전에 로드 밸런서 설정에서 먼저 뺀다. 순서가 반대면 그 IP를 받은 다른 VM으로 트래픽이 간다. 플로팅 IP도 같은 이유로 먼저 끊는다.
- **설정 변경:** `ConfigMap`을 바꾼 뒤 파드의 어노테이션도 바꿔 kubelet이 바로 반영하게 한다(어노테이션 없이는 52초, 있으면 1초). 파드 안의 감시 스크립트가 설정을 검사한 뒤 HAProxy를 다시 읽힌다. 검사에 실패하면 이전 설정을 유지한다. 파드 patch 권한은 보안 그룹 때문에 이미 있다.
- **상태 이어받기:** 다시 읽힐 때 대상별 상태를 파일로 넘긴다. 넘기지 않으면 새 프로세스가 죽은 대상도 살아 있다고 보고 시작한다. Octavia도 상태 파일을 쓴다(`macros.j2`의 `load-server-state-from-file`). 이 부분은 실험하지 않았다.
- **대상 주소:** 주기적으로 VM의 IP를 읽어 바뀌었으면 설정을 다시 쓴다. kube-ovn은 기본으로 VM의 IP를 유지하므로(`kube-ovn@1f127ff:pkg/controller/config.go:263`) 바뀌는 일은 드물 것으로 추정한다.
- **상태 읽기:** 파드가 VPC에만 있어 API가 IP로 접속할 수 없다. 파드가 대상 전체의 현재 상태를 주기적으로 로그에 출력하고(HAProxy의 기본 로그는 바뀔 때만 남아 다시 읽힌 뒤의 상태를 알 수 없다) API는 이미 있는 `pods/log` 권한으로 읽는다. `pods/exec`는 같은 네임스페이스의 특권 egress 파드에도 닿으므로 주지 않는다.
- **준비 확인:** 같은 이유로 네트워크 probe 대신 exec probe를 쓴다.
- **삭제:** 파드가 사라진 뒤에 삭제를 끝낸다. 파드보다 서브넷이 먼저 지워지면 kube-ovn의 IP 기록이 남는다(kvirt에서 egress 게이트웨이로 확인).
- **동시성·실패:** 보안 그룹과 같다. VPC별 잠금 안에서 DB를 먼저 저장하고, 반영에 실패하면 되돌린다.

## 7. 플로팅 IP 접점

플로팅 IP는 main에 들어왔다(`2026-12-23-floating-ip-design.md`). 연결 대상 종류에 `load_balancer`를 더한다.

- 플로팅 IP는 퍼블릭 서브넷의 대상에만 붙는다. 따라서 **외부용 로드 밸런서는 퍼블릭 서브넷에 만들어야 한다.** 내부용은 어느 서브넷이든 된다.
- 원본 클라이언트 주소는 로드 밸런서까지 유지된다(같은 문서 2절의 실측, VM 대상). 그래서 `allowedCidrs`와 `source_ip`를 외부 접속에도 쓸 수 있다. 같은 VPC에서 플로팅 IP로 접속하면 원본이 플로팅 IP로 바뀐다.
- 로드 밸런서를 지우면 먼저 플로팅 IP 연결을 끊는다. 플로팅 IP는 프로젝트에 남는다.

## 8. 화면

디자인 캔버스에서 먼저 정한다. 목록은 기존 목록 규칙을 따른다. 용어표에 리스너와 대상을 추가한다.

## 9. 실험 결과

2026-12-23, kvirt 클러스터(192.168.140.85), kube-ovn 1.16.14, KubeVirt 1.9.1, `haproxy:3.4.10-alpine`. 임시 VPC의 퍼블릭 서브넷에 CirrOS VM 2대(대상 포트 22), HAProxy 파드 1개, 접속용 파드 1개를 두고 쟀다. 임시 자원은 지웠다.

| 확인한 것 | 결과 |
|---|---|
| VPC 서브넷만 가진 파드가 고정 IP·MAC으로 뜬다. root 없이 80번 포트를 연다 | 된다 |
| 10번 접속 | 두 VM에 5번씩 |
| 로드 밸런서 파드에서 API 서버(서비스 IP, 노드 IP)와 파드 네트워크로 접속 | 모두 막힌다 |
| 전용 보안 그룹 | 80번만 열리고 다른 포트와 ping은 막힌다 |
| 대상 VM이 `default` 그룹만 가진 상태 | 상태 확인이 실패한다. 로드 밸런서 IP에서 22번을 허용하면 복귀한다 |
| 파드를 정상 삭제 / 강제 삭제 | 같은 IP로 돌아온다. 약 12초 / 7초 끊긴다(각 1회, 1초 단위) |
| 설정 변경 적용 | `ConfigMap`만 52초(1회), 파드 어노테이션도 바꾸면 1초(2회) |
| 설정을 다시 읽힐 때 열려 있던 연결 | 유지된다 |
| 잘못된 설정 | 적용되지 않고 이전 설정으로 계속 동작한다 |
| VM 중지 / 시작 | 약 20초 뒤 대상에서 빠진다. 같은 IP로 돌아오고 시작 후 약 68초에 복귀했다(게스트 부팅 포함) |

확인하지 못한 것: 노드가 죽었을 때 파드가 옮겨 가는 시간, 처리량, 플로팅 IP 연결.
