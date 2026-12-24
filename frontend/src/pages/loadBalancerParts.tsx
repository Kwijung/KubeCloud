import type { ReactNode } from "react";
import { ApiError } from "../api";
import type { BalancingAlgorithm, LoadBalancer, LoadBalancerListener, LoadBalancerListenerInput, LoadBalancerTarget, Subnet } from "../api";
import { useAllSubnets, useContainers, useContainersOn, useNetworks, useVMs } from "../app/queries";
import { formatCidr, parseCidr } from "../cidr";
import { fill } from "../format";
import { statusTone, useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Badge, Field, Input, Select, Spinner } from "../ui";
import { ContainerStatus } from "./containerParts";

// What the API takes.
export const MAX_LISTENERS = 10;
const MAX_TARGETS = 50;
const MAX_CIDRS = 20;

const algorithms = ["round_robin", "least_connections", "source_ip"] as const;

export function algorithmText(t: Messages, algorithm: BalancingAlgorithm) {
  return { round_robin: t.lbRoundRobin, least_connections: t.lbLeastConnections, source_ip: t.lbSourceIp }[algorithm] ?? algorithm;
}

export function LoadBalancerStatus({ status }: { status: string }) {
  const { t, statusText } = useI18n();
  const text = { Provisioning: t.lbStatusProvisioning, Ready: t.lbStatusReady, Deleting: t.lbStatusDeleting }[status];
  return (
    <Badge tone={status === "Deleting" ? "info" : statusTone(status)} dot>
      {text ?? statusText(status)}
    </Badge>
  );
}

// HealthCount says how many targets answer, in red when some do not.
export function HealthCount({ lb, listeners }: { lb: LoadBalancer; listeners: LoadBalancerListener[] }) {
  const { t } = useI18n();
  const targets = listeners.flatMap((listener) => listener.targets);
  const healthy = targets.filter((target) => target.status === "healthy").length;
  if (targets.length === 0) {
    return <>{t.lbNoTargets}</>;
  }
  if (lb.status !== "Ready" || targets.every((target) => target.status === "unknown")) {
    return <>{t.lbUnchecked}</>;
  }
  return (
    <span className={healthy < targets.length ? "health-count is-short" : "health-count"}>
      {healthy} / {targets.length}
    </span>
  );
}

// currentLoadBalancer is the loaded load balancer, or undefined once it is deleted: the query keeps its last data.
export function currentLoadBalancer({ data, error }: { data?: LoadBalancer; error: unknown }) {
  return error instanceof ApiError && error.status === 404 ? undefined : data;
}

// ListenerDraft is a listener as it is being typed.
export type ListenerDraft = {
  key: number;
  port: string;
  targetPort: string;
  algorithm: BalancingAlgorithm;
  cidrs: string;
  vmIds: string[];
  containerIds: string[];
};

// A VM or container that can be a target.
export type TargetChoice = {
  id: string;
  container: boolean;
  name: string;
  subnetId?: string;
  privateIp?: string;
  status: string; // empty when it is not in the list
};

export function emptyListener(key: number): ListenerDraft {
  return { key, port: "", targetPort: "", algorithm: "round_robin", cidrs: "0.0.0.0/0", vmIds: [], containerIds: [] };
}

export function listenerDraft(listener: LoadBalancerListener): ListenerDraft {
  return {
    key: listener.port,
    port: String(listener.port),
    targetPort: String(listener.targetPort),
    algorithm: listener.algorithm,
    cidrs: listener.allowedCidrs.join(", "),
    ...targetIds(listener.targets),
  };
}

function targetIds(targets: LoadBalancerTarget[]) {
  return {
    vmIds: targets.filter((target) => target.vmId).map((target) => target.vmId),
    containerIds: targets.filter((target) => target.containerId).map((target) => target.containerId),
  };
}

// sameListener says whether two listeners have the same settings and targets.
export function sameListener(a: LoadBalancerListener, b: LoadBalancerListener) {
  const form = (listener: LoadBalancerListener) => {
    const { vmIds, containerIds, ...rest } = listenerInput(listener);
    return JSON.stringify([rest.port, rest.targetPort, rest.algorithm, [...rest.allowedCidrs].sort(), [...vmIds].sort(), [...containerIds].sort()]);
  };
  return form(a) === form(b);
}

