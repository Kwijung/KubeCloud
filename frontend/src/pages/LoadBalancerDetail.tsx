import { useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import { Fragment, useEffect, useState } from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { api } from "../api";
import type { LoadBalancer, LoadBalancerTarget } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useAllSubnets, useContainers, useFloatingIPsOn, useLoadBalancer, useNetworks, useVMs } from "../app/queries";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Alert, Badge, Button, Card, DescriptionList, Empty, PageHeader, Select, Spinner, useSelection } from "../ui";
import type { Tone } from "../ui";
import { AttachedAddress, AttachToThisDialog, useDetachFloatingIP } from "./floatingIPParts";
import { BulkDeleteDialog, useDeleteFailureText } from "./listParts";
import type { DeletePick } from "./listParts";
import { algorithmText, currentLoadBalancer, HealthCount, listenerInput, LoadBalancerStatus, MAX_LISTENERS } from "./loadBalancerParts";

export function LoadBalancerDetail() {
  const id = useParams().loadBalancerId ?? "";
  return <LoadBalancerPage key={id} id={id} />;
}

function LoadBalancerPage({ id }: { id: string }) {
  const { t, language, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const floatingIpsOn = useFloatingIPsOn();
  const detail = useLoadBalancer(projectId, id);
  const networks = useNetworks(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const failureText = useDeleteFailureText();
  const { ask, detach } = useDetachFloatingIP(projectId);
  const [attaching, setAttaching] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");
  // Left by the create page when the load balancer was made but its floating IP was not attached.
  const location = useLocation();
  const attachError = (location.state as { attachError?: string } | null)?.attachError;
  const lb = currentLoadBalancer(detail);
  const attached = Boolean(lb?.floatingIp);
  useEffect(() => {
    // Settled once one is attached: the browser would keep the message, and show it again after a detach.
    if (attachError && attached) {
      navigate(location.pathname, { replace: true, state: null });
    }
  }, [attachError, attached, location.pathname, navigate]);

  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!lb) {
    return (
      <>
        <PageHeader crumbs={[{ label: t.navLoadBalancers, to: projectPath(projectId, "load-balancers") }]} title={t.navLoadBalancers} />
        <Alert tone="error">{detail.error ? errorText(detail.error) : t.lbNotFound}</Alert>
      </>
    );
  }
  const ip = lb.floatingIp;
  const subnetType = subnets.byId.get(lb.subnetId)?.type;
  const blockedReason = !floatingIpsOn ? t.fipOff : subnetType === "private" ? t.lbFipNeedsPublic : undefined;

  return (
    <>
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navLoadBalancers, to: projectPath(projectId, "load-balancers") },
          { label: lb.name },
        ]}
        title={lb.name}
        badge={<LoadBalancerStatus status={lb.status} />}
        actions={
          <Button
            icon={Trash2}
            onClick={() => {
              setDeleteError("");
              setDeleting(true);
            }}
          >
            {t.lbDelete}
          </Button>
        }
      />
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      {attachError && !ip && (
        <Alert tone="warning" title={t.lbFipFailed}>
          {attachError}
        </Alert>
      )}
      {detach.isError && <Alert tone="error">{errorText(detach.error)}</Alert>}
      <Card>
        <DescriptionList
          items={[
            {
              label: t.navFloatingIps,
              value: (
                <span className="row">
                  {ip ? <AttachedAddress projectId={projectId} ip={ip} /> : "—"}
                  {ip ? (
                    <Button size="sm" loading={detach.isPending} onClick={() => ask(ip, lb.name)}>
                      {t.fipDetach}
                    </Button>
                  ) : (
                    <Button
                      size="sm"
                      disabled={blockedReason !== undefined || lb.status === "Deleting"}
                      title={blockedReason}
                      onClick={() => setAttaching(true)}
                    >
                      {t.fipAttach}
                    </Button>
                  )}
                </span>
              ),
            },
            { label: t.detailIp, value: <span className="mono">{lb.privateIp}</span> },
            { label: t.navVPCs, value: <Link to={projectPath(projectId, `vpcs/${lb.networkId}`)}>{lb.networkName}</Link> },
            {
              label: t.detailSubnet,
              value: [lb.subnetName, subnetType && (subnetType === "public" ? t.subnetPublic : t.subnetPrivate)].filter(Boolean).join(" · "),
            },
            { label: t.created, value: formatDateTime(lb.createdAt, language) },
          ]}
        />
      </Card>
      <BlockedTargets projectId={projectId} lb={lb} />
      <Listeners projectId={projectId} lb={lb} />
      <Targets projectId={projectId} lb={lb} />
      {attaching && <AttachToThisDialog projectId={projectId} target={{ type: "load_balancer", id: lb.id }} onClose={() => setAttaching(false)} />}
      {deleting && (
        <BulkDeleteDialog
          noun={t.nounLoadBalancer}
          message={t.lbDeleteMessage}
          picks={[{ id: lb.id, name: lb.name, detail: ip ? fill(t.lbDeleteFip, { address: ip.address }) : lb.privateIp }]}
          remove={(pick) => api.deleteLoadBalancer(projectId, pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            void queryClient.invalidateQueries({ queryKey: keys.floatingIps(projectId) });
            if (failures.length > 0) {
              setDeleteError(failureText(failures));
              void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId) });
              return;
            }
            navigate(projectPath(projectId, "load-balancers"));
            // Only the list: this load balancer is gone.
            void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId), exact: true });
          }}
        />
      )}
    </>
  );
}

