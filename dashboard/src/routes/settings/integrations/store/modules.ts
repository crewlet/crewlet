/**
 * What the store's pages ask the engine, and the change of the company's
 * settings that installs, updates or removes a module.
 *
 * INSTALLING IS A CHANGE OF THE SETTINGS and nothing else: a look reads a
 * package and says what it asks for, and `modules` in the company's settings
 * is what a node installs from.
 */

import type { ModuleOffer, ModuleRow, ModulesAnswer, StoreAnswer } from "~/contract/modules.ts";
import { rest } from "~/protocol/rest.ts";
import { useRest, type RestResult } from "~/lib/useRest.ts";
import type { SettingChange } from "~/lib/useSettingWrite.ts";
import { href } from "~/app/router.tsx";

/** The store's own segment under Integrations, which no module may be named. */
export const STORE = "store";

export const storePath = (name?: string): string[] => [
  "company",
  "integrations",
  STORE,
  ...(name ? [name] : []),
];

export const storeHref = (name?: string): string => href(storePath(name));

/** The modules this company installed; asks nothing for a reader who may not read them. */
export function useInstalled(asked: boolean): RestResult<ModulesAnswer> {
  return useRest(
    asked ? "/modules" : null,
    async (signal) => (await rest.get("/modules", signal)) as ModulesAnswer,
    { refetchOnFocus: true },
  );
}

/** What the store offers. */
export function useShelf(): RestResult<StoreAnswer> {
  return useRest(
    "/modules/store",
    async (signal) => (await rest.get("/modules/store", signal)) as StoreAnswer,
  );
}

/** What names a package: one of the store's by its name, an address, or a file. */
export type Asked = { name: string } | { address: string } | { file: Blob };

/**
 * A package is fetched while the request waits: the engine gives a registry two
 * minutes for it, so the page waits longer than that and hears why it failed.
 */
const LOOK_TIMEOUT_MS = 150_000;

/** Reads a package and says what installing it would ask for. */
export async function look(asked: Asked, signal: AbortSignal): Promise<ModuleOffer> {
  const answer =
    "file" in asked
      ? await rest.request("POST", "/modules", {
          body: asked.file,
          contentType: "application/octet-stream",
          signal,
          timeoutMs: LOOK_TIMEOUT_MS,
        })
      : await rest.request("POST", "/modules/look", {
          body: asked,
          signal,
          timeoutMs: LOOK_TIMEOUT_MS,
        });
  return answer.body as ModuleOffer;
}

/** The change that installs `m` under its name, or puts it in the place of what is there. */
export function installChange(m: ModuleRow, was: ModuleRow | null): SettingChange {
  return {
    // A MERGE KEEPS WHAT IT DOESN'T NAME, so a file that takes the place of a
    // published version takes its address off.
    patch: {
      modules: { [m.name]: { source: m.source || null, version: m.version, digest: m.digest } },
    },
    summary: was
      ? `Changed ${m.title} from ${was.version} to ${m.version}`
      : `Installed ${m.title} ${m.version}`,
  };
}

export function removeChange(m: ModuleRow): SettingChange {
  return { patch: { modules: { [m.name]: null } }, summary: `Removed ${m.title}` };
}

/** What a tool that manages the company's settings adds for `m`. */
export function snippetOf(m: { name: string; source: string; version: string; digest: string }) {
  return [
    "modules:",
    `  ${m.name}:`,
    ...(m.source ? [`    source: ${m.source}`] : []),
    `    version: ${m.version}`,
    `    digest: ${m.digest}`,
  ].join("\n");
}

/** Whether version `a` is newer than `b`, both three plain numbers. */
export function newer(a: string, b: string): boolean {
  const [x, y] = [a.split("."), b.split(".")];
  for (let i = 0; i < 3; i++) {
    const by = Number(x[i] ?? 0) - Number(y[i] ?? 0);
    if (by !== 0) return by > 0;
  }
  return false;
}
