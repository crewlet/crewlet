/**
 * The rail's watches: what each check the engine runs for a task CLAIMS, and
 * the Stop a person presses on a running one.
 *
 * A watch is drawn in the engine's own words, with its cadence, its end and its
 * last result as the outcome and the typed value read. The result's sentence
 * and the next run are not drawn (the next run is not on the wire). Of the
 * ended watches only the latest is drawn, saying how it ended.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { ReactNode } from "react";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { ItemRail, watchCadence } from "./Rail.tsx";
import { Router } from "~/app/router.tsx";
import { FrameReadings } from "~/app/Shell.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { reloadForTest } from "~/lib/prefs.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { WorkItemDetail, WorkWatch } from "~/protocol/index.ts";
import { healthFrame } from "~/test/health.ts";
import { withDerived } from "~/test/org.ts";
import { settled } from "~/test/settle.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const NOW = Date.parse("2026-11-30T09:00:00Z");

/** A person every change on the task is made for, the watch's Stop among them. */
const JANE = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: ["update_work_item", "watch_work_item"],
};

const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [{ name: "Jane Founder", handle: "jane", kind: "human" }],
  units: [],
};

const SAID = "watching github workflow run of acme/web deploy.yml";

const watch = (over: Partial<WorkWatch> = {}): WorkWatch => ({
  id: "w-1",
  task: "t-1",
  seat: "swe",
  check: { kind: "vendor_probe", integration: "github", probe: "workflow_run" },
  every_seconds: 300,
  until: "2026-12-02T09:00:00Z",
  wake_on: "change",
  said: SAID,
  first: null,
  last: {
    outcome: "passed",
    said: "The latest run of deploy.yml on main succeeded.",
    observed: "success",
    at: "2026-11-30T08:55:00Z",
  },
  ended: null,
  end: "",
  ended_by: "",
  created_by: "swe",
  created_at: "2026-11-30T08:00:00Z",
  ...over,
});

const detail = (watches: WorkWatch[]): WorkItemDetail => ({
  flow: null,
  flow_live: false,
  task: {
    id: "t-1",
    key: "ENG-42",
    project: "ENG",
    title: "Ship the release",
    status: "in_progress",
    assignee: "swe",
    version: 7,
  },
  reassignment_budget: 8,
  entries_withheld: 0,
  complete: true,
  watches,
});

let asked: string[];
let posted: { tool: string; args: Record<string, unknown> }[];

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  vi.spyOn(Date, "now").mockReturnValue(NOW);
  asked = [];
  posted = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
      const body = JSON.parse(init.body as string) as { args: Record<string, unknown> };
      posted.push({ tool, args: body.args });
      return new Response(
        JSON.stringify({
          tool,
          outcome: "applied",
          position: "CREWLET_TRACKER_LOG@1:99",
          receipt: {},
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  localStorage.clear();
  reloadForTest();
  location.hash = "#/";
});

function mount(children: ReactNode) {
  const store = new Store();
  store.applyHealth(healthFrame({ nodes: 1 }));
  store.applyOrg(withDerived(ORG) as never);
  store.applySeats([] as never);
  const socket = new LiveSocket(store);
  socket.query = ((what: string) => {
    asked.push(what);
    return Promise.resolve(what === "viewer" ? JANE : {});
  }) as typeof socket.query;
  return render(
    <ToastProvider>
      <LayerHost>
        <ClientContext.Provider value={{ store, socket }}>
          <FrameReadings>
            <Router>{children}</Router>
          </FrameReadings>
        </ClientContext.Provider>
      </LayerHost>
    </ToastProvider>,
  );
}

async function settle() {
  await settled(
    () => asked.length,
    () => posted.length,
  );
}

const watchesSection = () => screen.getByRole("region", { name: "Watches" });

test("a running watch reads in the engine's words with its cadence, end and last reading, and Stop ends it", async () => {
  mount(<ItemRail detail={detail([watch()])} chrome={{}} project={null} now={NOW} />);
  await settle();
  const section = within(watchesSection());
  expect(section.getByText("Watching github workflow run of acme/web deploy.yml")).toBeTruthy();
  expect(section.getByText("every 5 min · until Dec 02")).toBeTruthy();
  expect(section.getByText("Passed")).toBeTruthy();
  expect(section.getByText("success")).toBeTruthy();
  // THE RESULT'S SENTENCE IS NOT DRAWN: the outcome and the value read are.
  expect(section.queryByText(/succeeded/)).toBeNull();

  const stop = section.getByRole("button", { name: `Stop ${SAID}` });
  expect(stop.getAttribute("aria-disabled")).not.toBe("true");
  fireEvent.click(stop);
  await settle();
  expect(posted).toEqual([{ tool: "watch_work_item", args: { item: "ENG-42", stop: "w-1" } }]);
});

test("of the ended watches only the latest is drawn, saying how it ended, with no Stop", async () => {
  const woke = watch({
    id: "w-2",
    ended: "2026-11-30T08:56:00Z",
    end: "woke",
    last: { outcome: "failed", said: "The latest run failed.", at: "2026-11-30T08:56:00Z" },
  });
  const older = watch({
    id: "w-3",
    ended: "2026-11-29T08:00:00Z",
    end: "expired",
    said: "watching an older check",
  });
  mount(<ItemRail detail={detail([woke, older])} chrome={{}} project={null} now={NOW} />);
  await settle();
  const section = within(watchesSection());
  expect(section.getByText("Woke the item")).toBeTruthy();
  expect(section.getByText("Failed")).toBeTruthy();
  expect(section.queryByText("Expired")).toBeNull();
  expect(section.queryByText("Watching an older check")).toBeNull();
  expect(section.queryByRole("button", { name: /^Stop/ })).toBeNull();
});

test("a task nothing watches draws no watches section", async () => {
  mount(<ItemRail detail={detail([])} chrome={{}} project={null} now={NOW} />);
  await settle();
  expect(screen.queryByRole("region", { name: "Watches" })).toBeNull();
});

test("a cadence reads in minutes, or hours where it is whole hours", () => {
  expect(watchCadence(300)).toBe("every 5 min");
  expect(watchCadence(7200)).toBe("every 2 h");
});
