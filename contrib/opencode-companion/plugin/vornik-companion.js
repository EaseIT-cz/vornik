// vornik-companion: the Vornik companion plugin for opencode (LLD 29, GitHub #841).
// Installed by `vornikctl companion connect opencode`, which writes the three
// constants below for this machine; edit nothing here by hand.
//
// It appends Vornik's working rules and a session digest to opencode's system
// prompt. Appended to the LAST existing system string: on opencode 1.14.37 a
// pushed entry did not reach the model, appended text did (LLD 29 A2). The
// digest comes from `vornikctl companion session-start`, fetched once per
// session; the key stays in the file connect wrote and never passes through
// here. Nothing in this plugin throws into opencode.
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

// 0.2.0: the delegate and knowledge skills follow the Codex copies' wording
// change (GitHub #1198).
// 0.4.6: the backlog deposit script refuses a Vornik key (GitHub #1433).
// 0.4.5: the backlog deposit script refuses a PGP private key (GitHub #1426).
// 0.4.4: the backlog deposit script refuses a Telegram bot token (GitHub #1404).
// 0.4.3: the public copy of the backlog command finds docs/BACKLOG.md in your
// repository again (GitHub #1329).
// 0.4.2: the delegate and knowledge skills give one command that prints the
// memory scope without a password or token from the clone address (GitHub #1294).
// 0.4.1: configure-vornik says that setup asks a wide embedding model for vectors
// that fit (GitHub #1191).
// 0.4.0: configure-vornik helps pick the model for every role and memory step
// (GitHub #1192).
// 0.3.0: the delegate skill follows the one shared text (GitHub #1213).
// 0.4.7: the backlog deposit script refuses a connector's token (GitHub #1438).
const VERSION = "0.4.7";
const TESTED_OPENCODE = "1.14.37";
void VERSION; void TESTED_OPENCODE; // read by vornikctl companion doctor, not here

const VORNIKCTL = "vornikctl";
const KEY_NAME = "default";
const VORNIK_URL = "";

const DIGEST_TIMEOUT_MS = 8000;
const FALLBACK =
  "Vornik: the session digest is unavailable; call Vornik's recent_memory tool to catch up.";

function readGuidance() {
  try {
    const here = dirname(fileURLToPath(import.meta.url));
    return readFileSync(join(here, "vornik-companion-guidance.md"), "utf8");
  } catch {
    return "";
  }
}

const guidance = readGuidance();
const digests = new Map();

function withTimeout(promise, ms) {
  return Promise.race([
    promise,
    new Promise((resolve) => setTimeout(() => resolve(null), ms)),
  ]);
}

function digestFor($, sessionID) {
  if (digests.has(sessionID)) return digests.get(sessionID);
  const pending = (async () => {
    try {
      const args = ["companion", "session-start", "--name", KEY_NAME];
      if (VORNIK_URL) args.push("--url", VORNIK_URL);
      const out = await withTimeout($`${VORNIKCTL} ${args}`.quiet().nothrow().text(), DIGEST_TIMEOUT_MS);
      if (!out) return FALLBACK;
      return JSON.parse(out).additional_context || FALLBACK;
    } catch {
      return FALLBACK;
    }
  })();
  digests.set(sessionID, pending);
  return pending;
}

export const VornikCompanion = async ({ $ }) => ({
  "experimental.chat.system.transform": async (input, output) => {
    try {
      const digest = await digestFor($, (input && input.sessionID) || "no-session");
      const text = "\n\n" + guidance + "\n\n" + digest;
      if (output.system.length === 0) output.system.push(text);
      else output.system[output.system.length - 1] += text;
    } catch {
      // Never break opencode's request.
    }
  },
});
