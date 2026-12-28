/**
 * The store and a module's page as an administrator meets them: what there is
 * to pick, what is asked before anything is saved, what the save writes, and
 * what stands when the store, a package or a node is out of reach.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type {
  ModuleAsks,
  ModuleOffer,
  ModuleRow,
  StoreAnswer,
  StoreModule,
} from "~/contract/modules.ts";
import { useRoute } from "~/app/router.tsx";
import {
  engineAnswer,
  mountSettings,
  savedAnswer,
  stubEngine,
  validAnswer,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { Integrations } from "../Directory.tsx";
import { newer } from "./modules.ts";
import { found } from "./StorePage.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const NOTHING: ModuleAsks = {
  hosts: [],
  links: [],
  secrets: [],
  people: null,
  box: [],
  git: [],
  events: [],
  tools: [],
  checks: [],
  atlas: [],
  owns: [],
  servers: [],
  program: false,
  accounts: false,
  permissions: [],
  ends: false,
  runs: [],
  trips: [],
  sign_in: null,
  spend: null,
  jobs: [],
  products: [],
};

const ASKS: ModuleAsks = {
  hosts: ["api.stripe.com"],
  links: ["dashboard.stripe.com"],
  secrets: [{ name: "key", label: "Stripe key", agents: false }],
  people: { label: "Stripe user ID", hint: [], mention: "@{id}" },
  box: ["STRIPE_KEY"],
  git: ["git.stripe.example.com"],
  events: [{ did: "A payment failed", told: ["Find out why."], wakes: ["a1"] }],
  tools: [
    {
      name: "refund",
      about: "Give a payment back.",
      writes: true,
      asks: "each",
      from: "Read and refund",
    },
    { name: "find", about: "Look a customer up.", writes: false, asks: "", from: "" },
  ],
  checks: [{ name: "payout", about: "Where a payout has got to.", said: "" }],
  atlas: [{ name: "domains", label: "Checkout domains", as: "stripe" }],
  owns: ["domain"],
  servers: ["stripe-docs"],
  program: true,
  accounts: true,
  permissions: [],
  ends: true,
  runs: [{ name: "anchor", label: "Setup script" }],
  trips: [{ name: "install", label: "Install at Stripe" }],
  sign_in: { label: "Sign in with Stripe", hint: [], scopes: ["read_only", "refunds.write"] },
  spend: {
    label: "Balance",
    hint: [],
    example: "",
    note: "Stripe may pay out more on a Monday.",
  },
  jobs: ["chat", "chat_thread", "code_host", "code_files", "tracker", "knowledge"],
  products: [
    {
      name: "stripe_tax",
      title: "Stripe Tax",
      summary: "What is owed where",
      category: "payments",
      asks: {
        ...NOTHING,
        hosts: ["tax.stripe.example.com"],
        tools: [{ name: "find", about: "Look a rate up.", writes: false, asks: "", from: "" }],
      },
    },
  ],
};

const digest = (c: string) => `sha256:${c.repeat(64)}`;

const STRIPE: ModuleRow = {
  name: "stripe",
  title: "Stripe",
  summary: "Payments, invoices and disputes",
  category: "payments",
  source: "ghcr.io/acme/crewlet-stripe",
  version: "2.1.0",
  digest: digest("a"),
  asks: ASKS,
  connections: [],
  logo: '<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>',
  readme: "# What it does\n\nIt watches payments.",
  licence: "MIT",
};

const LISTED: StoreModule = {
  name: "stripe",
  title: "Stripe",
  summary: STRIPE.summary,
  category: "payments",
  publisher: "acme",
  logo: STRIPE.logo,
  readme: STRIPE.readme,
  licence: "MIT",
  newest: {
    version: "2.1.0",
    source: STRIPE.source,
    digest: STRIPE.digest,
    published: "2026-12-14T00:00:00Z",
    format: 1,
    asks: ASKS,
  },
};

const SHELF: StoreAnswer = {
  off: false,
  problem: "",
  read_at: "2026-12-26T09:00:00Z",
  modules: [LISTED],
};

const FRESH: ModuleOffer = {
  module: STRIPE,
  installed: null,
  new: ASKS,
  reworded: [],
  stale: [],
  needed: [],
};

/** `stripe` as it is installed before an update. */
const OLD: ModuleRow = { ...STRIPE, version: "2.0.0", digest: digest("b") };

function Routed() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} module={path[3]} />;
}

