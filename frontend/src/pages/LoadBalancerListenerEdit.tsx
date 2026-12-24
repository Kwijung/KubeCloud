import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { FormEvent } from "react";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api, ApiError } from "../api";
import type { LoadBalancer, LoadBalancerListener, LoadBalancerListenerInput } from "../api";
import { projectPath, useProject } from "../app/Layout";
import { keys, useLoadBalancer } from "../app/queries";
import { useI18n } from "../i18n";
import { Alert, Button, Empty, PageHeader, Spinner } from "../ui";
import { checkListener, currentLoadBalancer, emptyListener, ListenerEditor, listenerDraft, listenerInput, sameListener, useTargetChoices } from "./loadBalancerParts";

// LoadBalancerListenerEdit is the page that adds a listener, or changes the one whose port is in the URL.
export function LoadBalancerListenerEdit() {
  const { t, errorText } = useI18n();
  const { projectId } = useProject();
  const { loadBalancerId = "", port } = useParams();
  const detail = useLoadBalancer(projectId, loadBalancerId);
  const lb = currentLoadBalancer(detail);
  // The listener as it was when the page opened: a refresh must not replace what is being typed.
  const [opened, setOpened] = useState<{ listener?: LoadBalancerListener }>();
  if (lb && !opened) {
    setOpened({ listener: lb.listeners.find((item) => String(item.port) === port) });
  }
  if (detail.isLoading) {
    return <Empty title={<Spinner label={t.loading} />} />;
  }
  if (!lb || !opened || (port !== undefined && !opened.listener)) {
    return (
      <>
        <PageHeader
          crumbs={[{ label: t.navLoadBalancers, to: projectPath(projectId, "load-balancers") }]}
          title={port === undefined ? t.lbListenerAdd : t.lbListenerEdit}
        />
        <Alert tone="error">{lb ? t.lbListenerGone : detail.error ? errorText(detail.error) : t.lbNotFound}</Alert>
      </>
    );
  }
  return <ListenerForm lb={lb} listener={opened.listener} />;
}

function ListenerForm({ lb, listener }: { lb: LoadBalancer; listener?: LoadBalancerListener }) {
  const { t, errorText } = useI18n();
  const { projectId, projectName } = useProject();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const choices = useTargetChoices(projectId, lb.networkId);
  const [draft, setDraft] = useState(() => (listener ? listenerDraft(listener) : emptyListener(1)));
  const others = lb.listeners.filter((item) => item.port !== listener?.port);
  const { errors, input } = checkListener(
    draft,
    others.map((item) => item.port),
    t,
  );
  const valid = input !== undefined && choices.ready;
  const title = listener ? t.lbListenerEdit : t.lbListenerAdd;
  const detailPath = projectPath(projectId, `load-balancers/${lb.id}`);

  const save = useMutation({
    mutationFn: async (next: LoadBalancerListenerInput) => {
      // The API replaces the whole list: start from the current one, not from what this page last saw.
      const current = (await api.loadBalancer(projectId, lb.id)).listeners;
      if (!listener) {
        return api.replaceListeners(projectId, lb.id, [...current.map(listenerInput), next]);
      }
      const now = current.find((item) => item.port === listener.port);
      // This form shows the listener as it was when the page opened: saving it would undo what changed since.
      if (!now || !sameListener(now, listener)) {
        throw new ApiError(now ? "LISTENER_CHANGED" : "LISTENER_GONE", 409, "the listener changed since the page opened");
      }
      return api.replaceListeners(projectId, lb.id, current.map((item) => (item === now ? next : listenerInput(item))));
    },
    // The detail page and the next edit start from this, not from what was loaded before.
    onSuccess: (saved) => queryClient.setQueryData(keys.loadBalancer(projectId, lb.id), saved),
    onSettled: () => void queryClient.invalidateQueries({ queryKey: keys.loadBalancers(projectId) }),
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    if (valid && !save.isPending) {
      save.mutate(input, { onSuccess: () => navigate(detailPath) });
    }
  }

  return (
    <form onSubmit={submit} className="stack">
      <PageHeader
        crumbs={[
          { label: projectName, to: projectPath(projectId) },
          { label: t.navLoadBalancers, to: projectPath(projectId, "load-balancers") },
          { label: lb.name, to: detailPath },
          { label: title },
        ]}
        title={title}
        subtitle={
          <>
            {t.navLoadBalancers} <Link to={detailPath}>{lb.name}</Link>
          </>
        }
      />
      {choices.error && <Alert tone="error">{errorText(choices.error)}</Alert>}
      <fieldset className="fieldset-plain" disabled={save.isPending}>
        <ListenerEditor
          title={t.lbListenerSettings}
          name={t.nounListener}
          draft={draft}
          errors={errors}
          targets={choices.targets}
          subnets={choices.subnets.byId}
          loading={!choices.ready && !choices.error}
          onChange={(patch) => setDraft((current) => ({ ...current, ...patch }))}
          footer={
            <div className="stack">
              {save.isError && <Alert tone="error">{errorText(save.error)}</Alert>}
              <div className="form-actions">
                <Button variant="ghost" onClick={() => navigate(detailPath)}>
                  {t.cancel}
                </Button>
                <Button type="submit" variant="primary" disabled={!valid} loading={save.isPending}>
                  {listener ? t.save : t.lbAdd}
                </Button>
              </div>
            </div>
          }
        />
      </fieldset>
    </form>
  );
}
