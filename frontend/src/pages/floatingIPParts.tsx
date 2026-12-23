import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api } from "../api";
import type { FloatingIP } from "../api";
import { keys, useAllSubnets, useFloatingIPs, useNetworks, useVMs } from "../app/queries";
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

// useRefreshFloatingIPs reloads the floating IPs and the VMs that show them.
function useRefreshFloatingIPs(projectId: string) {
  const queryClient = useQueryClient();
  return () => {
    void queryClient.invalidateQueries({ queryKey: keys.floatingIps(projectId) });
    void queryClient.invalidateQueries({ queryKey: ["vm", projectId] });
  };
}

// useDetachFloatingIP asks first, then detaches.
export function useDetachFloatingIP(projectId: string) {
  const { t } = useI18n();
  const confirm = useConfirm();
  const refresh = useRefreshFloatingIPs(projectId);
  const detach = useMutation({ mutationFn: (id: string) => api.detachFloatingIp(projectId, id), onSettled: refresh });
  async function ask(ip: { id: string; address: string }, vmName: string) {
    const ok = await confirm({
      title: t.fipDetachTitle,
      message: fill(t.fipDetachMessage, { name: vmName, address: ip.address }),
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

// AttachToVMDialog attaches a floating IP to a VM the user picks: a running one on a public subnet without one.
export function AttachToVMDialog({ projectId, ip, onClose }: { projectId: string; ip: FloatingIP; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const vms = useVMs(projectId);
  const networks = useNetworks(projectId);
  const subnets = useAllSubnets(projectId, networks.data);
  const ips = useFloatingIPs(projectId);
  const refresh = useRefreshFloatingIPs(projectId);
  const [picked, setPicked] = useState<string>();
  const targets = (vms.data ?? []).filter(
    (vm) =>
      vm.status === "Running" &&
      subnets.byId.get(vm.subnetId ?? "")?.type === "public" &&
      !(ips.data ?? []).some((other) => other.target?.id === vm.id),
  );
  // A picked VM that can no longer be attached to clears the choice: another one must not take its place.
  const vmId = targets.some((vm) => vm.id === (picked ?? targets[0]?.id)) ? picked ?? targets[0].id : "";
  const attach = useMutation({
    mutationFn: () => api.attachFloatingIp(projectId, ip.id, vmId),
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
          <Button variant="primary" disabled={vmId === ""} loading={attach.isPending} onClick={() => attach.mutate()}>
            {t.fipAttach}
          </Button>
        </>
      }
    >
      <div className="stack">
        {loadError ? (
          <Alert tone="error">{errorText(loadError)}</Alert>
        ) : !loading && targets.length === 0 ? (
          <Alert tone="warning">{t.fipNoTargets}</Alert>
        ) : (
          <>
            <Field label={t.vpcVms}>
              {(id) => (
                <Select id={id} value={vmId} disabled={loading || attach.isPending} onChange={(event) => setPicked(event.target.value)}>
                  {vmId === "" && <option value="">{t.createNotChosen}</option>}
                  {targets.map((vm) => {
                    const subnet = subnets.byId.get(vm.subnetId ?? "");
                    const network = networks.data?.find((item) => item.id === subnet?.networkId);
                    return (
                      <option key={vm.id} value={vm.id}>
                        {vm.name} · {network?.name} / {subnet?.name}
                      </option>
                    );
                  })}
                </Select>
              )}
            </Field>
            <Alert tone="warning">{t.fipFirstWarning}</Alert>
          </>
        )}
        {attach.isError && <Alert tone="error">{errorText(attach.error)}</Alert>}
      </div>
    </Modal>
  );
}

// AttachToThisVMDialog attaches a free floating IP, or a new one, to the VM whose page it is on.
export function AttachToThisVMDialog({ projectId, vmId, onClose }: { projectId: string; vmId: string; onClose: () => void }) {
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
      return api.attachFloatingIp(projectId, id, vmId);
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
        <Alert tone="warning">{t.fipFirstWarning}</Alert>
        {ips.isError && <Alert tone="error">{errorText(ips.error)}</Alert>}
        {attach.isError && <Alert tone="error">{errorText(attach.error)}</Alert>}
      </div>
    </Modal>
  );
}
