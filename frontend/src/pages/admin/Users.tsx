import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { MoreHorizontal, Plus, Search } from "lucide-react";
import type { FormEvent, ReactNode } from "react";
import { useState } from "react";
import { api } from "../../api";
import type { Role, User } from "../../api";
import { keys } from "../../app/queries";
import { useSession } from "../../app/session";
import { fill, formatDateTime } from "../../format";
import { useI18n } from "../../i18n";
import { ActionMenu, Alert, Badge, Breadcrumbs, Button, Empty, Field, Input, ListCard, Modal, Select, Spinner } from "../../ui";
import { CheckList, TemporaryPassword } from "./accountParts";

const USER_ID = /^[a-z0-9][a-z0-9-]{1,31}$/;

type Dialog = { kind: "create" } | { kind: "edit" | "reset" | "disable"; user: User } | { kind: "secret"; user: User; password: string };

export function Users() {
  const { t, language, errorText } = useI18n();
  const me = useSession();
  const queryClient = useQueryClient();
  const users = useQuery({ queryKey: keys.adminUsers, queryFn: api.admin.users });
  const [search, setSearch] = useState("");
  const [dialog, setDialog] = useState<Dialog>();
  const close = () => setDialog(undefined);
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: keys.adminUsers });
    void queryClient.invalidateQueries({ queryKey: keys.adminProjects });
    void queryClient.invalidateQueries({ queryKey: keys.me }); // it may have been about the one who is looking
  };
  const enable = useMutation({ mutationFn: (user: User) => api.admin.updateUser(user.id, { disabled: false }), onSettled: refresh });

  const all = users.data ?? [];
  const activeAdmins = all.filter((user) => user.role === "admin" && !user.disabled).length;
  const isLastAdmin = (user: User) => user.role === "admin" && !user.disabled && activeAdmins === 1;
  const query = search.trim().toLowerCase();
  const visible = all.filter((user) => !query || `${user.displayName} ${user.id}`.toLowerCase().includes(query));

  return (
    <>
      <Breadcrumbs crumbs={[{ label: t.navAccounts }, { label: t.navUsers }]} />
      {enable.isError && <Alert tone="error">{errorText(enable.error)}</Alert>}
      <ListCard
        title={t.navUsers}
        count={users.isSuccess ? all.length : undefined}
        actions={
          <Button icon={Plus} variant="primary" onClick={() => setDialog({ kind: "create" })}>
            {t.usrCreate}
          </Button>
        }
        filters={
          <div className="toolbar-search row" style={{ flexWrap: "nowrap" }}>
            <Search size={16} className="muted" aria-hidden />
            <Input type="search" aria-label={t.usrSearch} placeholder={t.usrSearch} value={search} onChange={(event) => setSearch(event.target.value)} />
          </div>
        }
      >
        {users.isLoading ? (
          <Empty title={<Spinner label={t.loading} />} />
        ) : users.isError ? (
          <div style={{ padding: 16 }}>
            <Alert tone="error">{errorText(users.error)}</Alert>
          </div>
        ) : visible.length === 0 ? (
          <Empty title={t.noMatch} />
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr>
                  <th>{t.name}</th>
                  <th>{t.usrRole}</th>
                  <th>{t.project}</th>
                  <th>{t.status}</th>
                  <th>{t.usrLastLogin}</th>
                  <th className="col-actions">
                    <span className="muted">{t.actions}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {visible.map((user) => (
                  <tr key={user.id}>
                    <td>
                      <div className="cell-main">
                        <span>{user.displayName}</span>
                        <span className="cell-sub mono">{user.id}</span>
                      </div>
                    </td>
                    <td>{user.role === "admin" ? t.roleAdmin : t.roleUser}</td>
                    <td>{user.role === "admin" ? t.all : user.projects.map((project) => project.name).join(", ") || "—"}</td>
                    <td>
                      {user.disabled ? (
                        <Badge dot>{t.usrDisabled}</Badge>
                      ) : user.lastLoginAt ? (
                        <Badge dot tone="success">
                          {t.usrActive}
                        </Badge>
                      ) : (
                        <Badge dot tone="warning">
                          {t.usrNew}
                        </Badge>
                      )}
                    </td>
                    <td className="muted">{user.lastLoginAt ? formatDateTime(user.lastLoginAt, language) : "—"}</td>
                    <td className="col-actions">
                      <ActionMenu
                        label={fill(t.usrActions, { name: user.displayName })}
                        icon={MoreHorizontal}
                        items={[
                          { label: t.usrEdit, onSelect: () => setDialog({ kind: "edit", user }) },
                          // One's own is changed in the account menu: a reset would log out whoever has to read it.
                          {
                            label: t.usrReset,
                            disabled: user.id === me.id,
                            hint: user.id === me.id ? t.usrSelf : undefined,
                            onSelect: () => setDialog({ kind: "reset", user }),
                          },
                          user.disabled
                            ? { label: t.usrEnable, disabled: enable.isPending, onSelect: () => enable.mutate(user) }
                            : {
                                label: t.usrDisable,
                                danger: true,
                                disabled: isLastAdmin(user),
                                hint: isLastAdmin(user) ? t.usrLastAdmin : undefined,
                                onSelect: () => setDialog({ kind: "disable", user }),
                              },
                        ]}
                      />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </ListCard>

      {dialog?.kind === "create" && (
        <CreateUser
          onClose={close}
          onCreated={(user, password) => {
            setDialog({ kind: "secret", user, password });
            refresh();
          }}
        />
      )}
      {dialog?.kind === "edit" && <EditUser user={dialog.user} lastAdmin={isLastAdmin(dialog.user)} onClose={close} onSaved={refresh} />}
      {dialog?.kind === "reset" && (
        <ConfirmChange
          title={t.usrReset}
          action={t.usrResetConfirm}
          run={() => api.admin.resetPassword(dialog.user.id)}
          onClose={close}
          onDone={(result) => {
            setDialog({ kind: "secret", user: dialog.user, password: result.temporaryPassword });
            refresh();
          }}
        >
          {fill(t.usrResetMessage, { name: dialog.user.displayName })}
        </ConfirmChange>
      )}
      {dialog?.kind === "disable" && (
        <ConfirmChange
          title={t.usrDisableTitle}
          action={t.usrDisable}
          danger
          run={() => api.admin.updateUser(dialog.user.id, { disabled: true })}
          onClose={close}
          onDone={() => {
            close();
            refresh();
          }}
        >
          {fill(t.usrDisableMessage, { name: dialog.user.displayName })}
        </ConfirmChange>
      )}
      {dialog?.kind === "secret" && (
        <TemporaryPassword name={dialog.user.displayName} id={dialog.user.id} password={dialog.password} onClose={close} />
      )}
    </>
  );
}

function ConfirmChange<T>({
  title,
  action,
  danger,
  run,
  onDone,
  onClose,
  children,
}: {
  title: string;
  action: string;
  danger?: boolean;
  run: () => Promise<T>;
  onDone: (result: T) => void;
  onClose: () => void;
  children: ReactNode;
}) {
  const { t, errorText } = useI18n();
  const change = useMutation({ mutationFn: run, onSuccess: onDone });
  return (
    <Modal
      title={title}
      onClose={() => !change.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={change.isPending}>
            {t.cancel}
          </Button>
          <Button variant={danger ? "danger" : "primary"} loading={change.isPending} onClick={() => change.mutate()}>
            {action}
          </Button>
        </>
      }
    >
      <div className="stack">
        <p style={{ margin: 0 }}>{children}</p>
        {change.isError && <Alert tone="error">{errorText(change.error)}</Alert>}
      </div>
    </Modal>
  );
}

function RoleField({ value, onChange, locked }: { value: Role; onChange: (role: Role) => void; locked?: boolean }) {
  const { t } = useI18n();
  return (
    <Field label={t.usrRole} hint={locked ? t.usrLastAdminRole : undefined}>
      {(id) => (
        <Select id={id} value={value} disabled={locked} onChange={(event) => onChange(event.target.value as Role)}>
          <option value="user">{t.roleUser}</option>
          <option value="admin">{t.roleAdmin}</option>
        </Select>
      )}
    </Field>
  );
}

function CreateUser({ onClose, onCreated }: { onClose: () => void; onCreated: (user: User, password: string) => void }) {
  const { t, errorText } = useI18n();
  const projects = useQuery({ queryKey: keys.adminProjects, queryFn: api.admin.projects });
  const [id, setId] = useState("");
  const [name, setName] = useState("");
  const [role, setRole] = useState<Role>("user");
  const [picked, setPicked] = useState<string[]>([]);
  const create = useMutation({
    mutationFn: () => api.admin.createUser({ id, displayName: name.trim(), role, projectIds: role === "user" ? picked : [] }),
    onSuccess: ({ user, temporaryPassword }) => onCreated(user, temporaryPassword),
  });
  const badId = id !== "" && !USER_ID.test(id);
  const valid = USER_ID.test(id) && name.trim() !== "";

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !create.isPending) {
      create.mutate();
    }
  }

  return (
    <Modal
      title={t.usrCreate}
      onClose={() => !create.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={create.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="user-form" variant="primary" disabled={!valid} loading={create.isPending}>
            {t.create}
          </Button>
        </>
      }
    >
      <form id="user-form" onSubmit={submit}>
        <fieldset className="stack plain-fieldset" disabled={create.isPending}>
          <Field label={t.userId} hint={t.userIdRule} error={badId ? t.userIdRule : undefined}>
            {(field) => (
              <Input id={field} value={id} maxLength={32} autoComplete="off" autoCapitalize="none" spellCheck={false} onChange={(event) => setId(event.target.value)} />
            )}
          </Field>
          <Field label={t.name}>
            {(field) => <Input id={field} value={name} maxLength={64} autoComplete="off" onChange={(event) => setName(event.target.value)} />}
          </Field>
          <RoleField value={role} onChange={setRole} />
          {role === "user" && projects.isSuccess && (
            <CheckList label={t.project} options={projects.data} picked={picked} onChange={setPicked} empty={t.prjEmpty} />
          )}
          {projects.isError && <Alert tone="error">{errorText(projects.error)}</Alert>}
          {create.isError && <Alert tone="error">{errorText(create.error)}</Alert>}
        </fieldset>
      </form>
    </Modal>
  );
}

function EditUser({ user, lastAdmin, onClose, onSaved }: { user: User; lastAdmin: boolean; onClose: () => void; onSaved: () => void }) {
  const { t, errorText } = useI18n();
  const [name, setName] = useState(user.displayName);
  const [role, setRole] = useState(user.role);
  const save = useMutation({
    // Only what changed: somebody else may have changed the rest meanwhile.
    mutationFn: () =>
      api.admin.updateUser(user.id, {
        ...(name.trim() !== user.displayName && { displayName: name.trim() }),
        ...(role !== user.role && { role }),
      }),
    onSuccess: () => {
      onClose();
      onSaved();
    },
  });
  const valid = name.trim() !== "";

  return (
    <Modal
      title={t.usrEditTitle}
      onClose={() => !save.isPending && onClose()}
      footer={
        <>
          <Button onClick={onClose} disabled={save.isPending}>
            {t.cancel}
          </Button>
          <Button type="submit" form="user-form" variant="primary" disabled={!valid} loading={save.isPending}>
            {t.save}
          </Button>
        </>
      }
    >
      <form
        id="user-form"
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
          <RoleField value={role} onChange={setRole} locked={lastAdmin} />
          {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
        </fieldset>
      </form>
    </Modal>
  );
}
