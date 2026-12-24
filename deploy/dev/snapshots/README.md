# Volume snapshots

kloudia takes volume snapshots as CSI `VolumeSnapshot`s and makes volumes from them with CDI
DataVolumes whose source is the snapshot. The cluster needs the snapshot API, its controller and a
snapshot class for the storage class volumes use. Without them `/api/v1/health` answers
`"snapshots": false` and the console leaves Snapshots as "planned".

These steps are what was installed on the kvirt cluster (192.168.140.85) on 2026-12-23, where volumes
use the `kvirt` storage class of csi-driver-nfs v4.13.3. Its controller already runs the
`csi-snapshotter` sidecar.

## 1. Snapshot API and controller

Install the manifests csi-driver-nfs ships for its version, from
[kubernetes-csi/csi-driver-nfs `deploy/v4.13.3`](https://github.com/kubernetes-csi/csi-driver-nfs/tree/v4.13.3/deploy/v4.13.3):

```bash
base=https://raw.githubusercontent.com/kubernetes-csi/csi-driver-nfs/v4.13.3/deploy/v4.13.3
kubectl apply -f $base/crd-csi-snapshot.yaml \
              -f $base/rbac-snapshot-controller.yaml \
              -f $base/csi-snapshot-controller.yaml
kubectl -n kube-system rollout status deploy/snapshot-controller --timeout=180s
```

The controller image comes from `registry.k8s.io`; a cluster that cannot pull from it needs the image
mirrored first.

## 2. Snapshot class

```bash
kubectl apply -f deploy/dev/snapshots/volumesnapshotclass.yaml
```

To use another class, set `KLOUDIA_SNAPSHOT_CLASS` on the kloudia-api deployment.

## 3. kloudia-api permissions

`deploy/dev/kloudia.yaml` grants the API `volumesnapshots` get/list/watch/create/delete in
`snapshot.storage.k8s.io`. Restoring uses the `datavolumes/source` permission it already has.

## What to expect

Measured on that cluster (2026-12-23, csi-driver-nfs v4.13.3):

- The NFS driver archives the whole volume folder as `tar.gz` each time, without pausing the disk.
  So kloudia snapshots only volumes that are detached or on a VM its user stopped.
- A 1 GiB empty volume took 6 seconds; a 10 GiB volume holding 1 GiB of random data took 1 min 39 s
  and stored 1,083,514,641 bytes.
- A volume made from a snapshot is copied in full (about 2.5 minutes for 1 GiB) and uses its whole
  size on the share. Its size is the source volume's.