// BlockedTargets warns about targets whose security groups refuse the load balancer, one notice per target port,
// as each port needs its own rule.
function BlockedTargets({ projectId, lb }: { projectId: string; lb: LoadBalancer }) {
  const { t } = useI18n();
  const byPort = new Map<number, Map<string, LoadBalancerTarget>>();
  for (const listener of lb.listeners) {
    for (const target of listener.targets.filter((item) => item.blockedBySecurityGroup)) {
      byPort.set(listener.targetPort, (byPort.get(listener.targetPort) ?? new Map()).set(target.vmId || target.containerId, target));
    }
  }
  return (
    <>
      {[...byPort].map(([port, targets]) => (
        <Alert key={port} tone="warning" title={fill(t.lbBlockedTitle, { names: [...targets.values()].map(targetName).join(", ") })}>
          {fill(t.lbBlockedBody, { source: `${lb.privateIp}/32`, port })}{" "}
          {[...targets].map(([id, target], index) => (
            <Fragment key={id}>
              {index > 0 && ", "}
              <Link to={projectPath(projectId, target.vmId ? `vms/${id}/network` : `containers/${id}`)}>{fill(t.lbVmGroups, { name: targetName(target) })}</Link>
            </Fragment>
          ))}
        </Alert>
      ))}
    </>
  );
}

function Listeners({ projectId, lb }: { projectId: string; lb: LoadBalancer }) {
  const { t } = useI18n();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const failureText = useDeleteFailureText();
  const [deleting, setDeleting] = useState<{ picks: DeletePick[]; remove: () => Promise<unknown> }>();
  const [deleteError, setDeleteError] = useState("");
  const selection = useSelection(lb.listeners, (listener) => String(listener.port));
  const locked = lb.status === "Deleting";
  const path = (port: number | "new") => projectPath(projectId, `load-balancers/${lb.id}/listeners/${port}`);

  function openDelete() {
    const ports = new Set(selection.picked.map((listener) => listener.port));
    // The picks go in one request, as the API replaces the whole list; every pick shares its outcome.
    let request: Promise<unknown> | undefined;
    const removeAll = async () => {
      const current = (await api.loadBalancer(projectId, lb.id)).listeners;
      return api.replaceListeners(projectId, lb.id, current.filter((listener) => !ports.has(listener.port)).map(listenerInput));
    };
    setDeleteError("");
    setDeleting({
      picks: selection.picked.map((listener) => ({
        id: String(listener.port),
        name: `TCP ${listener.port}`,
        detail: algorithmText(t, listener.algorithm),
      })),
      remove: () => (request ??= removeAll()),
    });
  }

  return (
    <>
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <Card
        title={`${t.lbListeners} (${lb.listeners.length})`}
        actions={
          <>
            {selection.picked.length > 0 && <span className="muted small">{fill(t.selectedCount, { n: selection.picked.length })}</span>}
            <Button
              icon={Trash2}
              disabled={selection.picked.length === 0 || selection.allPicked || locked}
              title={selection.allPicked ? t.lbListenerLast : undefined}
              onClick={openDelete}
            >
              {t.delete}
            </Button>
            <Button variant="primary" icon={Plus} disabled={locked || lb.listeners.length >= MAX_LISTENERS} onClick={() => navigate(path("new"))}>
              {t.lbListenerAdd}
            </Button>
          </>
        }
        flush
      >
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th className="col-check">
                  <input type="checkbox" aria-label={t.vmSelectAll} checked={selection.allPicked} onChange={selection.toggleAll} />
                </th>
                <th>{t.lbPort}</th>
                <th>{t.lbTargetPort}</th>
                <th>{t.lbAlgorithm}</th>
                <th>{t.lbAllowed}</th>
                <th>{t.lbHealthyTargets}</th>
                <th className="col-actions">
                  <span className="muted">{t.actions}</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {lb.listeners.map((listener) => {
                const name = fill(t.lbListener, { n: listener.port });
                return (
                  <tr key={listener.port} className={selection.isPicked(listener) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name })}
                        checked={selection.isPicked(listener)}
                        onChange={() => selection.toggle(listener)}
                      />
                    </td>
                    <td>
                      <strong>TCP {listener.port}</strong>
                    </td>
                    <td className="mono">{listener.targetPort}</td>
                    <td>{algorithmText(t, listener.algorithm)}</td>
                    <td className="mono">{listener.allowedCidrs.join(", ")}</td>
                    <td>
                      <HealthCount lb={lb} listeners={[listener]} />
                    </td>
                    <td className="col-actions">
                      <Button size="sm" aria-label={`${name} ${t.lbEdit}`} disabled={locked} onClick={() => navigate(path(listener.port))}>
                        {t.lbEdit}
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </Card>
      {deleting && (
        <BulkDeleteDialog
          noun={t.nounListener}
          message={t.lbListenerDeleteMessage}
          picks={deleting.picks}
          remove={deleting.remove}
          onClose={() => setDeleting(undefined)}
          onDone={(failures) => {
            setDeleting(undefined);
            setDeleteError(failureText(failures));
            selection.clear();
            void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId) });
          }}
        />
      )}
    </>
  );
}

