import { HardDrive, Plus, Search, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { isVolumeBusy, useSnapshots, useSnapshotsOn, useVMs, useVolumes } from "../app/queries";
import { fill, formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { CreateVolumeDialog, useVolumeRefresh, VolumeStatus, volumeStatusText } from "./volumeParts";
import { Alert, Breadcrumbs, Button, Empty, Input, ListCard, Select, Spinner, useSelection } from "../ui";

const statuses = ["InUse", "Available", "Creating", "Attaching", "Detaching", "Reverting", "Failed", "Missing"];

export function VolumeList() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const navigate = useNavigate();
  const refresh = useVolumeRefresh(projectId);
  const failureText = useDeleteFailureText();
  const volumes = useVolumes(projectId);
  const vms = useVMs(projectId);
  const snapshots = useSnapshots(projectId, useSnapshotsOn());
  const snapshotCount = (volumeId: string) => (snapshots.data ?? []).filter((s) => s.volumeId === volumeId).length;
  const [search, setSearch] = useState("");
  const [status, setStatus] = useState("all");
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const vmNames = new Map((vms.data ?? []).map((vm) => [vm.id, vm.name]));
  const vmName = (vmId?: string) => (vmId ? vmNames.get(vmId) ?? vmId : "");
  const query = search.trim().toLowerCase();
  const all = volumes.data ?? [];
  const visible = all.filter(
    (v) => (status === "all" || v.status === status) && (!query || `${v.name} ${vmName(v.vmId)}`.toLowerCase().includes(query)),
  );
  const selection = useSelection(visible, (v) => v.id);

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navVolumes }]} />
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.volTitle}
        count={volumes.isSuccess ? all.length : undefined}
        description={t.volSubtitle}
        actions={
          <>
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
            <Button variant="primary" icon={Plus} onClick={() => setCreating(true)}>
              {t.volCreate}
            </Button>
          </>
        }
        filters={
          <>
            <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
              <Search size={16} className="muted" aria-hidden />
              <Input type="search" aria-label={t.volSearch} placeholder={t.volSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
            </div>
            <Select aria-label={t.status} value={status} onChange={(event) => setStatus(event.target.value)} style={{ width: "auto" }}>
              <option value="all">{t.volAllStatuses}</option>
              {statuses.map((s) => (
                <option key={s} value={s}>
                  {volumeStatusText(t, s)}
                </option>
              ))}
            </Select>
          </>
        }
        selected={selection.picked.length > 0 ? fill(t.selectedCount, { n: selection.picked.length }) : undefined}
      >
        {volumes.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : volumes.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(volumes.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={HardDrive} title={t.volEmpty}>
            {t.volEmptyHint}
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
                  <th className="num">{t.volSize}</th>
                  <th>{t.volAttachedVm}</th>
                  <th>{t.created}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((v) => (
                  <tr key={v.id} className={selection.isPicked(v) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: v.name })}
                        checked={selection.isPicked(v)}
                        onChange={() => selection.toggle(v)}
                      />
                    </td>
                    <td>
                      <Link to={projectPath(projectId, `volumes/${v.id}`)}>{v.name}</Link>
                    </td>
                    <td>
                      <VolumeStatus volume={v} />
                    </td>
                    <td className="num">{formatBytes(v.sizeBytes)}</td>
                    <td>{v.vmId ? <Link to={projectPath(projectId, `vms/${v.vmId}/volumes`)}>{vmName(v.vmId)}</Link> : <span className="muted">—</span>}</td>
                    <td className="muted">{formatDateTime(v.createdAt, language)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      {creating && (
        <CreateVolumeDialog
          projectId={projectId}
          vms={vms.data ?? []}
          volumes={all}
          onClose={() => setCreating(false)}
          onCreated={(volume) => {
            setCreating(false);
            navigate(projectPath(projectId, `volumes/${volume.id}`));
          }}
        />
      )}

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounVolume}
          message={t.volDeleteMessage}
          picks={selection.picked.map((v) => ({
            id: v.id,
            name: v.name,
            detail: snapshotCount(v.id) > 0 ? `${formatBytes(v.sizeBytes)} · ${fill(t.volSnapshotsNote, { n: snapshotCount(v.id) })}` : formatBytes(v.sizeBytes),
            skip: v.vmId
              ? fill(t.volSkipAttached, { vm: vmName(v.vmId) })
              : isVolumeBusy(v.status)
                ? `${volumeStatusText(t, v.status)} · ${t.volSkipBusy}`
                : undefined,
          }))}
          skipTitle={t.volSkipTitle}
          skipBody={t.volSkipBody}
          notice={(() => {
            const n = selection.picked.filter((v) => !v.vmId && !isVolumeBusy(v.status)).reduce((sum, v) => sum + snapshotCount(v.id), 0);
            return n > 0 ? fill(t.volDeleteSnapshotsLeft, { n }) : undefined;
          })()}
          remove={(pick) => api.deleteVolume(projectId, pick.id)}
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