function fleet(statuses: Record<string, "ok" | "error" | "">) {
  return {
    nodes: Object.entries(statuses).map(([id, status]) => ({
      id,
      roles: [],
      broker: "embedded",
      seats: 0,
      ...(status
        ? {
            config_epoch: 5,
            config_revision_id: "r2",
            config_status: status,
            config_error: status === "error" ? "the object store is away" : "",
          }
        : {}),
    })),
  };
}

interface Engine {
  installed?: ModuleRow[];
  shelf?: StoreAnswer | Response;
  offer?: ModuleOffer | Response;
  fleet?: unknown;
  viewer?: Record<string, unknown>;
  /** The company's settings as they are read before a change. */
  document?: Record<string, unknown>;
}

async function open(hash: string, engine: Engine = {}): Promise<EngineCall[]> {
  const calls = stubEngine((call) => {
    const [path] = call.path.split("?");
    const say = (v: unknown) => (v instanceof Response ? v.clone() : engineAnswer(v, 200));
    if (path === "/modules/look" || (path === "/modules" && call.method === "POST")) {
      return say(engine.offer ?? FRESH);
    }
    if (path === "/modules") return say({ modules: engine.installed ?? [] });
    if (path === "/modules/store") return say(engine.shelf ?? SHELF);
    if (path === "/setup/integrations") return say({ tools: [], external_url: null });
    if (path === "/config" && call.method === "GET") {
      return engineAnswer(engine.document ?? { name: "Acme" }, 200, { ETag: '"r1"' });
    }
    if (call.path.includes("dry_run")) return validAnswer();
    if (path === "/config") return savedAnswer();
    return engineAnswer({}, 200);
  });
  mountSettings(
    <Routed />,
    {
      integrations: { integrations: [], tools: [], traffic_known: true, traffic_since: null },
      fleet: engine.fleet ?? fleet({ "node-1": "ok", "node-2": "" }),
    },
    { hash, ...(engine.viewer ? { viewer: engine.viewer } : {}) },
  );
  await act(async () => {});
  return calls;
}

const STORE = "#/company/integrations/store";
const PAGE = `${STORE}/stripe`;

const dialog = () => screen.findByRole("dialog");
const saves = (calls: readonly EngineCall[]) =>
  calls.filter((c) => c.method === "PATCH" && !c.path.includes("dry_run"));

test("the store lists the engine's own and other people's, who made them named", async () => {
  await open(STORE);
  const stripe = (await screen.findByRole("link", { name: "Stripe" })).closest("li")!;
  expect(stripe.textContent).toContain("by acme");
  expect(screen.getByRole("link", { name: "Slack" }).getAttribute("href")).toBe(
    "#/company/integrations/slack",
  );
  fireEvent.click(screen.getByRole("radio", { name: "Payments" }));
  expect(screen.queryByRole("link", { name: "Slack" })).toBeNull();
  expect(screen.getByRole("link", { name: "Stripe" })).toBeTruthy();
});

test("a search reads every word against the titles, the summaries, the maker and the categories", () => {
  const offers = [
    { key: "a", category: "payments", title: "Stripe", summary: "Invoices", publisher: "acme" },
    { key: "b", category: "chat", title: "Slack", summary: "Channels" },
    {
      key: "c",
      category: "cloud",
      title: "Google",
      summary: "Projects",
      products: [{ title: "Search Console", summary: "How pages rank", category: "analytics" }],
    },
  ].map((o) => ({ ...o, href: "", mark: null }));
  const names = (words: string, category = "") => found(offers, words, category).map((o) => o.key);
  expect(names("")).toEqual(["b", "c", "a"]);
  expect(names("ACME invoices")).toEqual(["a"]);
  expect(names("payments")).toEqual(["a"]);
  expect(names("acme channels")).toEqual([]);
  expect(names("", "chat")).toEqual(["b"]);
  // WHAT COMES WITH A MODULE is looked for by its own name, and in its own category.
  expect(names("rank google")).toEqual(["c"]);
  expect(names("console", "analytics")).toEqual(["c"]);
});

// SOMEBODY ELSE'S FILE never becomes part of the page, where its script would
// be the page's own.
test("a module's logo is drawn as an image and never put into the page", async () => {
  await open(PAGE);
  await screen.findByRole("heading", { level: 2, name: "Stripe" });
  expect(document.querySelector("script")).toBeNull();
  expect(document.querySelector<HTMLImageElement>(".module-logo")!.src).toMatch(
    /^data:image\/svg\+xml,/,
  );
  expect(screen.getByText("It watches payments.")).toBeTruthy();
});

