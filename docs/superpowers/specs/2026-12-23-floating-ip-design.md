# 플로팅 IP 백엔드 설계

VM이나 로드 밸런서에 외부망 주소를 1:1로 붙인다. 화면은 이 문서의 4절을 쓴다.

사용자가 정한 것: 대역은 설치할 때 운영자가 입력하고, 기본은 호스트 IP 대역이다(2026-12-23). 나머지는 이 문서를 쓰며 정했고, 사용자가 자동 진행을 지시해 검토 없이 구현했다.

## 1. 범위

- 한다: 할당, 해제, VM·로드 밸런서에 연결, 연결 끊기, 설치 시 대역 입력.
- 하지 않는다: 특정 주소를 골라 할당, 프로젝트별 한도, 대역폭 제한, IPv6, 여러 외부망.
- 연결 대상은 `종류 + ID`로 저장한다. 종류는 `vm`과 `load_balancer`다. 로드 밸런서의 사설 IP는 고정이라 클러스터에 묻지 않고 DB에서 읽는다.

## 2. 방식

kube-ovn의 `VpcNatGateway` + `IptablesEIP` + `IptablesFIPRule`(1:1 DNAT·SNAT)을 쓴다.

| 퍼블릭 서브넷이 나가는 방식 | 플로팅 IP 게이트웨이 |
|---|---|
| `eip` | VPC의 기존 NAT 게이트웨이를 같이 쓴다 |
| `node` | 첫 플로팅 IP를 붙일 때 VPC에 하나 만들고, 마지막을 뗄 때 지운다. 그 VM의 나가는 경로만 이 게이트웨이로 돌린다(정책 라우트 우선순위 20100, 서브넷 전체용은 20000) |

검토한 다른 방식: node 모드의 egress 게이트웨이 파드에 외부 NIC와 NAT 규칙을 더하는 방법. 규칙이 바뀔 때마다 파드가 재시작돼 VPC 전체의 통신이 끊기므로 고르지 않았다.

**실측** (2026-12-23, 140.99 클러스터, node 모드, kube-ovn 1.16.14, CirrOS):

- 다른 노드에서 플로팅 IP로 SSH와 ping이 된다. VM에서 보이는 원본 주소는 클라이언트 주소 그대로다.
- 같은 VPC에서 플로팅 IP로 접속해도 된다. 이때 원본은 플로팅 IP로 바뀐다(kube-ovn의 hairpin SNAT).
- 게이트웨이가 있는 노드 자신은 접속하지 못한다. macvlan은 부모 NIC와 통신하지 않는다.
- 게이트웨이 하나가 외부 주소를 하나 더 쓴다.

**보안 그룹.** 플로팅 IP를 붙여도 규칙을 열어야 접속된다. `default` 그룹은 같은 그룹에서 온 접속만 받는다.

**차단 대역.** node 모드의 egress 게이트웨이는 사설 대역으로 나가는 통신을 막지만, 플로팅 IP가 붙은 VM은 그 게이트웨이를 거치지 않아 외부망의 사설 주소로 나갈 수 있다. 막으면 사설망에 있는 클라이언트에게 응답도 못 보낸다. 제한이 필요하면 보안 그룹의 아웃바운드 규칙을 쓴다.

## 3. 저장과 반영

- `floating_ips`: 주소(유일), 프로젝트, 연결 정보(대상 종류·ID, VPC, 사설 IP, 클러스터 이름). 연결 정보는 모두 있거나 모두 없다. 대상 하나에 플로팅 IP는 하나다.
- 할당은 DB에서만 한다. 대역에서 비어 있는 가장 낮은 주소를 준다. 대역은 외부망 `Subnet`의 `excludeIps`에 들어 있어 kube-ovn이 다른 곳에 자동으로 주지 않는다.
- EIP와 규칙의 이름은 주소로 짓는다(`kloudia-fip-172-31-50-244`). kube-ovn은 주소를 EIP 이름에 묶어 예약하고, 설정이 끝나기 전에 지운 EIP의 예약은 풀지 않는다. 이름이 바뀌면 다음 연결이 `AddressConflict`로 막힌다(2026-12-23 140.99 실측). 같은 이름은 예약을 이어받는다(`kube-ovn@1f127ff:pkg/ipam/subnet.go:361`).
- 있는 객체는 고치지 않는다. kube-ovn이 붙인 finalizer를 지우지 않기 위해서다. 삭제 중이거나 다른 곳을 가리키는 객체가 있으면 연결은 실패한다.
- 변경은 VPC 잠금 안에서 한다. 연결은 DB를 먼저 쓰고, 끊기는 클러스터를 먼저 정리한다. 그래서 클러스터에 남아 있는 연결은 항상 DB에도 있다.
- 끊기는 kube-ovn이 NAT 규칙을 실제로 지운 것을 확인한 뒤 끝난다. 확인하지 못하면 502를 주고 연결 기록을 남긴다. 다시 요청하면 이어서 끝낸다. kube-ovn 컨트롤러가 꺼진 동안 삭제한 규칙은 컨트롤러가 다시 떠도 정리되지 않으므로(`kube-ovn@1f127ff:pkg/controller/vpc_nat_gw_nat.go`, `handleAddIptablesFip`), 기다리는 동안 객체를 건드려 다시 처리하게 한다.
- VM이나 로드 밸런서를 지우면 먼저 연결을 끊는다. 순서가 반대면 그 사설 IP를 받은 다음 VM이 외부에 열린다. 플로팅 IP는 프로젝트에 남는다.
- API가 시작할 때 DB의 연결 중 클러스터에 없는 것을 만든다. DB에 없는 EIP와 규칙은 시작할 때와 1분마다 지운다.

