import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, X } from "lucide-react";
import type { FormEvent } from "react";
import { useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { api } from "../api";
import type { RuleDirection, RuleProtocol, SecurityGroup, SecurityGroupDetail, SecurityGroupRule, SecurityGroupRuleInput } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useSecurityGroups, useVPCNetworking } from "../app/queries";
import { formatCidr, parseCidr } from "../cidr";
import { fill } from "../format";
import { useI18n } from "../i18n";
import { Alert, Button, Card, Empty, IconButton, Input, PageHeader, Segmented, Select, Spinner } from "../ui";
import { NetworkingOffNotice } from "./networkingOff";
import { ANYWHERE, parsePort, protocolText, serviceLabel, services, usedBy } from "./securityGroupParts";
import type { ServiceId } from "./securityGroupParts";

const MAX_ROWS = 50; // what the API takes at a time

// Ports that are worth a warning when they are open to everyone.
const loginPorts = [
  { label: "SSH", port: 22 },
  { label: "RDP", port: 3389 },
];

type PeerKind = "cidr" | "group" | "any";
type Row = {
  key: number;
  service: ServiceId | "custom";
  protocol: RuleProtocol;
  port: string;
  kind: PeerKind;
  cidr: string;
  groupId: string;
  description: string;
};

// readPeer reads "10.20.0.0/16", or a single address without its /32.
function readPeer(text: string) {
  return parseCidr(text.includes("/") ? text : `${text.trim()}/32`);
}

// readRow turns a row into the rule to add, or undefined while something is missing or wrong.
function readRow(row: Row, direction: RuleDirection): SecurityGroupRuleInput | undefined {
  const hasPort = row.protocol === "tcp" || row.protocol === "udp";
  const ports = hasPort ? parsePort(row.port) : undefined;
  const range = row.kind === "any" ? parseCidr(ANYWHERE) : row.kind === "cidr" ? readPeer(row.cidr) : undefined;
  if ((hasPort && !ports) || (row.kind !== "group" && !range)) {
    return undefined;
  }
  return {
    direction,
    protocol: row.protocol,
    portMin: ports?.min,
    portMax: ports?.max,
    ...(range ? { remoteCidr: formatCidr(range.start, range.bits) } : { remoteGroupId: row.groupId }),
    description: row.description.trim(),
  };
}

// sameKey is equal for two rules the API takes for the same one.
function sameKey(rule: SecurityGroupRuleInput | SecurityGroupRule) {
  return [rule.direction, rule.protocol, rule.portMin ?? "", rule.portMax ?? "", rule.remoteCidr ?? "", rule.remoteGroupId ?? ""].join("|");
}

// SecurityGroupRuleAdd is the page that adds one or more rules to a group at once.
export function SecurityGroupRuleAdd() {
  const { t, errorText } = useI18n();
  const { projectId } = useProject();
  const groupId = useParams().groupId ?? "";
  const detail = useQuery({ queryKey: keys.securityGroup(projectId, groupId), queryFn: () => api.securityGroup(projectId, groupId) });
  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!detail.data) {
    return (
      <>
        <PageHeader crumbs={[{ label: t.navSecurityGroups, to: projectPath(projectId, "security-groups") }]} title={t.sgRuleAdd} />
        <Alert tone="error">{detail.error ? errorText(detail.error) : t.sgNotFound}</Alert>
      </>
    );
  }
  return <RuleForm key={groupId} group={detail.data} />;
}