export function listenerInput({ targets, ...listener }: LoadBalancerListener): LoadBalancerListenerInput {
  return { ...listener, ...targetIds(targets) };
}

function readPort(text: string) {
  const port = /^\d{1,5}$/.test(text.trim()) ? Number(text) : 0;
  return port >= 1 && port <= 65535 ? port : undefined;
}

// readCidrs reads "10.0.0.0/8, 203.0.113.7", or undefined when one of them is not an address.
function readCidrs(text: string) {
  const ranges = text
    .split(",")
    .map((part) => part.trim())
    .filter(Boolean)
    .map((part) => parseCidr(part.includes("/") ? part : `${part}/32`));
  if (ranges.length === 0 || ranges.includes(undefined)) {
    return undefined;
  }
  return [...new Set(ranges.map((range) => (range ? formatCidr(range.start, range.bits) : "")))];
}

// checkListener reads a draft. input is undefined while something is missing or wrong; the messages say what is
// wrong, not what is still missing.
export function checkListener(draft: ListenerDraft, takenPorts: (number | undefined)[], t: Messages) {
  const port = readPort(draft.port);
  const targetPort = readPort(draft.targetPort);
  const allowedCidrs = readCidrs(draft.cidrs);
  const { vmIds, containerIds } = draft;
  const errors = {
    port: draft.port.trim() === "" ? "" : !port ? t.lbCheckPort : takenPorts.includes(port) ? t.lbCheckPortTaken : "",
    targetPort: draft.targetPort.trim() === "" || targetPort ? "" : t.lbCheckPort,
    cidrs: draft.cidrs.trim() === "" ? "" : !allowedCidrs ? t.lbCheckCidr : allowedCidrs.length > MAX_CIDRS ? t.lbCheckCidrCount : "",
    targets: vmIds.length + containerIds.length > MAX_TARGETS ? t.lbCheckTargets : "",
  };
  const input: LoadBalancerListenerInput | undefined =
    port && targetPort && allowedCidrs && !Object.values(errors).some(Boolean)
      ? { port, targetPort, algorithm: draft.algorithm, allowedCidrs, vmIds, containerIds }
      : undefined;
  return { errors, input };
}

// checkListeners checks drafts that are saved together.
export function checkListeners(drafts: ListenerDraft[], t: Messages) {
  const ports = drafts.map((draft) => readPort(draft.port));
  return drafts.map((draft, index) => checkListener(draft, ports.filter((_, other) => other !== index), t));
}

