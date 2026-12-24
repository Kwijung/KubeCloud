import { Box, Play, Plus, RotateCw, Search, Square, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { useContainers, useContainersOn, useVPCNetworking } from "../app/queries";
import { fill } from "../format";
import { useI18n } from "../i18n";
import { ActionMenu, Alert, Breadcrumbs, Button, Empty, Input, ListCard, Select, Spinner, useSelection } from "../ui";
import {
  actionText,
  canStart,
  canStop,
  ContainerActionDialog,
  containerStatuses,
  ContainerStatus,
  containerStatusText,
  containerWhy,
  sizeText,
  useRefreshContainers,
} from "./containerParts";
import type { ContainerAction } from "./containerParts";
import { useDeleteFailureText } from "./listParts";
import { NetworkingOffNotice } from "./networkingOff";

// Containers lists the containers of the project's VPCs.
export function Containers() {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const on = useContainersOn();
  const navigate = useNavigate();
  const containers = useContainers(projectId);
  const refresh = useRefreshContainers(projectId);
  const [search, setSearch] = useState("");
  const [status, setStatus] = useState("");
  const [asking, setAsking] = useState<ContainerAction>();
  const [starting, setStarting] = useState(false);
  const [error, setError] = useState("");
  const startFailure = useDeleteFailureText(t.vmStart);
  const failureTexts = {
    stop: useDeleteFailureText(t.vmStop),
    restart: useDeleteFailureText(t.vmRestart),
    delete: useDeleteFailureText(),
  };

  const all = containers.data ?? [];
  const query = search.trim().toLowerCase();
  const visible = all.filter(
    (c) =>
      (!status || c.status === status) && (!query || `${c.name} ${c.image} ${c.privateIp} ${c.floatingIp?.address ?? ""}`.toLowerCase().includes(query)),
  );
  const selection = useSelection(visible, (c) => c.id);
  const { picked } = selection;
  const targets = { stop: picked.filter(canStop), restart: picked.filter(canStop), delete: picked };
  const startable = picked.filter(canStart);
  const hint = (n: number) => (n > 0 ? String(n) : undefined);
  const ask = (action: ContainerAction) => {
    setError("");
    setAsking(action);
  };

  async function start() {
    setError("");
    setStarting(true);
    const results = await Promise.allSettled(startable.map((c) => api.startContainer(projectId, c.id)));
    setError(startFailure(results.flatMap((result, i) => (result.status === "rejected" ? [{ pick: startable[i], error: result.reason }] : []))));
    setStarting(false);
    refresh();
  }

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navContainers }]} />
      {!networking ? <NetworkingOffNotice /> : on === false && <Alert tone="warning">{t.ctrOff}</Alert>}
      {error && <Alert tone="error">{error}</Alert>}
      <ListCard
        title={t.navContainers}
        count={containers.isSuccess ? all.length : undefined}
        actions={
          <>
            <ActionMenu
              label={t.actions}
              disabled={picked.length === 0}
              loading={starting}
              items={[
                { label: t.vmStart, icon: Play, hint: hint(startable.length), disabled: startable.length === 0, onSelect: () => void start() },
                { label: t.vmStop, icon: Square, hint: hint(targets.stop.length), disabled: targets.stop.length === 0, onSelect: () => ask("stop") },
                {
                  label: t.vmRestart,
                  icon: RotateCw,
                  hint: hint(targets.restart.length),
                  disabled: targets.restart.length === 0,
                  onSelect: () => ask("restart"),
                },
                { label: actionText(t, "delete"), icon: Trash2, hint: hint(picked.length), danger: true, separatorBefore: true, onSelect: () => ask("delete") },
              ]}
            />
            <Button variant="primary" icon={Plus} disabled={!networking || !on} onClick={() => navigate(projectPath(projectId, "containers/new"))}>
              {t.ctrCreate}
            </Button>
          </>
        }
        filters={
          <>
            <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
              <Search size={16} className="muted" aria-hidden />
              <Input type="search" aria-label={t.ctrSearch} placeholder={t.ctrSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
            </div>
            <Select className="input select toolbar-filter" aria-label={t.ctrStatusFilter} value={status} onChange={(event) => setStatus(event.target.value)}>
              <option value="">{t.ctrAllStatuses}</option>
              {containerStatuses.map((item) => (
                <option key={item} value={item}>
                  {containerStatusText(t, item)}
                </option>
              ))}
            </Select>
          </>
        }
        selected={picked.length > 0 ? fill(t.selectedCount, { n: picked.length }) : undefined}
      >
        {on === undefined || containers.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : containers.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(containers.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Box} title={t.ctrEmpty} />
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
                  <th>{t.vmImage}</th>
                  <th>{t.ctrSize}</th>
                  <th>{t.detailSubnet}</th>
                  <th>{t.detailIp}</th>
                  <th>{t.navFloatingIps}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((c) => {
                  const why = containerWhy(t, c);
                  return (
                    <tr key={c.id} className={selection.isPicked(c) ? "is-selected" : undefined}>
                      <td className="col-check">
                        <input
                          type="checkbox"
                          // Another VPC can have a container of the same name.
                          aria-label={fill(t.vmSelect, { name: `${c.networkName} ${c.name}` })}
                          checked={selection.isPicked(c)}
                          onChange={() => selection.toggle(c)}
                        />
                      </td>
                      <td>
                        <Link to={projectPath(projectId, `containers/${c.id}`)}>{c.name}</Link>
                      </td>
                      <td>
                        <div className="cell-main">
                          <span>
                            <ContainerStatus status={c.status} />
                          </span>
                          {why && <span className="cell-sub">{why}</span>}
                        </div>
                      </td>
                      <td className="mono cell-wrap">{c.image}</td>
                      <td className="cell-nowrap">{sizeText(c)}</td>
                      <td>
                        <Link to={projectPath(projectId, `vpcs/${c.networkId}`)}>{c.networkName}</Link> / {c.subnetName}
                      </td>
                      <td className="mono">{c.privateIp}</td>
                      <td className="mono">{c.floatingIp?.address ?? "—"}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>
      {asking && (
        <ContainerActionDialog
          projectId={projectId}
          action={asking}
          containers={targets[asking]}
          onClose={() => setAsking(undefined)}
          onDone={(failures) => {
            setError(failureTexts[asking](failures));
            setAsking(undefined);
            selection.clear();
            refresh();
          }}
        />
      )}
    </>
  );
}
