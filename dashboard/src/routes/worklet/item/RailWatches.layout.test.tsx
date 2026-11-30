/**
 * THE RAIL'S WATCHES FIT IT: a running watch with its words, cadence, end,
 * last reading and Stop, and the latest ended one, scroll nothing sideways in
 * the rail's column or on a phone, in either theme.
 */
import "~/test/layout.tsx";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { InertWebSocket, LayoutClient, actsApplied, sidewaysScrollers } from "~/test/layout.tsx";
import type { WorkItemDetail, WorkWatch } from "~/protocol/index.ts";
import { ItemRail } from "./Rail.tsx";

const NOW = Date.parse("2026-11-30T09:00:00Z");

const VIEWER = {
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
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Release Engineer", handle: "release", kind: "agent" },
  ],
  units: [],
};

const watch = (over: Partial<WorkWatch>): WorkWatch => ({
  id: "w-1",
  task: "t-1",
  seat: "release",
  check: { kind: "vendor_probe", integration: "github", probe: "workflow_run" },
  every_seconds: 300,
  until: "2026-12-02T09:00:00Z",
  wake_on: "change",
  said: "watching github workflow run of acme/web-storefront-production-release deploy-production.yml",
  first: null,
  last: { outcome: "failed", said: "", observed: "in_progress", at: "2026-11-30T08:55:00Z" },
  ended: null,
  end: "",
  ended_by: "",
  created_by: "release",
  created_at: "2026-11-30T08:00:00Z",
  ...over,
});

const WATCHES: WorkWatch[] = [
  watch({}),
  watch({
    id: "w-2",
    said: "watching https://status.acme.example/",
    check: { kind: "public_url" },
    ended: "2026-11-30T07:00:00Z",
    end: "woke",
    last: { outcome: "passed", said: "", observed: "200", at: "2026-11-30T07:00:00Z" },
  }),
];

const DETAIL: WorkItemDetail = {
  flow: null,
  flow_live: false,
  task: {
    id: "t-1",
    key: "ENG-42",
    project: "ENG",
    title: "Set EXPERIMENT_FLAG for the storefront's deploy",
    status: "in_progress",
    assignee: "release",
    version: 7,
  },
  reassignment_budget: 8,
  entries_withheld: 0,
  complete: true,
  watches: WATCHES,
};

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  vi.stubGlobal("fetch", actsApplied());
  vi.spyOn(Date, "now").mockReturnValue(NOW);
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  document.documentElement.removeAttribute("data-theme");
});

async function mountRail(width: number, theme: "light" | "dark"): Promise<HTMLElement> {
  document.documentElement.setAttribute("data-theme", theme);
  host = document.createElement("div");
  host.style.width = `${width}px`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ viewer: VIEWER }} org={ORG}>
        <ItemRail detail={DETAIL} chrome={{}} project={null} now={NOW} />
      </LayoutClient>,
    ),
  );
  await document.fonts.ready;
  for (let i = 0; i < 6; i++) await new Promise((r) => requestAnimationFrame(r));
  return host;
}

for (const theme of ["light", "dark"] as const) {
  for (const [where, width] of [
    ["the rail's column", 320],
    ["a phone", 358],
  ] as const) {
    test(`the watches fit ${where} without scrolling sideways (${theme})`, async () => {
      const at = await mountRail(width, theme);
      const section = at.querySelector<HTMLElement>('[aria-label="Watches"], [aria-labelledby]');
      const region = Array.from(at.querySelectorAll<HTMLElement>("section, [role=region]")).find(
        (el) => (el.getAttribute("aria-label") ?? el.textContent ?? "").includes("Watches"),
      );
      expect(section ?? region, "the Watches section").toBeTruthy();
      expect(sidewaysScrollers(at)).toEqual([]);
      const edge = at.getBoundingClientRect().right;
      for (const el of at.querySelectorAll<HTMLElement>("button, [class*=tag]")) {
        expect(el.getBoundingClientRect().right, el.textContent ?? "").toBeLessThanOrEqual(
          edge + 0.5,
        );
      }
    });
  }
}
