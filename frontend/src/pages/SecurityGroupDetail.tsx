import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { api } from "../api";
import type { RuleDirection, SecurityGroupDetail as Group, SecurityGroupVM } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, LIST_REFRESH_MS, useContainersOn, useVPCNetworking } from "../app/queries";
import { fill } from "../format";
import { useI18n } from "../i18n";
import { Alert, Badge, Button, Card, Empty, PageHeader, Spinner, Tabs, useConfirm, useSelection } from "../ui";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import { protocolText, rulePeer, rulePort, ruleService, usedBy } from "./securityGroupParts";

// SecurityGroupDetail starts afresh for each group: a rule links to another group's page.
export function SecurityGroupDetail() {
  const groupId = useParams().groupId ?? "";
  return <GroupPage key={groupId} groupId={groupId} />;
}

function GroupPage({ groupId }: { groupId: string }) {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const confirm = useConfirm();
  const containersOn = useContainersOn();
  const [tab, setTab] = useState<RuleDirection | "vms" | "containers">(useSearchParams()[0].get("tab") === "outbound" ? "outbound" : "inbound");
  const detail = useQuery({
    queryKey: keys.securityGroup(projectId, groupId),
    queryFn: () => api.securityGroup(projectId, groupId),
    refetchInterval: LIST_REFRESH_MS,
  });
  const remove = useMutation({
    mutationFn: () => api.deleteSecurityGroup(projectId, groupId),
    onSuccess: () => {
      navigate(projectPath(projectId, "security-groups"));
      void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId), exact: true });
    },
  });

  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!detail.data) {
    return (
      <>
        <PageHeader crumbs={[{ label: t.navSecurityGroups, to: projectPath(projectId, "security-groups") }]} title={groupId} />
        <Alert tone="error">{detail.error ? errorText(detail.error) : t.sgNotFound}</Alert>
      </>
    );
  }
  const group = detail.data;
  const vms = group.vms ?? [];
  const containers = group.containers ?? [];
  const inUse = vms.length + containers.length > 0;
  const users = usedBy(t, vms.length, containers.length);
  const count = (direction: RuleDirection) => group.rules.filter((rule) => rule.direction === direction).length;

  async function removeGroup() {
    const ok = await confirm({
      title: t.sgDelete,
      message: t.sgDeleteMessage,
      confirmLabel: t.delete,
      cancelLabel: t.cancel,
      danger: true,
    });
    if (ok) {
      remove.mutate();
    }
  }

  return (
    <>
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navSecurityGroups, to: projectPath(projectId, "security-groups") },
          { label: group.name },
        ]}
        title={group.name}
        badge={group.isDefault ? <Badge>{t.sgDefault}</Badge> : undefined}
        subtitle={
          <>
            {group.description && `${group.description} · `}VPC <Link to={projectPath(projectId, `vpcs/${group.networkId}`)}>{group.networkName}</Link> ·{" "}
            {fill(t.sgUsedBy, { what: users })}
          </>
        }
        actions={
          <Button
            icon={Trash2}
            disabled={group.isDefault || inUse}
            title={group.isDefault ? t.sgDefaultLocked : inUse ? fill(t.sgInUse, { what: users }) : undefined}
            loading={remove.isPending}
            onClick={removeGroup}
          >
            {t.sgDelete}
          </Button>
        }
      />
      {remove.isError && <Alert tone="error">{errorText(remove.error)}</Alert>}
      <Tabs
        label={group.name}
        value={tab}
        onChange={setTab}
        tabs={[
          { value: "inbound", label: `${t.sgInbound} (${count("inbound")})` },
          { value: "outbound", label: `${t.sgOutbound} (${count("outbound")})` },
          { value: "vms", label: `${t.vpcVms} (${vms.length})` },
          ...(containersOn || containers.length > 0 ? [{ value: "containers" as const, label: `${t.navContainers} (${containers.length})` }] : []),
        ]}
      />
      {tab === "inbound" || tab === "outbound" ? (
        // The key drops the checked rows when the direction changes.
        <Rules key={tab} projectId={projectId} group={group} direction={tab} />
      ) : (
        <Users projectId={projectId} containers={tab === "containers"} users={tab === "containers" ? containers : vms} />
      )}
    </>
  );
}

