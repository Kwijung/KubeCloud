import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { FormEvent } from "react";
import { useState } from "react";
import { api } from "../api";
import type { Network, RuleDirection, RuleProtocol, SecurityGroup, SecurityGroupDetail, SecurityGroupRule, SecurityGroupRuleInput } from "../api";
import { keys } from "../app/queries";
import { parseCidr } from "../cidr";
import { fill } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Alert, Badge, Button, Field, Input, Modal, Segmented, Select } from "../ui";

const ANYWHERE = "0.0.0.0/0";

const services = {
  ssh: { label: "SSH", protocol: "tcp", port: "22" },
  http: { label: "HTTP", protocol: "tcp", port: "80" },
  https: { label: "HTTPS", protocol: "tcp", port: "443" },
  ping: { label: "Ping (ICMP)", protocol: "icmp", port: "" },
  all: { label: "", protocol: "all", port: "" },
} as const;

export function rulePort(rule: SecurityGroupRule) {
  if (rule.portMin === null || rule.portMin === undefined) {
    return "";
  }
  return rule.portMin === rule.portMax ? String(rule.portMin) : `${rule.portMin}-${rule.portMax}`;
}

export function protocolText(t: Messages, protocol: RuleProtocol) {
  return protocol === "all" ? t.all : protocol.toUpperCase();
}

export function ruleService(t: Messages, rule: SecurityGroupRule) {
  const port = rulePort(rule);
  const known = Object.values(services).find((service) => service.protocol === rule.protocol && service.port === port);
  return known ? known.label || t.all : t.sgCustomService;
}

export function rulePeer(t: Messages, rule: SecurityGroupRule) {
  return rule.remoteGroupId ? rule.remoteGroupName ?? rule.remoteGroupId : rule.remoteCidr === ANYWHERE ? t.sgAnywhere : rule.remoteCidr ?? "";
}

// parsePort reads "8080" or "8000-8100", or returns undefined.
function parsePort(text: string) {
  const match = /^(\d{1,5})(?:\s*-\s*(\d{1,5}))?$/.exec(text.trim());
  if (!match) {
    return undefined;
  }
  const min = Number(match[1]);
  const max = Number(match[2] ?? match[1]);
  return min >= 1 && max <= 65535 && min <= max ? { min, max } : undefined;
}

