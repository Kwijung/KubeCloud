import { useQueryClient } from "@tanstack/react-query";
import { Network, Plus, Search, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useAllSubnets, useContainers, useContainersOn, useNetworks, useSecurityGroups, useVMs, useVPCNetworking } from "../app/queries";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { NetworkingOffNotice } from "./networkingOff";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { NetworkStatus } from "./subnetParts";
import { Alert, Breadcrumbs, Button, Empty, Input, ListCard, Spinner, useSelection } from "../ui";

export function VPCList() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText();
  const networks = useNetworks(projectId);
  const groups = useSecurityGroups(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const vms = useVMs(projectId);
  const containersOn = useContainersOn();
  const containers = useContainers(projectId);
  const [search, setSearch] = useState("");
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const query = search.trim().toLowerCase();
  const all = networks.data ?? [];
  const visible = all.filter((network) => !query || `${network.name} ${network.cidr}`.toLowerCase().includes(query));
  const selection = useSelection(visible, (network) => network.id);
  const vmCount = (networkId: string) =>
    (vms.data ?? []).filter((vm) => vm.subnetId && subnets.byId.get(vm.subnetId)?.networkId === networkId).length;

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navVPCs }]} />
      {!networking && <NetworkingOffNotice />}
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.vpcTitle}
        count={networks.isSuccess ? all.length : undefined}
        description={t.vpcSubtitle}
        actions={
          <>
            {/* Whether a VPC still has subnets is only known once every subnet list is in. */}
            <Button
              icon={Trash2}
              disabled={selection.picked.length === 0 || subnets.loading || subnets.error !== undefined}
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
              onClick={() => navigate(projectPath(projectId, "vpcs/new"))}
            >
              {t.vpcCreate}
            </Button>
          </>
        }
        filters={
          <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
            <Search size={16} className="muted" aria-hidden />
            <Input type="search" aria-label={t.vpcSearch} placeholder={t.vpcSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
          </div>
        }
        selected={selection.picked.length > 0 ? fill(t.selectedCount, { n: selection.picked.length }) : undefined}
      >
        {networks.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : networks.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(networks.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Network} title={t.vpcEmpty}>
            {networking ? t.vpcEmptyHint : null}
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
                  <th>{t.vpcCidr}</th>
                  <th className="num">{t.vpcSubnets}</th>
                  <th className="num">{t.vpcVms}</th>
                  {containersOn && <th className="num">{t.navContainers}</th>}
                  <th>{t.created}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((network) => (
                  <tr key={network.id} className={selection.isPicked(network) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: network.name })}
                        checked={selection.isPicked(network)}
                        onChange={() => selection.toggle(network)}
                      />
                    </td>
                    <td>
                      <Link to={projectPath(projectId, `vpcs/${network.id}`)}>{network.name}</Link>
                    </td>
                    <td>
                      <NetworkStatus status={network.status} message={network.statusMessage} />
                    </td>
                    <td className="mono">{network.cidr || "—"}</td>
                    <td className="num">{subnets.byNetwork.get(network.id)?.length ?? "–"}</td>
                    <td className="num">{vmCount(network.id)}</td>
                    {containersOn && <td className="num">{(containers.data ?? []).filter((c) => c.networkId === network.id).length}</td>}
                    <td className="muted">{formatDateTime(network.createdAt, language)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounVpc}
          message={t.vpcDeleteMessage}
          picks={selection.picked.map((network) => {
            const left = subnets.byNetwork.get(network.id)?.length ?? 0;
            const names = (groups.data ?? []).filter((group) => group.networkId === network.id && !group.isDefault).map((group) => group.name);
            return {
              id: network.id,
              name: network.name,
              detail: [network.cidr, left === 0 && names.length > 0 && fill(t.vpcDeleteGroups, { names: names.join(", ") })].filter(Boolean).join(" · "),
              skip: left > 0 ? fill(t.vpcSkipSubnets, { n: left }) : undefined,
            };
          })}
          skipTitle={t.vpcSkipTitle}
          skipBody={t.vpcSkipBody}
          remove={(pick) => api.deleteNetwork(projectId, pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            void queryClient.invalidateQueries({ queryKey: keys.networks(projectId) });
            void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) });
          }}
        />
      )}
    </>
  );
}