// useTargetChoices loads the VMs and containers of a VPC, any of which can be a target.
export function useTargetChoices(projectId: string, networkId: string) {
  const vms = useVMs(projectId);
  const containersOn = useContainersOn();
  const containers = useContainers(projectId);
  const networks = useNetworks(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const error = vms.error ?? containers.error ?? networks.error ?? subnets.error;
  const targets: TargetChoice[] = [
    ...(vms.data ?? []).filter((vm) => subnets.byId.get(vm.subnetId ?? "")?.networkId === networkId).map((vm) => ({ ...vm, container: false })),
    ...(containers.data ?? []).filter((c) => c.networkId === networkId && c.status !== "Deleting").map((c) => ({ ...c, container: true })),
  ];
  return {
    targets,
    subnets,
    ready: vms.data !== undefined && (!containersOn || containers.data !== undefined) && networks.data !== undefined && !subnets.loading && !subnets.error,
    error,
  };
}

// ListenerEditor is the inputs of one listener: its ports, and the VMs and containers it sends to.
export function ListenerEditor({
  title,
  action,
  footer,
  name,
  draft,
  errors,
  targets,
  subnets,
  loading,
  onChange,
}: {
  title: string;
  action?: ReactNode;
  footer?: ReactNode;
  name: string; // tells the inputs of several listeners apart, as in "리스너 2"
  draft: ListenerDraft;
  errors: ReturnType<typeof checkListener>["errors"];
  targets: TargetChoice[];
  subnets: Map<string, Subnet>;
  loading: boolean;
  onChange: (patch: Partial<ListenerDraft>) => void;
}) {
  const { t, statusText } = useI18n();
  const label = (field: string) => `${name} ${field}`;
  // A picked target that is not in the list, deleted or not loaded yet, stays in sight: it is saved like the others.
  const missing = (ids: string[], container: boolean) =>
    ids.filter((id) => !targets.some((target) => target.id === id)).map((id): TargetChoice => ({ id, container, name: id, status: "" }));
  const rows = [...targets, ...missing(draft.vmIds, false), ...missing(draft.containerIds, true)];
  const pickedCount = draft.vmIds.length + draft.containerIds.length;
  const pick = (picked: TargetChoice[]) =>
    onChange({
      vmIds: picked.filter((target) => !target.container).map((target) => target.id),
      containerIds: picked.filter((target) => target.container).map((target) => target.id),
    });
  const isPicked = (target: TargetChoice) => (target.container ? draft.containerIds : draft.vmIds).includes(target.id);
  const allPicked = rows.length > 0 && pickedCount === rows.length;
  return (
    <section className="card" aria-label={title}>
      <header className="card-header">
        <h2 className="card-title">{title}</h2>
        {action}
      </header>
      <div className="card-body listener-fields">
        <Field label={t.lbPort} error={errors.port}>
          {(id) => (
            <Input
              id={id}
              aria-label={label(t.lbPort)}
              inputMode="numeric"
              placeholder="80"
              value={draft.port}
              onChange={(event) => onChange({ port: event.target.value })}
            />
          )}
        </Field>
        <Field label={t.lbTargetPort} error={errors.targetPort}>
          {(id) => (
            <Input
              id={id}
              aria-label={label(t.lbTargetPort)}
              inputMode="numeric"
              placeholder="8080"
              value={draft.targetPort}
              onChange={(event) => onChange({ targetPort: event.target.value })}
            />
          )}
        </Field>
        <Field label={t.lbAlgorithm}>
          {(id) => (
            <Select
              id={id}
              aria-label={label(t.lbAlgorithm)}
              value={draft.algorithm}
              onChange={(event) => onChange({ algorithm: event.target.value as BalancingAlgorithm })}
            >
              {algorithms.map((algorithm) => (
                <option key={algorithm} value={algorithm}>
                  {algorithmText(t, algorithm)}
                </option>
              ))}
            </Select>
          )}
        </Field>
        <Field label={t.lbAllowed} hint={t.lbAllowedHint} error={errors.cidrs}>
          {(id) => <Input id={id} aria-label={label(t.lbAllowed)} value={draft.cidrs} onChange={(event) => onChange({ cidrs: event.target.value })} />}
        </Field>
      </div>
      <div className="listener-targets-head">
        <strong>{t.lbTargets}</strong>
        {errors.targets ? (
          <span className="field-error">{errors.targets}</span>
        ) : (
          pickedCount > 0 && <span className="muted small">{fill(t.selectedCount, { n: pickedCount })}</span>
        )}
      </div>
      {loading ? (
        <div className="card-body">
          <Spinner label={t.loading} />
        </div>
      ) : rows.length === 0 ? (
        <div className="card-body muted">{t.lbNoVms}</div>
      ) : (
        <div className="table-wrap listener-targets">
          <table className="table">
            <thead>
              <tr>
                <th className="col-check">
                  <input
                    type="checkbox"
                    aria-label={fill(t.vmSelect, { name: label(t.lbTargets) })}
                    checked={allPicked}
                    onChange={() => pick(allPicked ? [] : rows)}
                  />
                </th>
                <th>{t.name}</th>
                <th>{t.kind}</th>
                <th>{t.detailSubnet}</th>
                <th>{t.detailIp}</th>
                <th>{t.status}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((target) => {
                const on = isPicked(target);
                return (
                  <tr key={target.id} className={on ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={label(target.name)}
                        checked={on}
                        onChange={() => pick(rows.filter((row) => (row === target ? !on : isPicked(row))))}
                      />
                    </td>
                    <td>{target.name}</td>
                    <td>{target.container ? t.navContainers : t.vpcVms}</td>
                    <td>{subnets.get(target.subnetId ?? "")?.name}</td>
                    <td className="mono">{target.privateIp || "—"}</td>
                    <td>
                      {target.container && target.status ? (
                        <ContainerStatus status={target.status} />
                      ) : (
                        <Badge tone={statusTone(target.status)} dot>
                          {target.status ? statusText(target.status) : t.lbVmMissing}
                        </Badge>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {footer && <div className="card-body">{footer}</div>}
    </section>
  );
}
