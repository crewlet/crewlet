/**
 * Company › Integrations as a reader meets it: one directory grouped by need,
 * Crewlet's own service first in each group, beside the page of the one
 * chosen.
 *
 * The derivation behind each line is held in `model.test.tsx` and the
 * catalogue's readings in `catalogue.test.tsx`. What only a render can hold is
 * how they meet: which line an address selects, what each kind of reader is
 * shown and, as importantly, never asked, and where the one control a tool
 * offers leads.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { LayerHost } from "@crewlethq/ui";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { Router, useRoute } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store, sessionRestored } from "~/protocol/index.ts";
import type {
  IntegrationTool,
  IntegrationsAnswer,
  ReconcileFinding,
  ReconcileStatus,
} from "~/contract/integrations.ts";
import { CHECK_BOUND_MS } from "~/contract/setup.ts";
import type { OrgServices } from "~/contract/services.ts";
import type { SetupListing, SetupToolState } from "~/protocol/types.ts";
import { withDerived } from "~/test/org.ts";
import { sshAnswer } from "./access/fixtures.ts";
import { SYNC_POLL_MS } from "~/lib/seatAccess/api.ts";
import { Integrations } from "./Directory.tsx";
import { installWindow } from "~/testing.tsx";
import { settled } from "~/test/settle.ts";
import { CONNECT_HINT } from "./home.ts";
import { engineJson } from "~/test/engineAnswer.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const expiring = "The Acme Ads key expires in 3 days.";

/**
 * Acme Ads connected with its admin token about to lapse, SSH connected and
 * working, and everything else not in use.
 */
const answer: IntegrationsAnswer = {
  integrations: [
    {
      key: "acme_ads",
      module: "acme_ads",
      title: "Acme Ads",
      configured: true,
      inbound: 4,
      reconcile: {
        phase: "ready",
        findings: [
          {
            kind: "credential_expiring",
            subject: "integrations.acme_ads.admin_token",
            detail: expiring,
            expires_at: "2026-10-02T00:00:00Z",
            phase: "degraded",
          },
        ],
      },
    },
    { key: "ssh", configured: true, inbound: 0, reconcile: { phase: "ready" } },
  ],
  tools: [
    {
      key: "acme_ads",
      surfaces: ["acme_ads"],
      unused: false,
      state: "attention",
      label: "Credential expiring",
      reason: expiring,
      surface: "acme_ads",
    },
    {
      key: "ssh",
      surfaces: ["ssh"],
      unused: false,
      state: "connected",
      label: "Connected",
      reason: "",
    },
  ],
  traffic_known: true,
  traffic_since: null,
};

function tool(key: string, configured = false): SetupToolState {
  return {
    key,
    configured,
    enabled: configured,
    satisfied: configured,
    agents_waiting: [],
    requirements: [
      {
        field: "admin_token",
        label: "Admin token",
        kind: "secret",
        config_path: `integrations.${key}.admin_token`,
        required: true,
        present: configured,
        resolved: configured,
      },
    ],
  };
}

const listing = {
  tools: [
    {
      ...tool("acme_ads", true),
      can_provision: true,
      module: { name: "acme_ads", version: "1.0.0", title: "Acme Ads", category: "advertising" },
    },
    tool("ssh", true),
  ],
  external_url: { value: "https://engine.example.com", config_path: "api.external_url" },
} as unknown as SetupListing;

const ADMIN = { login: "ana", owner: "ana", handle: "ana", grants: ["admin"], acts: [] };
const MEMBER = {
  login: "lee",
  owner: "lee",
  handle: "lee",
  grants: ["worklet", "doclet"],
  acts: [],
};
const NOBODY = { login: "", owner: "", grants: [], acts: [] };

const BUILT_IN: OrgServices = {
  tracker: "worklet",
  knowledge: "doclet",
  chat: "chatlet",
  code: "gitlet",
};

interface Mounted {
  /** Every socket question the page asked. */
  asked: string[];
  /** Every REST path the page fetched, with its method. */
  fetched: string[];
}

/**
 * The selection taken from the address, as App.tsx renders the page: one
 * page, never keyed on the selection, so a move between selections is a
 * change of address under a mounted page rather than a fresh mount.
 */
const ROUTED = Symbol("routed");

function RoutedIntegrations() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} />;
}

/** The page as `viewer`, on a company running `services`, at `kind`. */
function mount(
  viewer: unknown,
  kind?: string | typeof ROUTED,
  /** What the company runs, or null for a node running no company. */
  services: OrgServices | null = BUILT_IN,
  setup: { status: number; body: unknown } = { status: 200, body: listing },
  /** The company document the `config` question answers, or none at all. */
  config?: unknown,
  /**
   * What the page reads besides the defaults: each access read's answer for a
   * kind (nobody on it otherwise), and the integrations answer.
   */
  extra: {
    access?: (kind: string) => unknown;
    integrations?: IntegrationsAnswer;
    /** The chart's seats, where a case needs agents on it. */
    roles?: unknown[];
    /** The `limits` answer, the engine's rows of the settings a pane changes. */
    limits?: unknown;
    /** The `settings` answer, the engine's rows of the settings that are not numbers. */
    settings?: unknown;
    /** What a press of Check now is answered with; accepted over no look otherwise. */
    check?: () => Response;
    /** What `/setup/integrations/ssh` answers, which holds the servers. */
    ssh?: unknown;
  } = {},
): Mounted {
  const fetched: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      fetched.push(method === "GET" ? path : `${method} ${path}`);
      if (path === "/setup/integrations") return engineJson(setup.body, setup.status);
      if (path === "/modules") return engineJson({ modules: [] }, 200);
      if (path === "/setup/integrations/ssh" && extra.ssh) return engineJson(extra.ssh, 200);
      // AN APP'S AGENTS, as the access route answers them: nobody on it yet.
      const access = /^\/setup\/integrations\/([^/]+)\/access$/.exec(path);
      if (access && method === "GET") {
        return new Response(
          JSON.stringify(
            extra.access?.(access[1]!) ?? {
              kind: access[1],
              revision: "rev-1",
              unconnected: false,
              disconnecting: false,
              syncing: false,
              options: [],
              seats: [],
            },
          ),
          { status: 200 },
        );
      }
      if (method === "POST" && path.endsWith("/check"))
        return extra.check?.() ?? engineJson({ since: "2026-06-01T10:00:00Z" }, 202);
      return new Response(JSON.stringify({}), { status: 200 });
    }),
  );
  const store = new Store();
  store.applyOrg(
    withDerived({
      name: "Acme",
      roles: (extra.roles ?? []) as never[],
      ...(services ? { services } : {}),
    }),
  );
  const socket = new LiveSocket(store);
  const asked: string[] = [];
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) => {
    asked.push(what);
    if (what === "viewer") return Promise.resolve(viewer);
    // A NEW OBJECT ON EVERY ASK, as the wire decodes one.
    if (what === "integrations")
      return Promise.resolve(structuredClone(extra.integrations ?? answer));
    if (what === "config" && config !== undefined) return Promise.resolve(config);
    if (what === "limits" && extra.limits !== undefined) return Promise.resolve(extra.limits);
    if (what === "settings" && extra.settings !== undefined) return Promise.resolve(extra.settings);
    if (what === "work_projects") {
      return Promise.resolve({ projects: [], total: 0, census: { active: 0 } });
    }
    return new Promise(() => {});
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>{kind === ROUTED ? <RoutedIntegrations /> : <Integrations kind={kind} />}</Router>
      </ViewerProvider>
    </ClientContext.Provider>,
    { wrapper: LayerHost },
  );
  return { asked, fetched };
}

/** The integrations answer with these findings on SSH. */
function sshFinding(...findings: ReconcileFinding[]): IntegrationsAnswer {
  return {
    ...answer,
    integrations: answer.integrations.map((row) =>
      row.key === "ssh" ? { ...row, reconcile: { phase: "ready", findings } } : row,
    ),
  };
}

/** The company before it connects SSH: the integrations answer, and the setup listing. */
const noSSH: { integrations: IntegrationsAnswer } = {
  integrations: {
    ...answer,
    integrations: answer.integrations.filter((row) => row.key !== "ssh"),
    tools: (answer.tools ?? []).filter((t) => t.key !== "ssh"),
  },
};
const noSSHListing = {
  ...listing,
  tools: listing.tools.map((t) => (t.key === "ssh" ? tool("ssh") : t)),
} as SetupListing;

/** One finding, a note unless `phase` says otherwise. */
function finding(kind: string, subject: string, detail: string, phase = "ready"): ReconcileFinding {
  return { kind, subject, detail, phase };
}

/** The directory's line for `name`. */
async function line(name: RegExp | string): Promise<HTMLElement> {
  const nav = await screen.findByRole("navigation", { name: "Integrations" });
  return within(nav).getByRole("link", { name });
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  location.hash = "#/company/integrations";
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  sessionRestored();
  location.hash = "#/";
});

// GROUPED BY NEED, CREWLET'S OWN FIRST: the built-in answer to a need opens
// its group, beside the apps that answer it. A PRODUCT NAMES ITS MAKER beside
// it. Mutation: drop the services' vendor and the four lines lose "Crewlet".
test("the directory groups by need, with Crewlet's own service first in each", async () => {
  mount(MEMBER);
  const nav = await screen.findByRole("navigation", { name: "Integrations" });
  const groups = within(nav)
    .getAllByRole("heading")
    .map((h) => {
      const list = h.parentElement!.querySelector("ul")!;
      return [
        h.textContent,
        within(list)
          .getAllByRole("link")
          .map((a) => {
            const label = a.querySelector(".crewlet-directory__label")!.textContent;
            const hint = a.querySelector(".crewlet-directory__hint")?.textContent;
            return hint ? `${label} (${hint})` : label;
          }),
      ];
    });
  expect(groups).toEqual([
    ["Chat", ["Chatlet (Crewlet)", "Email (Crewlet)"]],
    ["Work tracking", ["Worklet (Crewlet)"]],
    ["Docs and knowledge", ["Doclet (Crewlet)"]],
    ["Code", ["Gitlet (Crewlet)"]],
    ["Cloud and Infrastructure", ["SSH"]],
  ]);
});

