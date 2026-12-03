// pi-sup's own permission gate, embedded in the pi-sup binary and loaded with `pi -e`.
//
// Every shell command pi wants to run becomes one select dialog. pi-sup answers it with the
// supervisor's decision. The labels and the title prefix are a contract with pi-sup's Go code
// (internal/gate/gate.go); a test there fails if they drift apart.

const TITLE_PREFIX = "pi-sup gate: ";
const ALLOW_ONCE = "Allow once";
const ALLOW_SESSION = "Allow for session";
const DENY = "Deny";
const DENY_STOP = "Deny and stop";
// A deny may carry the supervisor's reason after this separator ("Deny\n\nuse the edit tool"),
// which becomes the block reason pi reads with the refused call. An allow is matched exactly, so
// text after an allow label is an unknown answer, and an unknown answer blocks.
const REASON_SEP = "\n\n";

const SHELL_TOOLS = new Set(["bash", "powershell"]);

export default function piSupGate(pi: any) {
  // Exact commands the supervisor allowed for the rest of this pi session.
  const sessionAllowed = new Set<string>();
  // "Allow for session" means this pi session: a new, resumed or forked one asks again.
  pi.on("session_start", () => sessionAllowed.clear());

  pi.on("tool_call", async (event: any, ctx: any) => {
    if (!SHELL_TOOLS.has(event.toolName)) return;
    const command = String(event.input?.command ?? "");
    if (sessionAllowed.has(command)) return;

    const selection = await ctx.ui.select(
      `${TITLE_PREFIX}${event.toolName}\n\n${command}`,
      [ALLOW_ONCE, ALLOW_SESSION, DENY, DENY_STOP],
    );

    if (selection === ALLOW_ONCE) return;
    if (selection === ALLOW_SESSION) {
      sessionAllowed.add(command);
      return;
    }
    const [label, ...rest] = String(selection ?? "").split(REASON_SEP);
    const why = rest.join(REASON_SEP).trim();
    const because = why ? ` The supervisor's reason: ${why}` : "";
    if (label === DENY_STOP) {
      // terminate ends the run once this batch of tool calls is done (pi docs: extensions.md, tool_call)
      return { block: true, terminate: true, reason: `The supervisor denied this command and stopped the run.${because}` };
    }
    // Deny, a cancelled dialog, and anything unexpected all block: no answer is not an allow.
    return { block: true, reason: `The supervisor denied this command.${label === DENY ? because : ""}` };
  });
}
