import { useMutation } from "@tanstack/react-query";
import { Plus, X } from "lucide-react";
import type { FormEvent } from "react";
import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api";
import type { ContainerInput, RestartPolicy } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { useAllSubnets, useContainersOn, useFloatingIPs, useFloatingIPsOn, useNetworks, useSecurityGroups, useVPCNetworking } from "../app/queries";
import { splitCommand } from "../command";
import { fill, gibToBytes } from "../format";
import { useI18n } from "../i18n";
import { Alert, Button, Card, DescriptionList, Field, IconButton, Input, PageHeader, Select, Tabs } from "../ui";
import { formatGB, imageError, policyText, sizeText, useRefreshContainers } from "./containerParts";
import { NetworkingOffNotice } from "./networkingOff";
import { SecurityGroupPicker } from "./securityGroupParts";

const NEW_ADDRESS = "new";
const GB = 1024 ** 3;
const DISK_BYTES = 10 * GB; // what the API gives every container
const MAX_ENV = 100;

const sizes = [
  { cpuMillis: 250, memoryBytes: GB / 2 },
  { cpuMillis: 500, memoryBytes: GB },
  { cpuMillis: 1000, memoryBytes: 2 * GB },
  { cpuMillis: 2000, memoryBytes: 4 * GB },
  { cpuMillis: 4000, memoryBytes: 8 * GB },
];
const policies: RestartPolicy[] = ["always", "on_failure", "never"];

// quarters says whether text is a multiple of 0.25 from 0.25 to max.
function quarters(text: string, max: number) {
  const value = Number(text);
  return value >= 0.25 && value <= max && Number.isInteger(value * 4);
}

