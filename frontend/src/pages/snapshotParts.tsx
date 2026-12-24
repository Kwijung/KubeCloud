import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import type { Snapshot, VirtualMachine, Volume } from "../api";
import { keys } from "../app/queries";
import { fill, formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Alert, Badge, Button, Field, Input, Modal, Select } from "../ui";
import type { Tone } from "../ui";
import { MAX_VOLUMES_PER_VM, volumeNameError, volumeStatusText } from "./volumeParts";

export function snapshotStatusText(t: Messages, status: string): string {
  const key = `snapStatus${status}` as keyof Messages;
  return key in t ? t[key] : status;
}

export function snapshotTone(status: string): Tone {
  switch (status) {
    case "Ready":
      return "success";
    case "Creating":
      return "info";
    case "Failed":
      return "error";
    case "Missing":
      return "warning";
    default:
      return "neutral";
  }
}

export function SnapshotStatus({ snapshot }: { snapshot: Snapshot }) {
  const { t } = useI18n();
  return (
    <Badge tone={snapshotTone(snapshot.status)} dot title={snapshot.statusMessage}>
      {snapshotStatusText(t, snapshot.status)}
    </Badge>
  );
}

export function storedText(snapshot: Snapshot): string {
  return snapshot.storedBytes ? formatBytes(snapshot.storedBytes) : "—";
}

// snapshotBlockReason says why a snapshot of the volume cannot be taken now, or nothing when it can. The API
// takes one of a free, available volume or of one on a VM its user stopped.
export function snapshotBlockReason(t: Messages, volume: Volume, vm?: VirtualMachine): string | undefined {
  if (!volume.vmId) {
    return volume.status === "Available" ? undefined : fill(t.snapBlockedBusy, { status: volumeStatusText(t, volume.status) });
  }
  if (volume.status !== "InUse") {
    return fill(t.snapBlockedBusy, { status: volumeStatusText(t, volume.status) });
  }
  return vm?.status === "Stopped" ? undefined : t.snapBlockedRunning;
}

