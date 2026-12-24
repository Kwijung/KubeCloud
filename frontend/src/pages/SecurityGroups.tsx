import { useQueryClient } from "@tanstack/react-query";
import { Plus, Search, Shield, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { api } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useContainersOn, useNetworks, useSecurityGroups, useVPCNetworking } from "../app/queries";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { Alert, Badge, Breadcrumbs, Button, Empty, Input, ListCard, Select, Spinner, useSelection } from "../ui";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { NetworkingOffNotice } from "./networkingOff";
import { SecurityGroupCreateDialog, usedBy } from "./securityGroupParts";

// SecurityGroups lists the security groups of every VPC of the project.
export function SecurityGroups() {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const containersOn = useContainersOn();
  const networking = useVPCNetworking();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText();
  const networks = useNetworks(projectId);
  const groups = useSecurityGroups(projectId);
  const [search, setSearch] = useState("");
  const [vpc, setVpc] = useState("");
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  const all = groups.data ?? [];
  const networkList = networks.data ?? [];
  const query = search.trim().toLowerCase();
  const visible = all.filter(
    (group) => (!vpc || group.networkId === vpc) && (!query || `${group.name} ${group.description}`.toLowerCase().includes(query)),
  );
  // A default group goes with its VPC, so it is never picked.
  const selection = useSelection(
    visible.filter((group) => !group.isDefault),
    (group) => group.id,
  );

  return (
    <>
      <Breadcrumbs crumbs={[{ label: projectName, to: projectPath(projectId) }, { label: t.navSecurityGroups }]} />
      {!networking && <NetworkingOffNotice />}
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.navSecurityGroups}
        count={groups.isSuccess ? all.length : undefined}
        description={t.sgSubtitle}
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
              disabled={!networking || networkList.length === 0}
              title={!networking ? t.networkingOffTitle : networks.isSuccess && networkList.length === 0 ? t.subnetNeedsVpc : undefined}
              onClick={() => setAdding(true)}
            >
              {t.sgCreate}
            </Button>
          </>
        }
        filters={
          <>
            <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
              <Search size={16} className="muted" aria-hidden />
              <Input type="search" aria-label={t.sgSearch} placeholder={t.sgSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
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
        {groups.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : groups.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(groups.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={Shield} title={t.sgEmpty}>
            {networking && networks.isSuccess && networkList.length === 0 && <Link to={projectPath(projectId, "vpcs/new")}>{t.subnetNeedsVpc}</Link>}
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
                  <th className="num">{t.sgInboundRules}</th>
                  <th className="num">{t.sgOutboundRules}</th>
                  <th className="num">{t.vpcVms}</th>
                  {containersOn && <th className="num">{t.navContainers}</th>}
                  <th>{t.created}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((group) => (
                  <tr key={group.id} className={selection.isPicked(group) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: `${group.networkName} ${group.name}` })}
                        title={group.isDefault ? t.sgDefaultLocked : undefined}
                        disabled={group.isDefault}
                        checked={selection.isPicked(group)}
                        onChange={() => selection.toggle(group)}
                      />
                    </td>
                    <td>
                      <div className="cell-main">
                        <span className="row">
                          <Link to={projectPath(projectId, `security-groups/${group.id}`)}>{group.name}</Link>
                          {group.isDefault && <Badge>{t.sgDefault}</Badge>}
                        </span>
                        {group.description && <span className="cell-sub">{group.description}</span>}
                      </div>
                    </td>
                    <td>
                      <Link to={projectPath(projectId, `vpcs/${group.networkId}`)}>{group.networkName}</Link>
                    </td>
                    <td className="num">{group.inboundRuleCount}</td>
                    <td className="num">{group.outboundRuleCount}</td>
                    <td className="num">{group.vmCount}</td>
                    {containersOn && <td className="num">{group.containerCount}</td>}
                    <td className="muted">{formatDateTime(group.createdAt, language)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      {adding && networkList.length > 0 && (
        <SecurityGroupCreateDialog
          projectId={projectId}
          networks={networkList}
          initialNetworkId={networkList.some((network) => network.id === vpc) ? vpc : networkList[0].id}
          onCreated={(group) => navigate(projectPath(projectId, `security-groups/${group.id}`))}
          onClose={() => setAdding(false)}
        />
      )}

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounSecurityGroup}
          message={t.sgDeleteMessage}
          picks={selection.picked.map((group) => ({
            id: group.id,
            name: group.name,
            detail: `VPC ${group.networkName}`,
            skip: group.vmCount + group.containerCount > 0 ? fill(t.sgSkipUsed, { what: usedBy(t, group.vmCount, group.containerCount) }) : undefined,
          }))}
          skipTitle={t.sgSkipTitle}
          skipBody={t.sgSkipBody}
          remove={(pick) => api.deleteSecurityGroup(projectId, pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) });
          }}
        />
      )}
    </>
  );
}
