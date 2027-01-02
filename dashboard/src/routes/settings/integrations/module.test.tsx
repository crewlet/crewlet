/**
 * A module nobody here has heard of, followed as an administrator follows it:
 * from its own page to the form, to what is left at its app, to its line in the
 * list. Everything the page says of it is in the answers below, and nothing in
 * the dashboard names it.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { useRoute } from "~/app/router.tsx";
import type { AccessOptions } from "~/contract/access.ts";
import type { ModuleRow, CatalogAnswer } from "~/contract/modules.ts";
import type { SetupToolState } from "~/contract/setup.ts";
import {
  engineAnswer,
  mountSettings,
  stubEngine,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { Integrations } from "./Directory.tsx";
import { DESK, SPENDING_DESK, connectedAs, deskAccess, deskSetup } from "./moduleFixtures.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

async function open(
  hash: string,
  connected: readonly string[],
  secret: () => Response = () => engineAnswer({ value: "made-up-secret" }, 200),
  {
    module = DESK,
    answers = {},
    offers,
    document = {},
    engine = () => undefined,
    viewer,
  }: {
    module?: ModuleRow;
    answers?: Record<string, unknown>;
    offers?: Partial<AccessOptions>;
    document?: Record<string, unknown>;
    /** What answers before the answers below do. */
    engine?: (call: EngineCall) => Response | undefined;
    viewer?: Record<string, unknown> | undefined;
  } = {},
): Promise<EngineCall[]> {
  const keys = [...new Set(["desk", ...connected])];
  const calls = stubEngine((call) => {
    const [path] = call.path.split("?");
    const own = engine(call);
    if (own) return own;
    if (call.method === "DELETE") {
      return engineAnswer({ orphaned_secrets: ["DESK_API_KEY"], disconnecting: true }, 202);
    }
    if (path === "/modules") {
      return engineAnswer({ modules: [{ ...module, connections: connected }] }, 200);
    }
    if (path === "/setup/integrations") {
      const tools = keys.map((key) => deskSetup(key, connected.includes(key)));
      return engineAnswer({ tools, external_url: null }, 200);
    }
    if (path === "/setup/integrations/taken") {
      const problems = [{ path: "integrations.taken", message: "is a connection already" }];
      return engineAnswer({ error: "validation_error", problems }, 400);
    }
    if (path === "/setup/integrations/desk_eu")
      return engineAnswer(deskSetup("desk_eu", false), 200);
    if (path?.endsWith("/access")) {
      return engineAnswer(deskAccess("desk", {}, undefined, offers), 200);
    }
    if (path === "/config") return engineAnswer(document, 200, { ETag: '"r1"' });
    if (path?.startsWith("/secrets/")) return secret();
    if (path?.endsWith("/inputs")) return engineAnswer({ revision_id: "r2" }, 200);
    return engineAnswer({}, 200);
  });
  mountSettings(
    <Routed />,
    { integrations: connectedAs(connected), settings: { settings: [] }, ...answers },
    { hash, ...(viewer ? { viewer } : {}) },
  );
  await act(async () => {});
  return calls;
}

const PAGE = "#/company/integrations/desk";
const SETTINGS = `${PAGE}?tab=settings`;
const list = () => screen.findByRole("navigation", { name: "Integrations" });

// THE MODULE'S PAGE IS WHERE A PERSON LEARNS IT IS NOT SET UP, so the way into
// the form is there.
test("a module nobody connected is set up from its own page", async () => {
  await open("#/company/integrations/catalog/desk", []);
  const link = await screen.findByRole("link", { name: "Set up" });
  expect(link.getAttribute("href")).toBe(`${PAGE}?edit=settings`);
});

// THE PAGE SAYS WHAT THE MODULE IS, so the form on it doesn't. Mutation: have the engine's
// answer carry the module's summary too and this is red.
test("a module's page says once what it is while it is set up", async () => {
  await open(`${PAGE}?edit=settings`, []);
  await screen.findByRole("button", { name: "Connect" });
  expect(screen.getAllByText(DESK.summary)).toHaveLength(1);
});

// THE HIDDEN FIELD MAKES THE CONNECTION: without it, a module that asks for
// nothing could never be connected. Mutation: leave a hidden field's default
// out of the save and this is red.
test("Connect with every box left as it is says which module it is to", async () => {
  const calls = await open(`${PAGE}?edit=settings`, []);
  fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
  await waitFor(() =>
    expect(calls.find((c) => c.path.endsWith("/inputs"))?.body).toMatchObject({
      values: { "connection.module": "desk" },
    }),
  );
});