## 4. API

모두 `/api/v1/projects/{projectID}` 아래.

| 요청 | 설명 |
|---|---|
| `GET /floating-ips` | 목록 |
| `POST /floating-ips` | 할당. 본문 없음. 201 |
| `DELETE /floating-ips/{id}` | 해제. 연결돼 있으면 거절. 204 |
| `PUT /floating-ips/{id}/target` | 연결. `{"type":"vm","id":"..."}`. `type`은 `vm` 또는 `load_balancer` |
| `DELETE /floating-ips/{id}/target` | 연결 끊기. 200 |

```json
{"id":"fip-1a2b3c4d5e6f","projectId":"platform","address":"172.31.50.243","status":"Ready","createdAt":"...",
 "target":{"type":"vm","id":"platform-web","name":"web","networkId":"platform-main","networkName":"main","privateIp":"10.0.1.2"}}
```

- `status`: `Available`(연결 안 됨, `target`은 `null`), `Provisioning`, `Ready`.
- VM 상세에 `floatingIp`(`{"id","address"}` 또는 없음). 로드 밸런서에도 `floatingIp`가 있고, 없으면 `null`이다.
- 헬스 응답의 `floatingIps`가 `false`면 이 클러스터에서 쓸 수 없다.

| 코드 | 상태 | 뜻 |
|---|---|---|
| `FLOATING_IPS_UNAVAILABLE` | 409 | 대역이 설정되지 않았거나 외부망이 없다 |
| `FLOATING_IP_EXHAUSTED` | 409 | 남은 주소가 없다 |
| `FLOATING_IP_NOT_FOUND` | 404 | |
| `FLOATING_IP_ATTACHED` | 409 | 이미 연결돼 있다. 먼저 끊어야 한다 |
| `INVALID_FLOATING_IP_TARGET` | 400 | 대상 종류나 ID가 잘못됐다 |
| `VM_NOT_FOUND`, `LOAD_BALANCER_NOT_FOUND` | 404 | |
| `LOAD_BALANCER_DELETING` | 409 | 대상 로드 밸런서를 삭제하는 중이다 |
| `TARGET_HAS_FLOATING_IP` | 409 | 대상에 이미 플로팅 IP가 있다 |
| `TARGET_NOT_PUBLIC` | 409 | 대상이 퍼블릭 서브넷에 있지 않다 |
| `TARGET_ADDRESS_UNKNOWN` | 409 | 대상의 사설 IP를 모른다. VM을 켜고 다시 한다 |
| `FLOATING_IP_PROVISION_FAILED` | 502 | 연결 실패. 정리까지 실패하면 연결된 상태로 남으니, 목록을 다시 읽고 끊으면 된다 |
| `FLOATING_IP_DETACH_FAILED` | 502 | 끊기가 끝나지 않았다. 다시 요청한다. VM·로드 밸런서 삭제에서도 나오며, 이때 대상은 지워지지 않는다 |

## 5. 설치 입력

`deploy/dev/kube-ovn/external-network.sh`가 외부망 매니페스트를 만든다. NIC, CIDR, 게이트웨이는 실행한 노드의 기본 경로에서 읽고, 다른 값을 넣을 수 있다. 플로팅 IP 대역(`--floating-ips`)과 게이트웨이 대역(`--gateways`)은 운영자가 정한다. 비어 있는 주소를 스크립트가 알 수 없기 때문이다.

API에는 `KLOUDIA_FLOATING_IP_RANGE`로 같은 대역을 준다. 비우면 기능이 꺼진다.

게이트웨이 대역은 node 모드에서 플로팅 IP를 쓰는 VPC마다 1개, eip 모드에서 VPC마다 1개와 퍼블릭 서브넷마다 1개가 필요하다.

## 6. 알려진 제한

- node 모드에서 VPC에 첫 플로팅 IP를 붙이면 게이트웨이가 뜰 때까지(실측 22초) 그 VM의 외부 통신이 끊긴다.
- 같은 때, 게이트웨이가 뜨고 NAT 규칙이 들어가기 전의 짧은 동안 그 VM의 패킷이 사설 주소 그대로 외부망에 나갈 수 있다.
- 플로팅 IP 기능 전에 만든 퍼블릭 서브넷에서 VM이 이미 끝에서 두 번째 주소를 쓰고 있으면 게이트웨이가 뜨지 못한다.
- 게이트웨이 대역이 모자라면 연결은 성공으로 끝나지만 상태가 `Provisioning`에 머물고, 그 VM의 외부 통신도 끊긴다. API는 이유를 알려 주지 않는다. kube-ovn 컨트롤러 로그에 `NoAvailableAddress`가 남는다(2026-12-23 140.99 실측).
- 게이트웨이는 파드 하나다. 노드가 죽으면 다른 노드에서 다시 뜰 때까지 끊긴다.
