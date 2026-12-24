import { FitAddon } from "@xterm/addon-fit";
import { Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { useEffect, useRef } from "react";

// controlKey maps Ctrl+letter to the terminal control character using the physical key. With a Korean or
// other IME active, the browser reports Ctrl+C as event.key "ㅊ" or "Process", which xterm cannot translate.
export function controlKey(event: KeyboardEvent): string {
  if (!event.ctrlKey || event.metaKey || event.altKey) {
    return "";
  }
  const letter = /^Key([A-Z])$/.exec(event.code);
  if (letter) {
    return String.fromCharCode(letter[1].charCodeAt(0) - 64);
  }
  const symbols: Record<string, string> = { BracketLeft: "\x1b", Backslash: "\x1c", BracketRight: "\x1d", Space: "\x00" };
  return symbols[event.code] ?? "";
}

// stripAnsi removes terminal escape sequences and carriage returns so a log reads as plain text.
export function stripAnsi(text: string): string {
  // eslint-disable-next-line no-control-regex
  return text.replace(/\x1b\[[0-9;?]*[ -/]*[@-~]/g, "").replace(/\r/g, "");
}

// useTerminal puts one terminal in the element of hostRef while the component is mounted. send gets what the user
// types, and onResize the size whenever it changes; neither may change between renders.
export function useTerminal(send: (value: string) => void, onResize?: (size: { cols: number; rows: number }) => void) {
  const hostRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<Terminal | null>(null);
  useEffect(() => {
    if (!hostRef.current) {
      return;
    }
    const term = new Terminal({
      convertEol: false,
      cursorBlink: true,
      fontFamily: '"JetBrains Mono", "SFMono-Regular", Menlo, Consolas, monospace',
      fontSize: 13,
      scrollback: 5000,
      theme: { background: "#0f1720", foreground: "#d7e0ea" },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(hostRef.current);
    term.attachCustomKeyEventHandler((event) => {
      const control = event.type === "keydown" ? controlKey(event) : "";
      if (control) {
        event.preventDefault();
        send(control);
        return false;
      }
      return true;
    });
    const input = term.onData(send);
    const resized = onResize && term.onResize(onResize);
    termRef.current = term;
    const resize = new ResizeObserver(() => {
      try {
        fit.fit();
      } catch {
        // The host is hidden (e.g. a collapsed tab); fit again when it is shown.
      }
    });
    resize.observe(hostRef.current);
    return () => {
      resize.disconnect();
      resized?.dispose();
      input.dispose();
      term.dispose();
      termRef.current = null;
    };
  }, [send, onResize]);
  return { hostRef, termRef };
}
