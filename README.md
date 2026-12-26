<img src="docs/brand/logo.svg" alt="Fjord Cloud" height="48">

# Fjord Cloud

KubeVirt-backed private cloud platform.

## Current Status

This repository contains:

- Infra spike scripts for KubeVirt/CDI validation.
- Portal MVP scaffold with project, flavor, image, and VM inventory APIs.

## Local Development

Start PostgreSQL:

```bash
docker compose up -d postgres
```

Run the backend:

```bash
cd backend
go run ./cmd/api
```

Run the frontend:

```bash
cd frontend
npm install
npm run dev
```

Health checks:

```bash
curl http://localhost:8080/healthz
curl http://localhost:8080/api/v1/health
```

Catalog APIs:

```bash
curl http://localhost:8080/api/v1/projects
curl http://localhost:8080/api/v1/flavors
curl http://localhost:8080/api/v1/projects/platform/images
curl -X POST http://localhost:8080/api/v1/projects/platform/images \
  -H 'Content-Type: application/json' \
  -d '{"name":"Ubuntu 24.04","osType":"linux","sourceUrl":"https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img"}'
curl -X DELETE http://localhost:8080/api/v1/projects/platform/images/platform-ubuntu-24-04
# Public images: every project can use them (no auth yet; admin-only once accounts land)
curl http://localhost:8080/api/v1/admin/images
curl -X POST http://localhost:8080/api/v1/admin/images \
  -H 'Content-Type: application/json' \
  -d '{"name":"Debian 12","osType":"linux","sourceUrl":"https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-amd64.qcow2"}'
curl -X DELETE http://localhost:8080/api/v1/admin/images/public-debian-12
curl http://localhost:8080/api/v1/projects/platform/vms
curl http://localhost:8080/api/v1/projects/platform/vms/platform-api-01
curl -X POST http://localhost:8080/api/v1/projects/platform/vms \
  -H 'Content-Type: application/json' \
  -d '{"name":"api-01","imageId":"platform-cirros","flavorId":"small"}'
curl -X DELETE http://localhost:8080/api/v1/projects/platform/vms/platform-api-01
curl http://localhost:8080/api/v1/projects/platform/networks
curl -X POST http://localhost:8080/api/v1/projects/platform/networks \
  -H 'Content-Type: application/json' -d '{"name":"app","cidr":"10.20.0.0/16"}'
curl -X POST http://localhost:8080/api/v1/projects/platform/networks/platform-app/subnets \
  -H 'Content-Type: application/json' -d '{"name":"web","cidr":"10.20.1.0/24","type":"private"}'
curl http://localhost:8080/api/v1/projects/platform/networks/platform-app/subnets
```

An image is a name plus an http(s) URL and is `Ready` as soon as it is registered: CDI downloads the URL
into each VM's root disk when the VM is created, so the flavor's root disk must be larger than the image's
virtual size. An image that VMs still use cannot be deleted (409 `IMAGE_IN_USE`).

The VM create endpoint persists a VM record and prepares the KubeVirt/CDI resource
model. Set `FJORD_KUBEVIRT_ENABLED=true` to apply generated `DataVolume` and
`VirtualMachine` resources to Kubernetes. The delete endpoint removes KubeVirt
resources first and then deletes the database record.

KubeVirt provisioning settings:

