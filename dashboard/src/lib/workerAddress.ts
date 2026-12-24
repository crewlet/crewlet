/**
 * The address of the dashboard's service worker, as this browser takes one.
 *
 * THE ONE TRUSTED TYPES POLICY THE PAGE MAKES. The engine serves the dashboard
 * under `require-trusted-types-for 'script'`, where registering a worker by a
 * plain string throws, and names this policy as the only one that may be made
 * (internal/api/pagepolicy). It answers the one address WHATEVER IT IS ASKED, so
 * all that injected script could do with it is register the worker the
 * dashboard has already.
 */

import { PUSH_WORKER_POLICY, PUSH_WORKER_URL } from "~/contract/push.ts";

/** What this uses of the Trusted Types API. The address it answers is an object a sink takes. */
interface Factory {
  createPolicy(
    name: string,
    rules: { createScriptURL: () => string },
  ): { createScriptURL: (url: string) => string };
}

/** HELD ONCE MADE: a second policy of one name is refused. */
let policy: ReturnType<Factory["createPolicy"]> | null = null;

export function workerAddress(): string {
  const types = (globalThis as { trustedTypes?: Factory }).trustedTypes;
  if (!types) return PUSH_WORKER_URL;
  policy ??= types.createPolicy(PUSH_WORKER_POLICY, { createScriptURL: () => PUSH_WORKER_URL });
  return policy.createScriptURL(PUSH_WORKER_URL);
}
