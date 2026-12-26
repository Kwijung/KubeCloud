import { useMutation, useQuery } from "@tanstack/react-query";
import { Camera, History, ImagePlus, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { BUSY_REFRESH_MS, keys, LIST_REFRESH_MS, useVMs, useVolumes } from "../app/queries";
import { fill, formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import {
  RestoreSnapshotDialog,
  revertBlockReason,
  RevertDialog,
  rootSnapshotBlockReason,
  SnapshotSource,
  SnapshotStatus,
  snapshotStatusText,
  storedText,
  useSnapshotRefresh,
} from "./snapshotParts";
import { VolumeStatus } from "./volumeParts";
import { MakeImageDialog } from "./makeImageDialog";
import { Alert, Button, Card, DescriptionList, Empty, PageHeader, Spinner, useConfirm } from "../ui";

export function SnapshotDetail() {
  const { t, language, statusText, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const snapshotId = useParams().snapshotId ?? "";
  const navigate = useNavigate();
  const confirm = useConfirm();
  const refresh = useSnapshotRefresh(projectId);
  const vms = useVMs(projectId);
  const volumes = useVolumes(projectId);
  const [restoring, setRestoring] = useState(false);
  const [reverting, setReverting] = useState(false);
  const [makingImage, setMakingImage] = useState(false);
  const detail = useQuery({
    queryKey: [...keys.snapshots(projectId), snapshotId],
    queryFn: () => api.snapshot(projectId, snapshotId),
    refetchInterval: (query) => (query.state.data?.status === "Creating" ? BUSY_REFRESH_MS : LIST_REFRESH_MS),
  });
  const remove = useMutation({
    mutationFn: () => api.deleteSnapshot(projectId, snapshotId),
    onSuccess: () => {
      refresh();
      navigate(projectPath(projectId, "snapshots"));
    },
  });

  const crumbs = [
    { label: projectName, to: projectPath(projectId) },
    { label: t.navSnapshots, to: projectPath(projectId, "snapshots") },
  ];
  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (detail.isError || !detail.data) {
    return (
      <>
        <PageHeader crumbs={crumbs} title={snapshotId} />
        <Alert tone="error">{detail.error ? errorText(detail.error) : t.detailNotFound}</Alert>
      </>
    );
  }
  const snapshot = detail.data;
  const root = snapshot.source === "rootdisk";
  const source = root ? undefined : volumes.data?.find((v) => v.id === snapshot.volumeId);
  const sourceVM = root && snapshot.vmId ? vms.data?.find((vm) => vm.id === snapshot.vmId) : undefined;
  const made = (volumes.data ?? []).filter((v) => v.sourceSnapshotId === snapshot.id);
  const restoringNow = made.some((v) => v.status === "Creating");
  const revertingNow = [...(volumes.data ?? []), ...(vms.data ?? [])].some((x) => x.revertingTo === snapshot.id);
  const revertBlocked =
    !source && !sourceVM
      ? undefined
      : snapshot.status !== "Ready"
        ? t.revertSnapshotNotReady
        : sourceVM
          ? rootSnapshotBlockReason(t, statusText, sourceVM.status)
          : source && revertBlockReason(t, source, [snapshot]);
  const revertLabel = sourceVM ? t.vmRevertFromSnapshot : t.revertFromSnapshot;

  async function onDelete() {
    const ok = await confirm({
      title: fill(t.bulkDeleteTitle, { noun: t.nounSnapshot, verb: t.delete }),
      message: `${snapshot.name} — ${t.snapDeleteMessage}`,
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
        crumbs={[...crumbs, { label: snapshot.name }]}
        title={
          <span className="row">
            <Camera size={22} aria-hidden /> {snapshot.name}
          </span>
        }
        badge={<SnapshotStatus snapshot={snapshot} />}
        subtitle={<span className="mono">{snapshot.id}</span>}
        actions={
          <>
            <Button
              variant="primary"
              icon={Plus}
              disabled={snapshot.status !== "Ready"}
              title={snapshot.status !== "Ready" ? t.snapRestoreNotReady : undefined}
              onClick={() => setRestoring(true)}
            >
              {t.snapRestore}
            </Button>
            {(source || sourceVM) && (
              <Button icon={History} disabled={Boolean(revertBlocked)} title={revertBlocked} onClick={() => setReverting(true)}>
                {revertLabel}
              </Button>
            )}
            {root && (
              <Button
                icon={ImagePlus}
                disabled={snapshot.status !== "Ready"}
                title={snapshot.status !== "Ready" ? t.errorSNAPSHOT_NOT_READY : undefined}
                onClick={() => setMakingImage(true)}
              >
                {t.makeImage}
              </Button>
            )}
            <Button
              variant="danger"
              icon={Trash2}
              disabled={restoringNow || revertingNow}
              title={restoringNow ? t.snapSkipRestoring : revertingNow ? t.snapSkipReverting : undefined}
              loading={remove.isPending}
              onClick={onDelete}
            >
              {t.delete}
            </Button>
          </>
        }
      />
      {revertBlocked && (
        <p className="muted small" style={{ margin: "-8px 0 0", textAlign: "right" }}>
          {revertLabel}: {revertBlocked}
        </p>
      )}
      {remove.isError && <Alert tone="error">{errorText(remove.error)}</Alert>}
      {snapshot.statusMessage && snapshot.status === "Failed" && <Alert tone="error">{snapshot.statusMessage}</Alert>}
      <div className="grid-2">
        <Card title={t.volInfo}>
          <DescriptionList
            items={[
              {
                label: root ? t.snapSourceVM : t.snapSourceVolume,
                value: <SnapshotSource projectId={projectId} snapshot={snapshot} volumes={volumes.data ?? []} vms={vms.data ?? []} />,
              },
              { label: t.volSize, value: formatBytes(snapshot.sizeBytes) },
              { label: t.snapStored, value: snapshot.storedBytes ? `${storedText(snapshot)} ${t.snapStoredCompressed}` : "—" },
              { label: t.status, value: snapshotStatusText(t, snapshot.status) },
              { label: t.created, value: formatDateTime(snapshot.createdAt, language) },
              { label: "ID", value: <span className="mono">{snapshot.id}</span> },
            ]}
          />
        </Card>
        <Card title={t.snapMadeVolumes}>
          {made.length === 0 ? (
            <p className="muted" style={{ margin: 0 }}>
              {t.snapMadeNone}
            </p>
          ) : (
            <DescriptionList
              items={made.map((v) => ({
                label: <Link to={projectPath(projectId, `volumes/${v.id}`)}>{v.name}</Link>,
                value: (
                  <span className="row">
                    <VolumeStatus volume={v} /> {formatBytes(v.sizeBytes)}
                  </span>
                ),
              }))}
            />
          )}
        </Card>
      </div>

      {makingImage && <MakeImageDialog projectId={projectId} snapshot={snapshot} onClose={() => setMakingImage(false)} />}
      {reverting && (source || sourceVM) && (
        <RevertDialog projectId={projectId} volume={source} vm={sourceVM} snapshots={[snapshot]} initial={snapshot.id} onClose={() => setReverting(false)} />
      )}
      {restoring && (
        <RestoreSnapshotDialog
          projectId={projectId}
          snapshot={snapshot}
          vms={vms.data ?? []}
          volumes={volumes.data ?? []}
          onClose={() => setRestoring(false)}
          onCreated={(volume) => {
            setRestoring(false);
            navigate(projectPath(projectId, `volumes/${volume.id}`));
          }}
        />
      )}
    </>
  );
}
