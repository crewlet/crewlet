/**
 * THE PAGE'S REGION KEEPS THE SCREEN THE CONTENT COLUMN'S CHILD, laid out:
 * every rule keyed on that (a screen taking the column's padding back, a
 * list and its detail reserving the detail's scrollbar gutter) still
 * matches, the integration page's agents grid takes its detail's whole
 * width, and the integration page with Ask Crewlet docked beside it draws at
 * every width without a render loop.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import type { ReactNode } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { LayerHost } from "@crewlethq/ui";
import { Shell } from "~/app/Shell.tsx";
import { Router, useRoute } from "~/app/router.tsx";
import { writeTab } from "~/app/assistant/tab.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { InertWebSocket } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { withDerived } from "~/test/org.ts";
import { installDesktop, removeDesktop } from "~/test/desktopApp.ts";
import { storefrontAnswer } from "~/routes/settings/integrations/access/fixtures.ts";
import { Integrations } from "~/routes/settings/integrations/Directory.tsx";
import "~/styles/integrations.css";

const ADMIN = { login: "ana", owner: "ana", handle: "ana", grants: ["admin"], acts: [] };
const SESSION = { person: "p-ana", login: "ana", kind: "person", grants: ["admin"] };
const CONNECTED = {
  key: "storefront",
  module: {
    name: "storefront",
    version: "1.0.0",
    title: "Acme Storefront",
    category: "other",
  },
  configured: true,
  enabled: true,
  satisfied: true,
  agents_waiting: [],
  requirements: [],
};
const INTEGRATIONS = {
  integrations: [
    {
      key: "storefront",
      module: "storefront",
      title: "Acme Storefront",
      configured: true,
      inbound: 0,
      reconcile: { phase: "ready" },
    },
  ],
  tools: [
    {
      key: "storefront",
      surfaces: ["storefront"],
      unused: false,
      state: "connected",
      label: "Connected",
      reason: "",
    },
  ],
  traffic_known: true,
  traffic_since: null,
};

let host: HTMLElement | null = null;
let root: Root | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if (path === "/auth/session") return Response.json(SESSION);
      if (path === "/modules") return Response.json({ modules: [] });
      if (path === "/setup/integrations") return Response.json({ tools: [CONNECTED] });
      if (path === "/setup/integrations/storefront/access")
        return Response.json(storefrontAnswer());
      return Response.json({});
    }),
  );
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  host = null;
  root = null;
  removeDesktop();
  sessionStorage.clear();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

/** The frame around `screen`, at `hash`, as an admin. */
async function mount(hash: string, screen: ReactNode) {
  location.hash = hash;
  const store = new Store();
  store.applyOrg(withDerived({ name: "Acme", roles: [] }));
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) => {
    if (what === "viewer") return Promise.resolve(ADMIN);
    if (what === "integrations") return Promise.resolve(structuredClone(INTEGRATIONS));
    return new Promise(() => {});
  };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <ClientContext.Provider value={{ store, socket }}>
        <ViewerProvider>
          <LayerHost>
            <Router>
              <Shell>{screen}</Shell>
            </Router>
          </LayerHost>
        </ViewerProvider>
      </ClientContext.Provider>,
    ),
  );
  await laidOut();
}

/** The integration page's agents grid, once it is drawn: without it a case looks at an empty page. */
const agentsGrid = () =>
  eventually(() => {
    const found = document.querySelector<HTMLElement>(".agent-access .crewlet-data-grid");
    expect(found).not.toBeNull();
    return found!;
  });

function RoutedIntegrations() {
  const { path } = useRoute();
  return <Integrations kind={path[2]} />;
}

// THE FLUSH SCREENS TAKE THE COLUMN'S PADDING BACK by a rule keyed on the
// screen being the column's child (`screens.css`). Mutation: wrap the screen
// in a region of the dashboard's own, and each keeps the column's padding.
test.each(["task-frame", "inbox-frame", "prof-frame", "artifact-page", "artifact-create"])(
  "the %s screen is the content column's child, flush with the sheet",
  async (frame) => {
    await page.viewport(1440, 900);
    await mount("#/", <div className={frame}>the screen</div>);
    const screen = document.querySelector(`.${frame}`)!;
    const column = screen.parentElement!;
    expect(column.classList.contains("crewlet-app-shell__content")).toBe(true);
    expect(getComputedStyle(column).paddingLeft).toBe("0px");
    // The page's region is the kit's, around the column.
    expect(column.closest(".crewlet-app-shell__page")).not.toBeNull();
  },
);