// WHAT IT WAS INSTALLED TO DO, not what the newest version would: an update asks for that.
// Mutation: read the offered version's list while an older one is installed.
test("an installed module's page says what that version may do", async () => {
  await open(PAGE, {
    installed: [{ ...OLD, asks: { ...ASKS, hosts: ["old.stripe.example"] } }],
  });
  fireEvent.click(await screen.findByRole("button", { name: "What it may do" }));
  expect(await screen.findByText("old.stripe.example")).toBeTruthy();
  for (const host of ASKS.hosts) expect(screen.queryByText(host)).toBeNull();
});

// NOTHING IS SAVED BEFORE IT IS AGREED TO, and everything it asks for is on
// screen when it is. Mutation: leave a kind out of `Asks` and this is red.
test("an install says all it asks for, then writes the one entry", async () => {
  const calls = await open(PAGE);
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  const asked = await dialog();
  for (const words of [
    "Install Stripe?",
    "Version 2.1.0, made by acme.",
    "api.stripe.com",
    "dashboard.stripe.com",
    "Ask Crewlet may work on these sites in your browser, once you start it.",
    "stripe-docs",
    "Stripe key, one for the company",
    "Has one of you sign in for the company",
    "Sign in with Stripe",
    "It allows read_only, refunds.write",
    "Stripe user ID",
    "Your agents name them there as @{id}",
    "STRIPE_KEY",
    "git.stripe.example.com",
    "Give a payment back. Makes changes. An administrator allows each call. Only from the access Read and refund up.",
    "Look a customer up.",
    "Where a payout has got to.",
    "Checkout domains, as stripe",
    "It says which domains are yours. A check can open their public addresses.",
    "“A payment failed” “Find out why.”",
    "Runs a program of its own",
    "Makes accounts for your agents",
    "Ends what an agent signs in with",
    "Gives you something to run there",
    "Setup script",
    "Sends you there to approve",
    "Install at Stripe",
    "Lets agents ask to spend money",
    "within the two caps you set for each account",
    "Stripe may pay out more on a Monday.",
    "Answers for your company's code",
    "Can keep your company's work",
    "Can hold your company's pages",
    "Once you connect Stripe Tax",
    "tax.stripe.example.com",
    "Look a rate up.",
  ]) {
    expect(asked.textContent, words).toContain(words);
  }
  expect(calls.find((c) => c.path === "/modules/look")!.body).toEqual({ name: "stripe" });
  expect(calls.some((c) => c.method === "PATCH")).toBe(false);

  fireEvent.click(within(asked).getByRole("button", { name: "Install" }));
  expect(await screen.findByRole("region", { name: "Installing on 2 nodes" })).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(saves(calls).map((c) => c.body)).toEqual([
    expect.objectContaining({
      modules: {
        stripe: { source: STRIPE.source, version: "2.1.0", digest: STRIPE.digest },
      },
    }),
  ]);
});

test("each node says for itself whether it has the module, and why not", async () => {
  await open(PAGE, { fleet: fleet({ "node-1": "ok", "node-2": "", "node-3": "error" }) });
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  fireEvent.click(within(await dialog()).getByRole("button", { name: "Install" }));
  const nodes = await screen.findByRole("region", { name: "Installing on 3 nodes" });
  expect(
    within(nodes)
      .getAllByRole("listitem")
      .map((li) => li.textContent),
  ).toEqual([
    "node-1 Ready",
    "node-2 Getting it",
    "node-3 Couldn't get itthe object store is away",
  ]);
});

