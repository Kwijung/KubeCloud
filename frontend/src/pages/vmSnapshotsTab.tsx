import { useMutation } from "@tanstack/react-query";
import { Camera, History, X } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api";
import type { VirtualMachine } from "../api";
import { projectPath } from "../app/Layout";
import { useSnapshots } from "../app/queries";
import { formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { RevertDialog, rootSnapshotBlockReason, SnapshotStatus, storedText, TakeSnapshotDialog, useSnapshotRefresh } from "./snapshotParts";
import { Alert, Button, Card, Spinner } from "../ui";

// SnapshotsTab lists the snapshots of a VM's root disk, and takes them and reverts to them while the VM is
// stopped. status is the VM's status as its page shows it.
export function SnapshotsTab({ projectId, vm, status }: { projectId: string; vm: VirtualMachine; status: string }) {
  const { t, language, statusText, errorText } = useI18n();
  const snapshots = useSnapshots(projectId);
  const refresh = useSnapshotRefresh(projectId);
  const [dialog, setDialog] = useState<"" | "snapshot" | "revert">("");
  const own = (snapshots.data ?? []).filter((s) => s.source === "rootdisk" && s.vmId === vm.id);
  const reverting = Boolean(vm.revertingTo);
  const blocked = rootSnapshotBlockReason(t, statusText, status);
  const revertBlocked = blocked ?? (own.some((s) => s.status === "Ready") ? undefined : t.revertNoSnapshot);
  const cancel = useMutation({
    mutationFn: () => api.cancelVMRevert(projectId, vm.id),
    onSettled: refresh,
  });

  return (
    <div className="stack">
      {cancel.isError && <Alert tone="error">{errorText(cancel.error)}</Alert>}
      <Card
        title={`${t.vmRootSnapTitle} (${own.length})`}
        actions={
          <span className="row">
            {reverting ? (
              <Button icon={X} loading={cancel.isPending} onClick={() => cancel.mutate()}>
                {t.revertCancel}
              </Button>
            ) : (
              <Button icon={History} disabled={Boolean(revertBlocked)} title={revertBlocked} onClick={() => setDialog("revert")}>
                {t.revertAction}
              </Button>
            )}
            <Button variant="primary" icon={Camera} disabled={Boolean(blocked)} title={blocked} onClick={() => setDialog("snapshot")}>
              {t.snapTake}
            </Button>
          </span>
        }
        flush
      >
        {blocked && !reverting && (
          <p className="muted small" style={{ margin: 0, padding: "8px 16px 0", textAlign: "right" }}>
            {blocked}
          </p>
        )}
        {snapshots.isLoading ? (
          <div style={{ padding: 16 }}>
            <Spinner label={t.loading} />
          </div>
        ) : own.length === 0 ? (
          <p className="muted" style={{ margin: 0, padding: 16 }}>
            {t.vmRootSnapNone}
          </p>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t.name}</th>
                  <th>{t.status}</th>
                  <th className="num">{t.volSize}</th>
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
                    <td className="num">{formatBytes(s.sizeBytes)}</td>
                    <td className="num">{storedText(s)}</td>
                    <td className="muted">{formatDateTime(s.createdAt, language)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {dialog === "snapshot" && <TakeSnapshotDialog projectId={projectId} vm={vm} onClose={() => setDialog("")} />}
      {dialog === "revert" && <RevertDialog projectId={projectId} vm={vm} snapshots={own} onClose={() => setDialog("")} />}
    </div>
  );
}
