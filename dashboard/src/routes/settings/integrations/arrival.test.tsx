/**
 * A link to one agent's sheet on an integration's Agents tab, followed the
 * way Ask Crewlet follows one: through the frame's navigation (`Shell`, the
 * real router), onto a page that is ALREADY OPEN, which is where a plan's
 * "Open ..." button lands the person who is working the plan beside it.
 *
 * The address names what is on screen: a sheet a link opened takes `do=` off
 * the address when it closes, so the same link pressed again opens it again;
 * a link that arrives while the row cannot open the sheet yet waits for it;
 * one the row will not open is said and taken off; and an agent no row holds
 * is said rather than dropped.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { LayerHost } from "@crewlethq/ui";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { Shell } from "~/app/Shell.tsx";
import { emit as emitAssistant } from "~/app/assistant/bus.ts";
import { Router, useRoute } from "~/app/router.tsx";
import type { IntegrationsAnswer } from "~/contract/integrations.ts";
import type { AccessAnswer } from "~/contract/access.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store, sessionRestored } from "~/protocol/index.ts";
import type { SetupToolState } from "~/protocol/types.ts";
import { installWindow } from "~/testing.tsx";
import { withDerived } from "~/test/org.ts";
import { SYNC_POLL_MS } from "~/lib/seatAccess/api.ts";
import { metaAdsIdentityAnswer } from "./access/fixtures.ts";
import { Integrations } from "./Directory.tsx";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const ADMIN = { login: "ana", owner: "ana", handle: "ana", grants: ["admin"], acts: [] };
const SESSION = { person: "p-ana", login: "ana", kind: "person", grants: ["admin"] };
const PATH = ["company", "integrations", "meta_ads"];
const AGENTS = "#/company/integrations/meta_ads?tab=agents";

/** Meta Ads Manager connected, as the setup listing sends it. */
const CONNECTED = {
  key: "meta_ads",
  configured: true,
  enabled: true,
  satisfied: true,
  form_complete: true,
  agents_waiting: [],
  requirements: [
    {
      field: "business_id",
      label: "Business portfolio ID",
      kind: "id",
      connect: true,
      present: true,
      required: true,
      value: "5550001",
      config_path: "integrations.meta_ads.business_id",
    },
  ],
} as unknown as SetupToolState;

const INTEGRATIONS = {
  integrations: [{ key: "meta_ads", configured: true, inbound: 0, reconcile: { phase: "ready" } }],
  tools: [
    {
      key: "meta_ads",
      surfaces: ["meta_ads"],
      state: "connected",
      label: "Connected",
      reason: "",
    },
  ],
  traffic_known: true,
  traffic_since: null,
} as unknown as IntegrationsAnswer;

function RoutedIntegrations() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} />;
}

/** The access route's answer for Meta Ads Manager, read on every read. */
let access: () => AccessAnswer = () => metaAdsIdentityAnswer("refused");

/** The identity route of Growth's Meta Ads Manager lane. */
const GROWTH_IDENTITY = "/setup/integrations/meta_ads/access/seats/growth/meta_ads/identity";

/** Every body the identity route was sent, in order. */
let identities: unknown[] = [];

/** The integration's page in the frame, at `hash`. */
function mount(hash: string) {
  location.hash = hash;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if (path === "/auth/session") {
        // THE TAB'S READER, the same across a reload, so the tab is never handed over.
        return new Response(JSON.stringify(SESSION), { status: 200 });
      }
      if (path === "/setup/integrations") {
        return new Response(JSON.stringify({ tools: [CONNECTED] }), { status: 200 });
      }
      if (path === "/setup/integrations/meta_ads/access") {
        return new Response(JSON.stringify(access()), { status: 200 });
      }
      if (path === GROWTH_IDENTITY && init?.method === "POST") {
        identities.push(JSON.parse(String(init.body)));
        const verdict = { outcome: "works", summary: "Key TESTKEY001 works." };
        const ready = { ...metaAdsIdentityAnswer("ready"), revision: "rev-8" };
        return new Response(JSON.stringify({ verdict, access: ready }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    }),
  );
  const store = new Store();
  store.applyOrg(withDerived({ name: "Acme", roles: [] }));
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) => {
    if (what === "viewer") return Promise.resolve(ADMIN);
    if (what === "integrations") return Promise.resolve(structuredClone(INTEGRATIONS));
    return new Promise(() => {});
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <Shell>
            <RoutedIntegrations />
          </Shell>
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
    { wrapper: LayerHost },
  );
}

