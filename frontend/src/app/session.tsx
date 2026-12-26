// Who is logged in, and where to go when nobody is.
import { MutationCache, QueryCache, QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, Fragment, useContext } from "react";
import type { ReactNode } from "react";
import { Navigate, Outlet, useLocation } from "react-router-dom";
import { api, ApiError } from "../api";
import type { Me } from "../api";
import { useI18n } from "../i18n";
import { Alert, Button, Empty, Spinner } from "../ui";
import { keys } from "./queries";

const isMe = (query: { queryKey: readonly unknown[] }) => query.queryKey[0] === keys.me[0];

export function createQueryClient(): QueryClient {
  // Any request can find out that the session is over; the pages then follow from who is logged in.
  const onError = (error: unknown) => {
    if (!(error instanceof ApiError)) {
      return;
    }
    if (error.code === "LOGIN_REQUIRED") {
      client.setQueryData(keys.me, null);
      forgetData(client); // the next login may be somebody else, in another tab
    } else if (error.code === "PASSWORD_CHANGE_REQUIRED" || error.code === "ADMIN_REQUIRED") {
      void client.invalidateQueries({ queryKey: keys.me });
    } else if (error.code === "PROJECT_NOT_FOUND") {
      void client.invalidateQueries({ queryKey: keys.projects });
    }
  };
  const client: QueryClient = new QueryClient({
    queryCache: new QueryCache({ onError }),
    mutationCache: new MutationCache({ onError }),
    defaultOptions: {
      queries: {
        // Asking again does not give anybody access.
        retry: (failures, error) => failures < 1 && !(error instanceof ApiError && (error.status === 401 || error.status === 403)),
        refetchOnWindowFocus: true,
      },
    },
  });
  return client;
}

// useMe is null when nobody is logged in.
export function useMe() {
  const client = useQueryClient();
  return useQuery({
    queryKey: keys.me,
    queryFn: async () => {
      const me = await api.me();
      const before = client.getQueryData<Me | null>(keys.me);
      if (before && before.id !== me?.id) {
        forgetData(client); // another tab logged in as somebody else
      }
      return me;
    },
    // Nobody may have become somebody in another tab.
    staleTime: (query) => (query.state.data ? 30000 : 0),
  });
}

// forgetData drops everything loaded for the last user.
export function forgetData(client: QueryClient) {
  client.removeQueries({ predicate: (query) => !isMe(query) });
}

export function useSetMe() {
  const client = useQueryClient();
  return (me: Me | null) => {
    void client.cancelQueries({ queryKey: keys.me });
    client.setQueryData(keys.me, me);
    forgetData(client);
  };
}

const SessionContext = createContext<Me | null>(null);

// useSession is the logged-in user, below RequireSession.
export function useSession(): Me {
  const me = useContext(SessionContext);
  if (!me) {
    throw new Error("useSession outside RequireSession");
  }
  return me;
}

// safeNext is where to go after the login: only ever a page of this console.
export function safeNext(search: string): string {
  const next = new URLSearchParams(search).get("next") ?? "/";
  try {
    const url = new URL(next, window.location.origin);
    if (url.origin === window.location.origin && !url.pathname.startsWith("//") && !["/login", "/password"].includes(url.pathname)) {
      return url.pathname + url.search + url.hash;
    }
  } catch {
    // Not an address.
  }
  return "/";
}

export function withNext(path: string, location: { pathname: string; search: string }): string {
  const here = location.pathname + location.search;
  return here === "/" ? path : `${path}?next=${encodeURIComponent(here)}`;
}

export function RequireSession() {
  const location = useLocation();
  return (
    <WithMe>
      {(me) => {
        if (!me) {
          return <Navigate to={location.pathname === "/password" ? "/login" : withNext("/login", location)} replace />;
        }
        if (me.mustChangePassword && location.pathname !== "/password") {
          return <Navigate to={withNext("/password", location)} replace />;
        }
        return (
          <SessionContext.Provider value={me}>
            {/* Nothing a page keeps in its state outlives its user. */}
            <Fragment key={me.id}>
              <Outlet />
            </Fragment>
          </SessionContext.Provider>
        );
      }}
    </WithMe>
  );
}

export function WithMe({ children }: { children: (me: Me | null) => ReactNode }) {
  const { t, errorText } = useI18n();
  const me = useMe();
  if (me.data !== undefined) {
    return <>{children(me.data)}</>;
  }
  if (me.isError) {
    return (
      <div style={{ padding: 32 }}>
        <Alert tone="error" action={<Button onClick={() => me.refetch()}>{t.refresh}</Button>}>
          {errorText(me.error)}
        </Alert>
      </div>
    );
  }
  return <Empty title={<Spinner label={t.loading} />} />;
}