```bash
FJORD_KUBEVIRT_ENABLED=true
KUBECONFIG=/home/cloudia/.kube/config
FJORD_KUBEVIRT_NAMESPACE=fjord-vms
FJORD_KUBEVIRT_STORAGE_CLASS=test-delete
FJORD_OVN_EXTERNAL_NETWORK=ovn-vpc-external-network
# Ranges a VPC CIDR must not overlap. The default covers the Cilium pod, service and kube-ovn
# internal ranges; add the node network when NAT egress uses it.
FJORD_RESERVED_CIDRS=10.244.0.0/16,10.96.0.0/12,10.16.0.0/16,100.64.0.0/16
# DNS servers for VMs on a VPC subnet. A VPC cannot reach the cluster DNS service, so set a resolver the
# VPC can reach (through the NAT gateway for public subnets). Empty keeps the cluster DNS.
FJORD_VM_DNS_SERVERS=10.0.0.2
# CoreDNS image of the DNS server each VPC gets, so its VMs find each other as <name>.vpc.internal. It passes other
# names on to FJORD_VM_DNS_SERVERS, or to the nodes' servers when that is empty. "none" removes the servers; VMs
# then ask FJORD_VM_DNS_SERVERS themselves from their next start on.
# Containers take over a changed server or address when they are restarted from the console or the API.
FJORD_VPC_DNS_IMAGE=registry.k8s.io/coredns/coredns:v1.12.1
# The address VMs ask, in every VPC. Not a private one, and nothing VMs need may use it.
FJORD_VPC_DNS_ADDRESS=198.18.0.53
# Access mode of VM root disks. ReadWriteMany (needs a storage class that supports it, such as NFS) lets
# KubeVirt live-migrate VMs; the default is ReadWriteOnce. Draining a node migrates VMs only if KubeVirt's
# eviction strategy is LiveMigrate.
FJORD_KUBEVIRT_DISK_ACCESS_MODE=ReadWriteOnce
# Image uploads: the largest file one may register (bytes, default 1 TiB), and CDI's upload proxy, whose
# certificate is checked against the CA in ConfigMap cdi/cdi-uploadproxy-signer-bundle. The API does not check
# the storage's free space before an upload: storage classes such as NFS report no capacity to Kubernetes. Keep
# this limit well under the free space of the image storage class (deploy/kvirt sets 20 GiB). The nginx in
# frontend/nginx.conf takes upload bodies up to 1 TiB; raise it too to go above that.
FJORD_IMAGE_UPLOAD_MAX_BYTES=1099511627776
FJORD_CDI_UPLOAD_PROXY_URL=https://cdi-uploadproxy.cdi.svc
# HAProxy image that runs a load balancer. Set it when the nodes cannot pull from Docker Hub.
FJORD_LOAD_BALANCER_IMAGE=docker.io/library/haproxy:3.4.10-alpine
# Containers run as Kata pods: the RuntimeClass they use, and the namespace they are in. Without the
# RuntimeClass (deploy/kvirt/containers.yaml has one) or without VPCs there are no containers. That one runs them on
# nodes with Kata and hardware virtualization, which you mark: kubectl label node NODE fjord-cloud.io/kvm=true
# Set serializeImagePulls: false in the kubelet configuration of these nodes. By default a node pulls one image at
# a time, so an address that does not answer keeps every other container there from starting for minutes.
FJORD_CONTAINER_RUNTIME_CLASS=kata-qemu
FJORD_CONTAINER_NAMESPACE=fjord-containers
```

A VM on a subnet uses that subnet as its only NIC and as the launcher pod's default network, so the guest
gets the subnet gateway as its default route over DHCP.

A VPC takes a private CIDR from /16 to /28 (inside 10.0.0.0/8, 172.16.0.0/12 or 192.168.0.0/16)
that must not overlap `FJORD_RESERVED_CIDRS`; its subnets must fall inside it.

Subnets can be `private` (isolated) or `public` (outbound SNAT egress via a kube-ovn VPC NAT gateway). Public subnets require kube-ovn's VPC NAT gateway feature and an external provider network configured at the infra layer.

The default seeded `small` flavor is sized for the current VM-based test cluster:
`1 vCPU`, `512Mi` memory, and `2Gi` root disk.

Run tests:

```bash
make backend-test
make frontend-build
```

Run the Postgres-backed store integration test:

```bash
cd backend
FJORD_STORE_TEST_DATABASE_URL='postgres://fjord:fjord@localhost:5432/fjord?sslmode=disable' go test ./internal/store
```

Run the e2e tests against a cluster that runs Fjord Cloud. They create VPCs, VMs and floating IPs in the
`platform` project and delete them at the end:

```bash
cd backend
FJORD_E2E_API=http://<Fjord Cloud address>/api/v1 KUBECONFIG=<cluster kubeconfig> \
  go test -tags e2e ./e2e -run 'TestLoadBalancer$' -v -count=1 -timeout 45m
```

- Leave out `-run` to run all of them. A run that hits `-timeout` or is interrupted leaves its resources behind.
- `FJORD_E2E_API`: without it the tests are skipped.
- `KUBECONFIG`: must be able to read Fjord Cloud's objects in the cluster. `TestLoadBalancer` also reads pod logs and
  deletes the pod of its own load balancer.