// Users lists the VMs or the containers that use the group.
function Users({ projectId, containers, users }: { projectId: string; containers: boolean; users: SecurityGroupVM[] }) {
  const { t } = useI18n();
  return (
    <Card title={containers ? t.navContainers : t.vpcVms} flush>
      {users.length === 0 ? (
        <Empty title={containers ? t.sgNoContainers : t.sgNoVms} />
      ) : (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t.name}</th>
                <th>{t.detailSubnet}</th>
                <th>{t.detailIp}</th>
                <th>{t.navSecurityGroups}</th>
              </tr>
            </thead>
            <tbody>
              {users.map((user) => (
                <tr key={user.id}>
                  <td>
                    <Link to={projectPath(projectId, containers ? `containers/${user.id}` : `vms/${user.id}/network`)}>{user.name}</Link>
                  </td>
                  <td>{user.subnetName}</td>
                  <td className="mono">{user.privateIp || "—"}</td>
                  <td>{user.securityGroups.map((item) => item.name).join(", ")}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

function Rules({ projectId, group, direction }: { projectId: string; group: Group; direction: RuleDirection }) {
  const { t } = useI18n();
  const networking = useVPCNetworking();
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText();
  const navigate = useNavigate();
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  const rules = group.rules.filter((rule) => rule.direction === direction);
  const selection = useSelection(rules, (rule) => rule.id);
  const inbound = direction === "inbound";

  return (
    <>
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <Card
        title={inbound ? t.sgInboundRules : t.sgOutboundRules}
        actions={
          <>
            {selection.picked.length > 0 && <span className="muted small">{fill(t.selectedCount, { n: selection.picked.length })}</span>}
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
              onClick={() => navigate(projectPath(projectId, `security-groups/${group.id}/rules/new?direction=${direction}`))}
            >
              {t.sgRuleAdd}
            </Button>
          </>
        }
        flush
      >
        {rules.length === 0 ? (
          <Empty title={inbound ? t.sgNoInbound : t.sgNoOutbound} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th className="col-check">
                    <input type="checkbox" aria-label={t.vmSelectAll} checked={selection.allPicked} onChange={selection.toggleAll} />
                  </th>
                  <th>{t.sgService}</th>
                  <th>{t.sgProtocol}</th>
                  <th>{t.sgPort}</th>
                  <th>{inbound ? t.sgSource : t.sgDestination}</th>
                  <th>{t.sgDescription}</th>
                </tr>
              </thead>
              <tbody>
                {rules.map((rule) => {
                  const service = ruleService(t, rule);
                  const port = rulePort(rule) || t.all;
                  return (
                    <tr key={rule.id} className={selection.isPicked(rule) ? "is-selected" : undefined}>
                      <td className="col-check">
                        <input
                          type="checkbox"
                          aria-label={fill(t.vmSelect, { name: `${service} ${port} ${rulePeer(t, rule)}` })}
                          checked={selection.isPicked(rule)}
                          onChange={() => selection.toggle(rule)}
                        />
                      </td>
                      <td>
                        <strong>{service}</strong>
                      </td>
                      <td>{protocolText(t, rule.protocol)}</td>
                      <td className="mono">{port}</td>
                      <td>
                        {rule.remoteGroupId ? (
                          <Link to={projectPath(projectId, `security-groups/${rule.remoteGroupId}`)}>{rulePeer(t, rule)}</Link>
                        ) : (
                          <span className="mono">{rule.remoteCidr}</span>
                        )}
                      </td>
                      <td className="muted">{rule.description}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {deleting && (
        <BulkDeleteDialog
          noun={t.nounRule}
          message={t.sgRuleDeleteMessage}
          picks={selection.picked.map((rule) => ({
            id: rule.id,
            name: [ruleService(t, rule), rulePort(rule)].filter(Boolean).join(" · "),
            detail: rulePeer(t, rule),
          }))}
          remove={(pick) => api.deleteSecurityGroupRule(projectId, group.id, pick.id)}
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