const targetTone: Record<string, Tone> = { healthy: "success", unhealthy: "error" };

const targetName = (target: LoadBalancerTarget) => target.vmName || target.containerName;

function targetReason(t: Messages, target: LoadBalancerTarget, status: string | undefined) {
  // A container that is starting or stopping has no server yet, or not any more.
  if (target.containerId && status !== undefined && status !== "Running") {
    return t.lbContainerOff;
  }
  // Not told from an empty address: a VM that runs has none either while it cannot be read.
  if (target.vmId && status === "Stopped") {
    return t.lbVmOff;
  }
  return target.blockedBySecurityGroup ? t.lbBlocked : "—";
}

function Targets({ projectId, lb }: { projectId: string; lb: LoadBalancer }) {
  const { t } = useI18n();
  const vms = useVMs(projectId);
  const containers = useContainers(projectId);
  const statusOf = ({ vmId, containerId }: LoadBalancerTarget) =>
    vmId ? vms.data?.find((vm) => vm.id === vmId)?.status : containers.data?.find((c) => c.id === containerId)?.status;
  const [picked, setPort] = useState("");
  const route = (listener: { port: number; targetPort: number }) => `${listener.port} → ${listener.targetPort}`;
  // The listener filtered by can be deleted meanwhile.
  const port = lb.listeners.some((listener) => String(listener.port) === picked) ? picked : "";
  const rows = lb.listeners
    .filter((listener) => port === "" || String(listener.port) === port)
    .flatMap((listener) => listener.targets.map((target) => ({ listener, target })));
  return (
    <Card
      title={`${t.lbTargets} (${rows.length})`}
      actions={
        <Select className="input select toolbar-filter" aria-label={t.lbListeners} value={port} onChange={(event) => setPort(event.target.value)}>
          <option value="">{t.lbAllListeners}</option>
          {lb.listeners.map((listener) => (
            <option key={listener.port} value={listener.port}>
              {route(listener)}
            </option>
          ))}
        </Select>
      }
      flush
    >
      {rows.length === 0 ? (
        <Empty title={t.lbNoTargets} />
      ) : (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t.name}</th>
                <th>{t.kind}</th>
                <th>{t.detailIp}</th>
                <th>{t.lbListeners}</th>
                <th>{t.status}</th>
                <th>{t.lbReason}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map(({ listener, target }) => (
                <tr key={`${listener.port}/${target.vmId || target.containerId}`}>
                  <td>
                    <Link to={projectPath(projectId, target.vmId ? `vms/${target.vmId}` : `containers/${target.containerId}`)}>{targetName(target)}</Link>
                  </td>
                  <td>{target.vmId ? t.vpcVms : t.navContainers}</td>
                  <td className="mono">{target.privateIp || "—"}</td>
                  <td className="mono">{route(listener)}</td>
                  <td>
                    <Badge tone={targetTone[target.status] ?? "neutral"} dot>
                      {{ healthy: t.lbHealthy, unhealthy: t.lbUnhealthy }[target.status] ?? t.lbUnchecked}
                    </Badge>
                  </td>
                  <td className="muted">{targetReason(t, target, statusOf(target))}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}
