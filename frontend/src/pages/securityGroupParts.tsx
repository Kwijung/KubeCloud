import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { FormEvent } from "react";
import { useState } from "react";
import { api } from "../api";
import type { Network, RuleProtocol, SecurityGroup, SecurityGroupRule } from "../api";
import { keys } from "../app/queries";
import { fill } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Alert, Badge, Button, Field, Input, Modal, Select } from "../ui";

export const ANYWHERE = "0.0.0.0/0";

export type ServiceId = "ssh" | "http" | "https" | "rdp" | "mysql" | "postgres" | "dns" | "ping" | "allTcp" | "allUdp" | "all";

export const services: Record<ServiceId, { protocol: RuleProtocol; port: string }> = {
  ssh: { protocol: "tcp", port: "22" },
  http: { protocol: "tcp", port: "80" },
  https: { protocol: "tcp", port: "443" },
  rdp: { protocol: "tcp", port: "3389" },
  mysql: { protocol: "tcp", port: "3306" },
  postgres: { protocol: "tcp", port: "5432" },
  dns: { protocol: "udp", port: "53" },
  ping: { protocol: "icmp", port: "" },
  allTcp: { protocol: "tcp", port: "1-65535" },
  allUdp: { protocol: "udp", port: "1-65535" },
  all: { protocol: "all", port: "" },
};

export function serviceLabel(t: Messages, id: ServiceId) {
  return {
    ssh: "SSH",
    http: "HTTP",
    https: "HTTPS",
    rdp: "RDP",
    mysql: "MySQL",
    postgres: "PostgreSQL",
    dns: "DNS (UDP)",
    ping: "Ping (ICMP)",
    allTcp: t.sgAllTcp,
    allUdp: t.sgAllUdp,
    all: t.all,
  }[id];
}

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
  const known = (Object.keys(services) as ServiceId[]).find((id) => services[id].protocol === rule.protocol && services[id].port === port);
  return known ? serviceLabel(t, known) : t.sgCustomService;
}

export function rulePeer(t: Messages, rule: SecurityGroupRule) {
  return rule.remoteGroupId ? rule.remoteGroupName ?? rule.remoteGroupId : rule.remoteCidr === ANYWHERE ? t.sgAnywhere : rule.remoteCidr ?? "";
}

// parsePort reads "8080" or "8000-8100", or returns undefined.
export function parsePort(text: string) {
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

// usedBy counts the VMs and containers that use something, as in "가상 머신 2대, 컨테이너 1개".
export function usedBy(t: Messages, vms: number, containers: number) {
  const parts = [vms > 0 && fill(t.countVms, { n: vms }), containers > 0 && fill(t.countContainers, { n: containers })].filter(Boolean);
  return parts.join(", ") || fill(t.countVms, { n: 0 });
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

// SecurityGroupsDialog replaces the groups of a VM or a container.
export function SecurityGroupsDialog({
  groups,
  current,
  save: saveGroups,
  onSaved,
  onClose,
}: {
  groups: SecurityGroup[]; // of its VPC
  current: string[];
  save: (ids: string[]) => Promise<unknown>;
  onSaved: () => void;
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const [picked, setPicked] = useState(current);
  // A group deleted while the dialog is open cannot be saved.
  const ids = picked.filter((id) => groups.some((group) => group.id === id));
  const save = useMutation({
    mutationFn: () => saveGroups(ids),
    onSuccess: () => {
      onSaved();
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
