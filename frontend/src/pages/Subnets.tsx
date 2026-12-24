import { useQueryClient } from "@tanstack/react-query";
import { Network, Plus, Search, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useAllSubnets, useContainers, useContainersOn, useNetworks, useVMs, useVPCNetworking } from "../app/queries";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { Alert, Badge, Breadcrumbs, Button, Empty, Input, ListCard, Select, Spinner, useSelection } from "../ui";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { NetworkingOffNotice } from "./networkingOff";
import { usedBy } from "./securityGroupParts";
import { NetworkStatus, SubnetAddDialog } from "./subnetParts";

// Subnets lists the subnets of every VPC of the project in one table, adds a subnet to a VPC the user picks
// and deletes the checked subnets, as the VPC detail page does.
export function Subnets() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const networks = useNetworks(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const vms = useVMs(projectId);
  const containersOn = useContainersOn();
  const containers = useContainers(projectId);
  const [search, setSearch] = useState("");
  const [vpc, setVpc] = useState("");
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText();

  const networkList = networks.data ?? [];
  const all = networkList.flatMap((network) => (subnets.byNetwork.get(network.id) ?? []).map((subnet) => ({ subnet, network })));
  const query = search.trim().toLowerCase();
  const visible = all.filter(
    ({ subnet }) => (!vpc || subnet.networkId === vpc) && (!query || `${subnet.name} ${subnet.cidr}`.toLowerCase().includes(query)),
  );
  const selection = useSelection(visible, ({ subnet }) => subnet.id);
  const vmCount = (subnetId: string) => (vms.data ?? []).filter((vm) => vm.subnetId === subnetId).length;
  const containerCount = (subnetId: string) => (containers.data ?? []).filter((c) => c.subnetId === subnetId).length;
  const loaded = networks.isSuccess && !subnets.loading && subnets.error === undefined;

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navSubnets }]} />
      {!networking && <NetworkingOffNotice />}
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.subnetListTitle}
        count={loaded ? all.length : undefined}
        description={t.subnetListSubtitle}
        actions={
          <>
            {/* Whether a subnet is in use is only known once the lists of VMs and containers are in. */}
            <Button
              icon={Trash2}
              disabled={selection.picked.length === 0 || !vms.isSuccess || (containersOn && !containers.isSuccess) || !loaded}
              onClick={() => {
                setDeleteError("");
                setDeleting(true);
              }}
            >
              {t.delete}
            </Button>
            {/* The dialog suggests a free range from the subnet lists, so wait for them. */}
            <Button
              variant="primary"
              icon={Plus}
              disabled={!networking || !loaded || networkList.length === 0}
              title={!networking ? t.networkingOffTitle : networks.isSuccess && networkList.length === 0 ? t.subnetNeedsVpc : undefined}
              onClick={() => setAdding(true)}
            >
              {t.subnetAdd}
            </Button>
          </>
        }
        filters={
          <>
            <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
              <Search size={16} className="muted" aria-hidden />
              <Input
                type="search"
                aria-label={t.subnetSearch}
                placeholder={t.subnetSearch}
                value={search}
                onChange={(event) => setSearch(event.target.value)}
              />
            </div>
            <Select className="input select toolbar-filter" aria-label={t.subnetVpcFilter} value={vpc} onChange={(event) => setVpc(event.target.value)}>
              <option value="">{t.subnetAllVpcs}</option>
              {networkList.map((network) => (
                <option key={network.id} value={network.id}>
                  {network.name}
                </option>
              ))}
            </Select>
          </>
        }
        selected={selection.picked.length > 0 ? fill(t.selectedCount, { n: selection.picked.length }) : undefined}
      >
        {networks.isLoading || subnets.loading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : networks.isError || subnets.error ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(networks.error ?? subnets.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Network} title={t.subnetEmpty}>
            {!networking ? null : networkList.length === 0 ? <Link to={projectPath(projectId, "vpcs/new")}>{t.subnetNeedsVpc}</Link> : t.subnetListEmptyHint}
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
                  <th>{t.navVPCs}</th>
                  <th>{t.subnetType}</th>
                  <th>CIDR</th>
                  <th>{t.subnetGateway}</th>
                  <th className="num">{t.vpcVms}</th>
                  {containersOn && <th className="num">{t.navContainers}</th>}
                  <th>{t.status}</th>
                  <th>{t.created}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((row) => {
                  const { subnet, network } = row;
                  return (
                    <tr key={subnet.id} className={selection.isPicked(row) ? "is-selected" : undefined}>
                      <td className="col-check">
                        <input
                          type="checkbox"
                          aria-label={fill(t.vmSelect, { name: subnet.name })}
                          checked={selection.isPicked(row)}
                          onChange={() => selection.toggle(row)}
                        />
                      </td>
                      <td>{subnet.name}</td>
                      <td>
                        <Link to={projectPath(projectId, `vpcs/${network.id}`)}>{network.name}</Link>
                      </td>
                      <td>
                        <Badge tone={subnet.type === "public" ? "info" : "neutral"}>
                          {subnet.type === "public" ? t.subnetPublic : t.subnetPrivate}
                        </Badge>
                      </td>
                      <td className="mono">{subnet.cidr}</td>
                      <td className="mono">{subnet.gateway}</td>
                      <td className="num">{vmCount(subnet.id)}</td>
                      {containersOn && <td className="num">{containerCount(subnet.id)}</td>}
                      <td>
                        <NetworkStatus status={subnet.status} message={subnet.statusMessage} />
                      </td>
                      <td className="muted">{formatDateTime(subnet.createdAt, language)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      {adding && networkList.length > 0 && (
        <SubnetAddDialog
          projectId={projectId}
          networks={networkList}
          // Start on the VPC the list is filtered to.
          initialNetworkId={networkList.some((network) => network.id === vpc) ? vpc : networkList[0].id}
          subnetsOf={(networkId) => subnets.byNetwork.get(networkId) ?? []}
          pickNetwork
          onClose={() => setAdding(false)}
        />
      )}

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounSubnet}
          message={t.subnetDeleteMessage}
          picks={selection.picked.map(({ subnet, network }) => {
            const [n, m] = [vmCount(subnet.id), containerCount(subnet.id)];
            return {
              id: subnet.id,
              name: subnet.name,
              detail: `${network.name} · ${subnet.cidr}`,
              skip: n + m > 0 ? fill(t.subnetSkipUsed, { what: usedBy(t, n, m) }) : undefined,
            };
          })}
          skipTitle={t.subnetSkipTitle}
          skipBody={t.subnetSkipBody}
          remove={(pick) => {
            // A subnet gone since the dialog opened has nothing left to delete.
            const row = all.find((item) => item.subnet.id === pick.id);
            return row ? api.deleteSubnet(projectId, row.subnet.networkId, row.subnet.id) : Promise.resolve();
          }}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            for (const network of networkList) {
              void queryClient.invalidateQueries({ queryKey: keys.subnets(projectId, network.id) });
            }
          }}
        />
      )}
    </>
  );
}
