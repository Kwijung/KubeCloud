import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Network, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useContainers, useContainersOn, useNetworks, useSecurityGroups, useVMs, useVPCNetworking, whileSettingUp } from "../app/queries";
import { fill } from "../format";
import { statusTone, useI18n } from "../i18n";
import { Alert, Badge, Button, Card, Empty, PageHeader, Spinner, useConfirm, useSelection } from "../ui";
import { ContainerStatus } from "./containerParts";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { usedBy } from "./securityGroupParts";
import { NetworkStatus, SubnetAddDialog } from "./subnetParts";

export function VPCDetail() {
  const { t, statusText, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const networkId = useParams().networkId ?? "";
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const confirm = useConfirm();
  const networks = useNetworks(projectId);
  const groups = useSecurityGroups(projectId);
  const vms = useVMs(projectId);
  const containersOn = useContainersOn();
  const allContainers = useContainers(projectId);
  const subnets = useQuery({
    queryKey: keys.subnets(projectId, networkId),
    queryFn: () => api.subnets(projectId, networkId),
    refetchInterval: whileSettingUp,
  });
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  const selection = useSelection(subnets.data ?? [], (subnet) => subnet.id);
  const failureText = useDeleteFailureText();

  const deleteVPC = useMutation({
    mutationFn: () => api.deleteNetwork(projectId, networkId),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: keys.networks(projectId) });
      void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) });
      navigate(projectPath(projectId, "vpcs"));
    },
  });
  const network = networks.data?.find((item) => item.id === networkId);
  if (networks.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!network) {
    return (
      <>
        <PageHeader crumbs={[{ label: t.navVPCs, to: projectPath(projectId, "vpcs") }]} title={networkId} />
        <Alert tone="error">{networks.isError ? errorText(networks.error) : t.vpcNotFound}</Alert>
      </>
    );
  }

  const subnetList = subnets.data ?? [];
  const subnetById = new Map(subnetList.map((subnet) => [subnet.id, subnet]));
  const attached = (vms.data ?? []).filter((vm) => vm.subnetId && subnetById.has(vm.subnetId));
  const vmCount = (subnetId: string) => attached.filter((vm) => vm.subnetId === subnetId).length;
  const containers = (allContainers.data ?? []).filter((c) => c.networkId === networkId);
  const containerCount = (subnetId: string) => containers.filter((c) => c.subnetId === subnetId).length;
  const publicCount = subnetList.filter((subnet) => subnet.type === "public").length;

  async function removeVPC() {
    const names = (groups.data ?? []).filter((group) => group.networkId === networkId && !group.isDefault).map((group) => group.name);
    const ok = await confirm({
      title: t.vpcDelete,
      message: fill(t.vpcDeleteConfirm, { name: network!.name }) + (names.length > 0 ? ` ${fill(t.vpcDeleteConfirmGroups, { names: names.join(", ") })}` : ""),
      confirmLabel: t.delete,
      cancelLabel: t.cancel,
      danger: true,
    });
    if (ok) {
      deleteVPC.mutate();
    }
  }

  return (
    <>
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navVPCs, to: projectPath(projectId, "vpcs") },
          { label: network.name },
        ]}
        title={
          <span className="row">
            <Network size={22} aria-hidden /> {network.name}
          </span>
        }
        badge={
          <NetworkStatus status={network.status} message={network.statusMessage} />
        }
        subtitle={network.cidr ? `${network.cidr} · ${t.vpcIsolated}` : t.vpcLegacy}
        actions={
          <Button variant="danger" icon={Trash2} loading={deleteVPC.isPending} onClick={removeVPC}>
            {t.vpcDelete}
          </Button>
        }
      />
      {deleteVPC.isError && <Alert tone="error">{errorText(deleteVPC.error)}</Alert>}

      <div className="resource-strip">
        <div>
          <span className="muted small">{t.vpcSubnets}</span>
          <strong>{subnetList.length}</strong>
        </div>
        <div>
          <span className="muted small">{t.subnetPublic}</span>
          <strong>{publicCount}</strong>
        </div>
        <div>
          <span className="muted small">{t.vpcAttachedVms}</span>
          <strong>{attached.length}</strong>
        </div>
        {containersOn && (
          <div>
            <span className="muted small">{t.navContainers}</span>
            <strong>{containers.length}</strong>
          </div>
        )}
      </div>

      <Card
        title={t.subnetTitle}
        description={network.cidr ? fill(t.subnetWithin, { cidr: network.cidr }) : undefined}
        actions={
          <>
            {selection.picked.length > 0 && <span className="muted small">{fill(t.selectedCount, { n: selection.picked.length })}</span>}
            {/* Whether a subnet is in use is only known once the lists of VMs and containers are in. */}
            <Button
              icon={Trash2}
              disabled={selection.picked.length === 0 || !vms.isSuccess || (containersOn && !allContainers.isSuccess)}
              onClick={() => {
                setDeleteError("");
                setDeleting(true);
              }}
            >
              {t.delete}
            </Button>
            {/* The dialog suggests a free range from the subnet list, so wait for it. */}
            <Button
              variant="primary"
              icon={Plus}
              disabled={!networking || !subnets.isSuccess}
              title={networking ? undefined : t.networkingOffTitle}
              onClick={() => setCreating(true)}
            >
              {t.subnetAdd}
            </Button>
          </>
        }
        flush
      >
        {deleteError && (
          <div style={{ padding: "12px 16px 0" }}>
            <Alert tone="error">{deleteError}</Alert>
          </div>
        )}
        {subnets.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : subnetList.length === 0 ? (
          <Empty title={t.subnetEmpty} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th className="col-check">
                    <input type="checkbox" aria-label={t.vmSelectAll} checked={selection.allPicked} onChange={selection.toggleAll} />
                  </th>
                  <th>{t.subnetName}</th>
                  <th>{t.subnetType}</th>
                  <th>{t.status}</th>
                  <th>{t.vpcCidr}</th>
                  <th>{t.subnetGateway}</th>
                  <th>{t.subnetEgress}</th>
                  <th>{t.vpcVms}</th>
                  {containersOn && <th>{t.navContainers}</th>}
                </tr>
              </thead>
              <tbody>
                {subnetList.map((subnet) => (
                  <tr key={subnet.id} className={selection.isPicked(subnet) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: subnet.name })}
                        checked={selection.isPicked(subnet)}
                        onChange={() => selection.toggle(subnet)}
                      />
                    </td>
                    <td>
                      <strong>{subnet.name}</strong>
                    </td>
                    <td>
                      <Badge tone={subnet.type === "public" ? "info" : "neutral"}>
                        {subnet.type === "public" ? t.subnetPublic : t.subnetPrivate}
                      </Badge>
                    </td>
                    <td>
                      <NetworkStatus status={subnet.status} message={subnet.statusMessage} />
                    </td>
                    <td className="mono">{subnet.cidr}</td>
                    <td className="mono">{subnet.gateway}</td>
                    <td>{subnet.type === "public" ? t.subnetEgressPublic : t.subnetEgressPrivate}</td>
                    <td>{vmCount(subnet.id)}</td>
                    {containersOn && <td>{containerCount(subnet.id)}</td>}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {publicCount > 0 && (
          <div style={{ padding: 16 }}>
            <Alert tone="info">{t.subnetNatNote}</Alert>
          </div>
        )}
      </Card>

      <Card title={t.vpcAttachedVms} flush>
        {attached.length === 0 ? (
          <Empty title={t.vpcNoVms} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t.name}</th>
                  <th>{t.status}</th>
                  <th>{t.detailSubnet}</th>
                </tr>
              </thead>
              <tbody>
                {attached.map((vm) => (
                  <tr key={vm.id}>
                    <td>
                      <Link to={projectPath(projectId, `vms/${vm.id}`)}>{vm.name}</Link>
                    </td>
                    <td>
                      <Badge tone={statusTone(vm.status)} dot>
                        {statusText(vm.status)}
                      </Badge>
                    </td>
                    <td>{subnetById.get(vm.subnetId ?? "")?.name}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {containersOn && (
        <Card title={t.navContainers} flush>
          {containers.length === 0 ? (
            <Empty title={t.vpcNoContainers} />
          ) : (
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th>{t.name}</th>
                    <th>{t.status}</th>
                    <th>{t.detailSubnet}</th>
                  </tr>
                </thead>
                <tbody>
                  {containers.map((c) => (
                    <tr key={c.id}>
                      <td>
                        <Link to={projectPath(projectId, `containers/${c.id}`)}>{c.name}</Link>
                      </td>
                      <td>
                        <ContainerStatus status={c.status} />
                      </td>
                      <td>{c.subnetName}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      )}

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounSubnet}
          message={t.subnetDeleteMessage}
          picks={selection.picked.map((subnet) => {
            const [n, m] = [vmCount(subnet.id), containerCount(subnet.id)];
            return { id: subnet.id, name: subnet.name, detail: subnet.cidr, skip: n + m > 0 ? fill(t.subnetSkipUsed, { what: usedBy(t, n, m) }) : undefined };
          })}
          skipTitle={t.subnetSkipTitle}
          skipBody={t.subnetSkipBody}
          remove={(pick) => api.deleteSubnet(projectId, networkId, pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            void queryClient.invalidateQueries({ queryKey: keys.subnets(projectId, networkId) });
          }}
        />
      )}
      {creating && (
        <SubnetAddDialog
          projectId={projectId}
          networks={[network]}
          initialNetworkId={network.id}
          subnetsOf={() => subnetList}
          onClose={() => setCreating(false)}
        />
      )}
    </>
  );
}