// AN UPDATE ASKS FOR WHAT IS NEW and shows other words folded, before and after.
test("an update asks only for what the installed version didn't", async () => {
  const calls = await open(PAGE, {
    installed: [OLD],
    offer: {
      module: STRIPE,
      installed: OLD,
      new: {
        ...NOTHING,
        hosts: ["files.stripe.com"],
        program: true,
        accounts: true,
        permissions: [
          { name: "contents", label: "Contents" },
          { name: "issues", label: "Issues" },
        ],
        jobs: ["chat", "chat_thread", "code_host", "code_files", "tracker", "knowledge"],
        products: ASKS.products,
      },
      reworded: [{ of: "find", was: ["Find a customer."], now: ["Look a customer up."] }],
      stale: [],
      needed: [],
    },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Update to 2.1.0" }));
  const asked = await dialog();
  expect(asked.textContent).toContain("Update Stripe from 2.0.0 to 2.1.0?");
  expect(asked.textContent).toContain("Also talks to");
  expect(asked.textContent).toContain("Also runs a program of its own");
  expect(asked.textContent).toContain("Also makes accounts for your agents");
  expect(asked.textContent).toContain("You choose for each: Contents, Issues.");
  expect(asked.textContent).toContain("Also becomes your company's chat");
  expect(asked.textContent).toContain("Also reads threads for your agents");
  expect(asked.textContent).toContain("Also answers for your company's code");
  expect(asked.textContent).toContain("Also can keep your company's work");
  expect(asked.textContent).toContain(
    "Also adds to your atlasWhat your repositories' deploy and dependency files say",
  );
  expect(asked.textContent).toContain("files.stripe.com");
  expect(asked.textContent).not.toContain("api.stripe.com");
  expect(asked.textContent).toContain("Once you connect Stripe TaxAlso talks to");
  fireEvent.click(within(asked).getByRole("button", { name: /Words that changed/ }));
  expect(asked.textContent).toContain("“Find a customer.”");
  expect(asked.textContent).toContain("“Look a customer up.”");
  expect(within(asked).getByRole("button", { name: "Keep 2.0.0" })).toBeTruthy();
  fireEvent.click(within(asked).getByRole("button", { name: "Update" }));
  await waitFor(() => expect(saves(calls)).toHaveLength(1));
});

// WHAT THE NEW VERSION DOESN'T TAKE LEAVES WITH THE CHANGE, which the engine
// refuses otherwise, and nobody else's answers go with it.
test("an update names the answers it removes and those it needs, and removes them", async () => {
  const answer = { connection: "stripe", agent: "", setting: "region", label: "Region" };
  const calls = await open(PAGE, {
    installed: [OLD],
    offer: {
      ...FRESH,
      installed: OLD,
      new: NOTHING,
      stale: [
        answer,
        { ...answer, setting: "", label: "Spending caps" },
        { ...answer, connection: "stripe_eu", setting: "", label: "Spending caps" },
        { ...answer, agent: "ana", setting: "nickname", label: "Nickname" },
      ],
      needed: [{ ...answer, setting: "plan", label: "Plan" }],
    },
    document: {
      name: "Acme",
      roles: [{ handle: "rex", integrations: { stripe: { settings: { nickname: "R" } } } }],
      units: [
        {
          id: "eng",
          children: [
            {
              id: "web",
              roles: [
                {
                  handle: "ana",
                  integrations: { stripe: { settings: { nickname: "A", team: "x" } } },
                },
              ],
            },
          ],
        },
      ],
    },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Update to 2.1.0" }));
  const asked = await dialog();
  expect(asked.textContent).toContain(
    "It no longer asks for Region, Spending caps, and Nickname for ana. Those answers are removed.",
  );
  expect(asked.textContent).toContain("It needs Plan filled in. Until then, Stripe doesn't work.");
  fireEvent.click(within(asked).getByRole("button", { name: "Update" }));
  await waitFor(() => expect(saves(calls)).toHaveLength(1));
  const { integrations, units, roles } = saves(calls)[0]!.body as Record<string, unknown>;
  expect({ integrations, units, roles }).toEqual({
    integrations: {
      stripe: { settings: { region: null }, spend: null },
      stripe_eu: { spend: null },
    },
    units: [
      {
        id: "eng",
        children: [
          {
            id: "web",
            roles: [{ handle: "ana", integrations: { stripe: { settings: { team: "x" } } } }],
          },
        ],
      },
    ],
  });
});

test("a module is removed by taking its entry out", async () => {
  const calls = await open(PAGE, { installed: [STRIPE] });
  expect(await screen.findByRole("button", { name: "Remove" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Install|Update/ })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Remove" }));
  fireEvent.click(within(await dialog()).getByRole("button", { name: "Remove" }));
  await waitFor(() => expect(location.hash).toBe(STORE));
  expect(saves(calls)[0]!.body).toMatchObject({ modules: { stripe: null } });
});

test("a connected module names what to disconnect before it can be removed", async () => {
  const calls = await open(PAGE, {
    installed: [{ ...STRIPE, connections: ["stripe", "stripe_eu"] }],
  });
  fireEvent.click(await screen.findByRole("button", { name: "Remove" }));
  const asked = await dialog();
  expect(asked.textContent).toContain("To remove it, disconnect stripe and stripe_eu first.");
  expect(within(asked).getByRole("link", { name: "stripe_eu" }).getAttribute("href")).toBe(
    "#/company/integrations/stripe_eu",
  );
  expect(within(asked).queryByRole("button", { name: "Remove" })).toBeNull();
  expect(saves(calls)).toHaveLength(0);
});

// ANOTHER ADDRESS IS ANOTHER PACKAGE: what was found goes with the address it
// was found at. Mutation: keep the offer when the address changes and Continue
// agrees to a package nobody was shown.
test("a module from an address is looked up, shown, and said to be nobody's the store knows", async () => {
  const stranger = { ...STRIPE, name: "crm", title: "Example CRM", digest: digest("c") };
  const calls = await open(STORE, { offer: { ...FRESH, module: stranger } });
  fireEvent.click(await screen.findByRole("button", { name: "Add one from an address or a file" }));
  const add = await dialog();
  const address = within(add).getByLabelText("Address");
  fireEvent.change(address, { target: { value: "ghcr.io/example/crm:2.1.0" } });
  fireEvent.click(within(add).getByRole("button", { name: "Look it up" }));
  expect(await within(add).findByText("Example CRM 2.1.0")).toBeTruthy();
  fireEvent.change(address, { target: { value: "ghcr.io/example/other" } });
  expect(within(add).queryByText("Example CRM 2.1.0")).toBeNull();
  fireEvent.click(within(add).getByRole("button", { name: "Look it up" }));
  await within(add).findByText("Example CRM 2.1.0");
  fireEvent.click(within(add).getByRole("button", { name: "Continue" }));
  await screen.findByText("Install Example CRM?");
  expect((await dialog()).textContent).toContain("Crewlet can't say who made it");
  expect(calls.filter((c) => c.path === "/modules/look").map((c) => c.body)).toEqual([
    { address: "ghcr.io/example/crm:2.1.0" },
    { address: "ghcr.io/example/other" },
  ]);
});

// A PACKAGE THAT CAN'T BE TAKEN says why in the engine's words, and nothing
// is written.
test("a refused package says why and changes nothing", async () => {
  const calls = await open(PAGE, {
    offer: engineAnswer(
      { error: "module_unusable", detail: "its digest is not the one the list names" },
      422,
    ),
  });
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  expect(await screen.findByText(/digest is not the one the list names/)).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(calls.some((c) => c.path.startsWith("/config"))).toBe(false);
});

test("without the store, what is installed and what comes with Crewlet stand", async () => {
  await open(STORE, {
    installed: [STRIPE],
    shelf: { off: false, problem: "ghcr.io did not answer", read_at: null, modules: [] },
  });
  expect(await screen.findByText("The store can't be reached")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Slack" })).toBeTruthy();
  const list = screen.getByRole("navigation", { name: "Integrations" });
  expect(
    within(list)
      .getByRole("link", { name: /Stripe/ })
      .getAttribute("href"),
  ).toBe(PAGE);
});

// Mutation: leave the foot as it is over the store's own list.
test("a node that reads no list says that it offers only Crewlet's own", async () => {
  await open(STORE, { shelf: { off: true, problem: "", read_at: null, modules: [] } });
  expect(await screen.findByText(/^Only what comes with Crewlet is offered here/)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Add one from an address or a file" })).toBeTruthy();
  expect(screen.queryByText("The store can't be reached")).toBeNull();
});

// WHERE A TOOL HOLDS THE SETTINGS the page can't save, so it hands over what
// that tool adds.
test("a managed company is given the entry to add in place of Install", async () => {
  await open(PAGE, {
    viewer: { ...ADMIN_VIEWER, config_managed_by: ["acme-gitops"], config_writer: false },
  });
  const card = await screen.findByRole("region", { name: "Install it from acme-gitops" });
  expect(card.textContent).toContain(`digest: ${STRIPE.digest}`);
  expect(screen.queryByRole("button", { name: "Install" })).toBeNull();
});

test("a version is newer by its numbers, not its letters", () => {
  expect(newer("2.10.0", "2.9.9")).toBe(true);
  expect(newer("2.1.0", "2.1.0")).toBe(false);
  expect(newer("1.9.9", "2.0.0")).toBe(false);
});
