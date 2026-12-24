import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Globe, Plus, Search, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api";
import type { FloatingIP } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useFloatingIPs, useFloatingIPsOn } from "../app/queries";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { Alert, Breadcrumbs, Button, Empty, Input, ListCard, Spinner, useSelection } from "../ui";
import { AttachDialog, FloatingIPStatus, useDetachFloatingIP } from "./floatingIPParts";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";

// FloatingIPs lists the project's floating IPs, allocates and releases them, and attaches them to VMs, containers and load
// balancers.
export function FloatingIPs() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const enabled = useFloatingIPsOn();
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText(t.fipRelease);
  const ips = useFloatingIPs(projectId);
  const { ask, detach } = useDetachFloatingIP(projectId);
  const [search, setSearch] = useState("");
  const [attaching, setAttaching] = useState<FloatingIP>();
  const [releasing, setReleasing] = useState(false);
  const [releaseError, setReleaseError] = useState("");
  const refresh = () => void queryClient.invalidateQueries({ queryKey: keys.floatingIps(projectId) });
  const allocate = useMutation({ mutationFn: () => api.allocateFloatingIp(projectId), onSuccess: refresh });

  const all = ips.data ?? [];
  const query = search.trim().toLowerCase();
  const visible = all.filter((ip) => !query || `${ip.address} ${ip.target?.name ?? ""}`.toLowerCase().includes(query));
  const selection = useSelection(visible, (ip) => ip.id);

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navFloatingIps }]} />
      {!enabled && <Alert tone="warning">{t.fipOff}</Alert>}
      {releaseError && <Alert tone="error">{releaseError}</Alert>}
      {allocate.isError && <Alert tone="error">{errorText(allocate.error)}</Alert>}
      {detach.isError && <Alert tone="error">{errorText(detach.error)}</Alert>}
      <ListCard
        title={t.navFloatingIps}
        count={ips.isSuccess ? all.length : undefined}
        description={t.fipSubtitle}
        actions={
          <>
            <Button
              icon={Trash2}
              disabled={selection.picked.length === 0}
              onClick={() => {
                setReleaseError("");
                setReleasing(true);
              }}
            >
              {t.fipRelease}
            </Button>
            <Button variant="primary" icon={Plus} disabled={!enabled} loading={allocate.isPending} onClick={() => allocate.mutate()}>
              {t.fipAllocate}
            </Button>
          </>
        }
        filters={
          <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
            <Search size={16} className="muted" aria-hidden />
            <Input type="search" aria-label={t.fipSearch} placeholder={t.fipSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
          </div>
        }
        selected={selection.picked.length > 0 ? fill(t.selectedCount, { n: selection.picked.length }) : undefined}
      >
        {ips.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : ips.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(ips.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Globe} title={t.fipEmpty} />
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
                  <th>{t.fipAddress}</th>
                  <th>{t.status}</th>
                  <th>{t.fipTarget}</th>
                  <th>{t.detailIp}</th>
                  <th>{t.navVPCs}</th>
                  <th>{t.created}</th>
                  <th className="col-actions">
                    <span className="muted">{t.actions}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {visible.map((ip) => (
                  <tr key={ip.id} className={selection.isPicked(ip) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: ip.address })}
                        checked={selection.isPicked(ip)}
                        onChange={() => selection.toggle(ip)}
                      />
                    </td>
                    <td className="mono">{ip.address}</td>
                    <td>
                      <FloatingIPStatus status={ip.status} />
                    </td>
                    <td>
                      {ip.target ? (
                        <Link
                          to={projectPath(
                            projectId,
                            ip.target.type === "load_balancer"
                              ? `load-balancers/${ip.target.id}`
                              : ip.target.type === "container"
                                ? `containers/${ip.target.id}`
                                : `vms/${ip.target.id}/network`,
                          )}
                        >
                          {ip.target.name}
                        </Link>
                      ) : (
                        "—"
                      )}
                    </td>
                    <td className="mono">{ip.target?.privateIp || "—"}</td>
                    <td>{ip.target ? <Link to={projectPath(projectId, `vpcs/${ip.target.networkId}`)}>{ip.target.networkName}</Link> : "—"}</td>
                    <td className="muted">{formatDateTime(ip.createdAt, language)}</td>
                    <td className="col-actions">
                      {ip.target ? (
                        <Button
                          size="sm"
                          loading={detach.isPending && detach.variables === ip.id}
                          disabled={detach.isPending}
                          onClick={() => ask(ip, ip.target?.name ?? "")}
                        >
                          {t.fipDetach}
                        </Button>
                      ) : (
                        <Button size="sm" disabled={!enabled} onClick={() => setAttaching(ip)}>
                          {t.fipAttach}
                        </Button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      {attaching && <AttachDialog projectId={projectId} ip={attaching} onClose={() => setAttaching(undefined)} />}
      {releasing && (
        <BulkDeleteDialog
          noun={t.nounFloatingIp}
          verb={t.fipRelease}
          message={t.fipReleaseMessage}
          picks={selection.picked.map((ip) => ({
            id: ip.id,
            name: ip.address,
            skip: ip.target ? fill(t.fipSkipAttached, { name: ip.target.name }) : undefined,
          }))}
          skipTitle={t.fipSkipTitle}
          skipBody={t.fipSkipBody}
          remove={(pick) => api.releaseFloatingIp(projectId, pick.id)}
          onClose={() => setReleasing(false)}
          onDone={(failures) => {
            setReleasing(false);
            setReleaseError(failureText(failures));
            selection.clear();
            refresh();
          }}
        />
      )}
    </>
  );
}
