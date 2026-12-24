import { ExternalLink, RefreshCw } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useParams } from "react-router-dom";
import { api, CONSOLE_NO_SHELL_CLOSE_CODE, containerConsoleURL } from "../api";
import type { Container } from "../api";
import { useContainer } from "../app/queries";
import { useI18n } from "../i18n";
import type { Messages } from "../i18n";
import { Alert, Badge, Button, Card, Empty, Spinner } from "../ui";
import { stripAnsi, useTerminal } from "./terminal";

type ConsoleState = "connecting" | "connected" | "closed" | "noShell";

// ContainerConsole is a shell in the container, of its own for every page that opens one.
export function ContainerConsole({ projectId, container, standalone }: { projectId: string; container: Container; standalone?: boolean }) {
  const { t } = useI18n();
  const { id } = container;
  const running = container.status === "Running";
  const socketRef = useRef<WebSocket>();
  const [state, setState] = useState<ConsoleState>("connecting");

  const send = useCallback((value: string) => {
    if (socketRef.current?.readyState === WebSocket.OPEN) {
      socketRef.current.send(new TextEncoder().encode(value));
    }
  }, []);
  const resize = useCallback((size: { cols: number; rows: number }) => {
    if (socketRef.current?.readyState === WebSocket.OPEN) {
      socketRef.current.send(JSON.stringify({ cols: size.cols, rows: size.rows }));
    }
  }, []);
  const { hostRef, termRef } = useTerminal(send, resize);

  const connect = useCallback(() => {
    socketRef.current?.close();
    setState("connecting");
    termRef.current?.reset();
    const socket = new WebSocket(containerConsoleURL(projectId, id));
    socket.binaryType = "arraybuffer";
    socketRef.current = socket;
    socket.onopen = () => {
      if (socketRef.current === socket && termRef.current) {
        setState("connected");
        resize(termRef.current);
        termRef.current.focus();
      }
    };
    socket.onmessage = (event) => {
      if (socketRef.current === socket) {
        termRef.current?.write(typeof event.data === "string" ? event.data : new Uint8Array(event.data as ArrayBuffer));
      }
    };
    socket.onclose = (event) => {
      if (socketRef.current === socket) {
        socketRef.current = undefined;
        setState(event.code === CONSOLE_NO_SHELL_CLOSE_CODE ? "noShell" : "closed");
      }
    };
  }, [projectId, id, resize, termRef]);

  useEffect(() => {
    if (!running) {
      return;
    }
    connect();
    return () => {
      const socket = socketRef.current;
      socketRef.current = undefined;
      socket?.close();
    };
  }, [running, connect]);

  const badge = { connecting: t.consoleConnecting, connected: t.consoleConnected, closed: t.consoleDisconnected, noShell: "" }[state];
  return (
    <Card
      title={
        <span className="row">
          {t.ctrConsole}
          {running && badge && (
            <Badge tone={state === "connected" ? "success" : state === "connecting" ? "info" : "neutral"} dot>
              {badge}
            </Badge>
          )}
        </span>
      }
      actions={
        <>
          {running && state === "closed" && (
            <Button size="sm" icon={RefreshCw} onClick={connect}>
              {t.consoleReconnect}
            </Button>
          )}
          {!standalone && (
            <Button
              size="sm"
              icon={ExternalLink}
              disabled={!running || state === "noShell"}
              onClick={() => window.open(`/container-console/${projectId}/${id}`, `container-console-${id}`, "width=1000,height=640")}
            >
              {t.consoleOpenWindow}
            </Button>
          )}
        </>
      }
      flush
    >
      {!running ? <Empty title={notRunningText(t, container)} /> : state === "noShell" && <Empty title={t.ctrNoShell} />}
      <div className="console-pane" style={{ display: running && state !== "noShell" ? "flex" : "none" }}>
        <div className="terminal-host" ref={hostRef} data-testid="terminal" />
      </div>
    </Card>
  );
}

// notRunningText says why a container has no output or shell now.
function notRunningText(t: Messages, { status }: Container) {
  return status === "Stopped" || status === "Stopping" ? t.ctrOffNow : status === "Creating" || status === "Error" ? t.ctrNotStarted : t.ctrNotRunning;
}