// AN APP NOBODY CONNECTED HAS NO LINE: those are in the Hub. Mutation: draw
// every line for an Admin and SSH is back.
test("each line carries its own state, and an app not in use has none", async () => {
  mount(ADMIN, undefined, BUILT_IN, { status: 200, body: noSSHListing }, undefined, noSSH);
  expect((await line(/Acme Ads/)).textContent).toContain("Needs attention");
  const nav = screen.getByRole("navigation", { name: "Integrations" });
  expect(within(nav).queryByRole("link", { name: /SSH/ })).toBeNull();
  expect(screen.getByRole("link", { name: "Add integration" }).getAttribute("href")).toBe(
    "#/company/integrations/catalog",
  );
  expect((await line(/Worklet/)).textContent).toContain("In use");
  expect((await line(/Chatlet/)).textContent).toContain("In use");
});

// AN ADDRESS IS A SELECTION: an app's key or a service.
test("an address selects its line", async () => {
  for (const [kind, name] of [
    ["ssh", /SSH/],
    ["worklet", /^Worklet/],
    ["gitlet", /^Gitlet/],
  ] as const) {
    mount(MEMBER, kind);
    expect((await line(name)).getAttribute("aria-current"), kind).toBe("page");
    cleanup();
  }
});

// WITH NOTHING CHOSEN, WHAT NEEDS A LOOK: each issue under its app's name,
// sending the reader to the app's page rather than fixing it out of context,
// on a button that says the fix it opens there.
test("the summary lists what needs a look and links to each app", async () => {
  mount(ADMIN);
  expect(await screen.findByText(expiring)).toBeTruthy();
  const tile = screen.getByText(expiring).closest(".int-issue") as HTMLElement;
  const open = within(tile).getByRole("link", { name: "Replace key Acme Ads" });
  expect(open.textContent).toBe("Replace key");
  expect(open.getAttribute("href")).toBe("#/company/integrations/acme_ads?edit=key");
});

// ON A PHONE THE BARE ADDRESS LEADS WITH WHAT NEEDS A LOOK, then the
// directory: one pane showed the list alone, and a step waiting on the reader
// was a dot in it. Mutation: show the list pane on the bare address and the
// summary is in a pane a phone never draws.
test("on a phone the bare address shows what needs a look above the directory", async () => {
  const screenAt = installWindow(390);
  try {
    mount(ADMIN);
    expect(await screen.findByText(expiring)).toBeTruthy();
    const split = document.querySelector(".crewlet-list-detail")!;
    expect(split.className).toContain("crewlet-list-detail--showing-detail");
    const detail = split.querySelector(".crewlet-list-detail__detail")!;
    expect(detail.contains(screen.getByText(expiring))).toBe(true);
    expect(
      within(detail as HTMLElement).getByRole("navigation", { name: "Integrations" }),
    ).toBeTruthy();
  } finally {
    screenAt.restore();
  }
});

// A SERVICE'S AGENTS ARE THE PRODUCT'S DATA GRID: a head over them, the
// agent sortable, each row its agent's page, and the whole name in the row.
// Mutation: back on the hand-built lines there is no table and no link.
test("a service's agents are a sortable grid whose rows open each agent", async () => {
  const long = "Principal Product Manager for Learner Journeys and Phrase Discovery";
  mount(ADMIN, "worklet", BUILT_IN, undefined, undefined, {
    roles: [{ name: long, handle: "pm", llm: "zulu" }],
  });
  const grid = await screen.findByRole("table", { name: "Agents in Worklet" });
  expect(within(grid).getByRole("button", { name: /Agent/ })).toBeTruthy();
  // THE STATE KEEPS ITS WORDS: its track is its content, never a capped share.
  const tracks = (grid.closest("[style]") as HTMLElement | null)?.style.gridTemplateColumns ?? "";
  expect(tracks.trim().endsWith("max-content")).toBe(true);
  expect(within(grid).getByText(long)).toBeTruthy();
  const open = within(grid)
    .getAllByRole("link")
    .find((a) => a.getAttribute("href") === "#/company/org/seats/pm");
  expect(open).toBeTruthy();
});

// A RE-READ THAT SAYS THE SAME THING DRAWS NO ROW AGAIN: the readings keep
// their identity while unchanged and the table is `memo` on stable props, so
// an idle Agents tab writes nothing into its inputs. Mutation: drop `memo` on
// AgentsAccess, or hand it a new closure per render, and every switch's
// attributes are written again on each re-read.
test("a re-read of an unchanged reading draws no row of the agents again", async () => {
  // THE SAME READING EACH TIME, as a new object: the fixture's times are relative.
  const reading = sshAnswer();
  const { fetched } = mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => structuredClone(reading),
  });
  await screen.findByRole("switch", { name: "SRE on SSH" });
  await settled(() => fetched.length);
  const writes: MutationRecord[] = [];
  const observer = new MutationObserver((records) => writes.push(...records));
  observer.observe(document.body, { attributes: true, subtree: true });
  const before = fetched.length;
  act(() => void document.dispatchEvent(new Event("visibilitychange")));
  await settled(() => fetched.length);
  observer.disconnect();
  expect(fetched.length).toBeGreaterThan(before);
  expect(writes.filter((r) => (r.target as Element).tagName === "INPUT").length).toBe(0);
});

// THE HOME IS WHAT IS IN USE: the connected apps and the services
// the company runs, each a compact card with its state and one action.
test("the home shows only what is in use, each a compact card with one action", async () => {
  mount(ADMIN);
  const inUse = await screen.findByRole("region", { name: /^In use/ });
  const names = [...inUse.querySelectorAll(".int-tile-link")].map((a) => a.textContent);
  expect(names).toEqual(["Chatlet", "Worklet", "Doclet", "Gitlet", "SSH", "Acme Ads"]);
  for (const card of inUse.querySelectorAll(".crewlet-catalog-tile")) {
    expect(card.className).toContain("crewlet-catalog-tile--compact");
  }
  const ads = within(inUse).getByRole("link", { name: "Acme Ads" }).closest("li") as HTMLElement;
  expect(within(ads).getByRole("link", { name: "Replace key Acme Ads" }).getAttribute("href")).toBe(
    "#/company/integrations/acme_ads?edit=key",
  );
  // THE COUNT BESIDE IN USE is of every card under it, the services included.
  expect(within(inUse).getAllByRole("heading")[0]!.textContent).toBe("In use 6");
});

// EVERY STATE IS DRAWN ONE WAY: a service's "In use" and an app's
// "Connected" are each the tone's dot and the word, on the tile and on the
// directory's row alike. A service's was a pill beside the apps' dots.
// Mutation: hand a service's tile or row a Tag again and this goes red.
test("a service's state and an app's are drawn the same way, tile and row", async () => {
  mount(ADMIN);
  const inUse = await screen.findByRole("region", { name: /^In use/ });
  for (const name of ["Worklet", "SSH"]) {
    const card = within(inUse).getByRole("link", { name }).closest(".crewlet-catalog-tile")!;
    const state = card.querySelector(".crewlet-catalog-tile__status")!;
    expect(state.querySelector(".crewlet-status-dot"), name).toBeTruthy();
    expect(card.querySelector(".crewlet-tag"), name).toBeNull();
  }
  expect(inUse.querySelector(".crewlet-catalog-tile__status")?.textContent?.trim()).toBe("In use");
  for (const name of [/Worklet/, /SSH/]) {
    const row = await line(name);
    expect(row.querySelector(".crewlet-status-dot"), String(name)).toBeTruthy();
    expect(row.querySelector(".crewlet-tag"), String(name)).toBeNull();
  }
});

// EVERY CARD'S ACTION NAMES ITS CARD: a reader listing the links in In use
// meets "Open Worklet" and "Replace key Acme Ads", never a column of
// "Open". Mutation: drop the action's aria-label and the names repeat.
test("each card's action is named for its app, and no two share a name", async () => {
  mount(ADMIN);
  const inUse = await screen.findByRole("region", { name: /^In use/ });
  const cards = [...inUse.querySelectorAll(".crewlet-catalog-tile")] as HTMLElement[];
  const names = cards.map((card) => {
    const title = card.querySelector(".int-tile-link")!.textContent!;
    const links = within(card).getAllByRole("link");
    const action = links[links.length - 1]!;
    const name = action.getAttribute("aria-label") ?? "";
    expect(name.startsWith(action.textContent!.trim()), name).toBe(true);
    expect(name.endsWith(title), name).toBe(true);
    return name;
  });
  expect(new Set(names).size).toBe(names.length);
});

// A FIX LANDS ON ITS FORM'S OWN ADDRESS, which stays: a reload or a copied
// link opens the same form, inside the Settings tab under the page's header.
test("an address naming a form opens it in place, and keeps it", async () => {
  location.hash = "#/company/integrations/acme_ads?edit=key";
  mount(ADMIN, ROUTED);
  expect(await screen.findByRole("form", { name: "Replace the Acme Ads key" })).toBeTruthy();
  expect(screen.getByRole("heading", { level: 2, name: "Acme Ads" })).toBeTruthy();
  expect(screen.getByRole("tab", { name: "Settings", selected: true })).toBeTruthy();
  await settled();
  expect(location.hash).toBe("#/company/integrations/acme_ads?edit=key");
});

// A FIX FOLLOWED FROM THE HOME OPENS ITS FORM: the page stays mounted while
// the address moves, and the form is the address's, not a mount's.
test("a fix followed from the home opens its form on the app's page", async () => {
  mount(ADMIN, ROUTED);
  const inUse = await screen.findByRole("region", { name: /^In use/ });
  const ads = within(inUse).getByRole("link", { name: "Acme Ads" }).closest("li") as HTMLElement;
  location.hash = within(ads)
    .getByRole("link", { name: /^Replace key/ })
    .getAttribute("href")!;
  expect(await screen.findByRole("form", { name: "Replace the Acme Ads key" })).toBeTruthy();
});

// COMING BACK THROUGH THE LIST LANDS ON THE PAGE, not the form: the list links
// the bare address, which for a working app is its Agents tab.
test("coming back to an app through the list does not reopen its form", async () => {
  location.hash = "#/company/integrations/acme_ads?edit=key";
  mount(ADMIN, ROUTED);
  expect(await screen.findByRole("form", { name: "Replace the Acme Ads key" })).toBeTruthy();
  location.hash = (await line(/SSH/)).getAttribute("href")!;
  expect(await screen.findByRole("heading", { level: 2, name: "SSH" })).toBeTruthy();
  location.hash = (await line(/Acme Ads/)).getAttribute("href")!;
  expect(await screen.findByRole("heading", { level: 2, name: "Acme Ads" })).toBeTruthy();
  expect(screen.getByRole("tab", { name: /Agents/, selected: true })).toBeTruthy();
  expect(screen.queryByRole("form", { name: "Replace the Acme Ads key" })).toBeNull();
});

