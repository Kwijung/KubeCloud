import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Plus, X } from "lucide-react";
import type { FormEvent } from "react";
import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api";
import type { LoadBalancerListenerInput } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useFloatingIPs, useFloatingIPsOn, useNetworks, useVPCNetworking } from "../app/queries";
import { fill } from "../format";
import { useI18n } from "../i18n";
import { Alert, Button, Card, DescriptionList, Field, IconButton, Input, PageHeader, Select } from "../ui";
import { checkListeners, emptyListener, ListenerEditor, MAX_LISTENERS, useTargetChoices } from "./loadBalancerParts";
import type { ListenerDraft } from "./loadBalancerParts";
import { NetworkingOffNotice } from "./networkingOff";

const NEW_ADDRESS = "new";

export function LoadBalancerCreate() {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const networking = useVPCNetworking();
  const floatingIpsOn = useFloatingIPsOn();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const ips = useFloatingIPs(projectId);
  const [name, setName] = useState("");
  // Undefined until there is a first one to start with. A pick that disappears is not replaced by another.
  const [pickedNetwork, setNetwork] = useState<string>();
  const [pickedSubnet, setSubnet] = useState<string>();
  const [pickedIp, setIp] = useState(""); // empty for none
  const [listeners, setListeners] = useState<ListenerDraft[]>([emptyListener(1)]);
  const [nextKey, setNextKey] = useState(2);

  const networks = useNetworks(projectId).data ?? [];
  const network = networks.find((item) => item.id === pickedNetwork);
  if (pickedNetwork === undefined && networks.length > 0) {
    setNetwork(networks[0].id);
  }
  const choices = useTargetChoices(projectId, network?.id ?? "");
  const subnets = choices.subnets.byNetwork.get(network?.id ?? "") ?? [];
  const subnet = subnets.find((item) => item.id === pickedSubnet);
  if (pickedSubnet === undefined && subnets.length > 0) {
    setSubnet(subnets[0].id);
  }
  const free = (ips.data ?? []).filter((ip) => !ip.target);
  const canHaveIp = floatingIpsOn && subnet?.type === "public";
  const ip = canHaveIp ? pickedIp : "";
  const ipGone = ip !== "" && ip !== NEW_ADDRESS && !free.some((item) => item.id === ip);

  const checks = checkListeners(listeners, t);
  const inputs = checks.flatMap((check) => check.input ?? []);
  const valid = networking && choices.ready && name.trim() !== "" && subnet !== undefined && !ipGone && inputs.length === listeners.length;

  const create = useMutation({
    mutationFn: async (body: { name: string; subnetId: string; listeners: LoadBalancerListenerInput[]; ip: string }) => {
      const lb = await api.createLoadBalancer(projectId, { name: body.name, subnetId: body.subnetId, listeners: body.listeners });
      if (!body.ip) {
        return { id: lb.id, attachError: "" };
      }
      // From here on the load balancer exists: a failure is told on its page, where attaching can be tried again.
      try {
        const id = body.ip === NEW_ADDRESS ? (await api.allocateFloatingIp(projectId)).id : body.ip;
        await api.attachFloatingIp(projectId, id, { type: "load_balancer", id: lb.id });
        return { id: lb.id, attachError: "" };
      } catch (error) {
        return { id: lb.id, attachError: errorText(error) };
      }
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId) });
      void queryClient.invalidateQueries({ queryKey: keys.floatingIps(projectId) });
    },
  });

  const update = (key: number, patch: Partial<ListenerDraft>) =>
    setListeners((current) => current.map((item) => (item.key === key ? { ...item, ...patch } : item)));

  function submit(event: FormEvent) {
    event.preventDefault();
    if (!valid || create.isPending) {
      return;
    }
    create.mutate(
      { name: name.trim(), subnetId: subnet.id, listeners: inputs, ip },
      // Passed here so that it does not run when the user has already left the page.
      { onSuccess: ({ id, attachError }) => navigate(projectPath(projectId, `load-balancers/${id}`), { replace: true, state: { attachError } }) },
    );
  }

  const ipLabel = ip === "" ? t.lbFipNone : ip === NEW_ADDRESS ? t.fipNewAddress : free.find((item) => item.id === ip)?.address ?? t.createNotChosen;

  return (
    <form onSubmit={submit} className="stack">
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navLoadBalancers, to: projectPath(projectId, "load-balancers") },
          { label: t.lbCreate },
        ]}
        title={t.lbCreate}
      />
      {!networking && <NetworkingOffNotice />}
      {choices.error && <Alert tone="error">{errorText(choices.error)}</Alert>}
      <fieldset className="fieldset-plain" disabled={create.isPending}>
        <div className="create-layout">
          <div className="stack">
            <Card title={t.vpcCreateBasics}>
              <div className="form-grid">
                <Field label={t.name}>
                  {(id) => <Input id={id} value={name} maxLength={63} onChange={(event) => setName(event.target.value)} required autoFocus />}
                </Field>
                <Field label={t.navVPCs}>
                  {(id) => (
                    <Select
                      id={id}
                      value={network?.id ?? ""}
                      onChange={(event) => {
                        setNetwork(event.target.value);
                        setSubnet(undefined);
                        // Targets are VMs and containers of the VPC.
                        setListeners((current) => current.map((item) => ({ ...item, vmIds: [], containerIds: [] })));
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

            {listeners.map((draft, index) => (
              <ListenerEditor
                key={draft.key}
                title={fill(t.lbListener, { n: index + 1 })}
                name={fill(t.lbListener, { n: index + 1 })}
                action={
                  <IconButton
                    icon={X}
                    label={fill(t.lbListenerRemove, { n: index + 1 })}
                    disabled={listeners.length === 1}
                    onClick={() => setListeners((current) => current.filter((item) => item.key !== draft.key))}
                  />
                }
                draft={draft}
                errors={checks[index].errors}
                targets={choices.targets}
                subnets={choices.subnets.byId}
                loading={!choices.ready && !choices.error}
                onChange={(patch) => update(draft.key, patch)}
              />
            ))}
            <div>
              <Button
                icon={Plus}
                disabled={listeners.length >= MAX_LISTENERS}
                onClick={() => {
                  // Most load balancers send every port to the same VMs, so a new listener starts with the last one's.
                  setListeners((current) => [...current, { ...current[current.length - 1], key: nextKey, port: "", targetPort: "" }]);
                  setNextKey(nextKey + 1);
                }}
              >
                {t.lbListenerAdd}
              </Button>
            </div>
          </div>

          <div className="create-summary">
            <Card title={t.createSummary}>
              <div className="stack">
                <DescriptionList
                  items={[
                    { label: t.navVPCs, value: network?.name ?? t.createNotChosen },
                    { label: t.detailSubnet, value: subnet?.name ?? t.createNotChosen },
                    { label: t.navFloatingIps, value: ipLabel },
                    { label: t.lbListeners, value: listeners.map((item) => item.port.trim() || "-").join(", ") },
                  ]}
                />
                {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
                <Button type="submit" variant="primary" disabled={!valid} loading={create.isPending}>
                  {t.create}
                </Button>
                <Button variant="ghost" onClick={() => navigate(projectPath(projectId, "load-balancers"))}>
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
