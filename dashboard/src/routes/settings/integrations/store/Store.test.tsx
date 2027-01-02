/**
 * The store and a module's page as an administrator meets them: what there is
 * to pick, what is asked before anything is saved, what the save writes, and
 * what stands when the store, a package or a node is out of reach.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { ReactElement } from "react";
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
import { eventually } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { IntegrationPeek } from "../catalogue.tsx";
import { Integrations } from "../Directory.tsx";
import { deskSetup } from "../moduleFixtures.ts";
import { Asks } from "./Asks.tsx";
import { newer } from "./modules.ts";
import { found } from "./StorePage.tsx";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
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
  accounts_chosen: false,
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
  secrets: [{ name: "key", label: "Stripe key", agents: false, optional: false }],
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
  accounts_chosen: false,
  permissions: [],
  ends: true,
  runs: [{ name: "anchor", label: "Setup script", text: false }],
  trips: [{ name: "install", label: "Install at Stripe" }],
  sign_in: {
    label: "Sign in with Stripe",
    hint: [],
    scopes: ["read_only", "refunds.write"],
    optional: false,
  },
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
  products: ASKS.products.map(({ name, title, summary, category }) => ({
    name,
    title,
    summary,
    category,
  })),
  logo: digest("1"),
  newest: {
    version: "2.1.0",
    source: STRIPE.source,
    digest: STRIPE.digest,
    published: "2026-12-14T00:00:00Z",
    format: 1,
  },
};

/** What the store has of `stripe` beside its tile. */
const BESIDE = { readme: STRIPE.readme, licence: "MIT", asks: ASKS };

const SHELF: StoreAnswer = {
  off: false,
  problem: "",
  read_at: "2026-12-26T09:00:00Z",
  modules: [LISTED],
};

const FRESH: ModuleOffer = {
  module: STRIPE,
  publisher: "acme",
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
  /** What is installed, or what is by then. */
  installed?: ModuleRow[] | (() => ModuleRow[] | Response);
  shelf?: StoreAnswer | Response;
  /** What the store answers for one module's page beside its tile, and for its logo. */
  beside?: Partial<typeof BESIDE> | (() => Response);
  logo?: () => Response;
  offer?: ModuleOffer | Response;
  /** What the engine answers the save. */
  save?: Response;
  fleet?: unknown;
  viewer?: Record<string, unknown>;
  /** The connections the company has, as the integrations answer rows them. */
  connected?: {
    key: string;
    module: string;
    product?: string;
    title: string;
    inbound_path?: string | null;
  }[];
  /** The modules whose own page can be drawn, connected or not. */
  drawn?: string[];
  /** The company's settings as they are read before a change. */
  document?: Record<string, unknown>;
}

