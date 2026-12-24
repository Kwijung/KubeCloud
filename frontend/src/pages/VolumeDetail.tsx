import { useMutation, useQuery } from "@tanstack/react-query";
import { Camera, HardDrive, History, Link2, Link2Off, Trash2, X } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { BUSY_REFRESH_MS, isVolumeBusy, keys, LIST_REFRESH_MS, useSnapshots, useSnapshotsOn, useVMs, useVolumes } from "../app/queries";
import { fill, formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { revertBlockReason, RevertDialog, snapshotBlockReason, SnapshotStatus, storedText, TakeSnapshotDialog, useSnapshotRefresh } from "./snapshotParts";
import { AttachToVMDialog, DetachDialog, useVolumeRefresh, VolumeStatus, volumeStatusText } from "./volumeParts";
import { Alert, Button, Card, DescriptionList, Empty, PageHeader, Spinner, useConfirm } from "../ui";

export function VolumeDetail() {
  const { t, language, statusText, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const volumeId = useParams().volumeId ?? "";
  const navigate = useNavigate();
  const confirm = useConfirm();
  const refresh = useVolumeRefresh(projectId);
  const vms = useVMs(projectId);
  const volumes = useVolumes(projectId);
  const [dialog, setDialog] = useState<"" | "attach" | "detach" | "snapshot" | "revert">("");
  const snapshotRefresh = useSnapshotRefresh(projectId);
  const snapshotsOn = useSnapshotsOn();
  const snapshots = useSnapshots(projectId, snapshotsOn);
  const detail = useQuery({
    queryKey: [...keys.volumes(projectId), volumeId],
    queryFn: () => api.volume(projectId, volumeId),
    refetchInterval: (query) => (isVolumeBusy(query.state.data?.status ?? "") ? BUSY_REFRESH_MS : LIST_REFRESH_MS),
  });
  const cancelRevert = useMutation({
    mutationFn: () => api.cancelRevert(projectId, volumeId),
    onSettled: snapshotRefresh,
  });
  const remove = useMutation({
    mutationFn: () => api.deleteVolume(projectId, volumeId),
    onSuccess: () => {
      refresh();
      navigate(projectPath(projectId, "volumes"));
    },
  });

  const crumbs = [
    { label: projectName, to: projectPath(projectId) },
    { label: t.navVolumes, to: projectPath(projectId, "volumes") },
  ];
  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (detail.isError || !detail.data) {
    return (
      <>
        <PageHeader crumbs={crumbs} title={volumeId} />
        <Alert tone="error">{detail.error ? errorText(detail.error) : t.detailNotFound}</Alert>
      </>
    );
  }
  const volume = detail.data;
  const vm = vms.data?.find((item) => item.id === volume.vmId);
  const vmName = vm?.name ?? volume.vmId ?? "";
  const own = (snapshots.data ?? []).filter((s) => s.volumeId === volume.id);
  const blocked = snapshotBlockReason(t, volume, vm);
  const reverting = volume.status === "Reverting";
  const revertBlocked = reverting ? undefined : revertBlockReason(t, volume, own);

  async function onDelete() {
    const ok = await confirm({
      title: fill(t.bulkDeleteTitle, { noun: t.nounVolume, verb: t.delete }),
      message: `${volume.name} — ${t.volDeleteMessage}${own.length > 0 ? ` ${fill(t.volDeleteSnapshotsLeft, { n: own.length })}` : ""}`,
      confirmLabel: t.delete,
      cancelLabel: t.cancel,
      danger: true,
    });
    if (ok) {
      remove.mutate();
    }
  }

  return (
    <>
      <PageHeader
        crumbs={[...crumbs, { label: volume.name }]}
        title={
          <span className="row">
            <HardDrive size={22} aria-hidden /> {volume.name}
          </span>
        }
        badge={<VolumeStatus volume={volume} />}
        subtitle={<span className="mono">{volume.id}</span>}
        actions={
          <>
            {snapshotsOn && reverting && (
              <Button icon={X} loading={cancelRevert.isPending} onClick={() => cancelRevert.mutate()}>
                {t.revertCancel}
              </Button>
            )}
            {snapshotsOn && (
              <Button icon={Camera} disabled={Boolean(blocked)} title={blocked} onClick={() => setDialog("snapshot")}>
                {t.snapTake}
              </Button>
            )}
            {snapshotsOn && !reverting && (
              <Button icon={History} disabled={Boolean(revertBlocked)} title={revertBlocked} onClick={() => setDialog("revert")}>
                {t.revertAction}
              </Button>
            )}
            {volume.vmId ? (
              <Button icon={Link2Off} onClick={() => setDialog("detach")}>
                {t.volDetach}
              </Button>
            ) : (
              <Button icon={Link2} disabled={volume.status !== "Available"} onClick={() => setDialog("attach")}>
                {t.volAttach}
              </Button>
            )}
            <Button
              variant="danger"
              icon={Trash2}
              disabled={Boolean(volume.vmId) || isVolumeBusy(volume.status)}
              title={volume.vmId ? t.volDeleteAttachedHint : undefined}
              loading={remove.isPending}
              onClick={onDelete}
            >
              {t.delete}
            </Button>
          </>
        }
      />
      {volume.vmId && <p className="muted small" style={{ margin: "-8px 0 0", textAlign: "right" }}>{t.volDeleteAttachedHint}</p>}
      {snapshotsOn && blocked && (
        <p className="muted small" style={{ margin: "-8px 0 0", textAlign: "right" }}>
          {t.snapTake}: {blocked}
        </p>
      )}
      {snapshotsOn && revertBlocked && (
        <p className="muted small" style={{ margin: "-8px 0 0", textAlign: "right" }}>
          {t.revertAction}: {revertBlocked}
        </p>
      )}
      {remove.isError && <Alert tone="error">{errorText(remove.error)}</Alert>}
      {cancelRevert.isError && <Alert tone="error">{errorText(cancelRevert.error)}</Alert>}
      {volume.revertError && !reverting && (
        <Alert tone="warning" title={t.revertFailedTitle}>
          {fill(t.revertFailedBody, { reason: volume.revertError })}
        </Alert>
      )}
      {volume.statusMessage && (volume.status === "Failed" || volume.status === "Attaching") && (
        <Alert tone={volume.status === "Failed" ? "error" : "info"}>{volume.statusMessage}</Alert>
      )}
      <div className="grid-2">
        <Card title={t.volInfo}>
          <DescriptionList
            items={[
              { label: t.volSize, value: formatBytes(volume.sizeBytes) },
              { label: t.status, value: volumeStatusText(t, volume.status) },
              { label: t.created, value: formatDateTime(volume.createdAt, language) },
              { label: "ID", value: <span className="mono">{volume.id}</span> },
            ]}
          />
        </Card>
        <Card title={t.volAttachedVm}>
          {volume.vmId ? (
            <div className="stack">
              <DescriptionList
                items={[
                  { label: t.nounVm, value: <Link to={projectPath(projectId, `vms/${volume.vmId}/volumes`)}>{vmName}</Link> },
                  { label: t.volVmStatus, value: vm ? statusText(vm.status) : "—" },
                ]}
              />
              <div className="cell-main">
                <span className="small muted">{t.volDevicePath}</span>
                <code className="mono code-path">{volume.devicePath}</code>
                <span className="cell-sub">
                  <Link to={projectPath(projectId, `vms/${volume.vmId}/volumes`)}>{t.volGuideLink}</Link>
                </span>
              </div>
            </div>
          ) : (
            <p className="muted" style={{ margin: 0 }}>
              {t.volNotAttached}
            </p>
          )}
        </Card>
      </div>

      {snapshotsOn && (
        <Card title={`${t.navSnapshots} (${own.length})`} actions={<Link to={projectPath(projectId, "snapshots")}>{t.snapAll}</Link>} flush>
          {own.length === 0 ? (
            <p className="muted" style={{ margin: 0, padding: 16 }}>
              {t.snapNone}
            </p>
          ) : (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th>{t.name}</th>
                    <th>{t.status}</th>
                    <th className="num">{t.snapStored}</th>
                    <th>{t.created}</th>
                  </tr>
                </thead>
                <tbody>
                  {own.map((s) => (
                    <tr key={s.id}>
                      <td>
                        <Link to={projectPath(projectId, `snapshots/${s.id}`)}>{s.name}</Link>
                      </td>
                      <td>
                        <SnapshotStatus snapshot={s} />
                      </td>
                      <td className="num">{storedText(s)}</td>
                      <td className="muted">{formatDateTime(s.createdAt, language)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      )}

      {dialog === "revert" && <RevertDialog projectId={projectId} volume={volume} snapshots={own} onClose={() => setDialog("")} />}
      {dialog === "snapshot" && <TakeSnapshotDialog projectId={projectId} volume={volume} onClose={() => setDialog("")} />}
      {dialog === "attach" && (
        <AttachToVMDialog projectId={projectId} volume={volume} vms={vms.data ?? []} volumes={volumes.data ?? []} onClose={() => setDialog("")} />
      )}
      {dialog === "detach" && <DetachDialog projectId={projectId} volume={volume} vmName={vmName} onClose={() => setDialog("")} />}
    </>
  );
}
