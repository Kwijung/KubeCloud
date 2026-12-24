import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import type { FloatingIP, FloatingIPTargetType } from "../api";
import { keys, useAllSubnets, useFloatingIPs, useLoadBalancers, useNetworks, useVMs } from "../app/queries";
import { fill } from "../format";
import { statusTone, useI18n } from "../i18n";
import { Alert, Badge, Button, Field, Modal, Select, useConfirm } from "../ui";

export function FloatingIPStatus({ status }: { status: string }) {
  const { t, statusText } = useI18n();
  const text = { Available: t.fipStatusAvailable, Provisioning: t.fipStatusProvisioning, Ready: t.fipStatusReady }[status];
  return (
    <Badge tone={status === "Available" ? "neutral" : statusTone(status)} dot>
      {text ?? statusText(status)}
    </Badge>
  );
}

// useRefreshFloatingIPs reloads the floating IPs and the VMs and load balancers that show them.
function useRefreshFloatingIPs(projectId: string) {
  const queryClient = useQueryClient();
  return () => {
    void queryClient.invalidateQueries({ queryKey: keys.floatingIps(projectId) });
    void queryClient.invalidateQueries({ queryKey: ["vm", projectId] });
    void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId) });
  };
}

// useDetachFloatingIP asks first, then detaches.
export function useDetachFloatingIP(projectId: string) {
  const { t } = useI18n();
  const confirm = useConfirm();
  const refresh = useRefreshFloatingIPs(projectId);
  const detach = useMutation({ mutationFn: (id: string) => api.detachFloatingIp(projectId, id), onSettled: refresh });
  async function ask(ip: { id: string; address: string }, targetName: string) {
    const ok = await confirm({
      title: t.fipDetachTitle,
      message: fill(t.fipDetachMessage, { name: targetName, address: ip.address }),
      confirmLabel: t.fipDetach,
      cancelLabel: t.cancel,
      danger: true,
    });
    if (ok) {
      detach.mutate(ip.id);
    }
  }
  return { ask, detach };
}

