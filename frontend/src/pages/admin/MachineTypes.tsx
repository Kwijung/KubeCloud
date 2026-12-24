import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Pencil, Plus, Trash2 } from "lucide-react";
import type { FormEvent } from "react";
import { useState } from "react";
import { api } from "../../api";
import type { CustomMachineTypeSettings, MachineType } from "../../api";
import { keys, useCustomMachineType } from "../../app/queries";
import { bytesToGib, fill, formatBytes, gibToBytes } from "../../format";
import { useI18n } from "../../i18n";
import { Alert, Button, Card, Empty, Field, IconButton, Input, ListCard, Modal, Spinner, Switch, useSelection } from "../../ui";
import { BulkDeleteDialog, useDeleteFailureText } from "../listParts";

// MachineTypes lists the vCPU, memory and root disk combinations projects pick from when creating a VM.
export function MachineTypes() {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const machineTypes = useQuery({ queryKey: keys.adminMachineTypes, queryFn: api.admin.machineTypes });
  const [editing, setEditing] = useState<MachineType | "new" | null>(null);

  const invalidateMachineTypes = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: keys.adminMachineTypes }),
      queryClient.invalidateQueries({ queryKey: keys.machineTypes }),
    ]);
  const toggle = useMutation({
    mutationFn: (machineType: MachineType) => api.admin.updateMachineType(machineType.id, { enabled: !machineType.enabled }),
    onSettled: invalidateMachineTypes,
  });
  const all = machineTypes.data ?? [];
  const selection = useSelection(all, (machineType) => machineType.id);
  const failureText = useDeleteFailureText();
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState("");

  return (
    <>
      {machineTypes.isError && <Alert tone="error">{errorText(machineTypes.error)}</Alert>}
      {toggle.isError && <Alert tone="error">{errorText(toggle.error)}</Alert>}
      {deleteError && <Alert tone="error">{deleteError}</Alert>}
      <ListCard
        title={t.adminMachineTypes}
        count={machineTypes.isSuccess ? all.length : undefined}
        description={t.adminMachineTypesDesc}
        actions={
          <>
            {/* This list has no search row to hold the count, and one that appears would push the table down. */}
            {selection.picked.length > 0 && <span className="muted small">{fill(t.selectedCount, { n: selection.picked.length })}</span>}
            <Button
              icon={Trash2}
              disabled={selection.picked.length === 0}
              onClick={() => {
                setDeleteError("");
                setDeleting(true);
              }}
            >
              {t.delete}
            </Button>
            <Button icon={Plus} variant="primary" onClick={() => setEditing("new")}>
              {t.adminMachineTypeAdd}
            </Button>
          </>
        }
      >
        {machineTypes.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : all.length === 0 ? (
          <Empty title={t.adminMachineTypeEmpty} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th className="col-check">
                    <input type="checkbox" aria-label={t.vmSelectAll} checked={selection.allPicked} onChange={selection.toggleAll} />
                  </th>
                  <th>{t.adminMachineTypeName}</th>
                  <th>{t.vcpu}</th>
                  <th>{t.memory}</th>
                  <th>{t.createRootDisk}</th>
                  <th>{t.adminMachineTypeInUse}</th>
                  <th>{t.adminMachineTypeToggle}</th>
                  <th className="col-actions">
                    <span className="muted">{t.actions}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {all.map((machineType) => {
                  // Show the new visibility while the change is saved and the list reloads.
                  const enabled = toggle.isPending && toggle.variables?.id === machineType.id ? !machineType.enabled : machineType.enabled;
                  return (
                  <tr key={machineType.id} className={selection.isPicked(machineType) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: machineType.name })}
                        checked={selection.isPicked(machineType)}
                        onChange={() => selection.toggle(machineType)}
                      />
                    </td>
                    <td>
                      <div className="cell-main">
                        <span>{machineType.name}</span>
                        <span className="cell-sub mono">{machineType.id}</span>
                      </div>
                    </td>
                    <td>{machineType.cpu}</td>
                    <td>{formatBytes(machineType.memoryBytes)}</td>
                    <td>{formatBytes(machineType.rootDiskBytes)}</td>
                    <td>{machineType.vmCount ?? 0}</td>
                    <td>
                      <Switch
                        checked={enabled}
                        onChange={() => !toggle.isPending && toggle.mutate(machineType)}
                        label={enabled ? t.adminMachineTypeEnabled : t.adminMachineTypeDisabled}
                      />
                    </td>
                    <td className="col-actions">
                      <IconButton icon={Pencil} label={fill(t.adminMachineTypeEdit, { name: machineType.name })} onClick={() => setEditing(machineType)} />
                    </td>
                  </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      <CustomSizeCard />

      {deleting && (
        <BulkDeleteDialog
          noun={t.nounMachineType}
          message={t.adminMachineTypeDeleteMessage}
          picks={selection.picked.map((machineType) => {
            const n = machineType.vmCount ?? 0;
            return {
              id: machineType.id,
              name: machineType.name,
              detail: `${machineType.cpu} vCPU · ${formatBytes(machineType.memoryBytes)}`,
              skip: n > 0 ? fill(t.imgSkipVms, { n }) : undefined,
            };
          })}
          skipTitle={t.adminMachineTypeSkipTitle}
          skipBody={t.adminMachineTypeSkipBody}
          remove={(pick) => api.admin.deleteMachineType(pick.id)}
          onClose={() => setDeleting(false)}
          onDone={(failures) => {
            setDeleting(false);
            setDeleteError(failureText(failures));
            selection.clear();
            void invalidateMachineTypes();
          }}
        />
      )}

      {editing && (
        <MachineTypeDialog
          machineType={editing === "new" ? undefined : editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            void invalidateMachineTypes();
          }}
        />
      )}
    </>
  );
}

function MachineTypeDialog({ machineType, onClose, onSaved }: { machineType?: MachineType; onClose: () => void; onSaved: () => void }) {
  const { t, errorText } = useI18n();
  const [name, setName] = useState(machineType?.name ?? "");
  const [cpu, setCpu] = useState(String(machineType?.cpu ?? 1));
  const [memory, setMemory] = useState(machineType ? bytesToGib(machineType.memoryBytes) : "1");
  const [disk, setDisk] = useState(machineType ? bytesToGib(machineType.rootDiskBytes) : "10");
  // A machine type in use keeps its size: running VMs were sized by it.
  const locked = (machineType?.vmCount ?? 0) > 0;
  const save = useMutation({
    mutationFn: () => {
      const input = { name: name.trim(), cpu: Number(cpu), memoryBytes: gibToBytes(memory), rootDiskBytes: gibToBytes(disk) };
      if (!machineType) {
        return api.admin.createMachineType(input);
      }
      return api.admin.updateMachineType(machineType.id, locked ? { name: input.name } : input);
    },
    onSuccess: onSaved,
  });
  const valid = name.trim() !== "" && Number(cpu) >= 1 && Number(memory) > 0 && Number(disk) > 0;

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !save.isPending) {
      save.mutate();
    }
  }

  return (
    <Modal
      title={machineType ? fill(t.adminMachineTypeEdit, { name: machineType.name }) : t.adminMachineTypeAdd}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose}>{t.cancel}</Button>
          <Button type="submit" form="machine-type-form" variant="primary" disabled={!valid} loading={save.isPending}>
            {t.save}
          </Button>
        </>
      }
    >
      <form id="machine-type-form" className="stack" onSubmit={submit}>
        {locked && <Alert tone="info">{t.adminMachineTypeInUseNote}</Alert>}
        <Field label={t.adminMachineTypeName}>
          {(id) => <Input id={id} value={name} placeholder="medium" onChange={(event) => setName(event.target.value)} />}
        </Field>
        <div className="form-grid">
          <Field label={t.adminMachineTypeCpu}>
            {(id) => <Input id={id} type="number" min={1} step={1} value={cpu} disabled={locked} onChange={(event) => setCpu(event.target.value)} />}
          </Field>
          <Field label={t.adminMachineTypeMemory}>
            {(id) => (
              <Input id={id} type="number" min={0.25} step={0.25} value={memory} disabled={locked} onChange={(event) => setMemory(event.target.value)} />
            )}
          </Field>
          <Field label={t.adminMachineTypeDisk}>
            {(id) => <Input id={id} type="number" min={1} step={1} value={disk} disabled={locked} onChange={(event) => setDisk(event.target.value)} />}
          </Field>
        </div>
        {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
      </form>
    </Modal>
  );
}

