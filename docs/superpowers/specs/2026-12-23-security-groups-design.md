# 보안 그룹 백엔드 설계

작성일: 2026-12-23

## 1. 목표

VPC 서브넷에 붙은 VM으로 들어오고 나가는 트래픽을 보안 그룹으로 제한한다. 지금은 같은 VPC 안의 VM끼리 모든 포트가 열려 있다.

- 범위: DB, API, kube-ovn 연동, 배포 권한, e2e.
- 화면은 다른 작업에서 만든다. 4절의 API가 화면과의 약속이다.
- 하지 않는 것: 차단(deny) 규칙, 규칙 우선순위, IPv6, 규칙 수정, 그룹 이름 변경, 기본 네트워크(서브넷 없는) VM, 플로팅 IP.

## 2. 확인한 동작

2026-12-23, kvirt 클러스터(192.168.140.85), KubeVirt 1.9.1, kube-ovn 1.16.14. 임시 VPC에 CirrOS VM 1대와 접속 확인용 파드 1개를 두고 ping과 TCP 22 접속으로 쟀다. 임시 자원은 지웠다.

| 확인한 것 | 결과 |
|---|---|
| 실행 중인 launcher 파드의 `security_groups` 어노테이션을 바꾼다 | VM 재시작 없이 적용 |
| 규칙 추가·삭제, 다른 그룹을 상대로 한 규칙, 자기 그룹을 상대로 한 규칙, 그룹 2개 연결, 그룹 해제 | 모두 의도대로 허용·차단 |
| 적용 시간 | 최대 3.2초(1초짜리 접속 시도를 반복해 잰 값이라 실제는 더 짧다) |
| VM 템플릿과 VMI의 어노테이션만 바꾼다 | 실행 중인 파드에는 전달되지 않는다. 파드도 바꿔야 한다 |
| VM 템플릿을 바꾼 뒤 VMI를 지워 새로 띄운다 | 새 파드에 그룹이 붙어 있다. `RestartRequired` 조건은 생기지 않는다 |

소스로 확인한 것:

- 그룹이 하나라도 붙은 포트는 허용 규칙이 없는 IP 트래픽을 양방향 모두 버린다. ARP와 DHCP는 항상 허용하고, 허용된 연결의 응답도 통과한다 (`kube-ovn@1f127ff:pkg/ovs/ovn-nb-acl.go:393,428`).
- 규칙이 가리키는 상대 그룹이 없으면 그 그룹의 동기화가 실패하고(`kube-ovn@1f127ff:pkg/controller/security_group.go`, `validateSgRule`), 큐가 다시 시도한다(`pkg/controller/controller.go:1630`).
- 상대 그룹은 소속 포트의 IP 주소 목록으로 판정한다(같은 파일, `syncSgLogicalPort`). VPC끼리는 CIDR이 겹칠 수 있으므로 한 그룹을 여러 VPC가 쓰면 다른 VPC의 같은 IP가 허용 목록에 들어간다.
- KubeVirt는 launcher 파드를 만들 때 VMI의 어노테이션을 복사한다 (`kubevirt@c3d1909:pkg/virt-controller/services/template.go:1543-1580`).

주의: 보안 그룹이 붙은 VM은 서브넷 게이트웨이에 ping을 보내도 응답을 받지 못한다. 게이트웨이(OVN 라우터)가 직접 만드는 응답은 허용된 연결의 응답으로 처리되지 않는다. 라우터를 지나는 트래픽(다른 서브넷, 인터넷)은 정상이다. 게이트웨이 주소에서 오는 ICMP를 허용하면 ping도 된다 (2026-12-23, 같은 클러스터, 그룹이 있는 파드와 없는 파드로 비교).

확인하지 못한 것: 라이브 마이그레이션 뒤에도 규칙이 유지되는지. 이 클러스터에서 VM을 띄울 수 있는 노드가 kvm1 하나뿐이다. 위 복사 동작으로 보면 유지될 것으로 추정한다.

## 3. 방식

| 방식 | 장점 | 단점 |
|---|---|---|
| **kube-ovn SecurityGroup (채택)** | 그룹끼리 참조, 연결 추적, 실행 중 변경이 이미 된다 | 실행 중인 파드를 patch할 권한이 필요하다 |
| Kubernetes NetworkPolicy | 표준 API | VPC 서브넷은 Cilium 밖이고, 우리 kube-ovn은 `--enable-np=false`로 돈다 |
| 서브넷 ACL (kube-ovn `Subnet.spec.acls`) | 파드를 건드리지 않는다 | 서브넷 단위라 VM마다 다르게 걸 수 없다 |

