import { useMutation } from "@tanstack/react-query";
import { Play, RotateCw, Square, Trash2 } from "lucide-react";
import type { FormEvent } from "react";
import { useEffect, useState } from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { api, ApiError } from "../api";
import type { Container } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { useContainer, useFloatingIPsOn, useSecurityGroups } from "../app/queries";
import { joinCommand } from "../command";
import { fill, formatDateTime } from "../format";
import { useI18n } from "../i18n";
import { Alert, Button, Card, DescriptionList, Empty, Field, Input, Modal, PageHeader, Spinner, Tabs } from "../ui";
import { ContainerConsole, ContainerLogs } from "./ContainerConsole";
import {
  canStart,
  canStop,
  ContainerActionDialog,
  containerFailure,
  ContainerStatus,
  formatGB,
  imageError,
  policyText,
  sizeText,
  useRefreshContainers,
} from "./containerParts";
import type { ContainerAction } from "./containerParts";
import { AttachedAddress, AttachToThisDialog, useDetachFloatingIP } from "./floatingIPParts";
import { useDeleteFailureText } from "./listParts";
import { SecurityGroupsDialog } from "./securityGroupParts";

const tabValues = ["overview", "logs", "console"] as const;
type Tab = (typeof tabValues)[number];

export function ContainerDetail() {
  const id = useParams().containerId ?? "";
  return <ContainerPage key={id} id={id} />;
}

function ContainerPage({ id }: { id: string }) {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const navigate = useNavigate();
  const tabParam = useParams().tab ?? "";
  const tab: Tab = (tabValues as readonly string[]).includes(tabParam) ? (tabParam as Tab) : "overview";
  const detail = useContainer(projectId, id);
  const refresh = useRefreshContainers(projectId);
  const [asking, setAsking] = useState<ContainerAction>();
  const [failure, setFailure] = useState("");
  const failureTexts = {
    stop: useDeleteFailureText(t.vmStop),
    restart: useDeleteFailureText(t.vmRestart),
    delete: useDeleteFailureText(),
  };
  const start = useMutation({ mutationFn: () => api.startContainer(projectId, id), onSettled: refresh });
  // Left by the create page when the container was made but its floating IP was not attached.
  const location = useLocation();
  const attachError = (location.state as { attachError?: string } | null)?.attachError;
  // The query keeps its last data once the container is gone.
  const gone = detail.error instanceof ApiError && detail.error.status === 404;
  const c = gone ? undefined : detail.data;
  const attached = Boolean(c?.floatingIp);
  useEffect(() => {
    // Settled once one is attached: the browser would keep the message, and show it again after a detach.
    if (attachError && attached) {
      navigate(location.pathname, { replace: true, state: null });
    }
  }, [attachError, attached, location.pathname, navigate]);

  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!c) {
    return (
      <>
        <PageHeader crumbs={[{ label: t.navContainers, to: projectPath(projectId, "containers") }]} title={t.navContainers} />
        <Alert tone="error">{detail.error ? errorText(detail.error) : t.ctrNotFound}</Alert>
      </>
    );
  }
  const problem = containerFailure(t, c);
  const ask = (action: ContainerAction) => {
    setFailure("");
    start.reset();
    setAsking(action);
  };

  return (
    <>
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navContainers, to: projectPath(projectId, "containers") },
          { label: c.name },
        ]}
        title={c.name}
        badge={<ContainerStatus status={c.status} />}
        actions={
          <>
            {canStart(c) || c.status === "Stopping" ? (
              <Button
                icon={Play}
                disabled={!canStart(c)}
                loading={start.isPending}
                onClick={() => {
                  setFailure("");
                  start.mutate();
                }}
              >
                {t.vmStart}
              </Button>
            ) : (
              <Button icon={Square} disabled={!canStop(c)} onClick={() => ask("stop")}>
                {t.vmStop}
              </Button>
            )}
            <Button icon={RotateCw} disabled={!canStop(c)} onClick={() => ask("restart")}>
              {t.vmRestart}
            </Button>
            <Button icon={Trash2} disabled={c.status === "Deleting"} onClick={() => ask("delete")}>
              {t.delete}
            </Button>
          </>
        }
      />
      {failure && <Alert tone="error">{failure}</Alert>}
      {start.isError && <Alert tone="error">{errorText(start.error)}</Alert>}
      {attachError && !attached && (
        <Alert tone="warning" title={t.ctrFipFailed}>
          {attachError}
        </Alert>
      )}
      {problem && (
        <Alert tone="error" title={problem.title}>
          {problem.body}
        </Alert>
      )}
      <Tabs
        label={c.name}
        value={tab}
        onChange={(next) =>
          navigate(projectPath(projectId, `containers/${id}${next === "overview" ? "" : `/${next}`}`), { replace: true, state: location.state })
        }
        tabs={[
          { value: "overview", label: t.detailTabOverview },
          { value: "logs", label: t.ctrLogs },
          { value: "console", label: t.ctrConsole },
        ]}
      />
      {tab === "overview" && <Overview projectId={projectId} c={c} />}
      {tab === "logs" && <ContainerLogs projectId={projectId} container={c} />}
      {tab === "console" && <ContainerConsole projectId={projectId} container={c} />}
      {asking && (
        <ContainerActionDialog
          projectId={projectId}
          action={asking}
          containers={[c]}
          onClose={() => setAsking(undefined)}
          onDone={(failures) => {
            setFailure(failureTexts[asking](failures));
            setAsking(undefined);
            refresh();
            if (asking === "delete" && failures.length === 0) {
              navigate(projectPath(projectId, "containers"));
            }
          }}
        />
      )}
    </>
  );
}

