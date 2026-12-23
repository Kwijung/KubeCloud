import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Network, Plus, Search, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { api, type Subnet } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useAllSubnets, useNetworks, useVMs, useVPCNetworking } from "../app/queries";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { Alert, Badge, Button, Card, Empty, IconButton, Input, PageHeader, Select, Spinner, useConfirm } from "../ui";
import { NetworkingOffNotice } from "./networkingOff";
import { NetworkStatus, SubnetAddDialog } from "./subnetParts";

// Subnets lists the subnets of every VPC of the project in one table, adds a subnet to a VPC the user picks
// and deletes subnets, as the VPC detail page does.
export function Subnets() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const networks = useNetworks(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const vms = useVMs(projectId);
  const [search, setSearch] = useState("");
  const [vpc, setVpc] = useState("");
  const [adding, setAdding] = useState(false);
  const queryClient = useQueryClient();
  const confirm = useConfirm();
  const deleteSubnet = useMutation({
    mutationFn: (subnet: Subnet) => api.deleteSubnet(projectId, subnet.networkId, subnet.id),
    onSettled: (_data, _error, subnet) => queryClient.invalidateQueries({ queryKey: keys.subnets(projectId, subnet.networkId) }),
  });

  async function removeSubnet(subnet: Subnet) {
    const ok = await confirm({
      title: fill(t.subnetDelete, { name: subnet.name }),
      message: fill(t.subnetDeleteConfirm, { name: subnet.name }),
      confirmLabel: t.delete,
      cancelLabel: t.cancel,
      danger: true,
    });
    if (ok) {
      deleteSubnet.mutate(subnet);
    }
  }

  const networkList = networks.data ?? [];
  const all = networkList.flatMap((network) => (subnets.byNetwork.get(network.id) ?? []).map((subnet) => ({ subnet, network })));
  const query = search.trim().toLowerCase();
  const visible = all.filter(
    ({ subnet }) => (!vpc || subnet.networkId === vpc) && (!query || `${subnet.name} ${subnet.cidr}`.toLowerCase().includes(query)),
  );
  const vmCount = (subnetId: string) => (vms.data ?? []).filter((vm) => vm.subnetId === subnetId).length;

  return (
    <>
      <PageHeader
        crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navSubnets }]}
        title={t.subnetListTitle}
        subtitle={t.subnetListSubtitle}
        actions={
          // The dialog suggests a free range from the subnet lists, so wait for them.
          <Button
            variant="primary"
            icon={Plus}
            disabled={!networking || !networks.isSuccess || networkList.length === 0 || subnets.loading || subnets.error !== undefined}
            title={!networking ? t.networkingOffTitle : networks.isSuccess && networkList.length === 0 ? t.subnetNeedsVpc : undefined}
            onClick={() => setAdding(true)}
          >
            {t.subnetAdd}
          </Button>
        }
      />
      {!networking && <NetworkingOffNotice />}
      <Card flush>
        {deleteSubnet.isError && (
          <div style={{ padding: "12px 16px 0" }}>
            <Alert tone="error">{errorText(deleteSubnet.error)}</Alert>
          </div>
        )}
        <div className="toolbar">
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
          <span className="toolbar-spacer" />
          <span className="muted small">{fill(t.totalCount, { n: all.length })}</span>
        </div>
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
                  <th>{t.name}</th>
                  <th>{t.navVPCs}</th>
                  <th>{t.subnetType}</th>
                  <th>CIDR</th>
                  <th>{t.subnetGateway}</th>
                  <th>{t.vpcVms}</th>
                  <th>{t.status}</th>
                  <th>{t.created}</th>
                  <th className="col-actions">
                    <span className="muted">{t.actions}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {visible.map(({ subnet, network }) => (
                  <tr key={subnet.id}>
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
                    <td>{vmCount(subnet.id)}</td>
                    <td>
                      <NetworkStatus status={subnet.status} message={subnet.statusMessage} />
                    </td>
                    <td className="muted">{formatDateTime(subnet.createdAt, language)}</td>
                    <td className="col-actions">
                      <IconButton
                        variant="danger"
                        icon={Trash2}
                        label={fill(t.subnetDelete, { name: subnet.name })}
                        disabled={deleteSubnet.isPending}
                        onClick={() => removeSubnet(subnet)}
                      />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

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
    </>
  );
}
