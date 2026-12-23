import { Plus } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import type { VirtualMachine, Volume } from "../api";
import { projectPath } from "../app/Layout";
import { useVolumes } from "../app/queries";
import { fill, formatBytes } from "../format";
import { useI18n } from "../i18n";
import { AttachVolumeDialog, DetachDialog, MAX_VOLUMES_PER_VM, MountGuide, VolumeStatus } from "./volumeParts";
import { Alert, Badge, Button, Card, Spinner } from "../ui";

// VolumesTab lists a VM's root disk and attached volumes, with where each shows up in the guest.
// rootImport is the root disk's image import progress while it is not done yet.
export function VolumesTab({
  projectId,
  vm,
  rootSize,
  imageName,
  rootImport,
}: {
  projectId: string;
  vm: VirtualMachine;
  rootSize: string;
  imageName: string;
  rootImport: string;
}) {
  const { t, errorText } = useI18n();
  const volumes = useVolumes(projectId);
  const [attaching, setAttaching] = useState(false);
  const [detaching, setDetaching] = useState<Volume | undefined>();
  const attached = (volumes.data ?? []).filter((v) => v.vmId === vm.id);
  const full = attached.length >= MAX_VOLUMES_PER_VM;

  return (
    <div className="stack">
      <Card
        title={
          <span className="row">
            {t.volDisks} <span className="muted">({attached.length + 1})</span>
          </span>
        }
        description={t.volDisksHint}
        actions={
          <Button variant="primary" icon={Plus} disabled={full || !volumes.isSuccess} title={full ? t.volLimitReached : undefined} onClick={() => setAttaching(true)}>
            {t.volAttachVolume}
          </Button>
        }
        flush
      >
        {volumes.isError && (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(volumes.error)}</Alert>
          </div>
        )}
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t.name}</th>
                <th>{t.status}</th>
                <th className="num">{t.volSize}</th>
                <th>{t.volDevicePath}</th>
                <th>
                  <span className="sr-only">{t.actions}</span>
                </th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <td>
                  <strong>{t.volRootDisk}</strong> <span className="cell-sub">{fill(t.volRootImage, { name: imageName })}</span>
                </td>
                <td>
                  {rootImport ? (
                    <Badge tone="info" dot>
                      {t.detailDiskImport} · {rootImport}
                    </Badge>
                  ) : (
                    <Badge>{t.volStatusInUse}</Badge>
                  )}
                </td>
                <td className="num">{rootSize}</td>
                <td className="mono small">/dev/vda</td>
                <td />
              </tr>
              {attached.map((v) => (
                <tr key={v.id}>
                  <td>
                    <Link to={projectPath(projectId, `volumes/${v.id}`)}>{v.name}</Link>
                  </td>
                  <td>
                    <VolumeStatus volume={v} />
                  </td>
                  <td className="num">{formatBytes(v.sizeBytes)}</td>
                  <td className="mono small" style={{ overflowWrap: "anywhere" }}>
                    {v.devicePath}
                  </td>
                  <td className="num">
                    <Button size="sm" variant="ghost" onClick={() => setDetaching(v)}>
                      {t.volDetach}
                    </Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {volumes.isLoading && (
          <div style={{ padding: 16 }}>
            <Spinner label={t.loading} />
          </div>
        )}
      </Card>

      <MountGuide volumes={attached.filter((v) => v.status === "InUse")} />

      {attaching && <AttachVolumeDialog projectId={projectId} vm={vm} volumes={volumes.data ?? []} onClose={() => setAttaching(false)} />}
      {detaching && <DetachDialog projectId={projectId} volume={detaching} vmName={vm.name} onClose={() => setDetaching(undefined)} />}
    </div>
  );
}
