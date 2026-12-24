import { Camera, Search, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { useSnapshots, useSnapshotsOn, useVMs, useVolumes } from "../app/queries";
import { fill, formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { SnapshotSource, SnapshotStatus, snapshotStatusText, sourceName, storedText, useSnapshotRefresh } from "./snapshotParts";
import { Alert, Breadcrumbs, Button, Empty, Input, ListCard, Select, Spinner, useSelection } from "../ui";

const statuses = ["Ready", "Creating", "Failed", "Missing"];

export function SnapshotList() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const on = useSnapshotsOn();
  const refresh = useSnapshotRefresh(projectId);
  const failureText = useDeleteFailureText();
  const snapshots = useSnapshots(projectId, on);
  const volumes = useVolumes(projectId);
  const vms = useVMs(projectId);
  const [search, setSearch] = useState("");
  const [status, setStatus] = useState("all");
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const all = snapshots.data ?? [];
  const query = search.trim().toLowerCase();
  const visible = all.filter((s) => (status === "all" || s.status === status) && (!query || `${s.name} ${sourceName(t, s)}`.toLowerCase().includes(query)));
  const selection = useSelection(visible, (s) => s.id);
  // A snapshot a volume is still being made from, or something is reverting to, cannot be deleted; the API
  // refuses it too.
  const restoring = new Set((volumes.data ?? []).filter((v) => v.sourceSnapshotId && v.status === "Creating").map((v) => v.sourceSnapshotId));
  const reverting = new Set([...(volumes.data ?? []), ...(vms.data ?? [])].map((x) => x.revertingTo).filter(Boolean));

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navSnapshots }]} />
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.snapTitle}
        count={snapshots.isSuccess ? all.length : undefined}
        description={
          <>
            {t.snapSubtitle} <Link to={projectPath(projectId, "volumes")}>{t.snapTakeFromVolume}</Link>
          </>
        }
        actions={
          <Button
            icon={Trash2}
            disabled={selection.picked.length === 0}
            onClick={() => {
              setDeleteError("");
              setDeleting(true);
            }}
          >
            {t.delete}
          </Button>
        }
        filters={
          <>
            <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
              <Search size={16} className="muted" aria-hidden />
              <Input type="search" aria-label={t.snapSearch} placeholder={t.snapSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
            </div>
            <Select aria-label={t.status} value={status} onChange={(event) => setStatus(event.target.value)} style={{ width: "auto" }}>
              <option value="all">{t.volAllStatuses}</option>
              {statuses.map((s) => (
                <option key={s} value={s}>
                  {snapshotStatusText(t, s)}
                </option>
              ))}
            </Select>
          </>
        }
        selected={selection.picked.length > 0 ? fill(t.selectedCount, { n: selection.picked.length }) : undefined}
      >
        {!on ? (
          <div style={{ padding: 16 }}>
            <Alert tone="info">{t.errorSNAPSHOTS_UNAVAILABLE}</Alert>
          </div>
        ) : snapshots.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : snapshots.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(snapshots.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Camera} title={t.snapEmpty}>
            {t.snapEmptyHint}
          </Empty>
        ) : visible.length === 0 ? (
          <Empty title={t.noMatch} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th className="col-check">
                    <input type="checkbox" aria-label={t.vmSelectAll} checked={selection.allPicked} onChange={selection.toggleAll} />
                  </th>
                  <th>{t.name}</th>
                  <th>{t.status}</th>
                  <th>{t.snapSourceColumn}</th>
                  <th className="num">{t.volSize}</th>
                  <th className="num">{t.snapStored}</th>
                  <th>{t.created}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((s) => (
                  <tr key={s.id} className={selection.isPicked(s) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input type="checkbox" aria-label={fill(t.vmSelect, { name: s.name })} checked={selection.isPicked(s)} onChange={() => selection.toggle(s)} />
                    </td>
                    <td>
                      <Link to={projectPath(projectId, `snapshots/${s.id}`)}>{s.name}</Link>
                    </td>
                    <td>
                      <SnapshotStatus snapshot={s} />
                    </td>
                    <td>
                      <SnapshotSource projectId={projectId} snapshot={s} volumes={volumes.data ?? []} vms={vms.data ?? []} />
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
      </ListCard>

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounSnapshot}
          message={t.snapDeleteMessage}
          picks={selection.picked.map((s) => ({
            id: s.id,
            name: s.name,
            detail: storedText(s),
            skip: restoring.has(s.id) ? t.snapSkipRestoring : reverting.has(s.id) ? t.snapSkipReverting : undefined,
          }))}
          skipTitle={t.snapSkipTitle}
          skipBody={t.snapSkipBody}
          remove={(pick) => api.deleteSnapshot(projectId, pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            refresh();
          }}
        />
      )}
    </>
  );
}