function Overview({ projectId, c }: { projectId: string; c: Container }) {
  const { t, language, errorText } = useI18n();
  const floatingIpsOn = useFloatingIPsOn();
  const groups = useSecurityGroups(projectId);
  const refresh = useRefreshContainers(projectId);
  const { ask, detach } = useDetachFloatingIP(projectId);
  const [dialog, setDialog] = useState<"image" | "groups" | "floatingIp">();
  const { floatingIp } = c;
  const deleting = c.status === "Deleting";
  return (
    <>
      {detach.isError && <Alert tone="error">{errorText(detach.error)}</Alert>}
      <Card title={t.ctrRunning}>
        <DescriptionList
          items={[
            {
              label: t.vmImage,
              value: (
                <span className="row">
                  <span className="mono">{c.image}</span>
                  <Button size="sm" aria-label={t.ctrImageChange} disabled={deleting} onClick={() => setDialog("image")}>
                    {t.ctrChange}
                  </Button>
                </span>
              ),
            },
            { label: t.ctrSize, value: `${sizeText(c)} · ${fill(t.ctrDisk, { size: formatGB(c.diskBytes) })}` },
            { label: t.ctrPolicy, value: policyText(t, c.restartPolicy) },
            { label: t.ctrCommand, value: c.command.length > 0 ? <span className="mono">{joinCommand(c.command)}</span> : t.ctrCommandDefault },
            { label: t.ctrStarted, value: c.startedAt && formatDateTime(c.startedAt, language) },
            {
              label: t.ctrRestarts,
              value: c.exitCode === null ? String(c.restartCount) : fill(t.ctrRestartsValue, { n: c.restartCount, code: c.exitCode }),
            },
            { label: t.ctrCreated, value: formatDateTime(c.createdAt, language) },
          ]}
        />
      </Card>
      <Card title={t.navNetwork}>
        <DescriptionList
          items={[
            { label: t.detailIp, value: <span className="mono">{c.privateIp}</span> },
            {
              label: t.navFloatingIps,
              value: floatingIp ? (
                <span className="row">
                  <AttachedAddress projectId={projectId} ip={floatingIp} />
                  <Button size="sm" loading={detach.isPending} onClick={() => ask(floatingIp, c.name)}>
                    {t.fipDetach}
                  </Button>
                </span>
              ) : !floatingIpsOn ? (
                t.fipOff
              ) : c.subnetType !== "public" ? (
                t.ctrFipPrivate
              ) : (
                <span className="row">
                  —
                  <Button size="sm" disabled={deleting} onClick={() => setDialog("floatingIp")}>
                    {t.fipAttach}
                  </Button>
                </span>
              ),
            },
            {
              label: t.detailSubnet,
              value: (
                <>
                  <Link to={projectPath(projectId, `vpcs/${c.networkId}`)}>{c.networkName}</Link> / {c.subnetName} ·{" "}
                  {c.subnetType === "public" ? t.subnetPublic : t.subnetPrivate}
                </>
              ),
            },
            {
              label: t.navSecurityGroups,
              value: (
                <span className="row">
                  <span>
                    {c.securityGroups.map((group, index) => (
                      <span key={group.id}>
                        {index > 0 && ", "}
                        <Link to={projectPath(projectId, `security-groups/${group.id}`)}>{group.name}</Link>
                      </span>
                    ))}
                  </span>
                  <Button size="sm" aria-label={t.sgChange} disabled={deleting || !groups.isSuccess} onClick={() => setDialog("groups")}>
                    {t.ctrChange}
                  </Button>
                </span>
              ),
            },
          ]}
        />
      </Card>
      <Card title={`${t.ctrEnv} (${c.env.length})`} flush>
        {c.env.length === 0 ? (
          <Empty title={t.ctrEnvNone} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t.name}</th>
                  <th>{t.ctrValue}</th>
                </tr>
              </thead>
              <tbody>
                {c.env.map((item) => (
                  <tr key={item.name}>
                    <td className="mono">{item.name}</td>
                    <td className="mono cell-wrap">{item.value}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {dialog === "image" && <ImageDialog projectId={projectId} c={c} onClose={() => setDialog(undefined)} />}
      {dialog === "floatingIp" && <AttachToThisDialog projectId={projectId} target={{ type: "container", id: c.id }} onClose={() => setDialog(undefined)} />}
      {dialog === "groups" && (
        <SecurityGroupsDialog
          groups={(groups.data ?? []).filter((group) => group.networkId === c.networkId)}
          current={c.securityGroups.map((group) => group.id)}
          save={(ids) => api.setContainerSecurityGroups(projectId, c.id, ids)}
          onSaved={refresh}
          onClose={() => setDialog(undefined)}
        />
      )}
    </>
  );
}

function ImageDialog({ projectId, c, onClose }: { projectId: string; c: Container; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const refresh = useRefreshContainers(projectId);
  const [image, setImage] = useState(c.image);
  const next = image.trim();
  const problem = imageError(t, image);
  const save = useMutation({ mutationFn: () => api.setContainerImage(projectId, c.id, next), onSuccess: onClose, onSettled: refresh });
  // The same address is allowed: it may point to a newer image now.
  const valid = next !== "" && !problem;
  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !save.isPending) {
      save.mutate();
    }
  }
  return (
    <Modal
      title={t.ctrImageChange}
      onClose={() => !save.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={save.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="image-form" variant="primary" disabled={!valid} loading={save.isPending}>
            {t.ctrChange}
          </Button>
        </>
      }
    >
      <form id="image-form" onSubmit={submit} className="stack">
        <Field label={t.ctrImage} hint={t.ctrImageHint} error={problem}>
          {(id) => (
            <Input
              id={id}
              value={image}
              maxLength={512}
              disabled={save.isPending}
              onChange={(event) => setImage(event.target.value)}
              autoComplete="off"
              spellCheck={false}
            />
          )}
        </Field>
        {c.status !== "Stopped" && <p style={{ margin: 0 }}>{t.ctrImageChangeNote}</p>}
        {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
      </form>
    </Modal>
  );
}
