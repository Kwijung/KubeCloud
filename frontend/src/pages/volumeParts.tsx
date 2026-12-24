import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Check, ChevronDown, ChevronUp, Copy } from "lucide-react";
import { useState } from "react";
import { api } from "../api";
import type { VirtualMachine, Volume } from "../api";
import { keys } from "../app/queries";
import { fill, formatBytes } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Alert, Badge, Button, Field, Input, Modal, Segmented, Select } from "../ui";
import type { Tone } from "../ui";

export const MAX_VOLUMES_PER_VM = 8;

const volumeName = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

// The same name and size rules the API applies.
export function volumeNameError(t: Messages, name: string): string | undefined {
  return name.trim() === "" || volumeName.test(name.trim()) ? undefined : t.volNameInvalid;
}

export function volumeSizeError(t: Messages, size: string): string | undefined {
  const n = Number(size);
  return Number.isInteger(n) && n >= 1 && n <= 1024 ? undefined : t.volSizeInvalid;
}

export function volumeStatusText(t: Messages, status: string): string {
  const key = `volStatus${status}` as keyof Messages;
  return key in t ? t[key] : status;
}

export function volumeTone(status: string): Tone {
  switch (status) {
    case "InUse":
      return "success";
    case "Creating":
    case "Attaching":
    case "Detaching":
    case "Reverting":
      return "info";
    case "Failed":
      return "error";
    case "Missing":
      return "warning";
    default:
      return "neutral";
  }
}

export function VolumeStatus({ volume }: { volume: Volume }) {
  const { t } = useI18n();
  return (
    <Badge tone={volumeTone(volume.status)} dot title={volume.statusMessage}>
      {volumeStatusText(t, volume.status)}
    </Badge>
  );
}

// useVolumeRefresh reloads everything a volume change shows up in.
export function useVolumeRefresh(projectId: string) {
  const queryClient = useQueryClient();
  return () => {
    void queryClient.invalidateQueries({ queryKey: keys.volumes(projectId) });
    void queryClient.invalidateQueries({ queryKey: ["vm", projectId] });
  };
}

function vmOptionLabel(t: Messages, statusText: (s: string) => string, vm: VirtualMachine, volumes: Volume[]) {
  return fill(t.volVmOption, { name: vm.name, status: statusText(vm.status), n: volumes.filter((v) => v.vmId === vm.id).length });
}

// NewVolumeFields are the name and size inputs of a new volume.
function NewVolumeFields({
  name,
  size,
  onName,
  onSize,
  showErrors,
}: {
  name: string;
  size: string;
  onName: (value: string) => void;
  onSize: (value: string) => void;
  showErrors: boolean;
}) {
  const { t } = useI18n();
  return (
    <>
      <Field label={t.name} hint={t.volNameHint} error={volumeNameError(t, name)}>
        {(id) => <Input id={id} value={name} onChange={(event) => onName(event.target.value)} placeholder="data-01" autoComplete="off" />}
      </Field>
      <Field label={t.volSizeGiB} hint={t.volSizeHint} error={showErrors || size !== "" ? volumeSizeError(t, size) : undefined}>
        {(id) => <Input id={id} type="number" min={1} max={1024} value={size} onChange={(event) => onSize(event.target.value)} />}
      </Field>
    </>
  );
}