- `FJORD_E2E_DISK_ACCESS_MODE`: the access mode root disks must have. Empty skips that check.
- `TestLoadBalancer` starts three small VMs. It and `TestFloatingIPs` are skipped when the cluster has no
  floating IP range.

## CI and Images

Every push to any branch runs the tests, including the store tests against Postgres, and the console build
(`.github/workflows/ci.yml`). When they pass, CI pushes linux/amd64 images tagged with the full commit hash:

- `ghcr.io/vldskj/fjord-api:<commit>`
- `ghcr.io/vldskj/fjord-web:<commit>`

There is no `latest` or `dev` tag. An API image from CI reports its commit as `version` in `/api/v1/health`.
The e2e tests need a real cluster and do not run in CI.

## Deploying to the kvirt Cluster

`deploy/kvirt` holds the settings of http://192.168.140.99 on top of `deploy/dev/fjord.yaml`. When a commit on
`main` passes CI and its images are pushed, CI renders these manifests with its hash and commits them to the
`deploy` branch. Flux (`deploy/flux/kvirt.yaml`), once installed and connected, applies that branch to the cluster.
Undo a deploy with `git revert` on `main`. If that takes a feature with database tables away, CI refuses to
publish it: delete what users made with the feature first, then push a commit whose message has a line
`Removes-Table: <table>` for each. `deploy/rollback-checks` covers features without tables of their own.

Flux reverts what is changed by hand. To try a branch on this cluster, merge `main` into it, push, wait for CI, and:

```bash
./scripts/kvirt.sh try      # stops Flux and deploys the branch: images, settings and permissions
./scripts/kvirt.sh done     # back to main, and Flux runs again if it did before
./scripts/kvirt.sh status
```

Only one branch at a time gets the cluster; `try` refuses while another one holds it. `done` does not remove
objects or database tables that only the branch adds, and refuses while such a table has rows.

To apply by hand, set `newTag` in `deploy/kvirt/kustomization.yaml` to a commit whose CI passed, then:

```bash
kubectl diff -k deploy/kvirt
kubectl apply -k deploy/kvirt
```

A starting API changes the database schema, and an older image may not run on the new one. The API therefore
starts only after a backup is written to the volume `fjord-postgres-backup`; there is a daily one too. Postgres
and the namespaces are not part of `deploy/kvirt`. The API reads the database password from the Secret
`fjord-postgres`, which is only in the cluster.

VMs that boot with UEFI (Windows ones, installed from an ISO or made from such an image) keep their firmware
variables and TPM in a volume KubeVirt makes. KubeVirt needs a storage class for it in its own settings, which
are not part of `deploy/kvirt`; without one, and without a default storage class, it refuses such a VM:

```bash
KUBEVIRT_VM_STATE_STORAGE_CLASS=kvirt ./scripts/install-kubevirt.sh   # sets it on a new or existing KubeVirt
```

The VM detail then says so for such a VM. The state volume belongs to the VM and goes when it is deleted.

## Test Cluster Development

The current test cluster runs on `cloudia@192.168.160.81`. Dev-only cluster
manifests are in `deploy/dev`:

```bash
kubectl apply -f deploy/dev/fjord-namespaces.yaml
kubectl apply -f deploy/dev/postgres.yaml
```

On the control-plane VM, the backend can run against the cluster Postgres through
a local port-forward:

```bash
kubectl -n fjord-system port-forward svc/fjord-postgres 15432:5432
DATABASE_URL='postgres://fjord:fjord@127.0.0.1:15432/fjord?sslmode=disable' \
FJORD_API_ADDR='0.0.0.0:8080' \
FJORD_KUBEVIRT_ENABLED=true \
KUBECONFIG=/home/cloudia/.kube/config \
FJORD_KUBEVIRT_NAMESPACE=fjord-vms \
FJORD_KUBEVIRT_STORAGE_CLASS=test-delete \
./fjord-api
```

The API creates real KubeVirt/CDI resources, but VM status is not yet reconciled
back from Kubernetes into the database.

## Infra Spike

See [docs/infra/kubevirt-infra-spike.md](docs/infra/kubevirt-infra-spike.md).
