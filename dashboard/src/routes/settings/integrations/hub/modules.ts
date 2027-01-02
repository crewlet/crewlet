/**
 * What the Hub's pages ask the engine, and the change of the company's
 * settings that installs, updates or removes a module.
 *
 * INSTALLING IS A CHANGE OF THE SETTINGS and nothing else: a look reads a
 * package and says what it asks for, and `modules` in the company's settings
 * is what a node installs from.
 */

import type {
  ModuleAnswer,
  ModuleOffer,
  ModuleRow,
  ModulesAnswer,
  CatalogAnswer,
  CatalogModule,
  CatalogModulePage,
} from "~/contract/modules.ts";
import type { CompanyDocument } from "~/protocol/types.ts";
import { moduleConnections } from "~/lib/connectedApps.ts";
import { agentRoles } from "~/lib/modelUses.ts";
import { pathSegment, rest } from "~/protocol/rest.ts";
import { useRest, type RestResult } from "~/lib/useRest.ts";
import type { SettingChange } from "~/lib/useSettingWrite.ts";
import { useViewer } from "~/lib/viewer.ts";
import { href } from "~/app/router.tsx";

/** The Hub's own segment under Integrations, which no module may be named. */
export const HUB = "catalog";

export const hubPath = (name?: string): string[] => [
  "company",
  "integrations",
  HUB,
  ...(name ? [name] : []),
];

export const hubHref = (name?: string): string => href(hubPath(name));

/** The modules this company installed; asks nothing for a reader who may not read them. */
export function useInstalled(asked: boolean): RestResult<ModulesAnswer> {
  return useRest(
    asked ? "/modules" : null,
    async (signal) => (await rest.get("/modules", signal)) as ModulesAnswer,
    { refetchOnFocus: true },
  );
}

/**
 * The installed modules, for a screen that names what `company` is connected to:
 * undefined until they are read, for a reader who may not read them and for a
 * company with no connection to one.
 */
export function useConnectedModules(
  company: CompanyDocument | null | undefined,
): ModuleRow[] | undefined {
  const viewer = useViewer();
  return useInstalled(viewer.admin && moduleConnections(company).length > 0).data?.modules;
}

/** What the Hub offers, asked for only by a page that shows some of it. */
export function useShelf(asked: boolean): RestResult<CatalogAnswer> {
  return useRest(
    asked ? "/modules/catalog" : null,
    async (signal) => (await rest.get("/modules/catalog", signal)) as CatalogAnswer,
  );
}

/** What the Hub has of one module beside its tile, asked for when its page is opened. */
export function useCatalogModule(name: string | null): RestResult<CatalogModulePage> {
  return useRest(
    name === null ? null : `catalog-module:${name}`,
    async (signal) =>
      (await rest.get(`/modules/catalog/${pathSegment(name!)}`, signal)) as CatalogModulePage,
  );
}

/** What names a package: one of the Hub's by its name, an address, or a file. */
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

/**
 * The change that installs a module under its name, or puts it in the place of
 * what is there, less the answers it doesn't take.
 */
export function installChange(
  document: CompanyDocument,
  { module: m, installed: was, stale }: ModuleOffer,
): SettingChange {
  return {
    // A MERGE KEEPS WHAT IT DOESN'T NAME, so a file that takes the place of a
    // published version takes its address off.
    patch: {
      modules: { [m.name]: { source: m.source || null, version: m.version, digest: m.digest } },
      ...withoutAnswers(document, stale),
    },
    summary: was
      ? `Changed ${m.title} from ${was.version} to ${m.version}`
      : `Installed ${m.title} ${m.version}`,
  };
}

type Settings = Record<string, unknown>;

/**
 * The part of a patch that takes answers out. A PATCH REPLACES A LIST WHOLE, so
 * where an agent gave one, the agents go back as they were read, less it.
 */
function withoutAnswers(document: CompanyDocument, stale: readonly ModuleAnswer[]): Settings {
  const patch: Settings = {};
  const connections: Record<string, { settings?: Settings; spend?: null }> = {};
  for (const a of stale.filter((a) => a.agent === "")) {
    const connection = (connections[a.connection] ??= {});
    if (a.setting === "") connection.spend = null;
    else (connection.settings ??= {})[a.setting] = null;
  }
  if (Object.keys(connections).length > 0) patch.integrations = connections;
  for (const list of ["roles", "units"]) {
    const copy = structuredClone({ [list]: (document as Settings)[list] });
    const agents = agentRoles(copy);
    for (const a of stale) {
      const parts = agents.get(a.agent)?.integrations as
        Record<string, { settings?: Settings }> | undefined;
      const settings = parts?.[a.connection]?.settings;
      if (!settings) continue;
      delete settings[a.setting];
      patch[list] = copy[list];
    }
  }
  return patch;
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

/**
 * Whether what is installed is the listed module: one of its name from another
 * address, or from a file, is somebody else's.
 */
export function isListed(installed: ModuleRow, listed: CatalogModule | undefined): boolean {
  return !!installed.source && installed.source === listed?.newest?.source;
}

/** The version the Hub has for an installed module that is newer, or null. */
export function updateOf(installed: ModuleRow | undefined, listed: CatalogModule | undefined) {
  const newest = listed?.newest;
  if (!installed || !newest || !isListed(installed, listed)) return null;
  return newer(newest.version, installed.version) ? newest : null;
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