test("a connected module says what is left at its app, in its own words", async () => {
  await open(SETTINGS, ["desk"]);
  const left = (await screen.findByRole("heading", { name: "At Acme Desk" })).closest("section")!;
  expect(left.textContent).toContain("On the pro plan, add the address under");
  expect(
    within(left)
      .getByRole("link", { name: /Webhooks/ })
      .getAttribute("href"),
  ).toBe("https://desk.example.com/api-pro");
  expect(left.textContent).toContain("https://crewlet.example.com/webhooks/desk");
  expect(left.textContent).toContain("Support");
});

// NOBODY FILLS IN WHAT CREWLET READS AT THE APP, so one it found nothing for isn't shown as
// missing; what it makes is for a person to paste, and is. Mutation: show every kept value, or
// only those there are, and this is red.
test("a kept value the app has nothing for is left out, and a made one that is missing is not", async () => {
  const setup = deskSetup("desk", true);
  const module = setup.module!;
  const answering = (tool: SetupToolState) => ({
    engine: ({ path, method }: EngineCall) =>
      method === "GET" && path === "/setup/integrations"
        ? engineAnswer({ tools: [tool], external_url: null }, 200)
        : undefined,
  });
  const kept = [
    { label: "Webhook switched on again", made: false, secret_name: "", present: false },
    { ...module.kept![1]!, present: false },
  ];
  await open(SETTINGS, ["desk"], undefined, answering({ ...setup, module: { ...module, kept } }));
  const left = (await screen.findByRole("heading", { name: "At Acme Desk" })).closest("section")!;
  expect(left.textContent).not.toContain("Webhook switched on again");
  expect(left.textContent).toContain("Signing secret");
  cleanup();

  // AND NO HEADING STANDS OVER NOTHING.
  const { public_url: _, ...silent } = setup;
  const bare = { ...module, announce: [], kept: [kept[0]!] };
  await open(SETTINGS, ["desk"], undefined, answering({ ...silent, module: bare }));
  await screen.findByRole("button", { name: "Edit settings" });
  expect(screen.queryByRole("heading", { name: "At Acme Desk" })).toBeNull();
});

// AN APP THAT SENDS NO EVENTS HAS NO COUNT OF THEM AND NO EMPTY LIST, which told a person to
// check that it is sending. Mutation: leave either to show for a row with no path.
test("a module without a webhook has no deliveries to speak of", async () => {
  const at = (inbound_path?: string | null) => ({
    answers: {
      integrations: connectedAs(["desk"], () => ({
        module: "desk",
        title: "Acme Desk",
        ...(inbound_path === undefined ? {} : { inbound_path }),
      })),
      events: { events: [] },
    },
  });
  const said = () => document.body.textContent!;
  // With no word of a path the node hasn't read the module, so it can't say that none come.
  for (const takes of ["/webhooks/desk", undefined]) {
    await open(`${PAGE}?tab=activity`, ["desk"], undefined, at(takes));
    expect(await screen.findByText("Nothing has arrived on Acme Desk")).toBeTruthy();
    expect(said()).toContain("Delivered");
    expect(said()).toContain("Dropped");
    cleanup();
  }

  await open(`${PAGE}?tab=activity`, ["desk"], undefined, at(null));
  expect(await screen.findByText("Last check")).toBeTruthy();
  expect(screen.getByRole("tab", { name: "Activity", selected: true })).toBeTruthy();
  for (const gone of ["Delivered", "Dropped", "Acme Desk deliveries", "Nothing has arrived"]) {
    expect(said()).not.toContain(gone);
  }
});

