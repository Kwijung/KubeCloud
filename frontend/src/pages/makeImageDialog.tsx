import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api";
import type { CreateImageRequest, Snapshot, VirtualMachine } from "../api";
import { projectPath } from "../app/Layout";
import { keys, useImages, useSnapshots, useVMs } from "../app/queries";
import { formatBytes, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { Alert, Button, Field, Input, Modal, Select } from "../ui";

const NOW = "";

// MakeImageDialog makes a project image from a VM, now or as of one of its ready root disk snapshots, or from
// one root disk snapshot. Once made, the image list shows it filling.
export function MakeImageDialog({
  projectId,
  vm,
  snapshot,
  onClose,
}: {
  projectId: string;
  vm?: VirtualMachine;
  snapshot?: Snapshot;
  onClose: () => void;
}) {
  const { t, language, errorText } = useI18n();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const images = useImages(projectId);
  const vms = useVMs(projectId);
  const snapshots = useSnapshots(projectId, Boolean(vm));
  const sourceVM = vm ?? vms.data?.find((item) => item.id === snapshot?.vmId);
  const sourceOS = images.data?.find((image) => image.id === sourceVM?.imageId)?.osType ?? "linux";
  const stopped = vm?.status === "Stopped";
  // Newest first: the default for a running VM is its latest snapshot.
  const points = (snapshots.data ?? [])
    .filter((s) => s.source === "rootdisk" && s.vmId === vm?.id && s.status === "Ready")
    .sort((a, b) => b.createdAt.localeCompare(a.createdAt));

  const [name, setName] = useState(() => `${vm?.name ?? snapshot?.vmName ?? snapshot?.name ?? ""}-image`);
  const [osType, setOsType] = useState<string>();
  const [point, setPoint] = useState<string>();
  const chosenPoint = point ?? (vm && !stopped && points.length > 0 ? points[0].id : NOW);
  const blocked = vm && chosenPoint === NOW && !stopped ? t.makeImageStopFirst : undefined;

  const make = useMutation({
    mutationFn: () => {
      const request: CreateImageRequest = { name: name.trim(), osType: osType ?? sourceOS };
      if (snapshot || chosenPoint !== NOW) {
        Object.assign(request, { source: "snapshot", snapshotId: snapshot?.id ?? chosenPoint });
      } else {
        Object.assign(request, { source: "vm", vmId: vm?.id });
      }
      return api.createImage(projectId, request);
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: keys.images(projectId) });
      void queryClient.invalidateQueries({ queryKey: keys.snapshots(projectId) });
      navigate(projectPath(projectId, "images"));
    },
  });
  const valid = name.trim() !== "" && !blocked;

  return (
    <Modal
      title={t.makeImage}
      onClose={() => !make.isPending && onClose()}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={make.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={!valid} loading={make.isPending} onClick={() => make.mutate()}>
            {t.create}
          </Button>
        </>
      }
    >
      <div className="stack">
        <Field label={t.imgName}>
          {(id) => <Input id={id} value={name} disabled={make.isPending} onChange={(event) => setName(event.target.value)} autoComplete="off" />}
        </Field>
        {vm && (
          <Field label={t.makeImageFrom} error={blocked}>
            {(id) => (
              <Select id={id} value={chosenPoint} disabled={make.isPending} onChange={(event) => setPoint(event.target.value)}>
                <option value={NOW}>{t.makeImageNow}</option>
                {points.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name} · {formatDateTime(s.createdAt, language)}
                  </option>
                ))}
              </Select>
            )}
          </Field>
        )}
        <Field label={t.imgOs}>
          {(id) => (
            <Select id={id} value={osType ?? sourceOS} disabled={make.isPending} onChange={(event) => setOsType(event.target.value)}>
              <option value="linux">Linux</option>
              <option value="windows">Windows</option>
            </Select>
          )}
        </Field>
        {snapshot && (
          <Field label={t.imgMinDisk}>
            {(id) => <Input id={id} value={formatBytes(snapshot.sizeBytes)} readOnly />}
          </Field>
        )}
        {make.isError && <Alert tone="error">{errorText(make.error)}</Alert>}
      </div>
    </Modal>
  );
}