// EACH TAB IS AN ADDRESS: a tab pressed is written into the address (so Back,
// a reload and a copied link land on it), and an address naming a tab opens
// on it. Mutation: hold the tab in state again and the address never moves.
test("each tab of an app's page has its own address", async () => {
  location.hash = "#/company/integrations/acme_ads?tab=activity";
  mount(ADMIN, ROUTED);
  expect(await screen.findByRole("tab", { name: "Activity", selected: true })).toBeTruthy();
  fireEvent.click(screen.getByRole("tab", { name: "Settings" }));
  await waitFor(() => expect(location.hash).toBe("#/company/integrations/acme_ads?tab=settings"));
  expect(await screen.findByRole("tab", { name: "Settings", selected: true })).toBeTruthy();
  location.hash = "#/company/integrations/acme_ads?tab=agents";
  expect(await screen.findByRole("tab", { name: /Agents/, selected: true })).toBeTruthy();
});

// EDIT SETTINGS OPENS IN PLACE: the header, its facts and the tabs stay, the
// form is inside the Settings tab at its own address, and Cancel returns to
// the tab's read view. Mutation: draw the form in place of the page again and
// the tabs are gone.
test("Edit settings opens the form inside the Settings tab, and Cancel returns to it", async () => {
  location.hash = "#/company/integrations/acme_ads?tab=settings";
  mount(ADMIN, ROUTED);
  fireEvent.click(await screen.findByRole("button", { name: "Edit settings" }));
  expect(await screen.findByRole("form", { name: "Acme Ads settings" })).toBeTruthy();
  expect(screen.getByRole("heading", { level: 2, name: "Acme Ads" })).toBeTruthy();
  expect(screen.getByRole("tab", { name: "Settings", selected: true })).toBeTruthy();
  expect(screen.getByRole("tab", { name: /Agents/ })).toBeTruthy();
  expect(location.hash).toBe("#/company/integrations/acme_ads?edit=settings");
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(location.hash).toBe("#/company/integrations/acme_ads?tab=settings"));
  expect(screen.queryByRole("form", { name: "Acme Ads settings" })).toBeNull();
  expect(await screen.findByRole("button", { name: "Edit settings" })).toBeTruthy();
});

/** The listing with `key`'s own connection set but not finished. */
const unfinished = (key: string) =>
  ({
    ...listing,
    tools: listing.tools.map((t) =>
      t.key === key ? { ...t, satisfied: false, form_complete: false } : t,
    ),
  }) as unknown as SetupListing;

// A SAVE THAT FINISHES THE SETUP LANDS ON AGENTS, decided from the reading that
// shows the save, never from the one before it, which would open the form again.
// Mutation: close the form at once on an unfinished connection and the page
// lands back on the form.
test("saving the last answer of an unfinished connection lands on Agents", async () => {
  location.hash = "#/company/integrations/ssh";
  // THE READ AFTER THE SAVE STILL PREDATES IT, as an engine's may; the next has it.
  let after = -1;
  const setup = {
    status: 200,
    get body(): unknown {
      if (after < 0) return unfinished("ssh");
      return after++ === 0 ? unfinished("ssh") : listing;
    },
  };
  mount(ADMIN, ROUTED, BUILT_IN, setup);
  const form = await screen.findByRole("form", { name: "SSH settings" });
  fireEvent.change(within(form).getByLabelText(/Admin token/), { target: { value: "glpat-new" } });
  after = 0;
  fireEvent.click(within(form).getByRole("button", { name: "Save" }));
  await waitFor(() => expect(location.hash).toBe("#/company/integrations/ssh"));
  expect(await screen.findByRole("tab", { name: /Agents/, selected: true })).toBeTruthy();
  expect(screen.queryByRole("form", { name: "SSH settings" })).toBeNull();
});

// THE QUESTION COUNTS THE SERVERS IT TAKES, read as it opens. Mutation: pass no
// number to the dialog.
test("disconnecting SSH says how many servers go", async () => {
  location.hash = "#/company/integrations/ssh";
  mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    ssh: { key: "ssh", ssh: { hosts: [{ id: "web-1" }, { id: "db-1" }] } },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  expect(
    await screen.findByText("The list of 2 servers and what each allows is removed."),
  ).toBeTruthy();
});

// AN UNFINISHED CONNECTION LEADS WITH ITS SETUP: the bare address opens the
// form (written into the address), and its Agents tab says what is next
// rather than offering agents it cannot give access to yet.
test("an unfinished connection opens on its form, and its Agents tab leads with the next step", async () => {
  location.hash = "#/company/integrations/acme_ads";
  mount(ADMIN, ROUTED, BUILT_IN, { status: 200, body: unfinished("acme_ads") });
  expect(await screen.findByRole("form", { name: "Acme Ads settings" })).toBeTruthy();
  await waitFor(() => expect(location.hash).toBe("#/company/integrations/acme_ads?edit=settings"));
  location.hash = "#/company/integrations/acme_ads?tab=agents";
  expect(await screen.findByText("Finish setting up Acme Ads")).toBeTruthy();
  expect(screen.queryByRole("form", { name: "Acme Ads settings" })).toBeNull();
  expect(screen.queryByRole("table")).toBeNull();
});

/** Acme Ads connected, with one agent turned on and waiting on a step of its own. */
const waitingAgent = {
  ...listing,
  tools: listing.tools.map((t) =>
    t.key === "acme_ads"
      ? {
          ...t,
          agents_waiting: ["sre-lead"],
          seats: [
            {
              handle: "sre-lead",
              name: "SRE Lead",
              requirements: [],
              enrolled: true,
              satisfied: false,
              detail: "no app of its own yet",
            },
          ],
        }
      : t,
  ),
} as unknown as SetupListing;

// AN AGENT'S OWN STEP NEVER HIDES THE AGENTS: a working connection lands on
// its agents, says how many wait, and offers no settings form to finish.
// Mutation: read a waiting agent as an unfinished connection and the form
// opens, the callout says "Finish setting up" and the table goes.
test("a working connection with an agent waiting lists its agents and counts the one waiting", async () => {
  location.hash = "#/company/integrations/acme_ads";
  mount(ADMIN, ROUTED, BUILT_IN, { status: 200, body: waitingAgent }, undefined, {
    access: () => sshAnswer(),
  });
  expect(await screen.findByText("1 agent can't act on Acme Ads yet")).toBeTruthy();
  expect(screen.getByText(/SRE Lead has a step left, on its row below/)).toBeTruthy();
  expect(await screen.findByRole("table")).toBeTruthy();
  expect(screen.queryByText("Finish setting up Acme Ads")).toBeNull();
  expect(screen.queryByRole("form", { name: "Acme Ads settings" })).toBeNull();
  expect(location.hash).toBe("#/company/integrations/acme_ads");
});

// A HOME WITH NOTHING IN USE says so and points at the list.
test("a company with nothing in use is told to pick from the list", async () => {
  mount(MEMBER, undefined, { tracker: "none", knowledge: "none", chat: "none", code: "none" });
  expect(await screen.findByText("Nothing is in use yet")).toBeTruthy();
  expect(screen.queryByRole("region", { name: /^In use/ })).toBeNull();
});

// AN APP'S PAGE: its header, its tabs, and the one action the engine's state
// asks for. Replace key opens the settings form in place inside the Settings
// tab, saying why, with the header, the tabs and the directory still there.
test("an app's page offers Replace key, which opens its form in the Settings tab", async () => {
  location.hash = "#/company/integrations/acme_ads";
  mount(ADMIN, ROUTED);
  expect(await screen.findByRole("heading", { level: 2, name: "Acme Ads" })).toBeTruthy();
  expect(screen.getByRole("tab", { name: /Agents/, selected: true })).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: "Replace key Acme Ads" }));
  expect(await screen.findByRole("form", { name: "Replace the Acme Ads key" })).toBeTruthy();
  expect(screen.getByRole("tab", { name: "Settings", selected: true })).toBeTruthy();
  expect(location.hash).toBe("#/company/integrations/acme_ads?edit=key");
  expect(await line(/Acme Ads/)).toBeTruthy();
  // OPENED FROM AGENTS IT IS A MOVE, which Back undoes and that tab's guard is asked about.
  // Mutation: open it by a replace.
  history.back();
  await waitFor(() => expect(location.hash).toBe("#/company/integrations/acme_ads"));
  expect(screen.getByRole("tab", { name: /Agents/, selected: true })).toBeTruthy();
});