// WHY NOTHING ARRIVES IS SAID WHERE IT IS LOOKED FOR: an engine at a loopback address, as the
// quickstart's is, gets no event from an app outside its machine. Mutations: drop the callout
// from Activity, show it for a public address, or for an app that sends no events.
test("an app's deliveries say when only this machine can reach the engine", async () => {
  const at = (inbound_path: string | null, value: string, loopback: boolean) => ({
    answers: {
      integrations: connectedAs(["desk"], () => ({
        module: "desk",
        title: "Acme Desk",
        inbound_path,
      })),
      events: { events: [] },
    },
    engine: ({ path, method }: EngineCall) =>
      method === "GET" && path === "/setup/integrations"
        ? engineAnswer(
            {
              tools: [deskSetup("desk", true)],
              external_url: { value, config_path: "api.external_url", loopback },
            },
            200,
          )
        : undefined,
  });
  const home = "http://localhost:8000";
  await open(`${PAGE}?tab=activity`, ["desk"], undefined, at("/webhooks/desk", home, true));
  const said = await screen.findByText(`Only this machine can reach ${home}`);
  const list = await screen.findByText("Nothing has arrived on Acme Desk");
  expect(said.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  cleanup();

  const away = "https://crew.example.com";
  await open(`${PAGE}?tab=activity`, ["desk"], undefined, at("/webhooks/desk", away, false));
  await screen.findByText("Nothing has arrived on Acme Desk");
  expect(screen.queryByText(/Only this machine can reach/)).toBeNull();
  cleanup();

  await open(`${PAGE}?tab=activity`, ["desk"], undefined, at(null, home, true));
  await screen.findByText("Last check");
  expect(screen.queryByText(/Only this machine can reach/)).toBeNull();
});

// A SECRET IS READ ON A PRESS AND NEVER BEFORE, since each reading is logged.
test("a made secret is asked for on a press alone, and hidden again on the next", async () => {
  const calls = await open(SETTINGS, ["desk"]);
  const show = await screen.findByRole("button", { name: "Show Signing secret" });
  const reveals = () => calls.filter((c) => c.path.startsWith("/secrets/MODULE_"));
  expect(reveals()).toEqual([]);
  fireEvent.click(show);
  expect((await screen.findAllByText("made-up-secret")).length).toBeGreaterThan(0);
  expect(reveals().map((c) => c.path)).toEqual([
    "/secrets/MODULE_DESK__SIGNING_SECRET?reveal=true",
  ]);
  fireEvent.click(screen.getByRole("button", { name: "Hide Signing secret" }));
  expect(screen.queryByText("made-up-secret")).toBeNull();
});

test("a refused reading of the secret is said beside it", async () => {
  await open(SETTINGS, ["desk"], () =>
    engineAnswer({ error: "forbidden", message: "Only an administrator may read it." }, 403),
  );
  fireEvent.click(await screen.findByRole("button", { name: "Show Signing secret" }));
  expect(await screen.findByText(/administrator|Admin/)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Show Signing secret" })).toBeTruthy();
});

test("the list says Not set up until the module is connected, then how each connection is", async () => {
  await open("#/company/integrations", []);
  const before = within(await list()).getByRole("link", { name: /Acme Desk/ });
  expect(before.textContent).toContain("Not set up");
  expect(before.getAttribute("href")).toBe("#/company/integrations/catalog/desk");
  cleanup();

  await open("#/company/integrations", ["desk", "desk_eu"]);
  const lines = within(await list()).getAllByRole("link", { name: /Acme Desk/ });
  expect(lines.map((l) => l.getAttribute("href"))).toEqual([PAGE, `${PAGE}_eu`]);
  expect(lines[0]!.textContent).toContain("Connected");
  expect(lines[1]!.textContent).toContain("Acme Desk (desk_eu)");
});

// A SECOND ACCOUNT IS A CONNECTION OF ITS OWN, and the engine judges its name.
// THE LIST CUTS A LONG NAME, and what it is cut from is somebody else's to choose. Mutation:
// give the list the bare name and this is red.
test("a module's whole name is said on pointing at its line", async () => {
  for (const connected of [[], ["desk"]]) {
    await open("#/company/integrations", connected);
    expect(within(await list()).getByTitle("Acme Desk").textContent).toBe("Acme Desk");
    cleanup();
  }
});

// THE PAGE PEOPLE COME BACK TO IS THE CONNECTION'S, so that is where an update is seen; the
// list is about what works, and says nothing of it.
test("a connection's page says that the Hub has a newer version of its module", async () => {
  const source = "ghcr.io/acme/crewlet-desk";
  const { name, title, summary, category } = DESK;
  const logo = `sha256:${"c".repeat(64)}`;
  const listed = { name, title, summary, category, publisher: "acme", products: [], logo };
  const newest = { version: "1.1.0", source, digest: `sha256:${"b".repeat(64)}` };
  const shelf: CatalogAnswer = {
    off: false,
    problem: "",
    read_at: "2026-12-26T09:00:00Z",
    modules: [{ ...listed, newest: { ...newest, published: "2026-12-14T00:00:00Z", format: 1 } }],
  };
  const managed = { ...ADMIN_VIEWER, config_managed_by: ["acme-gitops"], config_writer: false };
  const none = { ...shelf, problem: "the registry did not answer", read_at: null, modules: [] };
  for (const { module = {}, catalog = engineAnswer(shelf, 200), viewer, says, asked } of [
    { says: true, asked: 1 },
    { module: { version: "1.1.0" }, says: false, asked: 1 },
    { module: { source: "ghcr.io/example/desk" }, says: false, asked: 1 },
    { module: { source: "" }, says: false, asked: 0 },
    { catalog: engineAnswer(none, 200), says: false, asked: 1 },
    { catalog: engineAnswer({ error: "unavailable" }, 503), says: false, asked: 1 },
    { viewer: managed, says: false, asked: 0 },
  ]) {
    const calls = await open(PAGE, ["desk"], undefined, {
      module: { ...DESK, source, ...module },
      engine: ({ path }) => (path === "/modules/catalog" ? catalog.clone() : undefined),
      viewer,
    });
    await screen.findByRole("tab", { name: /Agents/ });
    const words = "Acme Desk 1.1.0 is in the Hub, and 1.0.0 is installed.";
    if (says) {
      const line = await screen.findByText(words, { exact: false });
      expect(within(line).getByRole("link").getAttribute("href")).toBe(
        "#/company/integrations/catalog/desk",
      );
    }
    expect(calls.filter((c) => c.path === "/modules/catalog")).toHaveLength(asked);
    expect(document.body.textContent.includes("is in the Hub")).toBe(says);
    expect((await list()).textContent).not.toContain("1.1.0");
    cleanup();
  }
});

test("another account asks for a name, then the same form under it", async () => {
  const calls = await open(PAGE, ["desk"]);
  fireEvent.click(await screen.findByRole("button", { name: "Connect another" }));
  const name = await screen.findByRole("textbox", { name: "Name" });
  fireEvent.change(name, { target: { value: "taken" } });
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  expect(await screen.findByText(/is a connection already/i)).toBeTruthy();

  fireEvent.change(name, { target: { value: "desk_eu" } });
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
  fireEvent.click(await screen.findByRole("button", { name: "Connect" }));
  await waitFor(() => {
    const saved = calls.find((c) => c.path.includes("/inputs"));
    expect(saved?.path).toBe("/setup/integrations/desk_eu/inputs?module=desk");
    expect(saved?.body).toMatchObject({ values: { "connection.module": "desk" } });
  });
  await waitFor(() => expect(location.hash).toBe(`${PAGE}_eu?module=desk&tab=settings`));
});

// A TEXT TO RUN NEEDS A KEY BEFORE ANYTHING IS SAVED, a second account's too: every request
// says which module it is to, and the form stays open once the key is made.
// Mutation: leave the module off either request, or take the made key for the connection.
test("a second account's text to run is written before it is connected", async () => {
  let made = false;
  const calls = await open(`${PAGE}_eu?module=desk`, ["desk"], undefined, {
    engine: (call) => {
      if (call.path === "/setup/integrations/desk_eu?module=desk") {
        const setup = deskSetup("desk_eu", false);
        const text = { text: "", language: "sh", drawn_from: ["plan"], live: true };
        setup.requirements.push({
          field: "authority",
          label: "Setup script",
          kind: "secret",
          config_path: "integrations.desk_eu.settings.authority",
          required: true,
          present: made,
          resolved: made,
          mintable: true,
          mint_first: true,
          sealed_only: true,
          ...(made ? { public: text } : {}),
        });
        return engineAnswer(setup, 200);
      }
      if (call.path === "/setup/integrations/desk_eu/inputs?module=desk") {
        made = true;
        return engineAnswer({ revision_id: "r2" }, 201);
      }
      if (call.path === "/setup/integrations/desk_eu/draw?module=desk") {
        return engineAnswer({ public: { text: "trust acme", language: "sh", live: true } }, 200);
      }
      return undefined;
    },
  });
  await waitFor(() => expect(document.body.textContent).toContain("trust acme"));
  expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
  expect(location.hash).toBe(`${PAGE}_eu?module=desk`);
  expect(calls.filter((c) => c.path.includes("/inputs"))).toHaveLength(1);
});

// ONE ACCOUNT LEAVES AND THE OTHER STAYS, and what stays sealed is named, since
// only a person can take it back at the app.
test("disconnecting one of two accounts asks for that one, and names what it leaves", async () => {
  const calls = await open(`${PAGE}_eu`, ["desk", "desk_eu"]);
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const asked = await screen.findByRole("alertdialog");
  expect(asked.textContent).toContain("Disconnect Acme Desk (desk_eu)");
  // NOTHING IS PROMISED THAT CREWLET DOES NOT DO: it made no webhook there.
  expect(asked.textContent).not.toContain("webhooks are removed");
  expect(asked.textContent).toContain("until you remove Crewlet’s address there");
  expect(within(asked).queryByRole("checkbox")).toBeNull();
  await waitFor(() => expect(within(asked).queryByText(/Looking at/)).toBeNull());
  fireEvent.click(within(asked).getByRole("button", { name: /^Disconnect/ }));
  expect(await screen.findByText(/DESK_API_KEY/)).toBeTruthy();
  expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual([
    "/setup/integrations/desk_eu",
  ]);
});

// THE LOCK IS THERE FROM THE PRESS ON, on a page nobody left: the connection's row knows of the
// disconnect at once, while the answer about its agents is not read yet.
// Mutation: hand the access no row, and the switch stays free.
test("an open Agents tab is locked as soon as a disconnect is asked for", async () => {
  let leaving = false;
  const reads: string[] = [];
  await open(PAGE, ["desk"], undefined, {
    answers: {
      integrations: () => {
        const answer = connectedAs(["desk"]);
        const [row] = answer.integrations;
        return {
          ...answer,
          integrations: [{ ...row, reconcile: { phase: "ready", disconnecting: leaving } }],
        };
      },
    },
    engine: (call) => {
      if (call.method === "DELETE") leaving = true;
      if (!call.path.endsWith("/access")) return undefined;
      reads.push(leaving ? "after" : "before");
      // IT CANNOT BE REACHED once the disconnect runs, which keeps what was read.
      if (leaving) throw new TypeError("Failed to fetch");
      return engineAnswer(deskAccess("desk", { sre: "on" }), 200);
    },
  });
  expect(await screen.findByRole("switch")).toHaveProperty("disabled", false);
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const asked = await screen.findByRole("alertdialog");
  await waitFor(() => expect(within(asked).queryByText(/Looking at/)).toBeNull());
  fireEvent.click(within(asked).getByRole("button", { name: /^Disconnect/ }));
  fireEvent.click(await screen.findByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.getByRole("switch")).toHaveProperty("disabled", true));
  expect(reads).toContain("after");
});

/** The module with a tool that gives money back, and whether an administrator allows each call. */
function withRefund(asks: "" | "each"): ModuleRow {
  const refund = { name: "refund", about: "Refund a ticket.", writes: true, asks, from: "" };
  return { ...DESK, asks: { ...DESK.asks, tools: [refund] } };
}

// TWO ACCOUNTS AT ONE APP ARE TWO LISTS, and an app none of whose tools asks has none.
// Mutation: read them by the module's name, and both pages list the same calls.
test("a connection lists what its agents asked an administrator for", async () => {
  const read: unknown[] = [];
  const answers = {
    growth_changes: (params: unknown) => {
      read.push(params);
      return { rows: [], next: "", complete: true };
    },
  };
  await open(`${PAGE}_eu?tab=settings`, ["desk", "desk_eu"], undefined, {
    module: withRefund("each"),
    answers,
  });
  expect(await screen.findByRole("heading", { name: "Recent agent changes" })).toBeTruthy();
  expect(await screen.findByText("No agent has changed anything here yet.")).toBeTruthy();
  expect(read).toContainEqual(expect.objectContaining({ product: "desk_eu" }));
  cleanup();

  await open(SETTINGS, ["desk"], undefined, { module: withRefund(""), answers });
  await screen.findByRole("heading", { name: "At Acme Desk" });
  expect(screen.queryByRole("heading", { name: "Recent agent changes" })).toBeNull();
});

// THE CAPS OF AN APP WHERE AGENTS MAY ASK TO SPEND ARE SET WHERE ITS SETTINGS ARE, for the
// accounts it lists. Mutation: read the caps by the module's name, or leave the accounts the
// access answer lists out, and this is red.
test("a connection whose agents may ask to spend has its caps per account", async () => {
  const cap = { account: "act_7", currency: "EUR", per_change: "50.00", daily: "500.00" };
  const spends = {
    module: SPENDING_DESK,
    offers: {
      spend_accounts: [{ id: "act_7", name: "Acme GmbH", currency: "EUR" }, { id: "act_8" }],
    },
    document: {
      integrations: {
        desk: { settings: {} },
        desk_eu: { module: "desk", spend: { accounts: [cap] } },
      },
    },
  };
  await open(`${PAGE}_eu?tab=settings`, ["desk", "desk_eu"], undefined, spends);
  const caps = (await screen.findByRole("heading", { name: "Spending caps" })).closest("section")!;
  expect(await within(caps).findByText("€500.00")).toBeTruthy();
  expect(caps.textContent).toContain("Acme GmbH");
  expect(caps.textContent).toContain("act_8 has no caps, so agents cannot ask to spend on it.");
  expect(caps.textContent).toContain(
    "Acme Desk may spend more than a daily budget on a single day.",
  );
  cleanup();

  await open(SETTINGS, ["desk", "desk_eu"], undefined, {
    ...spends,
    offers: { spend_unlisted: "Acme Desk did not list its accounts just now." },
  });
  expect(await screen.findByText(/^No account has spending caps/)).toBeTruthy();
  expect(await screen.findByText(/^Acme Desk did not list its accounts just now\./)).toBeTruthy();
  cleanup();

  await open(SETTINGS, ["desk"]);
  await screen.findByRole("heading", { name: "At Acme Desk" });
  expect(screen.queryByRole("heading", { name: "Spending caps" })).toBeNull();
});

// WHERE THE COMPANY KEEPS ITS WORK AND ITS PAGES, AND WHERE IT TALKS, IS CHOSEN ON THE
// APP'S PAGE, where the engine says that this app can do it: one connected for its tools
// alone has the row too, and an app that does none of them has none. Mutation: show a row
// on every connection, or the tracker's row for an app that keeps pages alone.
test("an app that keeps work or pages, or that people talk on, has the company's choice of it on its page", async () => {
  const choice = (group: "tracker" | "knowledge" | "chat", own: string, choices: string[]) => ({
    key: `${group}.backend`,
    group,
    kind: "choice",
    value: own,
    default: own,
    set: false,
    off: false,
    has_off: false,
    choices: [own, ...choices, "none"].map((value) => ({ value, title: value })),
  });
  const row = (work: string[], pages: string[] = [], talks: string[] = []) => ({
    settings: [
      choice("tracker", "worklet", work),
      choice("knowledge", "doclet", pages),
      choice("chat", "chatlet", talks),
    ],
  });
  await open(SETTINGS, ["desk"], undefined, { answers: { settings: row(["desk"]) } });
  expect((await screen.findByRole("row", { name: /Work tracker/ })).textContent).toContain(
    "worklet",
  );
  fireEvent.click(screen.getByRole("button", { name: "Change Work tracker" }));
  expect(await screen.findByText(/The change counts at once/)).toBeTruthy();
  expect(screen.queryByRole("row", { name: /Knowledge base/ })).toBeNull();
  cleanup();

  await open(SETTINGS, ["desk"], undefined, { answers: { settings: row([], ["desk"]) } });
  expect((await screen.findByRole("row", { name: /Knowledge base/ })).textContent).toContain(
    "doclet",
  );
  fireEvent.click(screen.getByRole("button", { name: "Change Knowledge base" }));
  expect(await screen.findByText(/The change counts at once/)).toBeTruthy();
  expect(screen.queryByRole("row", { name: /Work tracker/ })).toBeNull();
  cleanup();

  await open(SETTINGS, ["desk"], undefined, { answers: { settings: row([], [], ["desk"]) } });
  const chat = await screen.findByRole("row", { name: /Company chat/ });
  expect(chat.textContent).toContain("chatlet");
  fireEvent.click(within(chat).getByRole("button", { name: "Change Company chat" }));
  expect(await screen.findByText(/The change counts at once/)).toBeTruthy();
  expect(screen.queryByRole("row", { name: /Work tracker/ })).toBeNull();
  cleanup();

  await open(SETTINGS, ["desk"], undefined, { answers: { settings: row(["desk_eu"]) } });
  expect(await screen.findByRole("heading", { name: "At Acme Desk" })).toBeTruthy();
  expect(screen.queryByRole("row", { name: /Work tracker/ })).toBeNull();
});
