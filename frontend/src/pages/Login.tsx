import { useMutation } from "@tanstack/react-query";
import type { FormEvent, ReactNode } from "react";
import { useState } from "react";
import { Navigate, useLocation } from "react-router-dom";
import { api } from "../api";
import { safeNext, useSetMe, WithMe } from "../app/session";
import { useI18n } from "../i18n";
import { Alert, Button, Field, Input } from "../ui";
import { Logo } from "../ui/Logo";

export function AuthPage({ title, children }: { title: string; children: ReactNode }) {
  const { t } = useI18n();
  return (
    <div className="auth-page">
      <div className="brand">
        <Logo label={t.appName} />
      </div>
      <main className="card auth-card">
        <h1>{title}</h1>
        {children}
      </main>
    </div>
  );
}

export function Login() {
  const location = useLocation();
  return <WithMe>{(me) => (me ? <Navigate to={safeNext(location.search)} replace /> : <LoginForm />)}</WithMe>;
}

function LoginForm() {
  const { t, errorText } = useI18n();
  const setMe = useSetMe();
  const [id, setId] = useState("");
  const [password, setPassword] = useState("");
  const [remember, setRemember] = useState(false);
  const login = useMutation({
    mutationFn: () => api.login({ id: id.trim(), password, remember }),
    onSuccess: setMe,
    onError: () => setPassword(""),
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    if (id.trim() && password && !login.isPending) {
      login.mutate();
    }
  }

  return (
    <AuthPage title={t.login}>
      <form className="stack" onSubmit={submit}>
        {login.isError && <Alert tone="error">{errorText(login.error)}</Alert>}
        <Field label={t.userId}>
          {(field) => (
            <Input
              id={field}
              value={id}
              autoFocus
              autoComplete="username"
              autoCapitalize="none"
              spellCheck={false}
              onChange={(event) => setId(event.target.value)}
            />
          )}
        </Field>
        <Field label={t.password}>
          {(field) => (
            <Input id={field} type="password" value={password} autoComplete="current-password" onChange={(event) => setPassword(event.target.value)} />
          )}
        </Field>
        <label className="check">
          <input type="checkbox" checked={remember} onChange={(event) => setRemember(event.target.checked)} />
          {t.loginRemember}
        </label>
        <Button type="submit" variant="primary" disabled={!id.trim() || !password} loading={login.isPending}>
          {t.login}
        </Button>
      </form>
    </AuthPage>
  );
}