// CustomSizeCard sets whether users may enter a VM size instead of picking a machine type, and the limits.
function CustomSizeCard() {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const settings = useCustomMachineType();
  if (!settings.data) {
    return (
      <Card title={t.adminCustomTitle} description={t.adminCustomDesc}>
        {settings.isError ? <Alert tone="error">{errorText(settings.error)}</Alert> : <Spinner label={t.loading} />}
      </Card>
    );
  }
  return (
    <CustomSizeForm
      key={JSON.stringify(settings.data)}
      initial={settings.data}
      onSaved={() => queryClient.invalidateQueries({ queryKey: keys.customMachineType })}
    />
  );
}

function CustomSizeForm({ initial, onSaved }: { initial: CustomMachineTypeSettings; onSaved: () => void }) {
  const { t, errorText } = useI18n();
  const [enabled, setEnabled] = useState(initial.enabled);
  const [maxCpu, setMaxCpu] = useState(String(initial.maxCpu));
  const [maxMemory, setMaxMemory] = useState(bytesToGib(initial.maxMemoryBytes));
  const [maxDisk, setMaxDisk] = useState(bytesToGib(initial.maxRootDiskBytes));
  // A field left as shown keeps its stored bytes: the GiB text is rounded to 2 decimals.
  const asBytes = (text: string, stored: number) => (text === bytesToGib(stored) ? stored : gibToBytes(text));
  const next = {
    enabled,
    maxCpu: Number(maxCpu),
    maxMemoryBytes: asBytes(maxMemory, initial.maxMemoryBytes),
    maxRootDiskBytes: asBytes(maxDisk, initial.maxRootDiskBytes),
  };
  const save = useMutation({ mutationFn: () => api.admin.updateCustomMachineType(next), onSuccess: onSaved });
  // The ranges the API accepts for any VM size.
  const cpuOk = Number.isInteger(next.maxCpu) && next.maxCpu >= 1 && next.maxCpu <= 64;
  const memoryOk = next.maxMemoryBytes >= 128 * 1024 ** 2 && next.maxMemoryBytes <= 512 * 1024 ** 3;
  const diskOk = next.maxRootDiskBytes >= 1024 ** 3 && next.maxRootDiskBytes <= 4096 * 1024 ** 3;
  const valid = cpuOk && memoryOk && diskOk;
  const changed =
    next.enabled !== initial.enabled ||
    next.maxCpu !== initial.maxCpu ||
    next.maxMemoryBytes !== initial.maxMemoryBytes ||
    next.maxRootDiskBytes !== initial.maxRootDiskBytes;

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && changed && !save.isPending) {
      save.mutate();
    }
  }

  return (
    <Card
      title={t.adminCustomTitle}
      description={t.adminCustomDesc}
      actions={<Switch checked={enabled} onChange={setEnabled} label={t.adminCustomAllow} />}
    >
      <form className="stack" onSubmit={submit} aria-label={t.adminCustomTitle}>
        <div className="form-grid">
          <Field label={t.adminCustomMaxCpu} hint="1 ~ 64" error={cpuOk ? undefined : t.createCustomOutOfRange}>
            {(id) => <Input id={id} type="number" min={1} step={1} value={maxCpu} onChange={(event) => setMaxCpu(event.target.value)} />}
          </Field>
          <Field label={t.adminCustomMaxMemory} hint="0.125 ~ 512" error={memoryOk ? undefined : t.createCustomOutOfRange}>
            {(id) => <Input id={id} type="number" min={0.125} step={0.125} value={maxMemory} onChange={(event) => setMaxMemory(event.target.value)} />}
          </Field>
          <Field label={t.adminCustomMaxDisk} hint="1 ~ 4096" error={diskOk ? undefined : t.createCustomOutOfRange}>
            {(id) => <Input id={id} type="number" min={1} step={1} value={maxDisk} onChange={(event) => setMaxDisk(event.target.value)} />}
          </Field>
        </div>
        {enabled && <Alert tone="warning">{t.adminCustomWarning}</Alert>}
        {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
        <div className="form-actions">
          <Button type="submit" variant="primary" disabled={!valid || !changed} loading={save.isPending}>
            {t.save}
          </Button>
        </div>
      </form>
    </Card>
  );
}
