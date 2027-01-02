/**
 * The dashboard's two workers, as this browser takes their addresses: the service
 * worker that shows notifications, and the one that turns speech into text.
 *
 * THE ONE TRUSTED TYPES POLICY THE PAGE MAKES. The engine serves the dashboard
 * under `require-trusted-types-for 'script'`, where starting a worker by a plain
 * string throws, and names this policy as the only one that may be made
 * (internal/api/pagepolicy). It answers one of two addresses WHATEVER IT IS ASKED,
 * so all that injected script could do with it is start a worker the dashboard
 * has already.
 */

import { RECOGNIZER_URL } from "~/contract/dictation.ts";
import { PUSH_WORKER_POLICY, PUSH_WORKER_URL } from "~/contract/push.ts";

/** What this uses of the Trusted Types API. The address it answers is an object a sink takes. */
interface Factory {
  createPolicy(
    name: string,
    rules: { createScriptURL: (url: string) => string },
  ): { createScriptURL: (url: string) => string };
}

/** HELD ONCE MADE: a second policy of one name is refused. */
let policy: ReturnType<Factory["createPolicy"]> | null = null;

function address(of: typeof PUSH_WORKER_URL | typeof RECOGNIZER_URL): string {
  const types = (globalThis as { trustedTypes?: Factory }).trustedTypes;
  if (!types) return of;
  policy ??= types.createPolicy(PUSH_WORKER_POLICY, {
    createScriptURL: (url) => (url === RECOGNIZER_URL ? RECOGNIZER_URL : PUSH_WORKER_URL),
  });
  return policy.createScriptURL(of);
}

export const workerAddress = (): string => address(PUSH_WORKER_URL);

/** Starts the worker that turns speech into text (`lib/dictation/recognizer.js`). */
export const startRecognizer = (): Worker => new Worker(address(RECOGNIZER_URL));