// CreateVolumeDialog creates a volume and, when a VM is picked, attaches it.
export function CreateVolumeDialog({
  projectId,
  vms,
  volumes,
  onClose,
  onCreated,
}: {
  projectId: string;
  vms: VirtualMachine[];
  volumes: Volume[];
  onClose: () => void;
  onCreated: (volume: Volume) => void;
}) {
  const { t, statusText, errorText } = useI18n();
  const refresh = useVolumeRefresh(projectId);
  const [name, setName] = useState("");
  const [size, setSize] = useState("20");
  const [vmId, setVmId] = useState("");
  const create = useMutation({
    mutationFn: () => api.createVolume(projectId, { name: name.trim(), sizeGiB: Number(size), vmId: vmId || undefined }),
    onSuccess: (volume) => {
      refresh();
      onCreated(volume);
    },
    onError: refresh,
  });
  const valid = name.trim() !== "" && !volumeNameError(t, name) && !volumeSizeError(t, size);
  const full = (vm: VirtualMachine) => volumes.filter((v) => v.vmId === vm.id).length >= MAX_VOLUMES_PER_VM;
  return (
    <Modal
      title={t.volCreate}
      onClose={() => !create.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={create.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!valid} loading={create.isPending} onClick={() => create.mutate()}>
            {t.create}
          </Button>
        </>
      }
    >
      <div className="stack">
        <NewVolumeFields name={name} size={size} onName={setName} onSize={setSize} showErrors={false} />
        <Field label={t.volAttachTo}>
          {(id) => (
            <Select id={id} value={vmId} onChange={(event) => setVmId(event.target.value)}>
              <option value="">{t.volAttachLater}</option>
              {vms.map((vm) => (
                <option key={vm.id} value={vm.id} disabled={full(vm)}>
                  {vmOptionLabel(t, statusText, vm, volumes)}
                </option>
              ))}
            </Select>
          )}
        </Field>
        {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
      </div>
    </Modal>
  );
}

// AttachToVMDialog attaches one volume to a VM the user picks.
export function AttachToVMDialog({
  projectId,
  volume,
  vms,
  volumes,
  onClose,
}: {
  projectId: string;
  volume: Volume;
  vms: VirtualMachine[];
  volumes: Volume[];
  onClose: () => void;
}) {
  const { t, statusText, errorText } = useI18n();
  const refresh = useVolumeRefresh(projectId);
  const full = (vm: VirtualMachine) => volumes.filter((v) => v.vmId === vm.id).length >= MAX_VOLUMES_PER_VM;
  const [vmId, setVmId] = useState(vms.find((vm) => !full(vm))?.id ?? "");
  const attach = useMutation({
    mutationFn: () => api.attachVolume(projectId, volume.id, vmId),
    onSuccess: () => {
      refresh();
      onClose();
    },
    onError: refresh,
  });
  return (
    <Modal
      title={fill(t.volAttachTitle, { name: volume.name })}
      onClose={() => !attach.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={attach.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!vmId} loading={attach.isPending} onClick={() => attach.mutate()}>
            {t.volAttachSubmit}
          </Button>
        </>
      }
    >
      <div className="stack">
        {vms.length === 0 ? (
          <Alert tone="info">{t.volNoVms}</Alert>
        ) : (
          <Field label={t.nounVm} hint={t.volAttachHint}>
            {(id) => (
              <Select id={id} value={vmId} onChange={(event) => setVmId(event.target.value)}>
                {vms.map((vm) => (
                  <option key={vm.id} value={vm.id} disabled={full(vm)}>
                    {vmOptionLabel(t, statusText, vm, volumes)}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
        {attach.isError && <Alert tone="error">{errorText(attach.error)}</Alert>}
      </div>
    </Modal>
  );
}

// AttachVolumeDialog attaches an available volume, or a new one, to a given VM.
export function AttachVolumeDialog({
  projectId,
  vm,
  volumes,
  onClose,
}: {
  projectId: string;
  vm: VirtualMachine;
  volumes: Volume[];
  onClose: () => void;
}) {
  const { t, errorText } = useI18n();
  const refresh = useVolumeRefresh(projectId);
  const free = volumes.filter((v) => !v.vmId && v.status === "Available");
  const [mode, setMode] = useState<"existing" | "new">(free.length > 0 ? "existing" : "new");
  const [volumeId, setVolumeId] = useState(free[0]?.id ?? "");
  const [name, setName] = useState("");
  const [size, setSize] = useState("20");
  const run = useMutation({
    mutationFn: async () => {
      if (mode === "existing") {
        await api.attachVolume(projectId, volumeId, vm.id);
      } else {
        await api.createVolume(projectId, { name: name.trim(), sizeGiB: Number(size), vmId: vm.id });
      }
    },
    onSuccess: () => {
      refresh();
      onClose();
    },
    onError: refresh,
  });
  const valid = mode === "existing" ? volumeId !== "" : name.trim() !== "" && !volumeNameError(t, name) && !volumeSizeError(t, size);
  return (
    <Modal
      title={t.volAttachVolume}
      onClose={() => !run.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={run.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!valid} loading={run.isPending} onClick={() => run.mutate()}>
            {mode === "new" ? t.volCreateAndAttach : t.volAttachSubmit}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Segmented
          label={t.volAttachVolume}
          name="attach-mode"
          value={mode}
          onChange={setMode}
          options={[
            { value: "existing", label: t.volModeExisting },
            { value: "new", label: t.volModeNew },
          ]}
        />
        {mode === "existing" ? (
          free.length === 0 ? (
            <Alert tone="info">{t.volNoFree}</Alert>
          ) : (
            <Field label={t.volFree} hint={t.volFreeHint}>
              {(id) => (
                <Select id={id} value={volumeId} onChange={(event) => setVolumeId(event.target.value)}>
                  {free.map((v) => (
                    <option key={v.id} value={v.id}>
                      {v.name} · {formatBytes(v.sizeBytes)}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
          )
        ) : (
          <NewVolumeFields name={name} size={size} onName={setName} onSize={setSize} showErrors={false} />
        )}
        {run.isError && <Alert tone="error">{errorText(run.error)}</Alert>}
      </div>
    </Modal>
  );
}

// DetachDialog warns to unmount first, then detaches.
export function DetachDialog({ projectId, volume, vmName, onClose }: { projectId: string; volume: Volume; vmName: string; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const refresh = useVolumeRefresh(projectId);
  const detach = useMutation({
    mutationFn: () => api.detachVolume(projectId, volume.id),
    onSuccess: () => {
      refresh();
      onClose();
    },
    onError: refresh,
  });
  return (
    <Modal
      title={fill(t.volDetachTitle, { name: volume.name })}
      onClose={() => !detach.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={detach.isPending}>
            {t.cancel}
          </Button>
          <Button variant="danger" loading={detach.isPending} onClick={() => detach.mutate()}>
            {t.volDetach}
          </Button>
        </>
      }
    >
      <div className="stack">
        <p style={{ margin: 0 }}>{fill(t.volDetachMessage, { vm: vmName })}</p>
        <Alert tone="warning" title={t.volDetachWarnTitle}>
          {t.volDetachWarn}
        </Alert>
        {detach.isError && <Alert tone="error">{errorText(detach.error)}</Alert>}
      </div>
    </Modal>
  );
}

export function guideCommands(t: Messages, volume: Volume): string {
  const dev = volume.devicePath ?? "";
  const mnt = `/mnt/${volume.name}`;
  return [
    t.volGuide1,
    "lsblk",
    "",
    t.volGuide2,
    // blkid succeeds when the disk already has a file system, so a volume with data is never reformatted.
    `sudo blkid ${dev} || sudo mkfs.ext4 ${dev}`,
    "",
    t.volGuide3,
    `sudo mkdir -p ${mnt}`,
    `sudo mount ${dev} ${mnt}`,
    `df -h ${mnt}`,
    "",
    t.volGuide4,
    `echo '${dev} ${mnt} ext4 defaults,nofail 0 2' | sudo tee -a /etc/fstab`,
  ].join("\n");
}

// MountGuide shows, for one of the attached volumes, the commands to format and mount it in the guest.
export function MountGuide({ volumes }: { volumes: Volume[] }) {
  const { t } = useI18n();
  // Collapsed until asked for, so its commands are not copied by habit.
  const [open, setOpen] = useState(false);
  const [pickedId, setPickedId] = useState("");
  const [copied, setCopied] = useState(false);
  const volume = volumes.find((v) => v.id === pickedId) ?? volumes[0];
  if (!volume) {
    return null;
  }
  const commands = guideCommands(t, volume);
  return (
    <section className="card">
      <div className="card-body stack">
        <button type="button" className="guide-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
          <span className="cell-main">
            <strong>{t.volGuideTitle}</strong>
            <span className="cell-sub">{t.volGuideSub}</span>
          </span>
          {open ? <ChevronUp size={18} aria-hidden /> : <ChevronDown size={18} aria-hidden />}
        </button>
        {open && (
          <>
            {volumes.length > 1 && (
              <Field label={t.nounVolume}>
                {(id) => (
                  <Select id={id} value={volume.id} onChange={(event) => setPickedId(event.target.value)} style={{ maxWidth: 280 }}>
                    {volumes.map((v) => (
                      <option key={v.id} value={v.id}>
                        {v.name} · {formatBytes(v.sizeBytes)}
                      </option>
                    ))}
                  </Select>
                )}
              </Field>
            )}
            <Alert tone="warning" title={t.volGuideWarnTitle}>
              {t.volGuideWarn}
            </Alert>
            <div className="guide-code">
              <pre className="boot-log" data-testid="mount-guide">
                {commands}
              </pre>
              <Button
                size="sm"
                icon={copied ? Check : Copy}
                onClick={() => {
                  void navigator.clipboard?.writeText(commands).then(() => {
                    setCopied(true);
                    window.setTimeout(() => setCopied(false), 1500);
                  });
                }}
              >
                {copied ? t.copied : t.copy}
              </Button>
            </div>
          </>
        )}
      </div>
    </section>
  );
}
