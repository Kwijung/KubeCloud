// splitCommand splits a command into its parts as a shell does: at spaces, with quotes and backslashes keeping
// them together. It expands nothing. It returns undefined when a quote is not closed.
export function splitCommand(text: string): string[] | undefined {
  const parts: string[] = [];
  let part: string | undefined;
  let quote = "";
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quote) {
      if (c === quote) {
        quote = "";
      } else if (c === "\\" && quote === '"' && (text[i + 1] === '"' || text[i + 1] === "\\")) {
        part += text[++i];
      } else {
        part += c;
      }
    } else if (c === '"' || c === "'") {
      quote = c;
      part ??= "";
    } else if (/\s/.test(c)) {
      if (part !== undefined) {
        parts.push(part);
        part = undefined;
      }
    } else {
      part = (part ?? "") + (c === "\\" && i + 1 < text.length ? text[++i] : c);
    }
  }
  if (quote) {
    return undefined;
  }
  return part === undefined ? parts : [...parts, part];
}

// joinCommand writes parts so that splitCommand gives them back.
export function joinCommand(parts: string[]): string {
  return parts.map((part) => (part !== "" && !/[\s"'\\]/.test(part) ? part : `"${part.replace(/["\\]/g, "\\$&")}"`)).join(" ");
}