/** Ask Crewlet opens `query` on the page, as a plan step's button does. */
const openHere = (query: Record<string, string>) =>
  act(async () => emitAssistant("assistant.navigation.open", { path: PATH, query, mode: "here" }));

const IDENTITY = { tab: "agents", seat: "growth", do: "identity" };

const details = () => screen.findByRole("button", { name: /Growth's Meta Ads Manager details/ });

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  access = () => metaAdsIdentityAnswer("refused");
  identities = [];
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  sessionRestored();
  location.hash = "#/";
});

// THE SAME LINK OPENS ITS SHEET EVERY TIME it is pressed on the open page,
// at a desktop's width and a phone's. The sheet's close takes `do=` off the
// address, so the press after it is a move. Mutation: leave `do=` on the
// address once the sheet closes, and the second press opens nothing.
test.each([1440, 390])(
  "a link pressed again after its sheet closed opens the sheet again (%ipx)",
  async (width) => {
    installWindow(width);
    mount(AGENTS);
    await details();
    await openHere(IDENTITY);
    const sheet = await screen.findByRole("dialog");
    expect(location.hash).toContain("do=identity");
    fireEvent.keyDown(sheet, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(location.hash).not.toContain("do="));
    expect(location.hash).toContain("seat=growth");
    await openHere(IDENTITY);
    expect(await screen.findByRole("dialog")).toBeTruthy();
  },
);

// A LINK THAT ARRIVES DURING A SYNC WAITS FOR IT, and opens its sheet once
// the row can: when the read that finds the sync over lands. While a sync
// runs, that read is the access's poll (SYNC_POLL_MS), so the case moves a
// faked clock by one poll; a window's focus re-reads nothing (`useRest`
// wakes on `visibilitychange`). Mutation: take the arrival once and drop
// what the row could not open then, and the sheet never opens.
test("a link that arrives while a sync runs opens its sheet once the sync ends", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  let syncing = true;
  access = () => ({ ...metaAdsIdentityAnswer("refused"), syncing });
  mount(AGENTS);
  await details();
  await openHere(IDENTITY);
  await act(async () => {});
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(location.hash).toContain("do=identity");
  syncing = false;
  await act(() => vi.advanceTimersByTimeAsync(SYNC_POLL_MS));
  expect(await screen.findByRole("dialog")).toBeTruthy();
});

// A SHEET THE ROW WILL NOT OPEN IS SAID, and taken off the address, so a
// later link asking for it is heard. Mutation: wait for it for ever, or drop
// it silently, and this fails.
test("a link to a sheet the row does not offer says why and leaves the address", async () => {
  // AN IDENTITY THE ROW OFFERS NOTHING FOR: no set up, no replace.
  access = () => {
    const answer = metaAdsIdentityAnswer("ready");
    const identity = answer.seats[0]!.lanes.meta_ads!.identity!;
    identity.set_up = false;
    identity.replace = false;
    return answer;
  };
  mount(AGENTS);
  await details();
  await openHere(IDENTITY);
  expect(await screen.findByText(/Growth's identity could not be opened\./)).toBeTruthy();
  await waitFor(() => expect(location.hash).not.toContain("do="));
  expect(screen.queryByRole("dialog")).toBeNull();
});

// AN AGENT NO ROW HOLDS IS SAID, never dropped in silence, and the address
// stops naming it. Mutation: land on the tab as it is, and this fails.
test("a link naming an agent no row holds says so and leaves the address", async () => {
  mount(AGENTS);
  await details();
  await openHere({ tab: "agents", seat: "site-reliability", do: "identity" });
  const said = await screen.findByText(/no agent "site-reliability", so the link opened nothing/);
  expect(said).toBeTruthy();
  await waitFor(() => expect(location.hash).not.toContain("seat="));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(within(document.body).queryByRole("button", { name: /^Hide / })).toBeNull();
});