function RuleForm({ group }: { group: SecurityGroupDetail }) {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const groups = useSecurityGroups(projectId);
  const [params] = useSearchParams();
  const [direction, setDirection] = useState<RuleDirection>(params.get("direction") === "outbound" ? "outbound" : "inbound");
  // An inbound rule starts without a source, so that opening a port to everyone is always a choice.
  const emptyRow = (key: number, service: "https" | "custom"): Row => ({
    key,
    service,
    protocol: "tcp",
    port: service === "https" ? "443" : "",
    kind: direction === "inbound" ? "cidr" : "any",
    cidr: "",
    groupId: group.id,
    description: "",
  });
  const [rows, setRows] = useState<Row[]>(() => [emptyRow(1, "https")]);
  const [nextKey, setNextKey] = useState(2);

  const inbound = direction === "inbound";
  const peers = (groups.data ?? []).filter((item: SecurityGroup) => item.networkId === group.networkId && item.id !== group.id);
  // A picked group can be deleted while this page is open.
  const groupKnown = (id: string) => id === group.id || peers.some((item) => item.id === id);
  const inputs = rows.map((row) => (row.kind === "group" && !groupKnown(row.groupId) ? undefined : readRow(row, direction)));
  const taken = new Set(group.rules.map(sameKey));
  const duplicate = inputs.map((input) => {
    if (!input) {
      return false;
    }
    const seen = taken.has(sameKey(input));
    taken.add(sameKey(input));
    return seen;
  });
  const valid = inputs.every((input, index) => input !== undefined && !duplicate[index]);

  const open = inputs.filter((input) => input !== undefined && inbound && input.remoteCidr?.endsWith("/0"));
  const openLogins = loginPorts.filter(({ port }) =>
    open.some((input) => input?.protocol === "tcp" && (input.portMin ?? 0) <= port && (input.portMax ?? 0) >= port),
  );
  const warning = open.some((input) => input?.protocol === "all")
    ? t.sgOpenAll
    : openLogins.length > 0
      ? fill(t.sgOpenLogins, { names: openLogins.map((login) => login.label).join(", ") })
      : "";

  const detailPath = projectPath(projectId, `security-groups/${group.id}${inbound ? "" : "?tab=outbound"}`);
  const back = () => navigate(detailPath);
  const add = useMutation({
    mutationFn: (rules: SecurityGroupRuleInput[]) => api.addSecurityGroupRules(projectId, group.id, rules),
    // Also after a refusal: the group may have changed since the page opened.
    onSettled: () => void queryClient.invalidateQueries({ queryKey: keys.securityGroups(projectId) }),
  });

  // The server names the rule it refused by its place in the list.
  const refused = add.error instanceof Error ? /^rule (\d+):/.exec(add.error.message)?.[1] : undefined;
  const failure = refused ? fill(t.sgRowError, { n: refused, reason: errorText(add.error) }) : errorText(add.error);

  const update = (key: number, patch: Partial<Row>) => setRows((current) => current.map((row) => (row.key === key ? { ...row, ...patch } : row)));

  function turn(next: RuleDirection) {
    setDirection(next);
    // "Any address" is where an outbound row starts, but for an inbound one it has to be chosen again.
    setRows((current) =>
      current.map((row) => {
        if (next === "inbound") {
          return row.kind === "any" ? { ...row, kind: "cidr" } : row;
        }
        return row.kind === "cidr" && row.cidr.trim() === "" ? { ...row, kind: "any" } : row;
      }),
    );
  }

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && networking && !add.isPending) {
      // Passed here, not above, so that it does not run when the user has already left the page.
      add.mutate(inputs as SecurityGroupRuleInput[], { onSuccess: back });
    }
  }

  const peerTitle = inbound ? t.sgSource : t.sgDestination;

  return (
    <form onSubmit={submit} className="stack">
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navSecurityGroups, to: projectPath(projectId, "security-groups") },
          { label: group.name, to: detailPath },
          { label: t.sgRuleAdd },
        ]}
        title={inbound ? t.sgInboundAdd : t.sgOutboundAdd}
        subtitle={
          <>
            {t.navSecurityGroups} <Link to={detailPath}>{group.name}</Link> · {fill(t.sgUsedBy, { what: usedBy(t, (group.vms ?? []).length, (group.containers ?? []).length) })}
          </>
        }
      />
      {!networking && <NetworkingOffNotice />}
      <fieldset className="stack fieldset-plain" disabled={add.isPending}>
        <div>
          <Segmented
            label={t.sgDirection}
            name="rule-direction"
            value={direction}
            onChange={turn}
            options={[
              { value: "inbound", label: t.sgInbound },
              { value: "outbound", label: t.sgOutbound },
            ]}
          />
        </div>
        <Card>
          <div className="stack">
            <div className="rule-scroll">
              <div className="rule-rows">
                <span className="subnet-rows-head">{t.sgService}</span>
                <span className="subnet-rows-head">{t.sgProtocol}</span>
                <span className="subnet-rows-head">{t.sgPort}</span>
                <span className="subnet-rows-head rule-peer-head">{peerTitle}</span>
                <span className="subnet-rows-head">{t.sgDescriptionOptional}</span>
                <span />
                {rows.map((row, index) => {
                  const label = (field: string) => fill(t.sgRowField, { n: index + 1, field });
                  const custom = row.service === "custom";
                  const hasPort = row.protocol === "tcp" || row.protocol === "udp";
                  return (
                    <div className="subnet-row" key={row.key}>
                      <Select
                        aria-label={label(t.sgService)}
                        value={row.service}
                        onChange={(event) => {
                          const service = event.target.value as Row["service"];
                          const preset = service === "custom" ? { protocol: "tcp" as const, port: "" } : services[service];
                          update(row.key, { service, protocol: preset.protocol, port: preset.port });
                        }}
                      >
                        {(Object.keys(services) as ServiceId[]).map((id) => (
                          <option key={id} value={id}>
                            {serviceLabel(t, id)}
                          </option>
                        ))}
                        <option value="custom">{t.sgCustomService}</option>
                      </Select>
                      <Select
                        aria-label={label(t.sgProtocol)}
                        value={row.protocol}
                        disabled={!custom}
                        onChange={(event) => update(row.key, { protocol: event.target.value as RuleProtocol })}
                      >
                        {(["tcp", "udp", "icmp", "all"] as const).map((value) => (
                          <option key={value} value={value}>
                            {protocolText(t, value)}
                          </option>
                        ))}
                      </Select>
                      <div className="subnet-cell">
                        <Input
                          aria-label={label(t.sgPort)}
                          value={hasPort ? row.port : ""}
                          placeholder={hasPort ? "8080, 8000-8100" : t.all}
                          disabled={!custom || !hasPort}
                          onChange={(event) => update(row.key, { port: event.target.value })}
                        />
                        {hasPort && row.port !== "" && !parsePort(row.port) && <span className="field-error">{t.sgPortInvalid}</span>}
                      </div>
                      <Select
                        aria-label={label(t.sgPeerKind)}
                        value={row.kind}
                        onChange={(event) => update(row.key, { kind: event.target.value as PeerKind })}
                      >
                        <option value="cidr">{t.sgPeerCidr}</option>
                        <option value="group">{t.navSecurityGroups}</option>
                        <option value="any">{t.sgAnywhere}</option>
                      </Select>
                      <div className="subnet-cell">
                        {row.kind === "group" ? (
                          <Select
                            aria-label={label(peerTitle)}
                            value={groupKnown(row.groupId) ? row.groupId : ""}
                            onChange={(event) => update(row.key, { groupId: event.target.value })}
                          >
                            {!groupKnown(row.groupId) && (
                              <option value="" disabled>
                                {t.sgGroupPick}
                              </option>
                            )}
                            <option value={group.id}>{fill(t.sgThisGroup, { name: group.name })}</option>
                            {peers.map((item) => (
                              <option key={item.id} value={item.id}>
                                {item.name}
                              </option>
                            ))}
                          </Select>
                        ) : (
                          <Input
                            aria-label={label(peerTitle)}
                            value={row.kind === "any" ? ANYWHERE : row.cidr}
                            placeholder={t.sgCidrPlaceholder}
                            disabled={row.kind === "any"}
                            onChange={(event) => update(row.key, { cidr: event.target.value })}
                          />
                        )}
                        {row.kind === "cidr" && row.cidr.trim() !== "" && !readPeer(row.cidr) && <span className="field-error">{t.sgCidrInvalid}</span>}
                        {duplicate[index] && <span className="field-error">{t.sgRuleDuplicate}</span>}
                      </div>
                      <Input
                        aria-label={label(t.sgDescription)}
                        value={row.description}
                        maxLength={255}
                        onChange={(event) => update(row.key, { description: event.target.value })}
                      />
                      <IconButton
                        icon={X}
                        label={fill(t.sgRowRemove, { n: index + 1 })}
                        disabled={rows.length === 1}
                        onClick={() => {
                          setRows((current) => current.filter((item) => item.key !== row.key));
                          add.reset(); // its row number no longer fits
                        }}
                      />
                    </div>
                  );
                })}
              </div>
            </div>
            <div>
              <Button
                size="sm"
                icon={Plus}
                disabled={rows.length >= MAX_ROWS}
                onClick={() => {
                  setRows((current) => [...current, emptyRow(nextKey, "custom")]);
                  setNextKey(nextKey + 1);
                }}
              >
                {t.sgRowAdd}
              </Button>
            </div>
            {warning && <Alert tone="warning">{warning}</Alert>}
            {add.isError && <Alert tone="error">{failure}</Alert>}
            <div className="form-actions">
              <Button variant="ghost" onClick={back}>
                {t.cancel}
              </Button>
              <Button type="submit" variant="primary" disabled={!valid || !networking} loading={add.isPending}>
                {fill(t.sgRulesSubmit, { n: rows.length })}
              </Button>
            </div>
          </div>
        </Card>
      </fieldset>
    </form>
  );
}
