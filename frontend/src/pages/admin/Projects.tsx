import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FolderOpen, Plus, Search } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api";
import type { ProjectSummary } from "../../api";
import { keys } from "../../app/queries";
import { formatDateTime } from "../../format";
import { useI18n } from "../../i18n";
import { Alert, Breadcrumbs, Button, Empty, Field, Input, ListCard, Modal, Spinner } from "../../ui";

const PROJECT_ID = /^(?!public$)[a-z][a-z0-9]{0,19}$/;

export function Projects() {
  const { t, language, errorText } = useI18n();
  const projects = useQuery({ queryKey: keys.adminProjects, queryFn: api.admin.projects });
  const [search, setSearch] = useState("");
  const [creating, setCreating] = useState(false);
  const all = projects.data ?? [];
  const query = search.trim().toLowerCase();
  const visible = all.filter((project) => !query || `${project.name} ${project.id}`.toLowerCase().includes(query));

  return (
    <>
      <Breadcrumbs crumbs={[{ label: t.navAccounts }, { label: t.project }]} />
      <ListCard
        title={t.navProjects}
        count={projects.isSuccess ? all.length : undefined}
        actions={
          <Button icon={Plus} variant="primary" onClick={() => setCreating(true)}>
            {t.prjCreate}
          </Button>
        }
        filters={
          <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
            <Search size={16} className="muted" aria-hidden />
            <Input type="search" aria-label={t.prjSearch} placeholder={t.prjSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
          </div>
        }
      >
        {projects.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : projects.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(projects.error)}</Alert>
          </div>
        ) : all.length === 0 ? (
          <Empty icon={FolderOpen} title={t.prjEmpty} />
        ) : visible.length === 0 ? (
          <Empty title={t.noMatch} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t.name}</th>
                  <th>{t.prjDescription}</th>
                  <th>{t.prjMembers}</th>
                  <th>{t.navVMs}</th>
                  <th>{t.navContainers}</th>
                  <th>{t.prjCreatedAt}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((project) => (
                  <tr key={project.id}>
                    <td>
                      <div className="cell-main">
                        <Link to={`/admin/projects/${project.id}`}>{project.name}</Link>
                        <span className="cell-sub mono">{project.id}</span>
                      </div>
                    </td>
                    <td style={{ overflowWrap: "anywhere" }}>{project.description || "—"}</td>
                    <td>{project.memberCount}</td>
                    <td>{project.vmCount}</td>
                    <td>{project.containerCount}</td>
                    <td className="muted">{formatDateTime(project.createdAt, language)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>
      {creating && <ProjectDialog onClose={() => setCreating(false)} />}
    </>
  );
}

// ProjectDialog creates a project, or edits the given one.
export function ProjectDialog({ project, onClose }: { project?: ProjectSummary; onClose: () => void }) {
  const { t, errorText } = useI18n();
  const queryClient = useQueryClient();
  const [name, setName] = useState(project?.name ?? "");
  const [id, setId] = useState("");
  const [description, setDescription] = useState(project?.description ?? "");
  const save = useMutation({
    mutationFn: () => {
      const input = { name: name.trim(), description: description.trim() };
      return project ? api.admin.updateProject(project.id, input) : api.admin.createProject({ id, ...input });
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: keys.adminProjects });
      void queryClient.invalidateQueries({ queryKey: keys.projects });
      onClose();
    },
  });
  const valid = name.trim() !== "" && (project !== undefined || PROJECT_ID.test(id));

  return (
    <Modal
      title={project ? t.prjEditTitle : t.prjCreate}
      onClose={() => !save.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={save.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="project-form" variant="primary" disabled={!valid} loading={save.isPending}>
            {project ? t.save : t.create}
          </Button>
        </>
      }
    >
      <form
        id="project-form"
        onSubmit={(event) => {
          event.preventDefault();
          if (valid && !save.isPending) {
            save.mutate();
          }
        }}
      >
        <fieldset className="stack plain-fieldset" disabled={save.isPending}>
          <Field label={t.name}>
            {(field) => <Input id={field} value={name} maxLength={64} autoComplete="off" onChange={(event) => setName(event.target.value)} />}
          </Field>
          {!project && (
            <Field label={t.prjId} hint={t.prjIdRule} error={id !== "" && !PROJECT_ID.test(id) ? t.prjIdRule : undefined}>
              {(field) => (
                <Input id={field} value={id} maxLength={20} autoComplete="off" autoCapitalize="none" spellCheck={false} onChange={(event) => setId(event.target.value)} />
              )}
            </Field>
          )}
          <Field label={t.prjDescription}>
            {(field) => (
              <Input id={field} value={description} maxLength={200} placeholder={t.sgOptional} autoComplete="off" onChange={(event) => setDescription(event.target.value)} />
            )}
          </Field>
          {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
        </fieldset>
      </form>
    </Modal>
  );
}