// THE INTEGRATION PAGE'S DETAIL RESERVES ITS SCROLLBAR GUTTER, the kit's
// ListDetail rule for a list and detail standing in a filled column, so a
// scrollbar coming and going never moves what the detail lays out. Mutation:
// put a box between the column and the ListDetail, and the gutter is gone.
test("the integration page's detail keeps its scrollbar gutter beside Ask Crewlet", async () => {
  await page.viewport(1600, 1000);
  writeTab({ open: true });
  installDesktop(["browser.begin", "layout.changed", "browser.changed"]);
  await mount("#/company/integrations/storefront", <RoutedIntegrations />);
  const detail = (await agentsGrid()).closest(".crewlet-list-detail__detail")!;
  expect(
    detail
      .closest(".crewlet-list-detail")!
      .parentElement!.classList.contains("crewlet-app-shell__content"),
  ).toBe(true);
  expect(getComputedStyle(detail).scrollbarGutter).toBe("stable");
  expect(getComputedStyle(detail).paddingRight).not.toBe("0px");
});

/** The width `box` lays its children out in: its client width less its padding. */
function contentWidth(box: HTMLElement): number {
  const style = getComputedStyle(box);
  return box.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
}

// THE INTEGRATION PAGE'S AGENTS GRID TAKES ITS DETAIL'S WIDTH, as the page
// narrows and widens again: every box between the detail pane and the grid
// stretches to the pane's content box, so the grid hides a column only where
// the pane itself is too narrow, and gives it back once the pane widens,
// never held narrow by a box around it. Mutation: give any of those boxes a
// width of its own, and the grid draws narrower than its detail.
test("the integration page's agents grid fills its detail as the page narrows and widens", async () => {
  await page.viewport(1440, 900);
  await mount("#/company/integrations/storefront", <RoutedIntegrations />);
  const grid = await agentsGrid();
  for (const width of [1440, 900, 1440]) {
    await page.viewport(width, 900);
    await laidOut();
    const detail = grid.closest<HTMLElement>(".crewlet-list-detail__detail")!;
    // THE PAGE ITSELF FILLS THE CONTENT COLUMN, whose child it is.
    const listDetail = detail.closest<HTMLElement>(".crewlet-list-detail")!;
    expect(listDetail.getBoundingClientRect().width, `${width}px`).toBeGreaterThanOrEqual(
      contentWidth(listDetail.parentElement!) - 0.5,
    );
    for (let box: HTMLElement | null = grid; box && box !== detail; box = box.parentElement) {
      expect(box.getBoundingClientRect().width, `${box.className} at ${width}px`).toBeCloseTo(
        contentWidth(detail),
        0,
      );
    }
  }
});

// THE INTEGRATION PAGE WITH ASK CREWLET DOCKED DRAWS AT EVERY WIDTH, inside
// the desktop app, the rail folded and not: no render loop (React's "Maximum
// update depth exceeded"). The precondition is held too: the panel stands
// beside the page as a column at every width swept. SWEPT IN HALVES, which
// share 2000 px so each width is reached from the one before it: the whole
// sweep, laid out at every width, outran a case's bound on a loaded machine.
test.each(
  [
    { browserOpen: false, height: 900 },
    { browserOpen: false, height: 1117 },
    { browserOpen: true, height: 900 },
    { browserOpen: true, height: 1117 },
  ].flatMap((shape) => [
    { ...shape, from: 1440, to: 2000 },
    { ...shape, from: 2000, to: 2560 },
  ]),
)(
  "the integration page beside Ask Crewlet's column never loops from $from to $to px ($height px tall, the app's browser open: $browserOpen)",
  async ({ browserOpen, height, from, to }) => {
    const errors: string[] = [];
    const real = console.error;
    console.error = (...args: unknown[]) => {
      errors.push(args.map((a) => (a instanceof Error ? a.message : String(a))).join(" "));
    };
    const caught = (event: ErrorEvent) => errors.push(String(event.message));
    window.addEventListener("error", caught);
    try {
      await page.viewport(1600, height);
      writeTab({ open: true });
      const desktop = installDesktop(["browser.begin", "layout.changed", "browser.changed"]);
      await mount("#/company/integrations/storefront", <RoutedIntegrations />);
      await agentsGrid();
      desktop.emit("layout.changed", { browserOpen, dashboardWidth: 1600, browserWidth: 0 });
      for (let width = from; width <= to; width += 16) {
        await page.viewport(width, height);
        await laidOut();
        expect(
          document.querySelector(".crewlet-app-shell__aside")?.getAttribute("data-shape"),
          `${width}px`,
        ).toBe("column");
      }
    } finally {
      console.error = real;
      window.removeEventListener("error", caught);
    }
    expect(errors.filter((e) => /Maximum update depth|Minified React error #185/.test(e))).toEqual(
      [],
    );
  },
);
