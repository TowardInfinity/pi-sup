// Loads pi-sup-gate.ts with a stub pi, answers one dialog per case, and prints what the gate
// returned to pi. Run by gate_test.go; node strips the TypeScript types itself.
import { pathToFileURL } from "node:url";

// A Windows path (C:\...) is not an import specifier; a file URL is.
const { default: gate } = await import(pathToFileURL(process.argv[2]).href);
const cases = JSON.parse(process.argv[3]);
const out = [];
for (const selection of cases) {
  let handler;
  gate({ on: (name, fn) => { if (name === "tool_call") handler = fn; } });
  const ctx = { ui: { select: async () => selection } };
  out.push((await handler({ toolName: "bash", input: { command: "ls" } }, ctx)) ?? null);
}
console.log(JSON.stringify(out));