// defaultSnapshotName is the volume's name and the time, cut to fit a name.
export function defaultSnapshotName(volumeName: string, now = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  const stamp = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}`;
  return `${volumeName.slice(0, 63 - stamp.length - 1).replace(/-+$/, "")}-${stamp}`;
}

// useSnapshotRefresh reloads what a snapshot change shows up in.
export function useSnapshotRefresh(projectId: string) {
  const queryClient = useQueryClient();
  return () => {
    void queryClient.invalidateQueries({ queryKey: keys.snapshots(projectId) });
    void queryClient.invalidateQueries({ queryKey: keys.volumes(projectId) });
    void queryClient.invalidateQueries({ queryKey: ["vm", projectId] });
  };
}

// TakeSnapshotDialog takes a snapshot of one volume.
export function TakeSnapshotDialog({ projectId, volume, onClose }: { projectId: string; volume: Volume; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const refresh = useSnapshotRefresh(projectId);
  const [name, setName] = useState(() => defaultSnapshotName(volume.name));
  const take = useMutation({
    mutationFn: () => api.createSnapshot(projectId, { name: name.trim(), volumeId: volume.id }),
    onSuccess: () => {
      refresh();
      onClose();
    },
    onError: refresh,
  });
  const valid = name.trim() !== "" && !volumeNameError(t, name);
  return (
    <Modal
      title={fill(t.snapTakeTitle, { name: volume.name })}
      onClose={() => !take.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={take.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!valid} loading={take.isPending} onClick={() => take.mutate()}>
            {t.snapTake}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label={t.name} hint={t.volNameHint} error={name.trim() === "" ? undefined : volumeNameError(t, name)}>
          {(id) => <Input id={id} value={name} onChange={(event) => setName(event.target.value)} autoComplete="off" />}
        </Field>
        {take.isError && <Alert tone="error">{errorText(take.error)}</Alert>}
      </div>
    </Modal>
  );
}

// RestoreSnapshotDialog makes a new volume from a snapshot and, when a VM is picked, attaches it.
export function RestoreSnapshotDialog({
  projectId,
  snapshot,
  vms,
  volumes,
  onClose,
  onCreated,
}: {
  projectId: string;
  snapshot: Snapshot;
  vms: VirtualMachine[];
  volumes: Volume[];
  onClose: () => void;
  onCreated: (volume: Volume) => void;
}) {
  const { t, statusText, errorText } = useI18n();
  const refresh = useSnapshotRefresh(projectId);
  const [name, setName] = useState("");
  const [vmId, setVmId] = useState("");
  const create = useMutation({
    mutationFn: () => api.createVolumeFromSnapshot(projectId, { name: name.trim(), snapshotId: snapshot.id, vmId: vmId || undefined }),
    onSuccess: (volume) => {
      refresh();
      onCreated(volume);
    },
    onError: refresh,
  });
  const valid = name.trim() !== "" && !volumeNameError(t, name);
  const count = (vm: VirtualMachine) => volumes.filter((v) => v.vmId === vm.id).length;
  return (
    <Modal
      title={t.snapRestoreTitle}
      onClose={() => !create.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={create.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!valid} loading={create.isPending} onClick={() => create.mutate()}>
            {t.create}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label={t.name} hint={t.volNameHint} error={volumeNameError(t, name)}>
          {(id) => <Input id={id} value={name} onChange={(event) => setName(event.target.value)} placeholder={`${snapshot.volumeName}-restore`} autoComplete="off" />}
        </Field>
        <Field label={t.volSize}>
          {(id) => (
            <span id={id}>
              {formatBytes(snapshot.sizeBytes)} <span className="muted">· {t.snapRestoreSameSize}</span>
            </span>
          )}
        </Field>
        <Field label={t.volAttachTo}>
          {(id) => (
            <Select id={id} value={vmId} onChange={(event) => setVmId(event.target.value)}>
              <option value="">{t.volAttachLater}</option>
              {vms.map((vm) => (
                <option key={vm.id} value={vm.id} disabled={count(vm) >= MAX_VOLUMES_PER_VM}>
                  {fill(t.volVmOption, { name: vm.name, status: statusText(vm.status), n: count(vm) })}
                </option>
              ))}
            </Select>
          )}
        </Field>
        {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
      </div>
    </Modal>
  );
}

// revertBlockReason says why the volume cannot be reverted now, or nothing when it can: it must be detached,
// available, and have a ready snapshot.
export function revertBlockReason(t: Messages, volume: Volume, snapshots: Snapshot[]): string | undefined {
  if (volume.vmId) {
    return t.revertBlockedAttached;
  }
  if (volume.status !== "Available") {
    return fill(t.revertBlockedBusy, { status: volumeStatusText(t, volume.status) });
  }
  return snapshots.some((s) => s.volumeId === volume.id && s.status === "Ready") ? undefined : t.revertNoSnapshot;
}

// RevertDialog reverts a volume to one of its ready snapshots, the newest picked first.
export function RevertDialog({
  projectId,
  volume,
  snapshots,
  initial,
  onClose,
}: {
  projectId: string;
  volume: Volume;
  snapshots: Snapshot[];
  initial?: string;
  onClose: () => void;
}) {
  const { t, language, errorText } = useI18n();
  const refresh = useSnapshotRefresh(projectId);
  const ready = snapshots
    .filter((s) => s.volumeId === volume.id && s.status === "Ready")
    .sort((a, b) => b.createdAt.localeCompare(a.createdAt));
  const [snapshotId, setSnapshotId] = useState(initial ?? ready[0]?.id ?? "");
  const picked = ready.find((s) => s.id === snapshotId);
  const revert = useMutation({
    mutationFn: () => api.revertVolume(projectId, volume.id, snapshotId),
    onSuccess: () => {
      refresh();
      onClose();
    },
    onError: refresh,
  });
  return (
    <Modal
      title={fill(t.revertTitle, { name: volume.name })}
      onClose={() => !revert.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={revert.isPending}>
            {t.cancel}
          </Button>
          <Button variant="danger" disabled={!picked} loading={revert.isPending} onClick={() => revert.mutate()}>
            {t.revertConfirm}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label={t.nounSnapshotTitle}>
          {(id) => (
            <Select id={id} value={snapshotId} disabled={revert.isPending} onChange={(event) => setSnapshotId(event.target.value)}>
              {ready.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name} · {formatDateTime(s.createdAt, language)}
                </option>
              ))}
            </Select>
          )}
        </Field>
        {picked && <Alert tone="warning" title={fill(t.revertLoss, { time: formatDateTime(picked.createdAt, language) })} />}
        {revert.isError && <Alert tone="error">{errorText(revert.error)}</Alert>}
      </div>
    </Modal>
  );
}