// CHECK NOW SITS AT THE FAR END OF THE TAB ROW, beside the tabs and never
// among them, on every tab of a connected app, and asks the loop to look.
test("Check now sits beside the tabs on every tab, and asks the loop to look", async () => {
  const { fetched } = mount(ADMIN, "acme_ads");
  const tabs = await screen.findByRole("tablist", { name: "Acme Ads sections" });
  const check = await screen.findByRole("button", { name: "Check now" });
  expect(tabs.contains(check)).toBe(false);
  fireEvent.click(screen.getByRole("tab", { name: /Activity/ }));
  expect(screen.getByRole("button", { name: "Check now" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Check now" }));
  await waitFor(() => expect(fetched).toContain("POST /setup/integrations/acme_ads/check"));
});

/** The integrations answer with Acme Ads last looked at `at`, and what that found. */
function lookedAt(
  at: string,
  found: ReconcileStatus = { phase: "ready" },
  tool: Partial<IntegrationTool> = { state: "connected", label: "Connected", reason: "" },
): IntegrationsAnswer {
  return {
    ...answer,
    integrations: answer.integrations.map((row) =>
      row.key === "acme_ads"
        ? { ...row, reconcile: { findings: [], ...found, last_attempt_at: at } }
        : row,
    ),
    tools: answer.tools!.map((row) => (row.key === "acme_ads" ? { ...row, ...tool } : row)),
  };
}

const LOOKED = "2026-06-01T10:00:00Z";
const PRESSED = "2026-06-01T10:05:00Z";

/** Acme Ads looked at once before the press, on a clock that only the case moves. */
async function beforeACheck(check?: () => Response, kind: string | typeof ROUTED = "acme_ads") {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  const read = lookedAt(LOOKED);
  const { asked, fetched } = mount(ADMIN, kind, BUILT_IN, undefined, undefined, {
    integrations: read,
    check: check ?? (() => engineJson({ since: PRESSED }, 202)),
  });
  const reads = () => asked.length + fetched.length;
  await settled(reads);
  return {
    fetched,
    press: async () => {
      fireEvent.click(screen.getByRole("button", { name: "Check now" }));
      await settled(reads);
    },
    /** Moves the clock, and lets what that asked for land. */
    pass: async (ms: number) => {
      await act(() => vi.advanceTimersByTimeAsync(ms));
      await settled(reads);
    },
    /** What the engine's rows say from now on. */
    now: (next: IntegrationsAnswer) => Object.assign(read, next),
  };
}

// CHECK NOW LASTS AS LONG AS THE APP TAKES, and what comes of it is the app's own
// state: a silent app outlasts every request, and the page said of the engine, which
// was well, that it did not answer, over a "Connected" that was true no longer.
// Mutation: end the check with its request, or follow it at the settled cadence.
test("Check now is at work until the app was looked at, and the state turns with it", async () => {
  const at = await beforeACheck();
  await at.press();
  await at.pass(55_000);
  expect(screen.getByRole("button", { name: "Checking" }).getAttribute("aria-busy")).toBe("true");
  expect(screen.queryByText(/engine/i, { selector: ".t-caption" })).toBeNull();

  const away = "Acme Ads did not answer in time.";
  at.now(
    lookedAt(
      PRESSED,
      { phase: "activating", actor: "engine", unreached: true, last_problem: away },
      { state: "not_connected", label: "Can't be reached", reason: away },
    ),
  );
  await at.pass(SYNC_POLL_MS);
  // On the page and in the list beside it.
  expect(screen.getAllByText("Can't be reached")).toHaveLength(2);
  expect(screen.getByRole("button", { name: "Check now" }).getAttribute("aria-busy")).not.toBe(
    "true",
  );
  expect(at.fetched.filter((path) => path.endsWith("/check"))).toHaveLength(1);
});

// A LOOK AT WORK BEFORE THE PRESS IS NO ANSWER TO IT: it may have read the app before
// the person put it right. Mutation: end the check on any look the page did not hold.
test("a look that had begun before the press does not end the check", async () => {
  const at = await beforeACheck();
  await at.press();
  at.now(lookedAt("2026-06-01T10:04:59Z"));
  await at.pass(SYNC_POLL_MS);
  expect(screen.getByRole("button", { name: "Checking" })).toBeTruthy();
  at.now(lookedAt("2026-06-01T10:05:09Z"));
  await at.pass(SYNC_POLL_MS);
  expect(screen.getByRole("button", { name: "Check now" })).toBeTruthy();
});

// THE CHECK IS THE APP'S, not the view's: a person who looks at another app meanwhile
// comes back to one still at work. Mutation: hold it in the app's pane.
test("a check is still at work when its app is opened again", async () => {
  location.hash = "#/company/integrations/acme_ads";
  const at = await beforeACheck(undefined, ROUTED);
  await at.press();
  const nav = screen.getByRole("navigation", { name: "Integrations" });
  fireEvent.click(within(nav).getByRole("link", { name: /SSH/ }));
  await at.pass(0);
  expect(screen.queryByRole("button", { name: "Checking" })).toBeNull();
  fireEvent.click(within(nav).getByRole("link", { name: /Acme Ads/ }));
  await at.pass(0);
  expect(screen.getByRole("button", { name: "Checking" })).toBeTruthy();
});

// A CHECK THAT LEFT NOTHING ENDS WITH THE ENGINE'S OWN BOUND on one, and says so until
// the app is looked at after all. Mutation: wait for a look alone, and it never ends.
test("a check that comes to nothing says so, until the next look", async () => {
  const unfinished = "This check didn’t finish. Crewlet looks at Acme Ads again by itself.";
  const at = await beforeACheck();
  await at.press();
  await at.pass(CHECK_BOUND_MS);
  expect(screen.getByRole("button", { name: "Check now" })).toBeTruthy();
  expect(screen.getByText(unfinished)).toBeTruthy();
  at.now(lookedAt("2026-06-01T10:20:00Z"));
  await at.pass(60_000);
  expect(screen.queryByText(unfinished)).toBeNull();
});

// CHECK NOW REFUSED IS SAID BY WHOEVER ANSWERED IT: the engine's words where
// it wrote the refusal, and who answered where something in front of it did
// ([RestError.unanswered]). Mutation: word it from the body alone, as the
// check did, and the gateway's JSON with no detail reads "Refused.".
test.each([
  [
    "a gateway's",
    () => new Response(JSON.stringify({ message: "Service Unavailable" }), { status: 503 }),
    "Something in front of the engine answered 503.",
  ],
  [
    "the engine's",
    () => engineJson({ error: "unavailable", detail: "Nothing was checked." }, 503),
    "Nothing was checked.",
  ],
])("Check now %s answer refused says who refused it", async (_whose, check, said) => {
  mount(ADMIN, "acme_ads", BUILT_IN, undefined, undefined, { check });
  fireEvent.click(await screen.findByRole("button", { name: "Check now" }));
  expect(await screen.findByText(said)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Check now" })).toBeTruthy();
  expect(screen.queryByText(/^Refused\.$|Service Unavailable/)).toBeNull();
});

// AN ANSWER THAT NEVER CAME IS OVER WITH THE NEXT LOOK: the check may have begun all
// the same. Mutation: keep the words until the next press.
test("what Check now says of a gateway goes once a later look stands", async () => {
  const at = await beforeACheck(
    () => new Response(JSON.stringify({ message: "Gateway Timeout" }), { status: 504 }),
  );
  await at.press();
  expect(screen.getByText(/answered 504/)).toBeTruthy();
  at.now(lookedAt("2026-06-01T10:01:00Z"));
  await at.pass(4_000);
  expect(screen.queryByText(/answered 504/)).toBeNull();
});

// THE COMPANY'S OWN CHAT IS NOT DISCONNECTED: the page reads the engine's row of
// the job as the dialog opens. Mutation: open the question without the jobs.
test("disconnecting the app the company keeps its tasks in says to choose another first", async () => {
  mount(ADMIN, "acme_ads", BUILT_IN, undefined, undefined, {
    settings: {
      settings: [
        {
          key: "tracker.backend",
          group: "tracker",
          kind: "choice",
          value: "acme_ads",
          default: "worklet",
          set: true,
          off: false,
          has_off: false,
          choices: [
            { value: "worklet", title: "Worklet" },
            { value: "acme_ads", title: "Acme Ads" },
          ],
        },
      ],
    },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  expect(
    await screen.findByText(/Acme Ads is your company’s work tracker, so it can’t be disconnected/),
  ).toBeTruthy();
  expect(screen.getByRole("link", { name: "Choose another" })).toBeTruthy();
});

// AN APP THAT IS LEAVING offers no second disconnect, until the first is held. Mutation:
// draw the button from the connection alone.
test("an app being disconnected offers no Disconnect until something holds it", async () => {
  const seen = structuredClone(answer);
  seen.integrations[0]!.reconcile = { phase: "disconnecting", disconnecting: true };
  const at = () => mount(ADMIN, "acme_ads", BUILT_IN, undefined, undefined, { integrations: seen });
  at();
  // In the list and on the page.
  expect(await screen.findAllByText("Disconnecting")).toHaveLength(2);
  expect(screen.queryByRole("button", { name: /^Disconnect/ })).toBeNull();
  expect(screen.queryByRole("button", { name: "" })).toBeNull();
  cleanup();
  seen.integrations[0]!.reconcile = {
    phase: "disconnecting",
    disconnecting: true,
    last_error: "dial tcp: connection refused",
    teardown_held_by: "vendor",
  };
  at();
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect anyway" }));
  expect(await screen.findByText("Disconnecting Acme Ads hasn’t finished yet")).toBeTruthy();
});

// WHAT THE PAGE KNOWS OF A HELD DISCONNECT IS IN ITS QUESTION: that the app sends events to
// Crewlet's address, and that the accounts were to go too, which asking again keeps to.
// Mutation: open the question on the connection alone.
test("a held disconnect's question knows what was asked for", async () => {
  const seen = structuredClone(answer);
  Object.assign(seen.integrations[0]!, {
    inbound_path: "/webhooks/acme_ads",
    reconcile: {
      phase: "disconnecting",
      disconnecting: true,
      remove_seats: true,
      last_error: "dial tcp: connection refused",
      teardown_held_by: "vendor",
    },
  });
  mount(ADMIN, "acme_ads", BUILT_IN, undefined, undefined, { integrations: seen });
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect anyway" }));
  expect(await screen.findByText(/^Acme Ads may keep sending events until you/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  const sent = () => vi.mocked(fetch).mock.calls.filter(([, init]) => init?.method === "DELETE");
  await waitFor(() => expect(sent()).toHaveLength(1));
  expect(JSON.parse(String(sent()[0]![1]!.body))).toEqual({ remove_seats: true, force: false });
});

// A LOOK THAT FAILED TAKES AWAY WHAT THE ONE BEFORE IT FOUND, as the engine recorded
// it: left standing, that reads as this one's finding.
test("a check that failed takes the earlier look's findings off the page", async () => {
  const away = "Acme Ads could not be reached: the connection failed.";
  const seen = structuredClone(answer);
  mount(ADMIN, "acme_ads", BUILT_IN, undefined, undefined, {
    integrations: seen,
    check: () => {
      seen.integrations[0]!.reconcile = {
        phase: "activating",
        last_error: "dial tcp: connection refused",
        last_problem: away,
        last_attempt_at: LOOKED,
      };
      seen.tools![0]!.reason = away;
      return engineJson({ since: LOOKED }, 202);
    },
  });
  expect(await screen.findByText(expiring)).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: "Check now" }));
  expect(await screen.findByText(away)).toBeTruthy();
  expect(screen.queryByText(expiring)).toBeNull();
});

// THE AGENTS TAB COUNTS THE AGENTS THAT ARE ON, once the access answer has
// said: one of SSH's agents. Mutation: count every agent and it reads more.
test("the Agents tab counts the agents that are on", async () => {
  mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => sshAnswer(),
  });
  const tab = await screen.findByRole("tab", { name: /Agents/ });
  // THE TAB BAR AND ITS PANEL share one `.tab-detail` column, one shared
  // step apart, rather than standing the pane's own gap from each other.
  expect(tab.closest(".tab-detail")?.querySelector(".int-tab")).toBeTruthy();
  await waitFor(() => expect(within(tab).getByText("1")).toBeTruthy());
  expect(within(tab).queryByText("3")).toBeNull();
});

/** The answer in which an agent has a step of its own left at `kind`. */
const seatWaiting = (kind: string): IntegrationsAnswer => ({
  ...answer,
  integrations: answer.integrations.map((row) =>
    row.key === kind
      ? {
          ...row,
          reconcile: {
            phase: "awaiting_admin",
            actor: "admin",
            findings: [
              {
                kind: "approval_required",
                subject: "sre",
                detail: "Ask an administrator to approve SRE's role",
                phase: "awaiting_admin",
                seat: true,
              },
            ],
          },
        }
      : row,
  ),
});

// THE REASON IS TRUE ON EVERY TAB, so it stands above them, once: a save lands on
// Settings, which said "Needs attention" and left why to another tab. The dot on Agents
// is for an agent's own step. The key's form says the reason itself.
// Mutation: draw the issues inside the Agents tab again.
test("what is wrong with a connection is said once above its tabs, on each of them", async () => {
  location.hash = "#/company/integrations/acme_ads?tab=settings";
  mount(ADMIN, ROUTED);
  for (const name of ["Settings", /Activity/, /Agents/]) {
    fireEvent.click(await screen.findByRole("tab", { name }));
    const tab = await screen.findByRole("tab", { name, selected: true });
    const said = screen.getAllByText(expiring);
    expect(said).toHaveLength(1);
    const above = said[0]!.compareDocumentPosition(tab) & Node.DOCUMENT_POSITION_FOLLOWING;
    expect(above, String(name)).toBeTruthy();
  }
  const agents = screen.getByRole("tab", { name: /Agents/ });
  expect(agents.querySelector(".crewlet-tabs__marker--warning")).toBeNull();
  const issue = screen.getByText(expiring).closest(".int-issue") as HTMLElement;
  fireEvent.click(within(issue).getByRole("button", { name: "Replace key" }));
  expect(await screen.findByRole("form", { name: "Replace the Acme Ads key" })).toBeTruthy();
  expect(document.querySelector(".int-issue")).toBeNull();
});

// THE WAY TO A SIGN-IN ENDS AT ITS BUTTON, also where the form folds the row away and where
// others write the document, which a sign-in doesn't change. The page's head offers no key.
// Mutation: open the settings at the top, or hold the form with the document.
test.each([
  ["an administrator", ADMIN],
  [
    "one who can't write the document",
    { ...ADMIN, config_writer: false, config_managed_by: ["gitops"] },
  ],
])("a sign-in that ended leads %s to the form's own button", async (_who, viewer) => {
  const ended = "The company's sign-in at Acme Ads came to its end.";
  const [ads, ...rest] = answer.integrations;
  const integrations = {
    ...answer,
    integrations: [
      {
        ...ads!,
        reconcile: {
          phase: "unconfigured",
          findings: [
            {
              kind: "credential_rejected",
              subject: "integrations.acme_ads.session",
              detail: ended,
              remedy: "Sign in again",
              phase: "unconfigured",
            },
          ],
        },
      },
      ...rest,
    ],
  } as IntegrationsAnswer;
  const held = tool("acme_ads", true);
  const [token] = held.requirements;
  const requirements = [
    { ...token!, connect: true },
    {
      field: "session",
      label: "Sign in with Acme",
      kind: "consent",
      config_path: "",
      required: false,
      present: true,
      resolved: true,
    },
  ];
  const body = { ...listing, tools: [{ ...held, requirements }] };
  mount(viewer, undefined, BUILT_IN, { status: 200, body }, undefined, { integrations });
  const links = await screen.findAllByRole("link", { name: "Sign in again Acme Ads" });
  expect(links[0]!.getAttribute("href")).toBe("#/company/integrations/acme_ads?edit=signin");
  cleanup();
  location.hash = "#/company/integrations/acme_ads";
  mount(viewer, ROUTED, BUILT_IN, { status: 200, body }, undefined, { integrations });
  const issue = (await screen.findByText(ended)).closest(".int-issue") as HTMLElement;
  expect(screen.queryByRole("button", { name: /^Replace key/ })).toBeNull();
  fireEvent.click(within(issue).getByRole("button", { name: "Sign in again" }));
  const form = await screen.findByRole("form", { name: "Acme Ads settings" });
  expect(location.hash).toBe("#/company/integrations/acme_ads?edit=signin");
  const button = within(form).getByRole("button", { name: "Sign in again" });
  // The sign-in alone has no fold.
  expect(button.closest("details")?.open ?? viewer !== ADMIN).toBe(true);
  expect(document.activeElement).toBe(button);
});

// THE SIGN-IN ALONE where others write the document: everything else on the form would change
// it, and an app where nobody signs in opens nothing for it.
// Mutation: draw the whole form, or keep its Save.
test("a managed document's sign-in form holds the sign-in alone", async () => {
  const managed = { ...ADMIN, config_writer: false, config_managed_by: ["gitops"] };
  const held = tool("acme_ads", true);
  const consent = {
    field: "session",
    label: "Sign in with Acme",
    kind: "consent",
    config_path: "",
    required: false,
    present: true,
    resolved: true,
  };
  const body = { ...listing, tools: [{ ...held, requirements: [...held.requirements, consent] }] };
  location.hash = "#/company/integrations/acme_ads?edit=signin";
  mount(managed, ROUTED, BUILT_IN, { status: 200, body });
  const form = await screen.findByRole("form", { name: "Acme Ads settings" });
  expect(within(form).getByRole("button", { name: "Sign in again" })).toBeTruthy();
  expect(within(form).queryByLabelText(/Admin token/)).toBeNull();
  expect(within(form).queryByRole("button", { name: "Save" })).toBeNull();
  cleanup();
  mount(managed, ROUTED);
  await screen.findByRole("tab", { name: /Agents/ });
  expect(screen.queryByRole("form")).toBeNull();
});

// WHAT WAS TYPED IS NOT LOST TO A CLICK: another tab, as any other way out, asks first and
// keeps both the form and the words. With nothing typed it asks nothing.
// Mutation: hold the guard always, or never.
test("leaving the settings asks first where something was typed", async () => {
  location.hash = "#/company/integrations/acme_ads?edit=settings";
  mount(ADMIN, ROUTED);
  const box = async () => (await screen.findByLabelText(/Admin token/)) as HTMLInputElement;
  await box();
  fireEvent.click(screen.getByRole("tab", { name: /Activity/ }));
  expect(location.hash).toContain("tab=activity");
  cleanup();

  location.hash = "#/company/integrations/acme_ads?edit=settings";
  mount(ADMIN, ROUTED);
  fireEvent.change(await box(), { target: { value: "typed" } });
  fireEvent.click(screen.getByRole("tab", { name: /Activity/ }));
  expect(await screen.findByText("Leave without saving?")).toBeTruthy();
  expect(location.hash).toContain("edit=settings");
  fireEvent.click(screen.getByRole("button", { name: "Keep editing" }));
  expect((await box()).value).toBe("typed");
  fireEvent.click(screen.getByRole("tab", { name: /Activity/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Leave" }));
  await waitFor(() => expect(location.hash).toContain("tab=activity"));
});

// "LEAVE" SAVES NOTHING, pressed or answered with Enter: the question is a form of its own, and
// its submit is not the settings'. The form here is complete, so a submit of it would be sent.
// Mutation: draw the question inside the settings' form.
test.each([
  ["pressed", (leave: HTMLElement) => fireEvent.click(leave)],
  ["answered with Enter", (leave: HTMLElement) => fireEvent.submit(leave.closest("form")!)],
])("leaving a changed form writes nothing, %s", async (_how, answered) => {
  const writes = (m: Mounted) => m.fetched.filter((path) => path.endsWith("/inputs"));
  location.hash = "#/company/integrations/acme_ads?edit=settings";
  const page = mount(ADMIN, ROUTED);
  fireEvent.change(await screen.findByLabelText(/Admin token/), { target: { value: "typed" } });
  fireEvent.click(screen.getByRole("tab", { name: /Activity/ }));
  answered(await screen.findByRole("button", { name: "Leave" }));
  await waitFor(() => expect(location.hash).toContain("tab=activity"));
  await waitFor(() => expect(screen.queryByRole("form")).toBeNull());
  expect(writes(page)).toEqual([]);
  cleanup();

  // The same form, saved, is sent: what the silence above is worth.
  location.hash = "#/company/integrations/acme_ads?edit=settings";
  const saved = mount(ADMIN, ROUTED);
  fireEvent.change(await screen.findByLabelText(/Admin token/), { target: { value: "typed" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await waitFor(() => expect(writes(saved)).toHaveLength(1));
});

// WHERE OTHERS WRITE THE DOCUMENT the settings can't be opened to change, so the issue's own
// button says who to ask rather than doing nothing. Mutation: hold it with the tool alone.
test("a managed document holds an issue's way to the settings, with why", async () => {
  const managed = { ...ADMIN, config_writer: false, config_managed_by: ["gitops"] };
  const refused = "Acme Ads does not know what the setup names.";
  const [ads, ...rest] = answer.integrations;
  const finding = {
    kind: "credential_rejected",
    subject: "integrations.acme_ads",
    detail: refused,
    phase: "unconfigured",
  };
  const integrations = {
    ...answer,
    integrations: [{ ...ads!, reconcile: { phase: "unconfigured", findings: [finding] } }, ...rest],
  } as IntegrationsAnswer;
  const held = tool("acme_ads", true);
  const requirements = held.requirements.map((r) => ({ ...r, required: false }));
  const body = { ...listing, tools: [{ ...held, requirements }] };
  location.hash = "#/company/integrations/acme_ads";
  mount(managed, ROUTED, BUILT_IN, { status: 200, body }, undefined, { integrations });
  const issue = (await screen.findByText(refused)).closest(".int-issue") as HTMLElement;
  const button = within(issue).getByRole("button", { name: "Open settings" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(location.hash).toBe("#/company/integrations/acme_ads");
});

// THE COUNT AND THE ATTENTION DOT ARE TWO FACTS: an agent at Acme Ads has a step left, so
// the tab carries the dot, and still counts the one agent that is on, before it.
// Mutation: let the marker stand in for the count and the "1" goes.
test("an Agents tab that needs attention still counts the agents that are on", async () => {
  mount(ADMIN, "acme_ads", BUILT_IN, undefined, undefined, {
    access: () => sshAnswer(),
    integrations: seatWaiting("acme_ads"),
  });
  const tab = await screen.findByRole("tab", { name: /Agents/ });
  const count = await within(tab).findByText("1");
  const dot = tab.querySelector(".crewlet-tabs__marker--warning");
  expect(dot).not.toBeNull();
  expect(count.compareDocumentPosition(dot!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

// AN AGENT'S OWN WAIT IS SAID ON ITS ROW, with the step's own control, and not
// again above the table as the integration's: the engine marks it `seat`. The
// tab still says something needs attention. Mutation: list every finding
// above the table and the wait is drawn twice.
test("an agent's own wait is left to its row, not listed above the agents", async () => {
  mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => sshAnswer(),
    integrations: seatWaiting("ssh"),
  });
  const tab = await screen.findByRole("tab", { name: /Agents/ });
  await waitFor(() => expect(tab.querySelector(".crewlet-tabs__marker--warning")).not.toBeNull());
  await screen.findByRole("table", { name: "Agents on SSH" });
  expect(document.querySelector(".int-issue")).toBeNull();
  expect(screen.queryByText(/approve SRE's role/)).toBeNull();
});

// A NOTE SITS UNDER THE AGENTS, its own row led by its title, the sentence
// with its key and address set as code, and what would change it beneath.
// Mutation: draw the notes above the table, or drop the lead, and it fails.
test("a working integration's notes sit under its agents, each led by its title", async () => {
  mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => sshAnswer(),
    integrations: sshFinding({
      kind: "coverage_partial",
      subject: "api.external_url",
      title: "SSH can't reach this engine",
      detail: "`api.external_url` is `http://localhost:8200`, so no events arrive",
      remedy: "Set `api.external_url` to a public address to receive events",
      phase: "ready",
    }),
  });
  const notes = await screen.findByRole("region", { name: "Notes" });
  const lead = within(notes).getByText("SSH can't reach this engine.");
  expect(lead.tagName).toBe("STRONG");
  expect(within(notes).getByText("http://localhost:8200").tagName).toBe("CODE");
  expect(within(notes).getByText(/to a public address to receive events\./)).toBeTruthy();
  const table = await screen.findByRole("table", { name: "Agents on SSH" });
  expect(table.compareDocumentPosition(notes) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

// A NOTE ABOUT AN AGENT SAYS WHOSE IT IS, as an issue does: two agents' webhooks
// that had been off read as the same words twice. One about a setting has
// nobody to name. Mutation: draw a note without its subjects and it fails.
test("a note about an agent names it, and links to it", async () => {
  mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => sshAnswer(),
    roles: [
      { name: "Ada", handle: "ada", llm: "zulu" },
      { name: "Bob", handle: "bob", llm: "zulu" },
    ],
    integrations: sshFinding(
      finding("deliveries_missed", "ada", "It was off since noon"),
      finding("deliveries_missed", "bob", "It was off since noon"),
      finding("coverage_partial", "api.external_url", "No events"),
    ),
  });
  const notes = await screen.findByRole("region", { name: "Notes" });
  const about = within(notes)
    .getAllByRole("listitem")
    .map((row) =>
      within(row)
        .queryAllByRole("link")
        .map((a) => `${a.textContent} ${a.getAttribute("href")}`),
    );
  expect(about).toEqual([
    [expect.stringMatching(/Ada #\/company\/org\/seats\/ada$/)],
    [expect.stringMatching(/Bob #\/company\/org\/seats\/bob$/)],
    [],
  ]);
});

// TWO FINDINGS OF ONE KIND ABOUT ONE THING ARE TWO ROWS: a module's program
// that finds two old webhooks says each. Keyed by kind and subject alone they
// were one key twice, which React reports and then draws as it likes.
// Mutation: key a row by what it is about alone and the case fails on that.
test("two findings of one kind about one thing are each drawn", async () => {
  mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => sshAnswer(),
    integrations: sshFinding(
      finding("registration_orphaned", "integrations.ssh", "One is old"),
      finding("registration_orphaned", "integrations.ssh", "Two is old"),
      finding("grant_short", "integrations.ssh", "It can't read", "degraded"),
      finding("grant_short", "integrations.ssh", "It can't write", "degraded"),
    ),
  });
  const notes = await screen.findByRole("region", { name: "Notes" });
  expect(within(notes).getAllByRole("listitem")).toHaveLength(2);
  expect(screen.getByText("It can't read.")).toBeTruthy();
  expect(screen.getByText("It can't write.")).toBeTruthy();
});

// A SYNC THAT ENDS HAS BEEN CHECKED: the engine looked again before it let the
// sync end, so the page reads the integration's rows again the moment it does,
// with nobody pressing Check now: as the access read that finds the sync over
// lands, on a clock that moves only by that read's poll, short of every other
// read's. Mutation: drop the re-read and the second integrations question
// never goes out.
test("the integration is read again the moment a sync ends", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  let syncing = true;
  const { asked, fetched } = mount(ADMIN, "ssh", BUILT_IN, undefined, undefined, {
    access: () => ({ ...sshAnswer(), syncing }),
  });
  const reads = () => asked.length + fetched.length;
  await settled(reads);
  expect(screen.getByRole("table", { name: "Agents on SSH" })).toBeTruthy();
  const before = asked.filter((q) => q === "integrations").length;
  syncing = false;
  await act(() => vi.advanceTimersByTimeAsync(SYNC_POLL_MS));
  await settled(reads);
  expect(asked.filter((q) => q === "integrations").length).toBeGreaterThan(before);
});

// THE ADDRESS APPS DELIVER TO, said once at the foot of the home rather than
// under the list, with a copy control named for what it copies.
test("the engine's address sits once at the foot of the home, copyable", async () => {
  mount(ADMIN);
  const nav = await screen.findByRole("navigation", { name: "Integrations" });
  await waitFor(() => expect(document.querySelector(".int-landing-foot")).not.toBeNull());
  expect(within(nav).queryByText("Apps reach this engine at")).toBeNull();
  expect(document.querySelectorAll(".int-engine-address")).toHaveLength(1);
  const foot = document.querySelector(".int-landing-foot") as HTMLElement;
  await waitFor(() =>
    expect(
      within(foot).getByRole("button", {
        name: "Copy the engine's address, https://engine.example.com",
      }),
    ).toBeTruthy(),
  );
});

// AN APP'S PAGE SAYS EACH FACT ONCE: its name, never its key beside it
// ("Integration ssh" over "SSH"); what it covers under the name, and how
// each agent gets in only under "Each agent"; and the step a person takes by
// hand apart from the values to have ready. Mutation: put the key back on the
// header, or the step back in the list, and the case fails.
test("an app's page names it once, and keeps what to do apart from what to have", async () => {
  mount(ADMIN, "ssh", BUILT_IN, { status: 200, body: noSSHListing }, undefined, noSSH);
  expect(await screen.findByRole("heading", { level: 2, name: "SSH" })).toBeTruthy();
  expect(screen.queryByText("ssh", { exact: true })).toBeNull();
  expect(screen.getAllByText(/signs a certificate for each agent's session/)).toHaveLength(1);
  const need = screen.getByRole("region", { name: "What you need" });
  expect(within(need).queryByText(/certificate authority/)).toBeNull();
  const byHand = screen.getByRole("region", { name: "What you do by hand" });
  expect(within(byHand).getByText(/create Crewlet's certificate authority/)).toBeTruthy();
});

// AN ADDRESS ONLY THIS MACHINE REACHES SAYS SO, on the engine's word: drawn
// bare, `http://127.0.0.1:…` read as the address every app was set up on,
// though no app outside the machine can deliver to it. Mutation: drop the
// warning and the case fails; draw it for a public address and the first half
// does.
test("a loopback address apps are given is said to be unreachable from outside", async () => {
  mount(ADMIN);
  await waitFor(() => expect(document.querySelector(".int-landing-foot")).not.toBeNull());
  expect(screen.queryByText(/Only this machine can reach/)).toBeNull();
  cleanup();
  const loopback = {
    ...listing,
    external_url: {
      value: "http://127.0.0.1:8080",
      config_path: "api.external_url",
      loopback: true,
    },
  };
  mount(ADMIN, undefined, BUILT_IN, { status: 200, body: loopback });
  expect(await screen.findByText("Only this machine can reach http://127.0.0.1:8080")).toBeTruthy();
});

// A MANAGED DOCUMENT HOLDS WHAT WRITES IT and keeps a key's rotation, which
// seals a value the document already names.
test("a managed document holds Connect and keeps Replace key", async () => {
  const managed = { ...ADMIN, config_writer: false, config_managed_by: ["gitops"] };
  mount(managed, "ssh", BUILT_IN, { status: 200, body: noSSHListing }, undefined, noSSH);
  // THE PAGE SAYS IT ONCE, and each held control carries the same sentence.
  expect(
    (await screen.findAllByText(/Managed by gitops\. Change it there\./)).some(
      (el) => el.closest(".crewlet-callout") !== null,
    ),
  ).toBe(true);
  const connect = await screen.findByRole("button", { name: "Connect SSH" });
  await waitFor(() => expect(connect.getAttribute("aria-disabled")).toBe("true"));
  fireEvent.click(connect);
  expect(screen.queryByRole("form")).toBeNull();
  cleanup();

  mount(managed, "acme_ads");
  fireEvent.click(await screen.findByRole("button", { name: "Replace key Acme Ads" }));
  expect(await screen.findByRole("form", { name: "Replace the Acme Ads key" })).toBeTruthy();
});

// AN ADMIN THE ENGINE REFUSES `/setup` is told what it takes, and every form
// action is held with that reason rather than removed.
test("a refused setup listing names the access it takes and holds every form action", async () => {
  const refused = {
    status: 403,
    body: { error: "unauthorized", reason: "no_grant", grants: ["admin"] },
  };
  mount(ADMIN, "ssh", BUILT_IN, refused, undefined, noSSH);
  expect(await screen.findByText(/Reading the integrations' setup state needs Admin/)).toBeTruthy();
  const connect = await screen.findByRole("button", { name: "Connect SSH" });
  expect(connect.getAttribute("aria-disabled")).toBe("true");
});

// --- a reader without Admin ---------------------------------------------------- //

// THE PAGE IS EVERY READER'S AND ASKS NOTHING AN ADMIN'S: the services are the
// overview every reader holds, the apps carry no state, and neither the
// `integrations` question nor `/setup` is read. Mutation: build the model for
// every reader and the first list names `integrations`.
test("a reader without Admin is shown the services and asked nothing an Admin's", async () => {
  const { asked, fetched } = mount(MEMBER);
  expect((await line(/Worklet/)).textContent).toContain("In use");
  expect((await line(/SSH/)).textContent).toBe("SSH");
  // NO HINT to connect what an Admin connects.
  expect(screen.queryByText(CONNECT_HINT)).toBeNull();
  expect(screen.getByText("Admins connect and manage apps")).toBeTruthy();
  expect(asked).not.toContain("integrations");
  expect(fetched).not.toContain("/setup/integrations");
  // AND NO ADDRESS: it is the setup listing's, which an Admin reads.
  expect(screen.queryByText("Apps reach this engine at")).toBeNull();
});

test("a reader without Admin is told on an app's page who manages it, and offered nothing", async () => {
  mount(MEMBER, "ssh");
  expect(await screen.findByRole("heading", { level: 2, name: "SSH" })).toBeTruthy();
  expect(screen.getByText("Admins connect and manage apps")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Connect/ })).toBeNull();
  expect(screen.queryByRole("button", { name: "Sign in" })).toBeNull();
});

// WHAT IS CONNECTED IS AN ADMIN'S TO KNOW, so nobody else is told that an app isn't there.
// Mutation: say there is no such integration.
test("a reader without Admin is told of no app whether it is connected", async () => {
  mount(MEMBER, "acme_ads");
  expect(await screen.findByText("Admins connect and manage apps")).toBeTruthy();
  expect(screen.queryByText(/no integration called|isn't installed/)).toBeNull();
});

// THE DOOR FOR A READER WHO IS NOBODY, and none for a signed-in reader, whom
// signing in again as themselves would not change.
test("a reader nobody signed in is offered the sign-in", async () => {
  mount(NOBODY);
  fireEvent.click(await screen.findByRole("button", { name: "Sign in" }));
  expect(location.hash).toMatch(/^#\/login/);
});

// --- Crewlet's own services -------------------------------------------------------- //

test("a service the company runs is in use, with its way in", async () => {
  mount(MEMBER, "worklet");
  expect(await screen.findByRole("heading", { level: 2, name: "Worklet" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Worklet" }).getAttribute("href")).toBe("#/worklet");
});

// A SERVICE OPENS ON ITS AGENTS, with no Overview: what that tab listed (a
// service's projects or spaces) is the service's own landing, so the header
// counts them as a link to that list. Mutation: bring the Overview tab back
// and the tab list goes red; drop the fact's path and the link does.
test.each([
  ["worklet", "Worklet", "#/worklet"],
  ["doclet", "Doclet", "#/doclet"],
])(
  "%s opens on its agents, with what it holds counted as a way to its list",
  async (kind, name, list) => {
    mount(
      { ...MEMBER, grants: [...MEMBER.grants, "worklet", "doclet"], worklet: true, doclet: true },
      kind,
    );
    const tabs = await screen.findByRole("tablist", { name: `${name} sections` });
    expect(within(tabs).queryByRole("tab", { name: /Overview/ })).toBeNull();
    expect(
      within(tabs)
        .getByRole("tab", { name: /^Agents/ })
        .getAttribute("aria-selected"),
    ).toBe("true");
    const counted = [...document.querySelectorAll<HTMLAnchorElement>(`a[href="${list}"]`)].filter(
      (a) => a.textContent !== `Open ${name}`,
    );
    expect(counted, "the header's count links to the service's own list").toHaveLength(1);
  },
);

// NOTHING IS ASKED OF A SERVICE THE COMPANY DOES NOT RUN. Mutation: ask the
// counts whatever runs, and the list names `work_projects`.
test("a service run elsewhere asks nothing of it", async () => {
  const { asked } = mount(
    { ...ADMIN, tracker_vendor: { name: "acme_tracker", title: "Acme Tracker" } },
    "worklet",
    { tracker: "vendor", knowledge: "doclet", chat: "chatlet", code: "none" },
  );
  expect(await screen.findByText("Acme Tracker does this for your company")).toBeTruthy();
  // The connections are known once the directory says how one of them is.
  expect((await line(/Acme Ads/)).textContent).toContain("Needs attention");
  expect(asked).not.toContain("work_projects");
});

// THE INBOX HORIZON IS THE COMPANY'S, read where its document keeps it — at the
// top level, `inbox.retention_days` — with the engine's default where it is
// unset. It was read off the `tracker` block, under a key no document wrote
// there, so the pane said the default whatever a company set. Mutation: read
// it under `tracker` again, and a company keeping ninety days is told the
// engine's default.
test("Worklet's settings say how long the company's inbox keeps a notice, and change it", async () => {
  // TWO UNITS FILING UNDER ONE PROJECT name it once.
  const doc = {
    name: "Acme",
    inbox: { retention_days: 90 },
    units: [
      { id: "web", name: "Web", project: "PROD" },
      { id: "api", name: "API", project: "PROD" },
      { id: "eng", name: "Engineering", project: "ENG" },
    ],
  };
  mount(ADMIN, "worklet", BUILT_IN, undefined, doc, {
    limits: {
      limits: [
        {
          key: "inbox.retention_days",
          group: "inbox",
          unit: "days",
          value: 90,
          default: 365,
          off: false,
          default_off: false,
          settable: true,
          range: { min: 30, max: 3650 },
        },
      ],
    },
  });
  fireEvent.click(await screen.findByRole("tab", { name: "Settings" }));
  const row = await screen.findByRole("row", { name: /Inbox keeps a notice for/ });
  await waitFor(() => expect(row.textContent).toContain("90 days"));
  expect(within(row).getByText("Changed from 365 days")).toBeTruthy();
  expect(within(row).getByRole("button", { name: "Change Inbox keeps a notice for" })).toBeTruthy();
  // WHERE EACH LIVES, said truly: the inbox is not under tracker.
  expect(screen.getByText(/the inbox under inbox/)).toBeTruthy();
  const projects = screen.getByRole("row", { name: /Projects the chart declares/ });
  await waitFor(() => expect(projects.textContent).toContain("ENG"));
  expect(projects.textContent).not.toContain("PROD, PROD");
});

// DOCLET'S SETTINGS ARE THE ENGINE'S ROWS (`settings`, group `knowledge`): each
// the value in force beside its default, said in the page's words, with the
// pencil that changes it. They were read off the document with a dashboard
// sentence for every unset key ("The engine's default"), so a company never
// learned which space its pages lived in. Mutation: read them off `config`
// again, and the defaults' values are gone.
test("Doclet's settings are the engine's rows, each beside its default, and change in place", async () => {
  const knowledge = (
    key: string,
    kind: string,
    value: unknown,
    def: unknown,
    over: Record<string, unknown> = {},
  ) => ({
    key,
    group: "knowledge",
    kind,
    value,
    default: def,
    set: false,
    off: false,
    has_off: false,
    ...over,
  });
  mount(
    ADMIN,
    "doclet",
    BUILT_IN,
    undefined,
    { name: "Acme" },
    {
      settings: {
        settings: [
          knowledge("knowledge.root_space", "container", "HOME", "HOME", { has_off: true }),
          knowledge("knowledge.skills_container", "container", "", "TS", {
            has_off: true,
            off: true,
            set: true,
          }),
          knowledge("knowledge.scope", "containers", ["ENG", "PROD"], [], { set: true }),
        ],
      },
    },
  );
  fireEvent.click(await screen.findByRole("tab", { name: "Settings" }));
  await waitFor(() =>
    expect(screen.getByRole("row", { name: /Company pages/ }).textContent).toContain("HOME"),
  );
  const pages = screen.getByRole("row", { name: /Company pages/ });
  expect(within(pages).getByText("Default")).toBeTruthy();
  const skills = screen.getByRole("row", { name: /Tool skills/ });
  expect(within(skills).getByText("Off")).toBeTruthy();
  expect(within(skills).getByText("Changed")).toBeTruthy();
  const reach = screen.getByRole("row", { name: /Search reaches/ });
  expect(within(reach).getByText("ENG, PROD")).toBeTruthy();
  for (const label of ["Company pages", "Tool skills", "Search reaches"]) {
    expect(screen.getByRole("button", { name: `Change ${label}` })).toBeTruthy();
  }
});

test("a reader without Admin is told Doclet's settings are an admin's, and asked nothing of them", async () => {
  const { asked } = mount(MEMBER, "doclet");
  fireEvent.click(await screen.findByRole("tab", { name: "Settings" }));
  const pages = await screen.findByRole("row", { name: /Company pages/ });
  expect(within(pages).getByText("Admins see this")).toBeTruthy();
  expect(asked).not.toContain("settings");
});

// THE COMPANY'S MESSAGE HORIZON IS SHOWN AND CHANGED ON CHATLET'S PAGE: the
// engine's row (`limits`, group `chat`), whose 0 keeps messages for ever and
// reads so. Its value was never drawn anywhere: a room said "as long as the
// company default" and no screen said how long that was. (What its field
// writes is `components/LimitSetting.test.tsx`'s.)
test("Chatlet's settings say how long the company keeps messages, and change it", async () => {
  mount(
    { ...ADMIN, grants: [...ADMIN.grants, "chatlet"] },
    "chat",
    BUILT_IN,
    undefined,
    undefined,
    {
      limits: {
        limits: [
          {
            key: "chat.chatlet.message_retention_days",
            group: "chat",
            unit: "days",
            value: 0,
            default: 365,
            off: true,
            default_off: false,
            settable: true,
            range: { min: 30, max: 3650, or_zero: true },
          },
        ],
      },
      settings: {
        settings: [
          {
            key: "chat.backend",
            group: "chat",
            kind: "choice",
            value: "chatlet",
            default: "chatlet",
            set: false,
            off: false,
            has_off: false,
            choices: [
              { value: "chatlet", title: "Chatlet" },
              { value: "none", title: "None" },
            ],
          },
        ],
      },
    },
  );
  // THE ROW IS DRAWN AGAIN once the engine's answer lands, so it is found then.
  await waitFor(() =>
    expect(screen.getByRole("row", { name: /Messages are kept for/ }).textContent).toContain(
      "For ever",
    ),
  );
  const row = screen.getByRole("row", { name: /Messages are kept for/ });
  expect(within(row).getByText("Changed from 365 days")).toBeTruthy();
  expect(within(row).getByRole("button", { name: "Change Messages are kept for" })).toBeTruthy();
  const chat = screen.getByRole("row", { name: /Company chat/ });
  expect(chat.textContent).toContain("Chatlet");
  expect(within(chat).getByRole("button", { name: "Change Company chat" })).toBeTruthy();
});

// NONE IS NO WAY OUT: whoever chose it finds the same row on the page of the service that
// went. Mutation: draw the row only where the service is in use.
test("a service the company runs none of says so, with the row that brings it back", async () => {
  const none = { tracker: "none", knowledge: "none", chat: "none", code: "none" } as const;
  for (const [page, key, label] of [
    ["worklet", "tracker.backend", "Work tracker"],
    ["doclet", "knowledge.backend", "Knowledge base"],
    ["chat", "chat.backend", "Company chat"],
  ] as const) {
    const row = {
      key,
      group: key.split(".")[0],
      kind: "choice",
      value: "none",
      default: "own",
      set: true,
      off: false,
      has_off: false,
      choices: [
        { value: "own", title: "Its own" },
        { value: "none", title: "None" },
      ],
    };
    mount(ADMIN, page, none, undefined, undefined, { settings: { settings: [row] } });
    expect(await screen.findByText("Nothing does this for your company"), page).toBeTruthy();
    expect(await screen.findByRole("button", { name: `Change ${label}` }), page).toBeTruthy();
    expect(screen.queryByRole("link", { name: /^Open / })).toBeNull();
    cleanup();
  }
});

// UNTIL THE ENGINE HAS SAID, nothing is guessed: a node running no company
// says so, and no service wears In use or Not in use.
test("a node running no company says so and wears no state", async () => {
  mount(MEMBER, "worklet", null);
  expect(await screen.findByText("This node runs no company yet.")).toBeTruthy();
  // ITS NAME AND ITS MAKER, and nothing after them: Crewlet beside each service.
  for (const [name, says] of [
    ["Worklet", "WorkletCrewlet"],
    ["Doclet", "DocletCrewlet"],
    ["Chatlet", "ChatletCrewlet"],
    ["Gitlet", "GitletCrewlet"],
  ] as const) {
    expect((await line(new RegExp(name))).textContent, name).toBe(says);
  }
});

// CHATLET COUNTS NOTHING: the rooms it answers for are the reader's own seat's,
// so its page says what it gives and the way in, and asks no count.
test("Chatlet in use is In use, with its way in and nothing counted", async () => {
  const { asked } = mount({ ...MEMBER, grants: [...MEMBER.grants, "chatlet"] }, "chat");
  expect(await screen.findByRole("heading", { level: 2, name: "Chatlet" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Chatlet" }).getAttribute("href")).toBe(
    "#/chatlet/activity",
  );
  expect(screen.getByText("Rooms, threads and direct messages with your agents.")).toBeTruthy();
  expect((await line(/Chatlet/)).textContent).toContain("In use");
  expect(asked.filter((q) => q !== "viewer" && q !== "integrations")).toEqual([]);
});

// THE WAY IN IS OFFERED TO A HOLDER OF CHATLET, as Worklet's and Doclet's are
// to a holder of their apps. Mutation: offer Open Chatlet to every reader, and
// a reader without Chatlet is sent to a screen that refuses them.
test("a reader without Chatlet is told what opens it, and offered no way in", async () => {
  mount(MEMBER, "chat");
  expect(await screen.findByRole("heading", { level: 2, name: "Chatlet" })).toBeTruthy();
  expect(screen.queryByRole("link", { name: "Open Chatlet" })).toBeNull();
  expect(screen.getByText(/needs Chatlet access/)).toBeTruthy();
  expect(screen.getByText("Rooms, threads and direct messages with your agents.")).toBeTruthy();
});

// THE VENDOR BY NAME, from the viewer answer that names it to a holder of
// Chatlet, with the way to its line. Mutation: drop chat's `replacedBy` and the
// page says nothing does this for your company.
test("a company talking on a vendor's chat is told which, with the way to it", async () => {
  mount({ ...ADMIN, chat_vendor: { name: "lounge", title: "Acme Lounge" } }, "chat", {
    ...BUILT_IN,
    chat: "vendor",
  });
  expect(await screen.findByText("Acme Lounge does this for your company")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Acme Lounge" }).getAttribute("href")).toBe(
    "#/company/integrations/lounge",
  );
  // THE COMPANY TALKS THERE, so nothing says that it is not connected.
  expect(screen.queryByText(/is not connected\.$/)).toBeNull();
  expect(screen.queryByRole("link", { name: "Open Chatlet" })).toBeNull();
});

// THE SAME FOR AN APP THAT KEEPS THE WORK, named to a holder of Worklet.
test("a company that keeps its work in a connected app is told which, with the way to it", async () => {
  mount({ ...ADMIN, tracker_vendor: { name: "acme_tracker", title: "Acme Tracker" } }, "worklet", {
    ...BUILT_IN,
    tracker: "vendor",
  });
  expect(await screen.findByText("Acme Tracker does this for your company")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Acme Tracker" }).getAttribute("href")).toBe(
    "#/company/integrations/acme_tracker",
  );
  expect(screen.queryByRole("link", { name: "Open Worklet" })).toBeNull();
});

// AND FOR ONE THAT KEEPS THE PAGES, named to a holder of Doclet.
test("a company that keeps its pages in a connected app is told which, with the way to it", async () => {
  mount({ ...ADMIN, knowledge_vendor: { name: "acme_shelf", title: "Acme Shelf" } }, "doclet", {
    ...BUILT_IN,
    knowledge: "vendor",
  });
  expect(await screen.findByText("Acme Shelf does this for your company")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Acme Shelf" }).getAttribute("href")).toBe(
    "#/company/integrations/acme_shelf",
  );
  expect(screen.queryByRole("link", { name: "Open Doclet" })).toBeNull();
});

// A VENDOR NOBODY NAMED is still a vendor's chat, never a blank and never
// "nothing does this": the projection says the chat is a vendor's, and only
// a holder of Chatlet is told which.
test("a vendor chat nobody named is said in words, with no line to open", async () => {
  mount(MEMBER, "chat", { ...BUILT_IN, chat: "vendor" });
  expect(await screen.findByText("A vendor's chat does this for your company")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /^Open / })).toBeNull();
});

test("a company running no chat says so, with nothing to open", async () => {
  mount(ADMIN, "chat", { ...BUILT_IN, chat: "none" });
  expect(await screen.findByText("Nothing does this for your company")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "Open Chatlet" })).toBeNull();
});

// GITLET COUNTS NOTHING: which repositories a reader sees is their own grant's
// answer, so its page says what it gives and the way in, asks no count, and
// opens where the sidebar's Gitlet row does. Mutation: drop the service's
// `open` and the link goes.
test("Gitlet in use is In use, with its way in and nothing counted", async () => {
  const { asked } = mount({ ...MEMBER, grants: [...MEMBER.grants, "gitlet"] }, "gitlet");
  expect(await screen.findByRole("heading", { level: 2, name: "Gitlet" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Gitlet" }).getAttribute("href")).toBe("#/gitlet");
  expect(screen.getByText("Git repositories, their changes and checks, hosted here.")).toBeTruthy();
  expect(screen.getByRole("region", { name: "What Gitlet gives you" })).toBeTruthy();
  expect((await line(/Gitlet/)).textContent).toContain("In use");
  // GITLET'S SETTINGS ARE AN ADMIN'S, as the company document is.
  expect(screen.queryByRole("link", { name: "Gitlet settings" })).toBeNull();
  expect(asked.filter((q) => q !== "viewer" && q !== "integrations")).toEqual([]);
});

// THE WAY IN IS OFFERED TO A HOLDER OF GITLET, as Chatlet's is to a holder of
// Chatlet. Mutation: offer Open Gitlet to every reader, and a reader without
// Gitlet is sent to a screen that refuses them.
test("a reader without Gitlet is told what opens it, and offered no way in", async () => {
  mount(MEMBER, "gitlet");
  expect(await screen.findByRole("heading", { level: 2, name: "Gitlet" })).toBeTruthy();
  expect(screen.queryByRole("link", { name: "Open Gitlet" })).toBeNull();
  expect(screen.getByText(/needs Gitlet access/)).toBeTruthy();
});

// AN ADMIN IS SENT TO GITLET'S OWN SETTINGS, where the rest of `code` is read.
// Mutation: drop the admin's link and this goes red.
test("an Admin is offered Gitlet's settings beside its way in", async () => {
  mount({ ...ADMIN, grants: ["admin", "gitlet"] }, "gitlet");
  expect((await screen.findByRole("link", { name: "Gitlet settings" })).getAttribute("href")).toBe(
    "#/settings/gitlet",
  );
  expect(screen.getByRole("link", { name: "Open Gitlet" })).toBeTruthy();
});

// NOTHING IS IN GITLET'S PLACE: a code host outside is an integration a seat
// calls, never a host the engine runs, so Gitlet off says Crewlet hosts none of the code
// rather than "nothing does this" for a company that keeps it on GitHub.
// Mutation: send Gitlet off through the replacement's sentences and the page
// says "Nothing does this for your company".
test("a company with Gitlet off is told Crewlet hosts none of its code", async () => {
  mount(ADMIN, "gitlet", { ...BUILT_IN, code: "none" });
  expect(await screen.findByText("Crewlet hosts none of your company's code")).toBeTruthy();
  expect(screen.queryByText("Nothing does this for your company")).toBeNull();
  expect(screen.getByRole("region", { name: "What Gitlet would give you" })).toBeTruthy();
  expect(screen.queryByRole("link", { name: "Open Gitlet" })).toBeNull();
});
