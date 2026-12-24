import { useQueryClient } from "@tanstack/react-query";
import { Plus, Search, Split, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useLoadBalancers, useNetworks, useVPCNetworking } from "../app/queries";
import { fill } from "../format";
import { useI18n } from "../i18n";
import { Alert, Breadcrumbs, Button, Empty, Input, ListCard, Select, Spinner, useSelection } from "../ui";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { HealthCount, LoadBalancerStatus } from "./loadBalancerParts";
import { NetworkingOffNotice } from "./networkingOff";

// LoadBalancers lists the load balancers of the project's VPCs.
export function LoadBalancers() {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText();
  const loadBalancers = useLoadBalancers(projectId);
  const networks = useNetworks(projectId);
  const [search, setSearch] = useState("");
  const [vpc, setVpc] = useState("");
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const all = loadBalancers.data ?? [];
  const query = search.trim().toLowerCase();
  const visible = all.filter(
    (lb) =>
      (!vpc || lb.networkId === vpc) && (!query || `${lb.name} ${lb.privateIp} ${lb.floatingIp?.address ?? ""}`.toLowerCase().includes(query)),
  );
  const selection = useSelection(visible, (lb) => lb.id);

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navLoadBalancers }]} />
      {!networking && <NetworkingOffNotice />}
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.navLoadBalancers}
        count={loadBalancers.isSuccess ? all.length : undefined}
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
            <Button
              variant="primary"
              icon={Plus}
              disabled={!networking}
              title={networking ? undefined : t.networkingOffTitle}
              onClick={() => navigate(projectPath(projectId, "load-balancers/new"))}
            >
              {t.lbCreate}
            </Button>
          </>
        }
        filters={
          <>
            <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
              <Search size={16} className="muted" aria-hidden />
              <Input type="search" aria-label={t.lbSearch} placeholder={t.lbSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
            </div>
            <Select className="input select toolbar-filter" aria-label={t.subnetVpcFilter} value={vpc} onChange={(event) => setVpc(event.target.value)}>
              <option value="">{t.subnetAllVpcs}</option>
              {(networks.data ?? []).map((network) => (
                <option key={network.id} value={network.id}>
                  {network.name}
                </option>
              ))}
            </Select>
          </>
        }
        selected={selection.picked.length > 0 ? fill(t.selectedCount, { n: selection.picked.length }) : undefined}
      >
        {loadBalancers.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : loadBalancers.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(loadBalancers.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Split} title={t.lbEmpty} />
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
                  <th>{t.navVPCs}</th>
                  <th>{t.detailSubnet}</th>
                  <th>{t.detailIp}</th>
                  <th>{t.navFloatingIps}</th>
                  <th>{t.lbListeners}</th>
                  <th>{t.lbHealthyTargets}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((lb) => (
                  <tr key={lb.id} className={selection.isPicked(lb) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        // Another VPC can have a load balancer of the same name.
                        aria-label={fill(t.vmSelect, { name: `${lb.networkName} ${lb.name}` })}
                        checked={selection.isPicked(lb)}
                        onChange={() => selection.toggle(lb)}
                      />
                    </td>
                    <td>
                      <Link to={projectPath(projectId, `load-balancers/${lb.id}`)}>{lb.name}</Link>
                    </td>
                    <td>
                      <LoadBalancerStatus status={lb.status} />
                    </td>
                    <td>
                      <Link to={projectPath(projectId, `vpcs/${lb.networkId}`)}>{lb.networkName}</Link>
                    </td>
                    <td>{lb.subnetName}</td>
                    <td className="mono">{lb.privateIp}</td>
                    <td className="mono">{lb.floatingIp?.address ?? "—"}</td>
                    <td className="mono">{lb.listeners.map((listener) => listener.port).join(", ")}</td>
                    <td>
                      <HealthCount lb={lb} listeners={lb.listeners} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>
      {deleting && (
        <BulkDeleteDialog
          noun={t.nounLoadBalancer}
          message={t.lbDeleteMessage}
          picks={selection.picked.map((lb) => ({
            id: lb.id,
            name: lb.name,
            detail: lb.floatingIp ? fill(t.lbDeleteFip, { address: lb.floatingIp.address }) : lb.privateIp,
          }))}
          remove={(pick) => api.deleteLoadBalancer(projectId, pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId) });
            void queryClient.invalidateQueries({ queryKey: keys.floatingIps(projectId) });
          }}
        />
      )}
    </>
  );
}