const LOG_LIMIT = 1_000_000; // characters kept in the page
const RETRY_MS = 3000;

// ContainerLogs follows the output of the container's current run.
export function ContainerLogs({ projectId, container }: { projectId: string; container: Container }) {
  const { t, errorText } = useI18n();
  const { id, status, startedAt } = container;
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const [loaded, setLoaded] = useState(false);
  const preRef = useRef<HTMLPreElement>(null);
  const atEnd = useRef(true);
  // One that has ended keeps its last output; one that was stopped has none.
  const off = ["Stopped", "Stopping", "Deleting"].includes(status);
  const ended = status === "Exited";

  useEffect(() => {
    setLoaded(false);
    setError("");
    if (off) {
      setText("");
      return;
    }
    const abort = new AbortController();
    let retry: number | undefined;
    // Output comes in many small pieces: the page shows them a few times a second.
    let shown = "";
    let received = "";
    let answered = false; // since the page last showed something
    const show = window.setInterval(() => {
      if (answered || received !== shown) {
        answered = false;
        shown = received;
        setText(shown);
        setLoaded(true);
      }
    }, 200);
    async function follow() {
      try {
        const response = await api.containerLogs(projectId, id, abort.signal);
        const reader = response.body!.pipeThrough(new TextDecoderStream()).getReader();
        // The answer starts over with the last lines, so what an earlier one gave is replaced.
        let current = "";
        received = "";
        answered = true;
        setError("");
        for (;;) {
          const { done, value } = await reader.read();
          if (done) {
            break;
          }
          current = (current + value).slice(-LOG_LIMIT);
          received = current;
        }
        received = current;
        shown = current;
        setText(current);
        setLoaded(true);
      } catch (failure) {
        if (abort.signal.aborted) {
          return;
        }
        // Between two runs there is nothing to read, which is no failure.
        const code = (failure as { code?: string }).code;
        setError(code === "CONTAINER_NOT_RUNNING" ? "" : errorText(failure));
        setLoaded(true);
      }
      if (!abort.signal.aborted && !ended) {
        retry = window.setTimeout(follow, RETRY_MS);
      }
    }
    void follow();
    return () => {
      abort.abort();
      window.clearTimeout(retry);
      window.clearInterval(show);
    };
    // A new run has a new startedAt.
  }, [projectId, id, off, ended, startedAt, errorText]);

  useEffect(() => {
    if (preRef.current && atEnd.current) {
      preRef.current.scrollTop = preRef.current.scrollHeight;
    }
  }, [text]);

  return (
    <Card title={t.ctrLogs} actions={<span className="muted small">{t.ctrLogsHint}</span>} flush>
      {error && (
        <div style={{ padding: 16 }}>
          <Alert tone="error">{error}</Alert>
        </div>
      )}
      {text ? (
        <pre
          className="boot-log container-log"
          ref={preRef}
          tabIndex={0}
          aria-label={t.ctrLogs}
          onScroll={({ currentTarget: pre }) => {
            // Someone reading further up is not pulled back down.
            atEnd.current = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 40;
          }}
        >
          {stripAnsi(text)}
        </pre>
      ) : (
        !error && (
          <Empty
            title={
              off || status === "Creating" || status === "Error" ? notRunningText(t, container) : loaded ? t.ctrLogsEmpty : <Spinner label={t.loading} />
            }
          />
        )
      )}
    </Card>
  );
}

// ContainerConsoleWindow is the console in a browser window of its own.
export function ContainerConsoleWindow() {
  const { projectId = "", containerId = "" } = useParams();
  const { t, errorText } = useI18n();
  const detail = useContainer(projectId, containerId);
  const name = detail.data?.name;
  useEffect(() => {
    document.title = `${name ?? ""} · ${t.ctrConsole}`;
  }, [name, t]);
  if (!detail.data) {
    return detail.error ? <Alert tone="error">{errorText(detail.error)}</Alert> : <Empty title={<Spinner label={t.loading} />} />;
  }
  return (
    <div className="console-window">
      <ContainerConsole projectId={projectId} container={detail.data} standalone />
    </div>
  );
}
