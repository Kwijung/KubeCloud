import { useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { Container, RestartPolicy } from "../api";
import { keys } from "../app/queries";
import { fill } from "../format";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Badge } from "../ui";
import type { Tone } from "../ui";
import { BulkDeleteDialog } from "./listParts";
import type { DeleteFailure } from "./listParts";

export const containerStatuses = ["Creating", "Running", "Restarting", "Exited", "Stopping", "Stopped", "Error", "Deleting"] as const;

export function containerStatusText(t: Messages, status: string) {
  const texts: Record<string, string> = {
    Creating: t.ctrStatusCreating,
    Running: t.ctrStatusRunning,
    Restarting: t.ctrStatusRestarting,
    Exited: t.ctrStatusExited,
    Stopping: t.ctrStatusStopping,
    Stopped: t.ctrStatusStopped,
    Error: t.ctrStatusError,
    Deleting: t.ctrStatusDeleting,
  };
  return texts[status] ?? status;
}

const tones: Record<string, Tone> = { Creating: "info", Running: "success", Restarting: "warning", Stopping: "info", Error: "error", Deleting: "info" };

export function ContainerStatus({ status }: { status: string }) {
  const { t } = useI18n();
  return (
    <Badge tone={tones[status] ?? "neutral"} dot>
      {containerStatusText(t, status)}
    </Badge>
  );
}

// containerWhy says in a few words why a container is in its status, or nothing when there is nothing to say.
export function containerWhy(t: Messages, c: Container) {
  if (c.status === "Error") {
    const texts: Record<string, string> = {
      IMAGE_PULL_FAILED: t.ctrImagePullFailedShort,
      START_FAILED: t.ctrStartFailedShort,
      NO_CAPACITY: t.ctrNoCapacityShort,
      DISK_LIMIT: t.ctrDiskLimitShort,
      EVICTED: t.ctrEvictedShort,
      LOST: t.ctrLostShort,
    };
    return texts[c.reason] ?? "";
  }
  if (c.exitCode === null || (c.status !== "Restarting" && c.status !== "Exited")) {
    return "";
  }
  return c.status === "Restarting" && c.restartCount > 0
    ? fill(t.ctrExitCodeTimes, { code: c.exitCode, n: c.restartCount })
    : fill(t.ctrExitCode, { code: c.exitCode });
}

// containerFailure explains the status Error at length.
export function containerFailure(t: Messages, c: Container): { title: string; body?: string } | undefined {
  if (c.status !== "Error") {
    return undefined;
  }
  switch (c.reason) {
    case "IMAGE_PULL_FAILED":
      return { title: t.ctrImagePullFailed, body: fill(t.ctrImagePullFailedBody, { image: c.image }) };
    case "NO_CAPACITY":
      return { title: t.ctrNoCapacity, body: t.ctrNoCapacityBody };
    case "DISK_LIMIT":
      return { title: fill(t.ctrDiskLimit, { size: formatGB(c.diskBytes) }) };
    case "EVICTED":
      return { title: t.ctrEvicted };
    case "LOST":
      return { title: t.ctrLost, body: t.ctrLostBody };
    default:
      // The cluster's words tell which program is missing, for example.
      return { title: t.ctrStartFailed, body: c.message };
  }
}

export function formatGB(bytes: number) {
  const gb = bytes / 1024 ** 3;
  // Two decimals, as sizes come in quarters.
  return gb < 1 ? `${Math.round(gb * 1024)} MB` : `${Number(gb.toFixed(2))} GB`;
}

export function sizeText({ cpuMillis, memoryBytes }: { cpuMillis: number; memoryBytes: number }) {
  return `${cpuMillis / 1000} vCPU · ${formatGB(memoryBytes)}`;
}

export function policyText(t: Messages, policy: RestartPolicy) {
  return { always: t.ctrPolicyAlways, on_failure: t.ctrPolicyOnFailure, never: t.ctrPolicyNever }[policy] ?? policy;
}

export function imageError(t: Messages, image: string) {
  return /\s/.test(image.trim()) ? t.ctrImageSpace : image.includes("://") ? t.ctrImageScheme : "";
}

// What can be done to a container now.
export const canStart = (c: Container) => c.status === "Stopped" || c.status === "Exited";
export const canStop = (c: Container) => ["Creating", "Running", "Restarting", "Error"].includes(c.status);

export function useRefreshContainers(projectId: string) {
  const queryClient = useQueryClient();
  return () => {
    for (const key of [keys.containers, keys.floatingIps, keys.securityGroups, keys.loadBalancers]) {
      void queryClient.invalidateQueries({ queryKey: key(projectId) });
    }
  };
}

export type ContainerAction = "stop" | "restart" | "delete";

export function actionText(t: Messages, action: ContainerAction) {
  return { stop: t.vmStop, restart: t.vmRestart, delete: t.delete }[action];
}

// ContainerActionDialog asks before what loses the files of containers, and does it.
export function ContainerActionDialog({
  projectId,
  action,
  containers,
  onDone,
  onClose,
}: {
  projectId: string;
  action: ContainerAction;
  containers: Container[];
  onDone: (failures: DeleteFailure[]) => void;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const call = { stop: api.stopContainer, restart: api.restartContainer, delete: api.deleteContainer }[action];
  return (
    <BulkDeleteDialog
      noun={t.nounContainer}
      verb={actionText(t, action)}
      message={action === "delete" ? t.ctrDeleteMessage : t.ctrStopMessage}
      picks={containers.map((c) => ({
        id: c.id,
        name: c.name,
        detail: action === "delete" && c.floatingIp ? fill(t.lbDeleteFip, { address: c.floatingIp.address }) : c.image,
      }))}
      remove={(pick) => call(projectId, pick.id)}
      onDone={onDone}
      onClose={onClose}
    />
  );
}