// AttachDialog attaches a floating IP to what the user picks: a running VM or a load balancer that is on a public
// subnet and has none.
export function AttachDialog({ projectId, ip, onClose }: { projectId: string; ip: FloatingIP; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const vms = useVMs(projectId);
  const loadBalancers = useLoadBalancers(projectId);
  const networks = useNetworks(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const ips = useFloatingIPs(projectId);
  const refresh = useRefreshFloatingIPs(projectId);
  const [picked, setPicked] = useState<string>();
  const free = (item: { id: string; subnetId?: string }) =>
    subnets.byId.get(item.subnetId ?? "")?.type === "public" && !(ips.data ?? []).some((other) => other.target?.id === item.id);
  const place = (subnetId?: string) => {
    const subnet = subnets.byId.get(subnetId ?? "");
    return `${networks.data?.find((item) => item.id === subnet?.networkId)?.name} / ${subnet?.name}`;
  };
  const vmTargets = (vms.data ?? []).filter((vm) => vm.status === "Running" && free(vm));
  const lbTargets = (loadBalancers.data ?? []).filter((lb) => lb.status !== "Deleting" && free(lb));
  const targets = [...vmTargets, ...lbTargets];
  // A picked target that can no longer be attached to clears the choice: another one must not take its place.
  const targetId = targets.some((target) => target.id === (picked ?? targets[0]?.id)) ? picked ?? targets[0].id : "";
  const type: FloatingIPTargetType = lbTargets.some((lb) => lb.id === targetId) ? "load_balancer" : "vm";
  const attach = useMutation({
    mutationFn: () => api.attachFloatingIp(projectId, ip.id, { type, id: targetId }),
    onSuccess: onClose,
    onSettled: refresh,
  });
  const loading = vms.isLoading || networks.isLoading || subnets.loading || ips.isLoading;
  const loadError = vms.error ?? networks.error ?? subnets.error ?? ips.error;
  return (
    <Modal
      title={fill(t.fipAttachTitle, { address: ip.address })}
      onClose={() => !attach.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={attach.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={targetId === ""} loading={attach.isPending} onClick={() => attach.mutate()}>
            {t.fipAttach}
          </Button>
        </>
      }
    >
      <div className="stack">
        {loadError ? (
          <Alert tone="error">{errorText(loadError)}</Alert>
        ) : !loading && loadBalancers.isSuccess && targets.length === 0 ? (
          <Alert tone="warning">{t.fipNoTargets}</Alert>
        ) : (
          <>
            <Field label={t.fipTarget}>
              {(id) => (
                <Select id={id} value={targetId} disabled={loading || attach.isPending} onChange={(event) => setPicked(event.target.value)}>
                  {targetId === "" && <option value="">{t.createNotChosen}</option>}
                  {[
                    { label: t.vpcVms, items: vmTargets },
                    { label: t.navLoadBalancers, items: lbTargets },
                  ].map(
                    (group) =>
                      group.items.length > 0 && (
                        <optgroup key={group.label} label={group.label}>
                          {group.items.map((item) => (
                            <option key={item.id} value={item.id}>
                              {item.name} · {place(item.subnetId)}
                            </option>
                          ))}
                        </optgroup>
                      ),
                  )}
                </Select>
              )}
            </Field>
            {/* Attaching to a VM works all the same. */}
            {loadBalancers.isError && <Alert tone="error">{errorText(loadBalancers.error)}</Alert>}
            {type === "vm" && targetId !== "" && <Alert tone="warning">{t.fipFirstWarning}</Alert>}
          </>
        )}
        {attach.isError && <Alert tone="error">{errorText(attach.error)}</Alert>}
      </div>
    </Modal>
  );
}

// AttachToThisDialog attaches a free floating IP, or a new one, to the VM or load balancer whose page it is on.
export function AttachToThisDialog({
  projectId,
  target,
  onClose,
}: {
  projectId: string;
  target: { type: FloatingIPTargetType; id: string };
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const ips = useFloatingIPs(projectId);
  const refresh = useRefreshFloatingIPs(projectId);
  // Undefined until the user picks: a free address, or a new one when there is none.
  const [picked, setPicked] = useState<string>();
  const free = (ips.data ?? []).filter((ip) => !ip.target);
  const ipId = picked !== undefined && (picked === "" || free.some((ip) => ip.id === picked)) ? picked : free[0]?.id ?? "";
  const attach = useMutation({
    mutationFn: async () => {
      let id = ipId;
      if (id === "") {
        const allocated = await api.allocateFloatingIp(projectId);
        id = allocated.id;
        // Attaching can still fail: a retry then uses this address instead of allocating another.
        await queryClient.cancelQueries({ queryKey: keys.floatingIps(projectId) });
        queryClient.setQueryData<FloatingIP[]>(keys.floatingIps(projectId), (list) => [...(list ?? []), allocated]);
        setPicked(id);
      }
      return api.attachFloatingIp(projectId, id, target);
    },
    onSuccess: onClose,
    onSettled: refresh,
  });
  return (
    <Modal
      title={fill(t.fipAttachTitle, { address: t.nounFloatingIp })}
      onClose={() => !attach.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={attach.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!ips.isSuccess} loading={attach.isPending} onClick={() => attach.mutate()}>
            {t.fipAttach}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label={t.fipPickAddress}>
          {(id) => (
            <Select id={id} value={ipId} disabled={attach.isPending} onChange={(event) => setPicked(event.target.value)}>
              {free.map((ip) => (
                <option key={ip.id} value={ip.id}>
                  {ip.address}
                </option>
              ))}
              <option value="">{t.fipNewAddress}</option>
            </Select>
          )}
        </Field>
        {target.type === "vm" && <Alert tone="warning">{t.fipFirstWarning}</Alert>}
        {ips.isError && <Alert tone="error">{errorText(ips.error)}</Alert>}
        {attach.isError && <Alert tone="error">{errorText(attach.error)}</Alert>}
      </div>
    </Modal>
  );
}
