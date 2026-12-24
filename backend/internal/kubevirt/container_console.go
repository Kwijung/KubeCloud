package kubevirt

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/util/exec"
)

// ConsoleNoShellCloseCode closes the console of a container whose image has no shell.
const ConsoleNoShellCloseCode = 4404

const (
	consolePingInterval = 20 * time.Second
	// consoleSilence is how long a browser may leave pings unanswered.
	consoleSilence      = 50 * time.Second
	consoleWriteTimeout = 10 * time.Second
	consoleReadLimit    = 1 << 20
	maxConsoleSize      = 1000
)

// consolePingEvery is consolePingInterval, but for tests.
var consolePingEvery = consolePingInterval

const shellPath = "/bin/sh"

// consoleShell runs bash when the image has it and sh otherwise. The sh around it owns the terminal, and session
// is on its command line for hangUp to find it.
func consoleShell(session string) []string {
	return []string{shellPath, "-c", "export TERM=xterm-256color; if command -v bash >/dev/null 2>&1; then bash; else sh; fi; exit $?", session}
}

// hangUp kills the owner of a session's terminal, upon which the kernel hangs the terminal up: what runs in the
// foreground gets SIGHUP and the shell can read no more. Without it both go on when the browser is gone, as the
// container runtime only stops passing on what they print.
func hangUp(session string) []string {
	return []string{shellPath, "-c", `for f in /proc/[0-9]*/cmdline; do
  p=${f#/proc/}; p=${p%/cmdline}
  if [ "$p" != $$ ] && grep -qs "$0" "$f"; then kill -9 "$p"; fi
done`, session}
}

const hangUpTimeout = 15 * time.Second

// execFunc runs a command in a container until it ends or ctx does.
type execFunc func(ctx context.Context, id string, command []string, streams remotecommand.StreamOptions) error

func clusterExec(cfg *rest.Config, client kubernetes.Interface, namespace string) execFunc {
	return func(ctx context.Context, id string, command []string, streams remotecommand.StreamOptions) error {
		url := client.CoreV1().RESTClient().Post().Namespace(namespace).Resource("pods").Name(containerPodName(id)).SubResource("exec").
			VersionedParams(&corev1.PodExecOptions{Container: userContainer, Command: command, Stdin: streams.Stdin != nil, Stdout: true, TTY: streams.Tty}, scheme.ParameterCodec).URL()
		// An API server from before 1.29 takes only the older protocol.
		spdy, err := remotecommand.NewSPDYExecutor(cfg, http.MethodPost, url)
		if err != nil {
			return err
		}
		socket, err := remotecommand.NewWebSocketExecutor(cfg, http.MethodGet, url.String())
		if err != nil {
			return err
		}
		executor, err := remotecommand.NewFallbackExecutor(socket, spdy, func(err error) bool {
			return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
		})
		if err != nil {
			return err
		}
		return executor.StreamWithContext(ctx, streams)
	}
}

// The router has checked the origin.
var consoleUpgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

// terminalSizes hands the browser's window sizes on, only ever the latest one.
type terminalSizes struct {
	ctx  context.Context
	next chan remotecommand.TerminalSize
}

func (s terminalSizes) Next() *remotecommand.TerminalSize {
	select {
	case size := <-s.next:
		return &size
	case <-s.ctx.Done():
		return nil
	}
}

func (s terminalSizes) set(size remotecommand.TerminalSize) {
	for {
		select {
		case s.next <- size:
			return
		default:
		}
		select {
		case <-s.next:
		default:
		}
	}
}

// socketWriter sends the shell's output as binary messages. When the browser takes no more it ends the console:
// the shell would go on without one.
type socketWriter struct {
	end   context.CancelFunc
	conn  *websocket.Conn
	wrote bool
}

func (w *socketWriter) Write(p []byte) (int, error) {
	w.wrote = true
	_ = w.conn.SetWriteDeadline(time.Now().Add(consoleWriteTimeout))
	if err := w.conn.WriteMessage(websocket.BinaryMessage, p); err != nil {
		w.end()
		return 0, err
	}
	return len(p), nil
}

// StreamConsole opens a shell in a container for a browser. Binary messages are what is typed and what the shell
// prints; a text message {"cols":80,"rows":24} sets the size of the terminal. Every browser gets its own shell.
func (c *ContainerCluster) StreamConsole(w http.ResponseWriter, r *http.Request, id string) error {
	conn, err := consoleUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return nil // Upgrade has answered
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	sizes := terminalSizes{ctx: ctx, next: make(chan remotecommand.TerminalSize, 1)}
	typed, input := io.Pipe()
	defer typed.Close() // lets the reader below go when the shell is gone
	go func() {
		defer cancel()
		defer input.Close()
		readConsole(conn, input, sizes)
	}()
	go pingConsole(ctx, cancel, conn, consolePingEvery)

	output := &socketWriter{end: cancel, conn: conn}
	session := "kloudia-console-" + rand.Text()
	err = c.exec(ctx, id, consoleShell(session), remotecommand.StreamOptions{Stdin: typed, Stdout: output, Tty: true, TerminalSizeQueue: sizes})
	if ctx.Err() != nil { // the browser went first
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hangUpTimeout)
		defer cancel()
		if err := c.exec(ctx, id, hangUp(session), remotecommand.StreamOptions{Stdout: io.Discard}); err != nil {
			log.Printf("hang up the console of container %s: %v", id, err)
		}
		return nil
	}
	code, reason := websocket.CloseNormalClosure, ""
	var exited exec.ExitError
	switch {
	case err == nil:
	case !output.wrote && noShell(err):
		code, reason = ConsoleNoShellCloseCode, "the image has no shell"
	case errors.As(err, &exited):
	default:
		log.Printf("console of container %s: %v", id, err)
		code, reason = websocket.CloseInternalServerErr, "the shell could not be opened"
	}
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	return nil
}

// noShell says whether running the shell failed because it is not there. Runtimes report that in their own words,
// or as the exit codes a shell uses for it.
func noShell(err error) bool {
	var exited exec.ExitError
	if errors.As(err, &exited) && (exited.ExitStatus() == 126 || exited.ExitStatus() == 127 || exited.ExitStatus() == 128) {
		return true
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, shellPath+" was not found") || strings.Contains(text, "no such file") || strings.Contains(text, "not found in $path") || strings.Contains(text, "enoent")
}

// readConsole passes on what the browser sends until it is gone.
func readConsole(conn *websocket.Conn, input io.Writer, sizes terminalSizes) {
	conn.SetReadLimit(consoleReadLimit)
	alive := func(string) error { return conn.SetReadDeadline(time.Now().Add(consoleSilence)) }
	conn.SetPongHandler(alive)
	for {
		_ = alive("")
		kind, message, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if kind == websocket.TextMessage {
			var size struct{ Cols, Rows int }
			if json.Unmarshal(message, &size) == nil && size.Cols > 0 && size.Rows > 0 && size.Cols <= maxConsoleSize && size.Rows <= maxConsoleSize {
				sizes.set(remotecommand.TerminalSize{Width: uint16(size.Cols), Height: uint16(size.Rows)})
			}
			continue
		}
		if _, err := input.Write(message); err != nil {
			return
		}
	}
}

// pingConsole ends the console when the browser is gone. readConsole does not see that while the shell takes no input.
func pingConsole(ctx context.Context, end context.CancelFunc, conn *websocket.Conn, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(consoleWriteTimeout)) != nil {
				end()
				return
			}
		}
	}
}