export function ContainerCreate() {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const on = useContainersOn();
  const floatingIpsOn = useFloatingIPsOn();
  const navigate = useNavigate();
  const refresh = useRefreshContainers(projectId);
  const ips = useFloatingIPs(projectId);
  const [name, setName] = useState("");
  const [image, setImage] = useState("");
  const [sizeMode, setSizeMode] = useState<"list" | "custom">("list");
  const [preset, setPreset] = useState(1);
  const [cpu, setCpu] = useState("1");
  const [memory, setMemory] = useState("2");
  // Undefined until there is a first one to start with. A pick that disappears is not replaced by another.
  const [pickedNetwork, setNetwork] = useState<string>();
  const [pickedSubnet, setSubnet] = useState<string>();
  const [pickedGroups, setGroups] = useState<string[]>(); // undefined for the VPC's default group
  const [pickedIp, setIp] = useState(""); // empty for none
  const [policy, setPolicy] = useState<RestartPolicy>("always");
  const [command, setCommand] = useState("");
  const [env, setEnv] = useState<{ key: number; name: string; value: string }[]>([]);
  const [nextKey, setNextKey] = useState(1);

  const networkQuery = useNetworks(projectId);
  const networks = networkQuery.data ?? [];
  const network = networks.find((item) => item.id === pickedNetwork);
  if (pickedNetwork === undefined && networks.length > 0) {
    setNetwork(networks[0].id);
  }
  const allSubnets = useAllSubnets(projectId, networkQuery.data);
  const subnets = allSubnets.byNetwork.get(network?.id ?? "") ?? [];
  const subnet = subnets.find((item) => item.id === pickedSubnet);
  if (pickedSubnet === undefined && subnets.length > 0) {
    setSubnet(subnets[0].id);
  }
  const groupQuery = useSecurityGroups(projectId);
  const vpcGroups = (groupQuery.data ?? []).filter((group) => group.networkId === network?.id);
  const groupIds = vpcGroups.filter((group) => (pickedGroups ? pickedGroups.includes(group.id) : group.isDefault)).map((group) => group.id);
  const free = (ips.data ?? []).filter((ip) => !ip.target);
  const canHaveIp = floatingIpsOn && subnet?.type === "public";
  const ip = canHaveIp ? pickedIp : "";
  const ipGone = ip !== "" && ip !== NEW_ADDRESS && !free.some((item) => item.id === ip);

  const custom = sizeMode === "custom";
  const sizeOk = !custom || (quarters(cpu, 8) && quarters(memory, 32));
  const size = custom ? { cpuMillis: Number(cpu) * 1000, memoryBytes: gibToBytes(memory) } : sizes[preset];
  const nameOk = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(name.trim());
  const badImage = imageError(t, image);
  const parts = splitCommand(command);
  // A row left empty is not sent.
  const envErrors = env.map((item) =>
    item.name === "" && item.value === ""
      ? ""
      : !/^[-._a-zA-Z][-._a-zA-Z0-9]*$/.test(item.name)
        ? t.ctrEnvInvalid
        : env.some((other) => other.key !== item.key && other.name === item.name)
          ? t.ctrEnvTwice
          : "",
  );
  const valid =
    networking && on && nameOk && image.trim() !== "" && !badImage && sizeOk && subnet && groupIds.length > 0 && !ipGone && parts && !envErrors.some(Boolean);

  const create = useMutation({
    mutationFn: async ({ body, address }: { body: ContainerInput; address: string }) => {
      const { id } = await api.createContainer(projectId, body);
      if (!address) {
        return { id, attachError: "" };
      }
      // From here on the container exists: a failure is told on its page, where attaching can be tried again.
      try {
        const ipId = address === NEW_ADDRESS ? (await api.allocateFloatingIp(projectId)).id : address;
        await api.attachFloatingIp(projectId, ipId, { type: "container", id });
        return { id, attachError: "" };
      } catch (error) {
        return { id, attachError: errorText(error) };
      }
    },
    onSettled: refresh,
  });

  const updateEnv = (key: number, patch: { name?: string; value?: string }) =>
    setEnv((current) => current.map((item) => (item.key === key ? { ...item, ...patch } : item)));

  function submit(event: FormEvent) {
    event.preventDefault();
    if (!valid || create.isPending) {
      return;
    }
    const body: ContainerInput = {
      name: name.trim(),
      image: image.trim(),
      ...size,
      subnetId: subnet.id,
      securityGroupIds: groupIds,
      restartPolicy: policy,
      command: parts,
      env: env.filter((item) => item.name !== "").map((item) => ({ name: item.name, value: item.value })),
    };
    create.mutate(
      { body, address: ip },
      // Passed here so that it does not run when the user has already left the page.
      { onSuccess: ({ id, attachError }) => navigate(projectPath(projectId, `containers/${id}`), { replace: true, state: { attachError } }) },
    );
  }

  const ipLabel = ip === "" ? t.lbFipNone : ip === NEW_ADDRESS ? t.fipNewAddress : free.find((item) => item.id === ip)?.address ?? t.createNotChosen;
  const loadError = networkQuery.error ?? allSubnets.error ?? groupQuery.error;

  return (
    <form onSubmit={submit} className="stack">
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navContainers, to: projectPath(projectId, "containers") },
          { label: t.ctrCreate },
        ]}
        title={t.ctrCreate}
      />
      {!networking ? <NetworkingOffNotice /> : on === false && <Alert tone="warning">{t.ctrOff}</Alert>}
      {loadError && <Alert tone="error">{errorText(loadError)}</Alert>}
      <fieldset className="fieldset-plain" disabled={create.isPending}>
        <div className="create-layout">
          <div className="stack">
            <Card title={t.vpcCreateBasics}>
              <div className="stack">
                <Field label={t.name} hint={t.ctrName} error={name.trim() !== "" && !nameOk && t.ctrName}>
                  {(id) => <Input id={id} value={name} maxLength={63} onChange={(event) => setName(event.target.value)} required autoFocus autoComplete="off" />}
                </Field>
                <Field label={t.ctrImage} hint={t.ctrImageHint} error={badImage}>
                  {(id) => <Input id={id} value={image} maxLength={512} onChange={(event) => setImage(event.target.value)} required autoComplete="off" spellCheck={false} />}
                </Field>
              </div>
            </Card>

            <Card title={t.ctrSize} actions={<span className="muted small">{fill(t.ctrDisk, { size: formatGB(DISK_BYTES) })}</span>}>
              <div className="stack">
                <Tabs
                  label={t.ctrSize}
                  tabs={[
                    { value: "list", label: t.createSizeList },
                    { value: "custom", label: t.vmCustomSize },
                  ]}
                  value={sizeMode}
                  onChange={setSizeMode}
                />
                {custom ? (
                  <div className="form-grid">
                    <Field label={t.vcpu} hint={t.ctrCpuHint} error={!quarters(cpu, 8) && t.ctrCpuHint}>
                      {(id) => <Input id={id} type="number" min={0.25} max={8} step={0.25} value={cpu} onChange={(event) => setCpu(event.target.value)} />}
                    </Field>
                    <Field label={t.ctrMemoryGB} hint={t.ctrMemoryHint} error={!quarters(memory, 32) && t.ctrMemoryHint}>
                      {(id) => <Input id={id} type="number" min={0.25} max={32} step={0.25} value={memory} onChange={(event) => setMemory(event.target.value)} />}
                    </Field>
                  </div>
                ) : (
                  <div className="size-grid" role="radiogroup" aria-label={t.ctrSize}>
                    {sizes.map((item, index) => (
                      <label className="choice" key={item.cpuMillis}>
                        <input type="radio" name="size" checked={index === preset} onChange={() => setPreset(index)} />
                        <span className="choice-title">{item.cpuMillis / 1000} vCPU</span>
                        <span className="choice-sub">{fill(t.ctrMemory, { size: formatGB(item.memoryBytes) })}</span>
                      </label>
                    ))}
                  </div>
                )}
              </div>
            </Card>

            <Card title={t.navNetwork}>
              <div className="stack">
                <Field label={t.navVPCs}>
                  {(id) => (
                    <Select
                      id={id}
                      value={network?.id ?? ""}
                      onChange={(event) => {
                        setNetwork(event.target.value);
                        setSubnet(undefined);
                        setGroups(undefined);
                      }}
                    >
                      {!network && <option value="">{t.createNotChosen}</option>}
                      {networks.map((item) => (
                        <option key={item.id} value={item.id}>
                          {item.name} ({item.cidr})
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
                <Field label={t.detailSubnet} hint={t.lbSubnetFixed}>
                  {(id) => (
                    <Select id={id} value={subnet?.id ?? ""} onChange={(event) => setSubnet(event.target.value)}>
                      {!subnet && <option value="">{t.createNotChosen}</option>}
                      {subnets.map((item) => (
                        <option key={item.id} value={item.id}>
                          {item.name} · {item.type === "public" ? t.subnetPublic : t.subnetPrivate} ({item.cidr})
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
                {vpcGroups.length > 0 && (
                  <div className="field">
                    <span className="field-label">{t.navSecurityGroups}</span>
                    <SecurityGroupPicker groups={vpcGroups} picked={groupIds} onChange={setGroups} />
                  </div>
                )}
                <Field label={t.navFloatingIps} hint={!floatingIpsOn ? t.fipOff : subnet && !canHaveIp ? t.lbFipNeedsPublic : undefined}>
                  {(id) => (
                    <Select id={id} value={ip} disabled={!canHaveIp} onChange={(event) => setIp(event.target.value)}>
                      {ipGone && <option value={ip}>{t.createNotChosen}</option>}
                      <option value="">{t.lbFipNone}</option>
                      <option value={NEW_ADDRESS}>{t.fipNewAddress}</option>
                      {free.map((item) => (
                        <option key={item.id} value={item.id}>
                          {item.address}
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
              </div>
            </Card>

            <Card title={t.ctrRun}>
              <div className="stack">
                <Field label={t.ctrPolicy}>
                  {(id) => (
                    <Select id={id} value={policy} onChange={(event) => setPolicy(event.target.value as RestartPolicy)}>
                      {policies.map((item) => (
                        <option key={item} value={item}>
                          {policyText(t, item)}
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
                <Field label={t.ctrCommand} hint={t.ctrCommandHint} error={!parts && t.ctrCommandQuote}>
                  {(id) => (
                    <Input
                      id={id}
                      value={command}
                      placeholder={t.ctrCommandDefault}
                      onChange={(event) => setCommand(event.target.value)}
                      autoComplete="off"
                      spellCheck={false}
                    />
                  )}
                </Field>
                <div className="field" role="group" aria-label={t.ctrEnv}>
                  <span className="field-label">{t.ctrEnv}</span>
                  {env.map((item, index) => (
                    <div key={item.key}>
                      <div className="env-row">
                        <Input
                          aria-label={fill(t.ctrEnvName, { n: index + 1 })}
                          placeholder={t.name}
                          value={item.name}
                          onChange={(event) => updateEnv(item.key, { name: event.target.value })}
                          autoComplete="off"
                          spellCheck={false}
                        />
                        <Input
                          aria-label={fill(t.ctrEnvValue, { n: index + 1 })}
                          placeholder={t.ctrValue}
                          value={item.value}
                          onChange={(event) => updateEnv(item.key, { value: event.target.value })}
                          autoComplete="off"
                          spellCheck={false}
                        />
                        <IconButton
                          icon={X}
                          label={fill(t.ctrEnvRemove, { n: index + 1 })}
                          onClick={() => setEnv((current) => current.filter((other) => other.key !== item.key))}
                        />
                      </div>
                      {envErrors[index] && <span className="field-error">{envErrors[index]}</span>}
                    </div>
                  ))}
                  <div className="row">
                    <Button
                      size="sm"
                      icon={Plus}
                      disabled={env.length >= MAX_ENV}
                      onClick={() => {
                        setEnv((current) => [...current, { key: nextKey, name: "", value: "" }]);
                        setNextKey(nextKey + 1);
                      }}
                    >
                      {t.ctrEnvAdd}
                    </Button>
                    <span className="muted small">{t.ctrEnvWarning}</span>
                  </div>
                </div>
              </div>
            </Card>
          </div>

          <div className="create-summary">
            <Card title={t.createSummary}>
              <div className="stack">
                <DescriptionList
                  items={[
                    { label: t.vmImage, value: image.trim() || t.createNotChosen },
                    { label: t.ctrSize, value: sizeOk ? sizeText(size) : t.createNotChosen },
                    { label: t.disk, value: formatGB(DISK_BYTES) },
                    { label: t.detailSubnet, value: subnet ? `${network?.name} / ${subnet.name}` : t.createNotChosen },
                    { label: t.navFloatingIps, value: ipLabel },
                    { label: t.ctrPolicy, value: policyText(t, policy) },
                  ]}
                />
                {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
                <Button type="submit" variant="primary" disabled={!valid} loading={create.isPending}>
                  {t.create}
                </Button>
                <Button variant="ghost" onClick={() => navigate(projectPath(projectId, "containers"))}>
                  {t.cancel}
                </Button>
              </div>
            </Card>
          </div>
        </div>
      </fieldset>
    </form>
  );
}
