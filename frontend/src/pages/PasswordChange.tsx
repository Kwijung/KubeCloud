import { useMutation } from "@tanstack/react-query";
import type { FormEvent } from "react";
import { useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { api } from "../api";
import { safeNext, useSession, useSetMe } from "../app/session";
import { useI18n } from "../i18n";
import { Alert, Button, Field, Input } from "../ui";
import { AuthPage } from "./Login";

const MIN_LENGTH = 10;

export function PasswordChange() {
  const { t, errorText } = useI18n();
  const me = useSession();
  const setMe = useSetMe();
  const navigate = useNavigate();
  const location = useLocation();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [again, setAgain] = useState("");
  const leave = () => navigate(safeNext(location.search), { replace: true });
  const change = useMutation({
    mutationFn: () => api.changePassword(current, next),
    onSuccess: () => {
      setMe({ ...me, mustChangePassword: false });
      leave();
    },
  });
  const logout = useMutation({ mutationFn: api.logout, onSuccess: () => setMe(null) });
  const short = next !== "" && [...next].length < MIN_LENGTH;
  const differs = again !== "" && again !== next;
  const valid = current !== "" && [...next].length >= MIN_LENGTH && again === next;

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !change.isPending) {
      change.mutate();
    }
  }

  return (
    <AuthPage title={t.passwordChange}>
      <form className="stack" onSubmit={submit}>
        {me.mustChangePassword && <Alert tone="info">{t.passwordMustChange}</Alert>}
        {change.isError && <Alert tone="error">{errorText(change.error)}</Alert>}
        {logout.isError && <Alert tone="error">{errorText(logout.error)}</Alert>}
        {/* Lets password managers know whose password changes. */}
        <input type="text" autoComplete="username" value={me.id} readOnly hidden />
        <Field label={t.passwordCurrent}>
          {(id) => (
            <Input id={id} type="password" autoFocus value={current} autoComplete="current-password" onChange={(event) => setCurrent(event.target.value)} />
          )}
        </Field>
        <Field label={t.passwordNew} hint={t.passwordRule} error={short ? t.passwordRule : undefined}>
          {(id) => <Input id={id} type="password" value={next} autoComplete="new-password" onChange={(event) => setNext(event.target.value)} />}
        </Field>
        <Field label={t.passwordAgain} error={differs ? t.passwordDiffers : undefined}>
          {(id) => <Input id={id} type="password" value={again} autoComplete="new-password" onChange={(event) => setAgain(event.target.value)} />}
        </Field>
        <Button type="submit" variant="primary" disabled={!valid} loading={change.isPending}>
          {t.passwordSubmit}
        </Button>
        {me.mustChangePassword ? (
          <Button variant="ghost" loading={logout.isPending} onClick={() => logout.mutate()}>
            {t.logout}
          </Button>
        ) : (
          <Button variant="ghost" onClick={leave}>
            {t.cancel}
          </Button>
        )}
      </form>
    </AuthPage>
  );
}