export function SecurityGroupCreateDialog({
  projectId,
  networks,
  initialNetworkId,
  onCreated,
  onClose,
}: {
  projectId: string;
  networks: Network[];
  initialNetworkId: string;
  onCreated: (group: SecurityGroup) => void;
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const [name, setName] = useState("");
  const [networkId, setNetworkId] = useState(initialNetworkId);
  const [description, setDescription] = useState("");
  const create = useMutation({
    mutationFn: () => api.createSecurityGroup(projectId, { name: name.trim(), description: description.trim(), networkId }),
    onSuccess: (group) => {
      void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) });
      onCreated(group);
    },
  });
  const valid = name.trim() !== "" && networkId !== "";

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !create.isPending) {
      create.mutate();
    }
  }

  return (
    <Modal
      title={t.sgCreate}
      onClose={() => !create.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={create.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="sg-form" variant="primary" disabled={!valid} loading={create.isPending}>
            {t.create}
          </Button>
        </>
      }
    >
      <form id="sg-form" onSubmit={submit} className="stack">
        <fieldset className="stack fieldset-plain" disabled={create.isPending}>
          <Field label={t.name}>
            {(id) => <Input id={id} value={name} maxLength={63} autoComplete="off" onChange={(event) => setName(event.target.value)} />}
          </Field>
          <Field label={t.navVPCs} hint={t.sgVpcFixed}>
            {(id) => (
              <Select id={id} value={networkId} onChange={(event) => setNetworkId(event.target.value)}>
                {networks.map((network) => (
                  <option key={network.id} value={network.id}>
                    {network.name}
                    {network.cidr ? ` (${network.cidr})` : ""}
                  </option>
                ))}
              </Select>
            )}
          </Field>
          <Field label={t.sgDescription}>
            {(id) => (
              <Input id={id} value={description} maxLength={255} placeholder={t.sgOptional} onChange={(event) => setDescription(event.target.value)} />
            )}
          </Field>
        </fieldset>
        {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
      </form>
    </Modal>
  );
}

// RuleAddDialog adds one rule. groups are the groups of the same VPC a rule can point to.
export function RuleAddDialog({
  projectId,
  group,
  direction,
  groups,
  onClose,
}: {
  projectId: string;
  group: SecurityGroupDetail;
  direction: RuleDirection;
  groups: SecurityGroup[];
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const [service, setService] = useState<keyof typeof services | "custom">("ssh");
  const [customProtocol, setCustomProtocol] = useState<RuleProtocol>("tcp");
  const [customPort, setCustomPort] = useState("");
  const [peer, setPeer] = useState<"cidr" | "group">("cidr");
  // An inbound rule starts empty, so that opening a port to everyone is typed, not left in.
  const [cidr, setCidr] = useState(direction === "outbound" ? ANYWHERE : "");
  const [groupId, setGroupId] = useState(group.id);
  const [description, setDescription] = useState("");

  const custom = service === "custom";
  const protocol: RuleProtocol = custom ? customProtocol : services[service].protocol;
  const port = custom ? customPort : services[service].port;
  const hasPort = protocol === "tcp" || protocol === "udp";
  const ports = hasPort ? parsePort(port) : undefined;
  const range = parseCidr(cidr);
  const valid = (!hasPort || ports !== undefined) && (peer === "group" ? groupId !== "" : range !== undefined);
  const anywhere = direction === "inbound" && peer === "cidr" && range?.bits === 0;
  const opensSsh = protocol === "tcp" && ports !== undefined && ports.min <= 22 && ports.max >= 22;

  const add = useMutation({
    mutationFn: () => {
      const rule: SecurityGroupRuleInput = {
        direction,
        protocol,
        portMin: ports?.min,
        portMax: ports?.max,
        ...(peer === "group" ? { remoteGroupId: groupId } : { remoteCidr: cidr.trim() }),
        description: description.trim(),
      };
      return api.addSecurityGroupRule(projectId, group.id, rule);
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) });
      onClose();
    },
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !add.isPending) {
      add.mutate();
    }
  }

  return (
    <Modal
      title={direction === "inbound" ? t.sgInboundAdd : t.sgOutboundAdd}
      onClose={() => !add.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={add.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="rule-form" variant="primary" disabled={!valid} loading={add.isPending}>
            {t.sgAdd}
          </Button>
        </>
      }
    >
      <form id="rule-form" onSubmit={submit} className="stack">
        <fieldset className="stack fieldset-plain" disabled={add.isPending}>
          <Field label={t.sgService}>
            {(id) => (
              <Select id={id} value={service} onChange={(event) => setService(event.target.value as typeof service)}>
                {Object.entries(services).map(([value, item]) => (
                  <option key={value} value={value}>
                    {item.label || t.all}
                  </option>
                ))}
                <option value="custom">{t.sgCustomService}</option>
              </Select>
            )}
          </Field>
          <div className="form-grid">
            <Field label={t.sgProtocol}>
              {(id) => (
                <Select id={id} value={protocol} disabled={!custom} onChange={(event) => setCustomProtocol(event.target.value as RuleProtocol)}>
                  {(["tcp", "udp", "icmp", "all"] as const).map((value) => (
                    <option key={value} value={value}>
                      {protocolText(t, value)}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
            <Field label={t.sgPort} hint={custom && hasPort ? t.sgPortHint : undefined} error={custom && hasPort && port !== "" && !ports ? t.sgPortInvalid : undefined}>
              {(id) => (
                <Input id={id} value={hasPort ? port : ""} disabled={!custom || !hasPort} onChange={(event) => setCustomPort(event.target.value)} />
              )}
            </Field>
          </div>
          <div className="field">
            <span className="field-label">{direction === "inbound" ? t.sgSource : t.sgDestination}</span>
            <Segmented
              label={t.sgPeerKind}
              name="rule-peer"
              value={peer}
              onChange={setPeer}
              options={[
                { value: "cidr", label: t.sgPeerCidr },
                { value: "group", label: t.navSecurityGroups },
              ]}
            />
          </div>
          {peer === "cidr" ? (
            <Field label="CIDR" hint={t.sgCidrHint} error={cidr !== "" && !range ? t.sgCidrInvalid : undefined}>
              {(id) => <Input id={id} value={cidr} placeholder="10.20.0.0/16" onChange={(event) => setCidr(event.target.value)} />}
            </Field>
          ) : (
            <Field label={t.navSecurityGroups}>
              {(id) => (
                <Select id={id} value={groupId} onChange={(event) => setGroupId(event.target.value)}>
                  <option value={group.id}>{fill(t.sgThisGroup, { name: group.name })}</option>
                  {groups
                    .filter((item) => item.networkId === group.networkId && item.id !== group.id)
                    .map((item) => (
                      <option key={item.id} value={item.id}>
                        {item.name}
                      </option>
                    ))}
                </Select>
              )}
            </Field>
          )}
          <Field label={t.sgDescription}>
            {(id) => (
              <Input id={id} value={description} maxLength={255} placeholder={t.sgOptional} onChange={(event) => setDescription(event.target.value)} />
            )}
          </Field>
        </fieldset>
        {anywhere && (protocol === "all" || opensSsh) && <Alert tone="warning">{protocol === "all" ? t.sgOpenAll : t.sgOpenSsh}</Alert>}
        {add.isError && <Alert tone="error">{errorText(add.error)}</Alert>}
      </form>
    </Modal>
  );
}

// SecurityGroupPicker is a list of checkboxes, the default group first.
export function SecurityGroupPicker({ groups, picked, onChange }: { groups: SecurityGroup[]; picked: string[]; onChange: (ids: string[]) => void }) {
  const { t } = useI18n();
  const sorted = [...groups].sort((a, b) => Number(b.isDefault) - Number(a.isDefault) || a.name.localeCompare(b.name));
  return (
    <div role="group" aria-label={t.navSecurityGroups}>
      {sorted.map((group) => (
        <label key={group.id} className="check-row">
          <input
            type="checkbox"
            checked={picked.includes(group.id)}
            onChange={(event) => onChange(event.target.checked ? [...picked, group.id] : picked.filter((id) => id !== group.id))}
          />
          <span>{group.name}</span>
          {group.isDefault && <Badge>{t.sgDefault}</Badge>}
          <span className="muted small">{fill(t.sgRuleCounts, { in: group.inboundRuleCount, out: group.outboundRuleCount })}</span>
        </label>
      ))}
      {picked.length === 0 && <span className="field-error">{t.sgPickOne}</span>}
    </div>
  );
}

// VMSecurityGroupsDialog replaces the groups of a VM.
export function VMSecurityGroupsDialog({
  projectId,
  vmId,
  groups,
  current,
  onClose,
}: {
  projectId: string;
  vmId: string;
  groups: SecurityGroup[]; // of the VM's VPC
  current: string[];
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const [picked, setPicked] = useState(current);
  // A group deleted while the dialog is open cannot be saved.
  const ids = picked.filter((id) => groups.some((group) => group.id === id));
  const save = useMutation({
    mutationFn: () => api.setVMSecurityGroups(projectId, vmId, ids),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: keys.vm(projectId, vmId) });
      void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) });
      onClose();
    },
  });
  return (
    <Modal
      title={t.sgChange}
      onClose={() => !save.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={save.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={ids.length === 0} loading={save.isPending} onClick={() => save.mutate()}>
            {t.save}
          </Button>
        </>
      }
    >
      <div className="stack">
        <fieldset className="fieldset-plain" disabled={save.isPending}>
          <SecurityGroupPicker groups={groups} picked={ids} onChange={setPicked} />
        </fieldset>
        {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
      </div>
    </Modal>
  );
}
