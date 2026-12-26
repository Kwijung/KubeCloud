import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useState } from "react";
import { useParams } from "react-router-dom";
import { api } from "../../api";
import type { ProjectMember, ProjectSummary } from "../../api";
import { keys } from "../../app/queries";
import { fill, formatDateTime } from "../../format";
import { useI18n } from "../../i18n";
import { Alert, Badge, Button, Card, DescriptionList, Empty, Modal, PageHeader, Spinner, useSelection } from "../../ui";
import { CheckList } from "./accountParts";
import { ProjectDialog } from "./Projects";

export function ProjectDetail() {
  const { t, language, errorText } = useI18n();
  const { projectId = "" } = useParams();
  const project = useQuery({ queryKey: keys.adminProject(projectId), queryFn: () => api.admin.project(projectId) });
  const members = useQuery({ queryKey: keys.adminMembers(projectId), queryFn: () => api.admin.members(projectId) });
  const [dialog, setDialog] = useState<"edit" | "add" | "remove">();
  const close = () => setDialog(undefined);
  const all = members.data ?? [];
  const selection = useSelection(all, (member) => member.id);

  if (project.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!project.data) {
    return <Alert tone="error">{errorText(project.error)}</Alert>;
  }
  const { name, description, createdAt } = project.data;
  return (
    <>
      <PageHeader
        title={name}
        crumbs={[{ label: t.navAccounts }, { label: t.navProjects, to: "/admin/projects" }, { label: name }]}
        actions={<Button onClick={() => setDialog("edit")}>{t.usrEdit}</Button>}
      />
      <Card>
        <DescriptionList
          items={[
            { label: t.prjId, value: <span className="mono">{projectId}</span> },
            { label: t.prjDescription, value: description },
            { label: t.prjCreatedAt, value: formatDateTime(createdAt, language) },
          ]}
        />
      </Card>
      <Card
        title={
          <>
            {t.prjMembers} {members.isSuccess && <span className="list-card-count">({all.length})</span>}
          </>
        }
        actions={
          <>
            {selection.picked.length > 0 && <span className="muted small">{fill(t.prjMembersPicked, { n: selection.picked.length })}</span>}
            <Button disabled={selection.picked.length === 0} onClick={() => setDialog("remove")}>
              {t.prjRemove}
            </Button>
            <Button icon={Plus} variant="primary" disabled={!members.isSuccess} onClick={() => setDialog("add")}>
              {t.prjMemberAdd}
            </Button>
          </>
        }
        flush
      >
        {members.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : members.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(members.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty title={t.prjNoMembers} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th className="col-check">
                    <input type="checkbox" aria-label={t.vmSelectAll} checked={selection.allPicked} onChange={selection.toggleAll} />
                  </th>
                  <th>{t.name}</th>
                  <th>{t.prjAddedAt}</th>
                </tr>
              </thead>
              <tbody>
                {all.map((member) => (
                  <tr key={member.id} className={selection.isPicked(member) ? "is-selected" : undefined}>
                    <td className="col-check">
                      <input
                        type="checkbox"
                        aria-label={fill(t.vmSelect, { name: member.displayName })}
                        checked={selection.isPicked(member)}
                        onChange={() => selection.toggle(member)}
                      />
                    </td>
                    <td>
                      <div className="cell-main">
                        <span className="row">
                          {member.displayName}
                          {member.disabled && <Badge dot>{t.usrDisabled}</Badge>}
                        </span>
                        <span className="cell-sub mono">{member.id}</span>
                      </div>
                    </td>
                    <td className="muted">{formatDateTime(member.addedAt, language)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {dialog === "edit" && <ProjectDialog project={project.data} onClose={close} />}
      {dialog === "add" && <AddMembers project={project.data} members={all} onClose={close} />}
      {dialog === "remove" && <RemoveMembers project={project.data} picks={selection.picked} onClose={close} />}
    </>
  );
}

function useRefreshMembers() {
  const queryClient = useQueryClient();
  return () => {
    void queryClient.invalidateQueries({ queryKey: keys.adminProjects }); // with each project and its members
    void queryClient.invalidateQueries({ queryKey: keys.adminUsers });
  };
}

function AddMembers({ project, members, onClose }: { project: ProjectSummary; members: ProjectMember[]; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const refresh = useRefreshMembers();
  const users = useQuery({ queryKey: keys.adminUsers, queryFn: api.admin.users });
  const [picked, setPicked] = useState<string[]>([]);
  const add = useMutation({
    mutationFn: () => api.admin.addMembers(project.id, picked),
    onSuccess: onClose,
    onSettled: refresh,
  });
  const candidates = (users.data ?? [])
    .filter((user) => user.role === "user" && !user.disabled && !members.some((member) => member.id === user.id))
    .map((user) => ({ id: user.id, name: user.displayName }));
  return (
    <Modal
      title={t.prjMemberAdd}
      onClose={() => !add.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={add.isPending}>
            {t.cancel}
          </Button>
          <Button variant="primary" disabled={picked.length === 0} loading={add.isPending} onClick={() => add.mutate()}>
            {t.prjAdd}
          </Button>
        </>
      }
    >
      <fieldset className="stack plain-fieldset" disabled={add.isPending}>
        {users.isLoading ? (
          <Spinner label={t.loading} />
        ) : users.isError ? (
          <Alert tone="error">{errorText(users.error)}</Alert>
        ) : (
          <CheckList label={t.navUsers} options={candidates} picked={picked} onChange={setPicked} empty={t.prjNoCandidates} />
        )}
        {add.isError && <Alert tone="error">{errorText(add.error)}</Alert>}
      </fieldset>
    </Modal>
  );
}

function RemoveMembers({ project, picks: initialPicks, onClose }: { project: ProjectSummary; picks: ProjectMember[]; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const refresh = useRefreshMembers();
  // The list behind the dialog refreshes; what the user confirms does not change.
  const [picks] = useState(initialPicks);
  const remove = useMutation({
    mutationFn: async () => {
      const results = await Promise.allSettled(picks.map((member) => api.admin.removeMember(project.id, member.id)));
      const failed = results.find((result) => result.status === "rejected");
      if (failed) {
        throw failed.reason;
      }
    },
    onSuccess: onClose,
    onSettled: refresh,
  });
  return (
    <Modal
      title={t.prjMemberRemove}
      onClose={() => !remove.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={remove.isPending}>
            {t.cancel}
          </Button>
          <Button variant="danger" loading={remove.isPending} disabled={remove.isError} onClick={() => remove.mutate()}>
            {t.prjRemove}
          </Button>
        </>
      }
    >
      <div className="stack">
        <p style={{ margin: 0 }}>{fill(t.prjRemoveMessage, { name: project.name })}</p>
        <ul className="pick-list">
          {picks.map((member) => (
            <li key={member.id}>
              <span className="cell-main">
                <strong>{member.displayName}</strong>
                <span className="cell-sub mono">{member.id}</span>
              </span>
            </li>
          ))}
        </ul>
        {remove.isError && <Alert tone="error">{errorText(remove.error)}</Alert>}
      </div>
    </Modal>
  );
}