### 정한 것

| 항목 | 결정 | 이유 |
|---|---|---|
| 소속 | 보안 그룹은 VPC 하나에 속하고 바꿀 수 없다 | 상대 그룹을 IP로 판정하므로, VPC를 넘으면 잘못 허용할 수 있다 |
| `default` 그룹 | VPC마다 하나, VPC와 함께 만들고 지울 수 없다. 아웃바운드 전체 허용, 인바운드는 같은 그룹만 허용. 규칙은 고칠 수 있다 | OpenStack도 `default`를 자동으로 만들고 일반 사용자의 삭제를 거절한다 (`neutron@de62593:neutron/db/securitygroups_db.py:276,1183`). 단, OpenStack은 프로젝트 단위다 |
| 새 VM | 그룹을 지정하지 않으면 `default`. 최소 1개 | 그룹이 없는 포트는 모두 열린다 |
| 규칙 | 허용 규칙만 | 여러 그룹의 규칙이 합집합이 되어 순서를 따질 필요가 없다 |
| 기존 VM | 그룹 없이 그대로 둔다. 사용자가 연결하면 그때부터 최소 1개를 유지한다 | 업그레이드만으로 통신이 끊기면 안 된다 |
| 사용 중 삭제 | VM에 붙었거나 다른 그룹의 규칙이 가리키면 거절 | 앞은 OpenStack과 같다(같은 파일 `:266-271`). 뒤는 kube-ovn이 상대 그룹 없는 규칙의 동기화에 실패하기 때문이다 |
| VPC 삭제 | 보안 그룹을 모두 함께 지운다 | 서브넷이 남은 VPC는 지울 수 없으므로 이때 그룹을 쓰는 VM이 없고, 그룹은 다른 VPC로 옮길 수 없다. [AWS 콘솔](https://docs.aws.amazon.com/vpc/latest/userguide/delete-vpc.html)도 함께 지우고, CloudStack은 VPC의 ACL을 함께 지운다 (`cloudstack@a0c44ff:server/src/main/java/com/cloud/network/vpc/VpcManagerImpl.java:2802-2815`). 화면은 삭제 확인 창에 함께 지워질 그룹을 보여 준다 |

기존 VM은 그룹이 없으므로 `default`의 "같은 그룹" 주소 목록에 들어가지 않는다. 같은 VPC에 새로 만든 VM은 기존 VM이 먼저 거는 접속을 받지 않는다. 기존 VM에도 `default`를 연결하면 풀린다.

## 4. API

경로 앞에 `/api/v1/projects/{projectID}`가 붙는다. 오류 형식은 기존과 같다.

| 메서드·경로 | 동작 |
|---|---|
| `GET /security-groups?networkId=` | 목록. `networkId`는 선택 |
| `POST /security-groups` | `{name, description, networkId}`. 아웃바운드 전체 허용 규칙 하나를 넣어 만든다 |
| `GET /security-groups/{id}` | 상세: 규칙과 연결된 VM 포함 |
| `DELETE /security-groups/{id}` | 삭제 |
| `POST /security-groups/{id}/rules` | `{rules: [...]}`로 1~50개 추가. 하나라도 거절되면 모두 넣지 않는다. 추가한 규칙 목록을 돌려준다 |
| `DELETE /security-groups/{id}/rules/{ruleID}` | 규칙 하나 삭제 |
| `PUT /vms/{vmID}/security-groups` | `{securityGroupIds: [...]}`로 통째로 교체 |

기존 API에 더하는 것:

- `POST /vms`: `securityGroupIds`(선택). `subnetId`가 있고 생략했거나 비어 있으면 `default`를 붙인다. `subnetId` 없이 보내면 거절한다.
- `GET /vms/{vmID}`: `securityGroups: [{id, name}]`

```jsonc
// 목록 항목
{"id": "sg-3f9a1c0b7d2e", "projectId": "data", "networkId": "data-web", "networkName": "web",
 "name": "app", "description": "", "isDefault": false,
 "inboundRuleCount": 2, "outboundRuleCount": 1, "vmCount": 3, "createdAt": "..."}

// 상세에 더 있는 것
{"rules": [{"id": "...", "direction": "inbound", "protocol": "tcp", "portMin": 80, "portMax": 80,
            "remoteCidr": "0.0.0.0/0", "remoteGroupId": null, "remoteGroupName": null,
            "description": "", "createdAt": "..."}],
 "vms": [{"id": "...", "name": "...", "subnetId": "...", "subnetName": "...", "privateIp": "10.0.1.5",
          "securityGroups": [{"id": "...", "name": "..."}]}]}
```

`privateIp`는 클러스터에서 읽는다. 꺼진 VM이거나 읽지 못하면 빈 문자열이다.

규칙 검증:

- `direction`: `inbound` / `outbound`. `protocol`: `tcp` / `udp` / `icmp` / `all`.
- `tcp`·`udp`는 `portMin`과 `portMax`가 필수다(1~65535, min ≤ max). 단일 포트는 두 값이 같다. `icmp`·`all`은 포트를 받지 않는다.
- `remoteCidr`(IPv4)와 `remoteGroupId` 중 정확히 하나. CIDR은 네트워크 주소로 맞춰 저장한다. 상대 그룹은 같은 VPC에 있어야 하고 자기 자신도 된다.
- 방향·프로토콜·포트·상대가 모두 같은 규칙이 이미 있으면 거절한다. OpenStack도 같다(`securitygroups_db.py:1005-1016`).

| 코드 | 상태 | 경우 |
|---|---|---|
| `INVALID_SECURITY_GROUP_REQUEST` | 400 | 이름이나 VPC가 없음, 이름이나 설명이 너무 긺 |
| `INVALID_SECURITY_GROUP_RULE` | 400 | 규칙 검증 실패 |
| `INVALID_SECURITY_GROUP` | 400 | VM에 줄 그룹이 없거나 서브넷과 다른 VPC에 있음, 서브넷 없는 VM |
| `SECURITY_GROUP_REQUIRED` | 400 | `PUT`의 목록이 비어 있음 |
| `NETWORK_NOT_FOUND`, `SECURITY_GROUP_NOT_FOUND`, `SECURITY_GROUP_RULE_NOT_FOUND`, `VM_NOT_FOUND` | 404 | 대상이 없음 |
| `SECURITY_GROUP_NAME_TAKEN` | 409 | VPC에 같은 이름이 있음 |
| `SECURITY_GROUP_RULE_EXISTS` | 409 | 같은 규칙이 있음 |
| `SECURITY_GROUP_IS_DEFAULT` | 409 | `default` 삭제 |
| `SECURITY_GROUP_IN_USE` | 409 | VM에 붙어 있음 |
| `SECURITY_GROUP_VM_STOPPING` | 409 | 이 그룹을 쓰던 VM을 지웠지만 아직 꺼지는 중. 지금 지우면 꺼질 때까지 포트가 열린다. 잠시 뒤 다시 한다 |
| `NETWORK_VM_STOPPING` | 409 | VPC 삭제에서 같은 경우. VPC와 함께 지울 그룹을 꺼지는 중인 VM이 아직 쓴다 |
| `SECURITY_GROUP_REFERENCED` | 409 | 다른 그룹의 규칙이 가리킴 |
| `VPC_NETWORKING_UNAVAILABLE` | 409 | VPC 네트워킹이 없는 클러스터에서 그룹·규칙을 만들거나 VM의 그룹을 바꿈. 삭제는 서브넷처럼 허용한다 |
| `VM_NAME_TAKEN` | 409 | `POST /vms`에 이미 있는 VM 이름. 전에는 기존 VM의 기록을 덮어썼는데, 그러면 실행 중인 VM의 실제 그룹과 기록이 달라진다 |
| `SECURITY_GROUP_PROVISION_FAILED` | 502 | 클러스터 반영 실패. DB는 되돌린다 |

## 5. 데이터

```sql
security_groups(id PK, network_id → networks ON DELETE CASCADE, project_id, name, description,
                is_default, ovn_name, created_at, UNIQUE(network_id, lower(name)))
security_group_rules(id PK, security_group_id → security_groups ON DELETE CASCADE,
                     direction, protocol, port_min, port_max,
                     remote_cidr, remote_group_id → security_groups, description, created_at)
virtual_machine_security_groups(vm_id → virtual_machines ON DELETE CASCADE,
                                security_group_id → security_groups, PRIMARY KEY(vm_id, security_group_id))
```

- 그룹 ID는 `sg-<무작위 16진수 12자>`, `ovn_name`은 `kloudia-<ID>`. 규칙 ID는 UUID. 서브넷처럼 이름을 이어 붙이면 VPC `a`의 `b-default`와 VPC `a-b`의 `default`가 같은 ID가 된다. 이름이 ID에 들어가지 않으므로 한글 이름도 된다.
- 이름은 1~63자, 설명은 255자까지. 같은 VPC에서 이름은 대소문자를 구분하지 않고 겹칠 수 없다.
- 붙어 있거나 참조되는 그룹의 삭제는 외래 키가 막는다. VM 생성과 그룹 삭제가 겹쳐도 한쪽이 실패한다.
- VPC를 만드는 트랜잭션에서 `default`도 만든다. 기존 VPC에는 스키마 적용 때 한 번 채운다(이미 있으면 건너뜀).

## 6. 클러스터 반영

**그룹.** DB의 규칙 전체로 `SecurityGroup` 하나를 만들어 통째로 적용한다. 모든 규칙은 `ipVersion: ipv4`, `priority: 1`, `policy: allow`. 자기 자신을 가리키는 규칙은 `remoteSecurityGroup`에 자기 이름을 넣는다.

**VM 생성.** VM 템플릿에 `<NAD>.<네임스페이스>.ovn.kubernetes.io/security_groups: <ovn_name,...>`를 붙인다. 처음 부팅할 때부터 막혀 있다.

**주소 위조 차단.** 그룹과 함께 `<NAD>.<네임스페이스>.ovn.kubernetes.io/port_security: "true"`를 붙인다. 규칙이 상대를 IP로 판정하므로, 게스트가 다른 VM의 주소로 보내면 그 VM으로 통과할 수 있기 때문이다. 대신 VM이 자기 것이 아닌 IP나 MAC을 쓰는 구성(VIP, 브리지를 쓰는 중첩 가상화)은 통신되지 않는다. 그룹이 없는 VM에는 붙이지 않는다.

**VM의 그룹 변경.** VM 템플릿 → VMI → launcher 파드 순서로 patch한다. 이 순서면 도중에 파드가 새로 생겨도 새 값을 갖는다. 꺼진 VM은 VMI와 파드가 없으므로 템플릿만 바꾼다. 파드는 `kloudia.io/vm-id` 라벨로 찾아 모두 바꾼다(마이그레이션 중에는 둘이다).

**동시성.** 그룹과 규칙 변경, VM의 그룹 변경은 VPC별 잠금(`httpapi/vpc_lock.go`) 안에서 한다. 전체 상태를 적용하므로 두 요청이 겹치면 늦은 쪽이 앞의 규칙을 지울 수 있기 때문이다.

**실패.** DB를 먼저 저장하고 클러스터에 반영한다. 실패하면 DB를 되돌리고 이전 상태를 다시 적용한 뒤 502를 낸다. 요청이 끊겨도 되돌리기는 끝까지 한다. 그룹 삭제는 DB를 지운 뒤 클러스터 삭제가 실패하면 로그만 남긴다. 아무도 쓰지 않는 객체라 해가 없고, 다음 시작 때 지운다.

**시작할 때 맞추기.** 배포 전략은 `Recreate`다. 두 API가 함께 돌면 새 쪽이 읽어 둔 규칙을 적용하면서, 그사이 옛 쪽이 지운 규칙을 되살릴 수 있다. API가 뜰 때 DB의 모든 그룹을 다시 적용하고, `app.kubernetes.io/managed-by: kloudia` 라벨이 있는데 DB에 없는 `SecurityGroup`은 지운다. 기존 VPC의 `default`도 이때 클러스터에 생긴다. 실패해도 API는 뜨고 로그를 남긴다.

**권한** (`deploy/dev/kloudia.yaml`): ClusterRole의 `kubeovn.io`에 `security-groups`를 더하고, `pods`의 `patch`는 `kloudia-vms` 네임스페이스 Role로만 준다.

## 7. 검증

- 단위 테스트: 규칙 검증, 매니페스트, 어노테이션 patch 순서와 꺼진 VM, 라우터의 오류 코드와 되돌리기.
- 저장소 테스트(Postgres): `default` 생성과 기존 VPC 채우기, 중복 규칙, 삭제 거절 세 가지, 서로 참조하는 그룹이 있는 VPC 삭제, 스키마 두 번 적용.
- e2e (140.99): VM 2대로
  1. 둘 다 `default`: 서로 통신된다.
  2. 한 대를 새 그룹으로 옮긴다: 인바운드가 막힌다.
  3. TCP 22 규칙을 더한다: 22번만 열린다. 규칙을 지우면 다시 막힌다.
  4. 상대를 그룹으로 지정한 규칙이 동작한다.
  5. VM을 재시작해도 유지된다.
  6. 사용 중인 그룹 삭제가 거절된다.
  7. 게스트가 규칙이 허용한 다른 주소를 자기 것처럼 써도 막힌다.
- 배포 후 기존 `data-qqw` VM의 인터넷 접속이 그대로인지 확인한다.