async function open(
  hash: string,
  engine: Engine = {},
  page: ReactElement = <Routed />,
): Promise<EngineCall[]> {
  const calls = stubEngine((call) => {
    const [path] = call.path.split("?");
    const say = (v: unknown) => (v instanceof Response ? v.clone() : engineAnswer(v, 200));
    if (path === "/modules/look" || (path === "/modules" && call.method === "POST")) {
      return say(engine.offer ?? FRESH);
    }
    if (path === "/modules") {
      const { installed = [] } = engine;
      const now = typeof installed === "function" ? installed() : installed;
      return say(now instanceof Response ? now : { modules: now });
    }
    if (path === "/modules/store") return say(engine.shelf ?? SHELF);
    if (path?.startsWith("/modules/store/")) {
      const { modules } = (engine.shelf ?? SHELF) as StoreAnswer;
      const of = modules.find((m) => path.startsWith(`/modules/store/${m.name}`));
      if (path.endsWith("/logo")) {
        return engine.logo?.() ?? say({ digest: of?.logo, logo: STRIPE.logo });
      }
      if (typeof engine.beside === "function") return engine.beside();
      return say({ ...of, ...BESIDE, ...engine.beside });
    }
    if (path === "/setup/integrations") {
      const tools = (engine.drawn ?? []).map((name) => {
        const state = deskSetup(name, false);
        return { ...state, module: { ...state.module, name, title: "Stripe" } };
      });
      return say({ tools, external_url: null });
    }
    if (path === "/config" && call.method === "GET") {
      return engineAnswer(engine.document ?? { name: "Acme" }, 200, { ETag: '"r1"' });
    }
    if (call.path.includes("dry_run")) return validAnswer();
    if (path === "/config") return engine.save?.clone() ?? savedAnswer();
    return engineAnswer({}, 200);
  });
  mountSettings(
    page,
    {
      integrations: {
        integrations: (engine.connected ?? []).map((c) => ({ ...c, configured: true })),
        tools: [],
        traffic_known: true,
        traffic_since: null,
      },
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
  expect(screen.getByRole("link", { name: "SSH" }).getAttribute("href")).toBe(
    "#/company/integrations/ssh",
  );
  fireEvent.click(screen.getByRole("radio", { name: "Payments" }));
  expect(screen.queryByRole("link", { name: "SSH" })).toBeNull();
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

// SOMEBODY LOOKS FOR A THING BY ITS NAME: "ads" is not in "threads", what is called
// that comes before what only says it, and a tile found by one of its products says
// which. Mutation: match inside words, or leave out `by`.
test("a search finds the start of a word, names first, and says which product it found", () => {
  const offers = [
    { key: "lounge", category: "chat", title: "Lounge", summary: "Threads and channels" },
    { key: "crm", category: "work", title: "Desk", summary: "Keeps the ads you ran" },
    {
      key: "acme",
      category: "cloud",
      title: "Acme Cloud",
      summary: "Projects",
      products: [
        { title: "Acme Ads", summary: "Campaigns", category: "advertising" },
        { title: "Acme Play", summary: "Releases", category: "mobile" },
      ],
    },
    { key: "orchard", category: "advertising", title: "Orchard Ads", summary: "Campaigns" },
  ].map((o) => ({ ...o, href: "", mark: null }));
  const said = (words: string) =>
    found(offers, words, "").map((o) => (o.by ? `${o.key}: ${o.by}` : o.key));
  expect(said("ads")).toEqual(["acme: Acme Ads", "orchard", "crm"]);
  expect(said("acme play")).toEqual(["acme: Acme Play"]);
  expect(said("acme")).toEqual(["acme"]);
  expect(said("releases")).toEqual(["acme: Acme Play"]);
  expect(said("monitoring")).toEqual([]);
});

// THE BEST FIT, NOT THE FIRST: a whole word before the beginning of one, and what is
// called exactly that before what only has it in its name. Mutation: name the first product
// that fits, or keep the page's order among the names that do.
test("a search names the product that fits best, and puts the best fit first", () => {
  const product = (title: string) => ({ title, summary: "Its own", category: "advertising" });
  const offers = [
    {
      key: "acme",
      category: "cloud",
      title: "Acme Cloud",
      summary: "Projects",
      products: ["Acme AdSpace", "Acme Ads Reports", "Acme Ads"].map(product),
    },
    { key: "adsorb", category: "chat", title: "Adsorb", summary: "Rooms" },
    { key: "orchard", category: "advertising", title: "Orchard Ads", summary: "Campaigns" },
  ].map((o) => ({ ...o, href: "", mark: null }));
  const said = (words: string) =>
    found(offers, words, "").map((o) => (o.by ? `${o.key}: ${o.by}` : o.key));
  expect(said("ads")).toEqual(["acme: Acme Ads Reports", "orchard", "adsorb"]);
  expect(said("Acme Ads")).toEqual(["acme: Acme Ads"]);
  expect(said("acme ad")).toEqual(["acme: Acme AdSpace"]);
  expect(said("acme cloud")).toEqual(["acme"]);
});

// LOOKED FOR BY WHAT ONE WANTS TO DO WITH IT, which no app has to write into its own two
// lines: a category's own words find what is in it, after everything that says it itself.
// Mutation: leave a category's words out, or rank them with what an app says.
test("a search finds an app by what its category is looked for by", () => {
  const offers = [
    { key: "desk", category: "work", title: "Desk", summary: "Boards for a team" },
    {
      key: "suite",
      category: "work",
      title: "Suite",
      summary: "Work, together",
      products: [{ title: "Suite Papers", summary: "Written together", category: "docs" }],
    },
    { key: "forge", category: "code", title: "Forge", summary: "Closes tickets as it merges" },
    { key: "rack", category: "cloud", title: "Rack", summary: "Machines by the hour" },
  ].map((o) => ({ ...o, href: "", mark: null }));
  const said = (words: string) =>
    found(offers, words, "").map((o) => (o.by ? `${o.key}: ${o.by}` : o.key));
  expect(said("tickets")).toEqual(["forge", "desk", "suite"]);
  for (const words of ["wiki", "documents"]) expect(said(words)).toEqual(["suite: Suite Papers"]);
  for (const words of ["repository", "repositories", "repo", "pull request", "ci", "pipeline"]) {
    expect(said(words)).toEqual(["forge"]);
  }
  // ISSUES ARE WORKED ON WHERE THE CODE IS, as they are in a tracker.
  expect(said("issues")).toEqual(["desk", "suite", "forge"]);
  for (const words of [
    "kubernetes",
    "dns",
    "domain",
    "database",
    "website",
    "hosting",
    "cdn",
    "firewall",
  ]) {
    expect(said(words)).toEqual(["rack"]);
  }
  expect(said("suite wiki")).toEqual(["suite: Suite Papers"]);
});

// A SERVER REACHED OVER SSH is among the clouds and sells none of what they do.
// Mutation: let the category's words find it.
test("SSH is found by its own words and not by what a cloud is looked for by", async () => {
  await open(STORE);
  await screen.findByRole("link", { name: "SSH" });
  const looked = (value: string) => {
    fireEvent.change(screen.getByRole("searchbox", { name: "Search the store" }), {
      target: { value },
    });
    return screen.queryByText(/^Nothing matches/) === null;
  };
  expect(looked("servers")).toBe(true);
  expect(looked("kubernetes")).toBe(false);
});

// NOTHING FOUND IS NO EMPTY PAGE: what there is stands under a line that says so.
test("a search that finds nothing shows everything there is", async () => {
  await open(STORE);
  await screen.findByRole("link", { name: "Stripe" });
  fireEvent.change(screen.getByRole("searchbox", { name: "Search the store" }), {
    target: { value: "testflight" },
  });
  const said = screen.getByText("Nothing matches “testflight”. Here is everything there is.");
  expect(said.getAttribute("role")).toBe("status");
  expect(screen.getByRole("link", { name: "Stripe" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "SSH" })).toBeTruthy();
});

// AN APP'S NAME STANDS ONCE ON ITS PAGE: a README opens on it, and so does the page. A first
// heading that says something else is the README's own. Mutation: draw the README as it came.
test("an app's page leaves out the README's own title", async () => {
  await open(PAGE, {
    beside: { readme: "# Stripe\n\nIt charges.\n\n## Set up" },
  });
  expect(await screen.findByText("It charges.")).toBeTruthy();
  expect(screen.getAllByRole("heading", { name: "Stripe" })).toHaveLength(1);
  expect(screen.getByRole("heading", { name: "Set up" }).tagName).toBe("H3");
});

// WHAT IT IS FOR is said before what it may do. Mutation: leave the summary out.
test("an install says what the module is for above what it asks", async () => {
  await open(PAGE);
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  const asked = await dialog();
  const words = asked.textContent;
  expect(words).toContain(FRESH.module.summary);
  expect(words.indexOf(FRESH.module.summary)).toBeLessThan(words.indexOf("Sends requests to"));
});

// SOMEBODY ELSE'S FILE never becomes part of the page, where its script would
// be the page's own.
test("a module's logo is drawn as an image and never put into the page", async () => {
  await open(PAGE);
  await screen.findByRole("heading", { level: 2, name: "Stripe" });
  expect(await screen.findByText("It watches payments.")).toBeTruthy();
  expect(document.querySelector("script")).toBeNull();
  expect(document.querySelector<HTMLImageElement>("img.module-logo")!.src).toMatch(
    /^data:image\/svg\+xml,/,
  );
});

const asked = (calls: readonly EngineCall[], path: string) =>
  calls.filter((c) => c.path === `/modules/store/stripe${path}`).length;

// WHAT ONE PAGE SHOWS IS READ FOR THAT PAGE, and an installed module brings its own.
// Mutation: read it for the store's tiles, or for a module that is installed.
test("what the store has of one module is read when its page is opened", async () => {
  let calls = await open(STORE);
  await screen.findByRole("link", { name: "Stripe" });
  expect(asked(calls, "")).toBe(0);
  cleanup();

  calls = await open(PAGE);
  expect(await screen.findByText("It watches payments.")).toBeTruthy();
  expect(asked(calls, "")).toBe(1);
  cleanup();

  calls = await open(PAGE, { installed: [OLD] });
  expect(await screen.findByText("It watches payments.")).toBeTruthy();
  expect(asked(calls, "")).toBe(0);
});

// INSTALLING READS THE PACKAGE ITSELF, so a README that can't be had keeps nobody from it.
// Mutation: draw nothing but the failure.
test("a module whose README can't be read can be installed, and read again", async () => {
  let away = true;
  const gone = engineAnswer({ error: "unavailable", detail: "the registry is away" }, 503);
  await open(PAGE, {
    beside: () => (away ? gone.clone() : engineAnswer({ ...LISTED, ...BESIDE }, 200)),
  });
  expect(await screen.findByText("The registry is away.")).toBeTruthy();
  expect(screen.getByText("2.1.0, from Dec 14, 2026")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Install" })).toBeTruthy();
  away = false;
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(await screen.findByText("It watches payments.")).toBeTruthy();
});

// A STORE OF THOUSANDS IS SCROLLED THROUGH, and a logo nobody has come to costs nothing.
// Mutation: read it at once, or again whenever its tile comes back.
test("a logo is read once, when its tile is on screen", async () => {
  const watched: ((seen: boolean) => void)[] = [];
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      constructor(tell: (entries: { isIntersecting: boolean }[]) => void) {
        watched.push((isIntersecting) => tell([{ isIntersecting }]));
      }
      observe() {}
      disconnect() {}
    },
  );
  const shelf = { ...SHELF, modules: [{ ...LISTED, logo: digest("2") }] };
  let calls = await open(STORE, { shelf });
  await screen.findByRole("link", { name: "Stripe" });
  const mark = () =>
    screen.getByRole("link", { name: "Stripe" }).closest("li")!.querySelector(".module-logo");
  expect(mark()!.tagName).toBe("SPAN");
  expect(asked(calls, "/logo")).toBe(0);
  act(() => watched.at(-1)!(true));
  act(() => watched.at(-1)!(false));
  await waitFor(() => expect(mark()!.tagName).toBe("IMG"));
  expect(asked(calls, "/logo")).toBe(1);
  cleanup();

  calls = await open(STORE, { shelf });
  await screen.findByRole("link", { name: "Stripe" });
  expect(mark()!.tagName).toBe("IMG");
  expect(asked(calls, "/logo")).toBe(0);
});

// TWO NODES CAN HAVE TWO LISTS, so a logo is kept as what it is and not as what was asked
// for. Mutation: keep it under the digest that the page has.
test("another logo than the one asked for is kept for none but itself", async () => {
  const other = '<svg xmlns="http://www.w3.org/2000/svg"><title>other</title></svg>';
  const shelf = (digit: string) => ({ ...SHELF, modules: [{ ...LISTED, logo: digest(digit) }] });
  const shownLogo = async () => {
    const tile = (await screen.findByRole("link", { name: "Stripe" })).closest("li")!;
    await waitFor(() => expect(tile.querySelector("img.module-logo")).toBeTruthy());
    return decodeURIComponent(tile.querySelector<HTMLImageElement>("img.module-logo")!.src);
  };
  await open(STORE, {
    shelf: shelf("4"),
    logo: () => engineAnswer({ digest: digest("5"), logo: other }, 200),
  });
  expect(await shownLogo()).toContain("other");
  cleanup();

  let calls = await open(STORE, { shelf: shelf("4") });
  expect(await shownLogo()).not.toContain("other");
  expect(asked(calls, "/logo")).toBe(1);
  cleanup();

  calls = await open(STORE, { shelf: shelf("5") });
  expect(await shownLogo()).toContain("other");
  expect(asked(calls, "/logo")).toBe(0);
});

// Mutation: wait for what is installed, which never comes, and the README loads for ever.
test("a module's page has its README though what is installed can't be read", async () => {
  await open(PAGE, { installed: () => engineAnswer({ error: "internal_error" }, 500) });
  expect(await screen.findByText("It watches payments.")).toBeTruthy();
});

test("a module whose logo can't be read is drawn with a plug", async () => {
  await open(STORE, {
    shelf: { ...SHELF, modules: [{ ...LISTED, logo: digest("3") }] },
    logo: () => engineAnswer({ error: "unavailable" }, 503),
  });
  const tile = (await screen.findByRole("link", { name: "Stripe" })).closest("li")!;
  await waitFor(() => expect(tile.querySelector("svg")).toBeTruthy());
  expect(tile.querySelector(".module-logo")).toBeNull();
});

// WHAT IT WAS INSTALLED TO DO, not what the newest version would: an update asks for that.
// Mutation: read the offered version's list while an older one is installed.
test("an installed module's page says what that version may do", async () => {
  await open(PAGE, {
    installed: [{ ...OLD, asks: { ...ASKS, hosts: ["old.stripe.example"] } }],
  });
  fireEvent.click(await screen.findByRole("button", { name: "What it may do" }));
  expect(
    await screen.findByRole("button", { name: "Sends requests to old.stripe.example" }),
  ).toBeTruthy();
  for (const host of ASKS.hosts) expect(screen.queryByText(host)).toBeNull();
});

/** What `box` shows, less what a line of it still holds closed. */
function shown(box: HTMLElement): string {
  const copy = box.cloneNode(true) as HTMLElement;
  for (const closed of copy.querySelectorAll("[hidden]")) closed.remove();
  return copy.textContent;
}

// SHORT ENOUGH TO BE READ: a line for each kind of thing, in words for a person.
test("an install says in a line each what it asks for", async () => {
  const many = Array.from({ length: 90 }, (_, i) => `eu-${i}.stripe.com`);
  await open(PAGE, {
    offer: { ...FRESH, new: { ...ASKS, hosts: ["api.stripe.com", "<API address>", ...many] } },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  const asked = await dialog();
  const lines = within(asked)
    .getAllByRole("button", { expanded: false })
    .map((b) => b.textContent);
  expect(lines).toEqual([
    "Sends requests to api.stripe.com, the address you give as API address, eu-0.stripe.com, eu-1.stripe.com, and 88 more",
    "Signs in with 1 secret of your company, which Crewlet keeps",
    "Runs a program beside Crewlet, which can't read your files or secrets",
    "Gives agents 2 tools, 1 of which makes changes",
    "Gives agents the tool set stripe-docs, which can make changes",
    "Lets agents ask to spend money at Stripe",
    "Wakes agents when 1 kind of event happens at Stripe",
    "Can be your company's chat",
    "Reads threads for your agents",
    "Can be where your company's code lives",
    "Can be where your company's tasks are kept",
    "Can be where your company's pages are kept",
    "Gives each agent you turn on access of its own at Stripe",
    "Cancels an agent's token at Stripe once you turn the agent off or paste another",
    "Signs each agent's own commands in to Stripe",
    "Signs each agent's git in to git.stripe.example.com",
    "Adds what you have at Stripe to the Atlas page",
    "Lets Crewlet look up 1 thing at Stripe without an agent",
    "Shows links to dashboard.stripe.com",
    "Asks one person to sign in at Stripe for the whole company",
    "Sends you to Stripe to approve each agent",
    "Writes a script for you to run at Stripe, which sets it up",
    "Asks each of your people for their Stripe user ID",
    "If you also connect Stripe Tax: 1 tool and 1 more address",
  ]);
  expect(shown(asked)).not.toContain("eu-2.stripe.com");
  fireEvent.click(within(asked).getByRole("button", { name: /^Sends requests to/ }));
  expect(shown(asked)).toContain("eu-89.stripe.com");

  // A TOOL IS ITS NAME, and what an agent reads of it is opened by itself.
  fireEvent.click(within(asked).getByRole("button", { name: /^Gives agents 2 tools/ }));
  expect(shown(asked)).toContain(
    "refund Makes changes. An administrator allows each call. Only from the access Read and refund up.",
  );
  expect(shown(asked)).not.toContain("Give a payment back.");
  fireEvent.click(within(asked).getAllByRole("button", { name: "What agents are told" })[0]!);
  expect(shown(asked)).toContain("Give a payment back.");
});

// "THERE" NAMES NO PLACE in a line that is read by itself.
test("a line names the app it is about, and a product's its own", () => {
  const asks: ModuleAsks = {
    ...NOTHING,
    permissions: [{ name: "issues", label: "Issues" }],
    runs: ASKS.runs,
    trips: ASKS.trips,
  };
  const tax = { ...ASKS.products[0]!, asks };
  render(<Asks title="Stripe" asks={{ ...asks, products: [tax] }} />);
  const lines = (app: string) => [
    `Can give agents 1 permission at ${app}`,
    `Sends you to ${app} to approve each agent`,
    `Writes a script for you to run at ${app}, which sets it up`,
  ];
  const buttons = () => screen.getAllByRole("button").map((b) => b.textContent);
  expect(buttons().slice(0, 3)).toEqual(lines("Stripe"));
  fireEvent.click(screen.getByRole("button", { name: /^If you also connect Stripe Tax/ }));
  expect(buttons()).toEqual(expect.arrayContaining(lines("Stripe Tax")));
});

/** What stands under the line that begins with `says`, once it is opened. */
function opened(asks: Partial<ModuleAsks>, says: RegExp): string {
  const { container, unmount } = render(<Asks title="Stripe" asks={{ ...NOTHING, ...asks }} />);
  fireEvent.click(screen.getByRole("button", { name: says }));
  const words = shown(container);
  unmount();
  return words;
}

// A KEY TO PASTE IS NO SCRIPT, and either works with the person's own rights. Mutation: say
// one line for both, or leave the warning out of either.
test("a text to paste is told from a script to run", () => {
  const key = { name: "key", label: "Public key", text: true };
  const pasted = opened({ runs: [key] }, /^Gives you a text to paste at Stripe, which sets it up$/);
  expect(pasted).toContain("Public key");
  expect(pasted).toContain("What you paste works there with your own rights. You see all of it");
  expect(pasted).not.toContain("script");
  const both = opened({ runs: [...ASKS.runs, key] }, /^Writes a script for you to run at Stripe/);
  expect(both).toContain("Setup scriptIt runs with your own rights there.");
  expect(both).toContain("Gives you a text to paste at Stripe");
  expect(both).not.toContain("Public key");
});

// NOT EVERY AGENT GETS ONE where agents share the company's account, and an update that moves
// them there makes none.
test("whose account an agent works with is said", () => {
  const some = { accounts: true, accounts_chosen: true };
  const words = opened(some, /^Gives access of its own at Stripe to each agent you choose$/);
  expect(words).toContain("The others work there with your company's account.");
  expect(words).not.toContain("each agent you turn on");
  const permissions = [{ name: "issues", label: "Issues" }];
  const every = opened(
    { accounts: true, permissions },
    /^Gives each agent you turn on access of its own at Stripe$/,
  );
  expect(every).not.toContain("The others");
  expect(every).toContain("You choose for each: Issues.");
  expect(every).not.toContain("Can give agents");
  const moved = opened(
    { accounts_chosen: true, permissions },
    /^Has agents work at Stripe with your company's account until you give them access of their own$/,
  );
  expect(moved).toContain("An agent whose access you never chose moves to it from its own");
  expect(moved).toContain("Can give agents 1 permission at Stripe");
  expect(moved).not.toContain("access of its own");
  const tax = { ...ASKS.products[0]!, asks: { ...NOTHING, accounts_chosen: true } };
  opened({ products: [tax] }, /^If you also connect Stripe Tax: your company's account for agents/);
  const own = { ...tax, asks: { ...NOTHING, accounts: true } };
  opened({ products: [own] }, /^If you also connect Stripe Tax: access for agents/);
});

// NOBODY HAS TO GIVE IT, so a line that only counts it would ask for too much.
test("what can be left out is said to be", () => {
  const key = { name: "key", label: "Atlas key", agents: false, optional: true };
  const token = { name: "token", label: "Token", agents: true, optional: false };
  const more = { ...key, name: "more", label: "More" };
  expect(opened({ secrets: [key] }, /^Signs in with 1 .*, and can do without it$/)).toContain(
    "Atlas key, one for the company. You can leave it out.",
  );
  opened({ secrets: [key, more] }, /2 secrets of your company, .*, and can do without them$/);
  const both = opened({ secrets: [key, token] }, /1 of each agent, .*, and can do without 1 of/);
  expect(both).toMatch(/Token, one for each agent(?!\. You can)/);

  const signIn = { ...ASKS.sign_in!, optional: true };
  const spare = opened({ sign_in: signIn }, /^Lets one person sign in at Stripe for the whole/);
  expect(spare).toContain("Nobody has to. It does some of its work without.");
  expect(opened({ sign_in: ASKS.sign_in }, /^Asks one person to sign in/)).not.toContain("Nobody");
});

// A PRODUCT'S LIST LEAVES OUT what its app has already, and an update's what was agreed to.
test("where else requests go is said beside the addresses that are new", () => {
  const hosts = { ...NOTHING, hosts: ["api.stripe.com"] };
  const tax = { ...ASKS.products[0]!, asks: { ...NOTHING, hosts: ["tax.stripe.com"] } };
  const words = (also: boolean) => {
    const { container, unmount } = render(
      <Asks title="Stripe" asks={{ ...hosts, products: [tax] }} also={also} />,
    );
    const all = container.textContent;
    unmount();
    return all;
  };
  const [own, products] = words(false).split("If you also connect Stripe Tax");
  expect(own).toContain("It sends requests nowhere else.");
  expect(products).toContain("It sends requests to these and where Stripe does, and nowhere else.");
  const [update, more] = words(true).split("If you also connect Stripe Tax");
  expect(update).toContain("It sends requests to these and where it did before, and nowhere else.");
  expect(more).toContain(
    "It sends requests to these and where it did before and where Stripe does, and nowhere else.",
  );
});

// SAID ONCE: a list under its line is for the names the line leaves out.
test("a tool set the line names isn't named again under it", () => {
  const four = ["a-set", "b-set", "c-set", "d-set"];
  expect(opened({ servers: four }, /^Gives agents the tool sets/).match(/a-set/g)).toHaveLength(1);
  const five = opened({ servers: [...four, "e-set"] }, /1 more, which can make changes$/);
  expect(five).toContain("e-set");
});

// THE WORDS ARE FOR THE AGENT, so "you" in them isn't whoever reads the page.
test("what an event says is quoted as what the agent reads", () => {
  const events = [{ did: "Somebody named you", told: ["Answer there."], wakes: ["a"] }];
  const words = opened({ events }, /^Wakes agents when 1 kind of event/);
  expect(words).toContain("The agent it wakes reads one of these:“Somebody named you”");
  expect(words).not.toContain("Answer there.");
});

// NOTHING IS SAVED BEFORE IT IS AGREED TO, and everything it asks for is in the
// question when it is, closed or open. Mutation: leave a kind out of `Asks` and
// this is red.
test("an install says all it asks for, then writes the one entry", async () => {
  const calls = await open(PAGE);
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  const asked = await dialog();
  for (const words of [
    "Install Stripe?",
    "Version 2.1.0, made by acme.",
    "api.stripe.com",
    "It sends requests nowhere else.",
    "dashboard.stripe.com",
    "Ask Crewlet may work on these sites in your browser, once you start it.",
    "stripe-docs",
    "The tools there are their maker's, who can change them. With them an agent can make changes at Stripe, as far as what it signs in with allows.",
    "Stripe key, one for the company",
    "Sign in with Stripe",
    "read_only",
    "refunds.write",
    "What is done there with it is done as that person.",
    "Your agents name them there as @…",
    "STRIPE_KEY",
    "git.stripe.example.com",
    "refund Give a payment back.",
    "find Look a customer up.",
    "payout Where a payout has got to.",
    "Checkout domains, as stripe",
    "What your repositories' deploy and dependency files say",
    "It says which domains are yours. A check can open their public addresses.",
    "“A payment failed” “Find out why.”",
    "reaches nothing but the addresses this integration sends requests to",
    "It turns that access off, or takes it away with the agent.",
    "it stops working everywhere",
    "Setup script",
    "Install at Stripe",
    "within the two caps you set for each account",
    "Stripe may pay out more on a Monday.",
    "What it says decides whether a merge or a deployment they ask for can go ahead",
    "in place of Chatlet",
    "It takes the program's word for what that was",
    "in place of Worklet",
    "in place of Doclet",
    "tax.stripe.example.com",
    "find Look a rate up.",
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
// THE STORE'S VERSION IS AN UPDATE OF ITS OWN PACKAGE ALONE: one of the name from another
// address or a file is somebody else's, and so is not said to be the store's maker's either.
test("a tile and a module's page say Update where the store has a newer version of that package", async () => {
  const managed = { ...ADMIN_VIEWER, config_managed_by: ["acme-gitops"], config_writer: false };
  const others = [
    { ...OLD, source: "ghcr.io/example/crewlet-stripe" },
    { ...OLD, source: "" },
  ];
  for (const [installed, says, viewer] of [
    [OLD, "Update", undefined],
    [OLD, "Installed", managed],
    [STRIPE, "Installed", undefined],
    ...others.map((m) => [m, "Installed", undefined] as const),
  ] as const) {
    await open(STORE, { installed: [installed], ...(viewer ? { viewer } : {}) });
    const link = await screen.findByRole("link", { name: "Stripe" });
    const tile = link.closest("li")!.textContent;
    expect(["Update", "Installed"].filter((word) => tile.includes(word))).toEqual([says]);
    cleanup();
  }
  for (const [installed, offers] of [[OLD, 1], ...others.map((m) => [m, 0] as const)] as const) {
    await open(PAGE, { installed: [installed] });
    await screen.findByText("2.0.0");
    expect(screen.queryAllByRole("button", { name: "Update to 2.1.0" })).toHaveLength(offers);
    expect(screen.queryAllByText("Made by")).toHaveLength(offers);
    cleanup();
  }
});

test("an update asks only for what the installed version didn't", async () => {
  const calls = await open(PAGE, {
    installed: [OLD],
    offer: {
      ...FRESH,
      installed: OLD,
      new: {
        ...NOTHING,
        hosts: ["files.stripe.com"],
        program: true,
        accounts: true,
        accounts_chosen: false,
        permissions: [
          { name: "contents", label: "Contents" },
          { name: "issues", label: "Issues" },
        ],
        jobs: ["chat", "chat_thread", "code_host", "code_files", "tracker", "knowledge"],
        products: ASKS.products,
      },
      reworded: [{ of: "find", was: ["Find a customer."], now: ["Look a customer up."] }],
    },
  });
  fireEvent.click(await screen.findByRole("button", { name: "Update to 2.1.0" }));
  const asked = await dialog();
  expect(asked.textContent).toContain("Update Stripe from 2.0.0 to 2.1.0?");
  expect(asked.textContent).toContain("Also sends requests to");
  expect(asked.textContent).toContain(
    "Also runs a program beside Crewlet, which can't read your files or secrets",
  );
  expect(asked.textContent).toContain(
    "Also gives each agent you turn on access of its own at Stripe",
  );
  expect(asked.textContent).toContain("You choose for each: Contents, Issues.");
  expect(asked.textContent).toContain("Also can be your company's chat");
  expect(asked.textContent).toContain("Also reads threads for your agents");
  expect(asked.textContent).toContain("Also can be where your company's code lives");
  expect(asked.textContent).toContain("Also can be where your company's tasks are kept");
  expect(asked.textContent).toContain(
    "Also adds what you have at Stripe to the Atlas pageWhat your repositories' deploy and dependency files say",
  );
  expect(asked.textContent).toContain("files.stripe.com");
  expect(asked.textContent).not.toContain("api.stripe.com");
  expect(asked.textContent).toContain(
    "If you also connect Stripe Tax: 1 tool and 1 more addressAlso sends requests to",
  );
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

// EACH BY ITS TITLE, a second account with its own name beside it, as the list has them.
test("a connected module names what to disconnect before it can be removed", async () => {
  const calls = await open(PAGE, {
    installed: [{ ...STRIPE, connections: ["stripe", "stripe_eu"] }],
    connected: ["stripe", "stripe_eu"].map((key) => ({ key, module: "stripe", title: "Stripe" })),
  });
  fireEvent.click(await screen.findByRole("button", { name: "Remove" }));
  const asked = await dialog();
  expect(asked.textContent).toContain(
    "To remove it, disconnect Stripe and Stripe (stripe_eu) first.",
  );
  expect(within(asked).getByRole("link", { name: "Stripe (stripe_eu)" }).getAttribute("href")).toBe(
    "#/company/integrations/stripe_eu",
  );
  expect(within(asked).queryByRole("button", { name: "Remove" })).toBeNull();
  expect(saves(calls)).toHaveLength(0);
});

// AN ADDRESS THE COMPANY HAS NO INTEGRATION AT says what is so and leads on. Mutation:
// look the name up among the modules alone, or say there is none while the list is unread.
test("an integration that isn't installed leads to its page in the store", async () => {
  const at = (kind: string) => `#/company/integrations/${kind}`;
  await open(at("stripe"));
  expect(await screen.findByText("Stripe isn't installed")).toBeTruthy();
  expect(screen.getByRole("link", { name: "See Stripe in the store" }).getAttribute("href")).toBe(
    PAGE,
  );
  cleanup();
  await open(at("stripe_tax"));
  expect(await screen.findByText("Stripe Tax isn't installed")).toBeTruthy();
  expect(screen.getByText(/It comes with Stripe\./)).toBeTruthy();
  cleanup();
  await open(at("stripe"), { installed: [STRIPE] });
  expect(await screen.findByText("Stripe is getting ready")).toBeTruthy();
  cleanup();
  await open(at("acme"));
  expect(await screen.findByText("There is no integration called “acme”")).toBeTruthy();
  expect(screen.getByText("Neither the company nor the store has one.")).toBeTruthy();
  expect(screen.getByRole("link", { name: "See all integrations" }).getAttribute("href")).toBe(
    "#/company/integrations",
  );
  cleanup();
  await open(at("acme"), { shelf: engineAnswer({ error: "unavailable" }, 503) });
  expect(await screen.findByText(/the store's list can't be read right now/)).toBeTruthy();
});

// THE PEEK DATES THE DELIVERIES OF AN APP THAT SENDS ANY, by what the engine's row says of it.
// Mutation: date those of every app, and one without a webhook reads as one that fell silent.
test("a peek speaks of deliveries only where the app sends them", async () => {
  const at = (inbound_path: string | null) =>
    open(
      "#/atlas",
      { connected: [{ key: "stripe", module: "stripe", title: "Stripe", inbound_path }] },
      <IntegrationPeek kind="stripe" />,
    );
  await at("/webhooks/stripe");
  expect(await screen.findByText("Last delivery")).toBeTruthy();
  cleanup();
  await at(null);
  expect(await screen.findAllByText("Stripe")).not.toHaveLength(0);
  expect(screen.queryByText("Last delivery")).toBeNull();
});

// WHAT THE COMPANY HAS DECIDES, NOT THE STORE'S LIST: a product of an installed module was
// said not to be installed, and to come with the module that was there. Mutation: look the
// name up in the list alone, or among the installed modules' own names alone.
test("a product of an installed module leads to where it is connected", async () => {
  const at = "#/company/integrations/stripe_tax";
  const lead = () => screen.getByRole("link", { name: "Open Stripe" }).getAttribute("href");
  await open(at, { installed: [STRIPE], drawn: ["stripe"] });
  expect(await screen.findByText("Stripe Tax isn't connected")).toBeTruthy();
  expect(
    screen.getByText("It comes with Stripe, which is installed. Connect that first."),
  ).toBeTruthy();
  expect(lead()).toBe("#/company/integrations/stripe");
  cleanup();
  // BY ITS ADDRESS, and the store's list unread.
  await open(at, {
    installed: [{ ...STRIPE, source: "ghcr.io/example/stripe" }],
    drawn: ["stripe"],
    shelf: engineAnswer({ error: "unavailable" }, 503),
  });
  expect(await screen.findByText("Stripe Tax isn't connected")).toBeTruthy();
  cleanup();
  await open(at, { installed: [STRIPE] });
  expect(await screen.findByText("Stripe Tax is getting ready")).toBeTruthy();
  cleanup();
  await open(at, {
    installed: [{ ...STRIPE, connections: ["stripe"] }],
    connected: [{ key: "stripe", module: "stripe", title: "Stripe" }],
  });
  expect(
    await screen.findByText("It comes with Stripe, which is connected. Connect it there."),
  ).toBeTruthy();
  expect(lead()).toBe("#/company/integrations/stripe?tab=products");
});

// WHICH CONNECTION IS TO WHAT, NOT WHICH COMES FIRST: a connection under a name of its own was
// called none, and its module's first one, a product's perhaps, was led to. Mutation: go by the
// names that the module's connections have.
test("what is connected under another name leads to that connection", async () => {
  const at = (kind: string) => `#/company/integrations/${kind}`;
  const eu = { key: "stripe_eu", module: "stripe", title: "Stripe" };
  const us = { ...eu, key: "stripe_us" };
  const tax = { key: "a_tax", module: "stripe", product: "stripe_tax", title: "Stripe Tax" };
  const reach = async (kind: string, ...connected: (typeof eu | typeof tax)[]) => {
    cleanup();
    const connections = connected.map((c) => c.key).sort();
    await open(at(kind), { installed: [{ ...STRIPE, connections }], connected });
  };
  const leads = (name: string) => screen.getByRole("link", { name }).getAttribute("href");

  await reach("stripe", eu, tax);
  expect(await screen.findByText("Stripe is connected under another name")).toBeTruthy();
  expect(screen.getByText("It is here as stripe_eu.")).toBeTruthy();
  expect(leads("Open Stripe")).toBe(at("stripe_eu"));

  await reach("stripe", eu, us);
  expect(await screen.findByText("It is here as stripe_eu and stripe_us.")).toBeTruthy();
  expect(leads("See all integrations")).toBe("#/company/integrations");

  await reach("stripe_tax", eu, tax);
  expect(await screen.findByText("Stripe Tax is connected under another name")).toBeTruthy();
  expect(leads("Open Stripe Tax")).toBe(at("a_tax"));

  await reach("stripe_tax", eu);
  expect(await screen.findByText("Stripe Tax isn't connected")).toBeTruthy();
  expect(leads("Open Stripe")).toBe(at("stripe_eu?tab=products"));

  await reach("stripe_tax", eu, us);
  expect(await screen.findByText(/which is connected more than once/)).toBeTruthy();
  expect(leads("See all integrations")).toBe("#/company/integrations");
});

// THE PEEK KNOWS A MODULE'S CONNECTION, as the page does. Mutation: look among the
// engine's own integrations alone.
test("a peek at an integration shows a module's connection, or where to get one", async () => {
  const connected = [{ key: "stripe", module: "stripe", title: "Stripe" }];
  await open("#/atlas", { connected }, <IntegrationPeek kind="stripe" />);
  expect(await screen.findAllByText("Stripe")).not.toHaveLength(0);
  expect(screen.queryByText(/isn't installed/)).toBeNull();
  cleanup();
  await open("#/atlas", {}, <IntegrationPeek kind="stripe" />);
  expect(await screen.findByText("Stripe isn't installed")).toBeTruthy();
  cleanup();
  await open("#/atlas", { installed: [STRIPE] }, <IntegrationPeek kind="stripe" />);
  expect(await screen.findByText("Stripe isn't connected")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Stripe" }).getAttribute("href")).toBe(
    "#/company/integrations/stripe",
  );
});

// ANOTHER ADDRESS IS ANOTHER PACKAGE: what was found goes with the address it
// was found at. Mutation: keep the offer when the address changes and Continue
// agrees to a package nobody was shown.
test("a module from an address is looked up, shown, and said to be nobody's the store knows", async () => {
  const stranger = { ...STRIPE, name: "crm", title: "Example CRM", digest: digest("c") };
  const calls = await open(STORE, { offer: { ...FRESH, module: stranger, publisher: "" } });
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
  expect((await dialog()).textContent).toContain(
    "It isn't in the store, so Crewlet can't say who made it.",
  );
  expect(calls.filter((c) => c.path === "/modules/look").map((c) => c.body)).toEqual([
    { address: "ghcr.io/example/crm:2.1.0" },
    { address: "ghcr.io/example/other" },
  ]);
});

// THE ENGINE KNOWS EVERY LISTED VERSION, so its word is taken and the page asks
// nothing of its own list, which has the newest alone.
test("an older version of the store's is said to be its maker's", async () => {
  const older = { ...STRIPE, version: "2.0.0", digest: digest("d") };
  for (const [publisher, words] of [
    ["acme", "Version 2.0.0, made by acme."],
    [null, "This node can't read the store's list now, so Crewlet can't say who made it."],
  ] as const) {
    await open(STORE, { offer: { ...FRESH, module: older, publisher } });
    fireEvent.click(
      await screen.findByRole("button", { name: "Add one from an address or a file" }),
    );
    const add = await dialog();
    fireEvent.change(within(add).getByLabelText("Address"), {
      target: { value: "ghcr.io/acme/crewlet-stripe:2.0.0" },
    });
    fireEvent.click(within(add).getByRole("button", { name: "Look it up" }));
    await within(add).findByText("Stripe 2.0.0");
    fireEvent.click(within(add).getByRole("button", { name: "Continue" }));
    await screen.findByText("Install Stripe?");
    const asked = await dialog();
    expect(asked.textContent).toContain(words);
    expect(asked.textContent.includes("Add it only if you know.")).toBe(publisher === null);
    cleanup();
  }
});

// A QUESTION BELONGS TO THE PAGE THAT ASKED IT. Mutation: keep it when the address
// changes and it stands over the store.
test("going back from a module's page takes the question with it", async () => {
  await open(PAGE);
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  await dialog();
  act(() => {
    location.hash = STORE;
  });
  expect(await screen.findByRole("searchbox")).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
});

// Mutation: offer Install until the module's row is there, and it stands beside
// "Getting it".
test("a module on its way is not offered again, and is set up once it is there", async () => {
  let here = false;
  const row = { id: "node-1", roles: [], broker: "embedded", seats: 0 };
  const applied = { config_epoch: 5, config_revision_id: "r2", config_status: "ok" };
  await open(PAGE, {
    installed: () => (here ? [STRIPE] : []),
    fleet: () => ({ nodes: [here ? { ...row, ...applied } : row] }),
  });
  fireEvent.click(await screen.findByRole("button", { name: "Install" }));
  const install = within(await dialog()).getByRole("button", { name: "Install" });
  // The page asks the nodes again every four seconds.
  vi.useFakeTimers();
  fireEvent.click(install);
  await eventually(() =>
    expect(screen.getByRole("region", { name: "Installing on 1 node" }).textContent).toContain(
      "node-1 Getting it",
    ),
  );
  expect(screen.queryByRole("button", { name: "Install" })).toBeNull();
  here = true;
  await act(() => vi.advanceTimersByTimeAsync(4_000));
  await eventually(() => expect(screen.getByRole("link", { name: "Set up" })).toBeTruthy());
  expect(screen.getByRole("region", { name: "Installed on 1 node" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Install" })).toBeNull();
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
  expect(screen.getByRole("link", { name: "SSH" })).toBeTruthy();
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
