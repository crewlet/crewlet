/**
 * Settings' Home widgets count a node behind on config by the Nodes screen's
 * own rule (`configStanding`), never by its epoch alone.
 *
 * Both used to read `config_epoch < target_epoch`, so a node that refused the
 * fleet's revision — it reports the target's epoch beside `error` and runs the
 * one before — was missing from "Behind on config" and "Nodes behind" while
 * the Nodes screen listed it, and a node on another revision at the target's
 * epoch was missing everywhere.
 */

import { act, cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import type { ComponentType } from "react";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { FleetActivation, FleetNode, UnplaceableSeat } from "~/protocol/types.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { widgets } from "./home.widgets.tsx";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const ACTIVE = "01JACTIVE00000000000000000A";
const PREVIOUS = "01JPREVIOUS000000000000000P";
const activation: FleetActivation = {
  epoch: 3,
  revision_id: ACTIVE,
  at: "2026-10-26T08:00:00Z",
  summary: "",
};

const node = (id: string, over: Partial<FleetNode> = {}): FleetNode => ({
  id,
  roles: [],
  broker: "member",
  seats: 0,
  config_epoch: 3,
  config_status: "ok",
  config_revision_id: ACTIVE,
  config_serving_revision_id: ACTIVE,
  ...over,
});

/** Runs the activated revision at the activated epoch. */
const current = node("current-0");
/** Refused the activated revision at its epoch, and runs the one before. */
const refused = node("refused-0", {
  config_status: "error",
  config_error: "env var CREWLET_X is not set",
  config_serving_revision_id: PREVIOUS,
});
/** Reports the activated epoch on another revision: a rebuilt coordination store. */
const other = node("other-0", {
  config_revision_id: PREVIOUS,
  config_serving_revision_id: PREVIOUS,
});

const fleet = (
  nodes: FleetNode[],
  active: FleetActivation | null = activation,
  unplaceable: UnplaceableSeat[] = [],
) => ({
  nodes,
  seats: [],
  duties: [],
  unplaceable,
  unmanned_roles: [],
  away: [],
  removals: [],
  joins: [],
  growth: null,
  this_node: nodes[0]?.id ?? "",
  target_epoch: active?.epoch ?? 0,
  activation: active,
});

const revision = {
  revision_id: ACTIVE,
  created_at: "2026-10-26T07:59:00Z",
  activated_at: "2026-10-26T08:00:00Z",
  created_by: "jane",
  summary: "",
  is_active: true,
};

function widget(key: string): ComponentType {
  const def = widgets.find((d) => d.key === key);
  expect(def, key).toBeDefined();
  return def!.Component as ComponentType;
}

function mount(key: string, answer: ReturnType<typeof fleet>) {
  return mountAnswering(key, { fleet: answer, config_audit: [revision] });
}

/** A widget with the questions it asks answered from `answers`, and every other one left waiting. */
function mountAnswering(key: string, answers: Record<string, unknown>) {
  const Widget = widget(key);
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
    what in answers ? Promise.resolve(answers[what]) : new Promise(() => {});
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <SessionReading>
        <ViewerProvider>
          <Router>
            <Widget />
          </Router>
        </ViewerProvider>
      </SessionReading>
    </ClientContext.Provider>,
  );
}

/** The figure on the stat card labelled `label`, once it is drawn. */
async function figure(container: HTMLElement, label: string) {
  await screen.findAllByText(label); // A tag of a row may say it too.
  const card = [...container.querySelectorAll<HTMLElement>(".crewlet-statcard")].find((c) =>
    c.textContent?.includes(label),
  );
  expect(card, `the ${label} card is drawn`).toBeDefined();
  return card!.querySelector(".crewlet-statcard__number")?.textContent;
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
});

afterEach(() => {
  cleanup();
  location.hash = "#/";
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("the Nodes widget", () => {
  test("counts a refusal and another revision, and tags each by why", async () => {
    const view = mount("settings.nodes", fleet([current, refused, other]));
    expect(await figure(view.container, "Behind on config")).toBe("2");
    const item = (id: string) =>
      screen.getByText(id).closest<HTMLElement>(".crewlet-list-item, li, a")!;
    // A REFUSAL IS THE ONE TO ACT ON, so it is the danger tone.
    const refusal = within(item("refused-0")).getByText("Refused");
    expect(refusal.closest(".crewlet-tag")!.className).toContain("crewlet-tag--danger");
    const elsewhere = within(item("other-0")).getByText("Elsewhere");
    expect(elsewhere.closest(".crewlet-tag")!.className).toContain("crewlet-tag--warning");
    expect(screen.queryByText("current-0")).toBeNull();
  });

  // Mutation: name every agent that runs nowhere.
  test("names an agent that no node can run, not one that waits for a node to take agents again", async () => {
    const view = mount(
      "settings.nodes",
      fleet([current], activation, [
        { handle: "stranded", placement: { node: "gone-1" } },
        { handle: "waits", placement: {}, closed: ["current-0"] },
      ]),
    );
    expect(await figure(view.container, "Unplaceable")).toBe("1");
    expect(screen.getByText("stranded")).toBeDefined();
    expect(screen.queryByText("waits")).toBeNull();
  });

  test("an answer with no activation counts no node behind", async () => {
    const view = mount("settings.nodes", fleet([refused, other], null));
    expect(await figure(view.container, "Behind on config")).toBe("0");
    expect(screen.getByText("no target yet")).toBeDefined();
  });
});

describe("the Configuration widget", () => {
  test("counts a refusal and another revision among the nodes behind", async () => {
    const view = mount("settings.config", fleet([current, refused, other]));
    await screen.findByText("of 3 nodes");
    expect(await figure(view.container, "Nodes behind")).toBe("2");
  });

  test("a fleet where every node runs the activated revision has none behind", async () => {
    const view = mount("settings.config", fleet([current, node("current-1")]));
    await screen.findByText("of 2 nodes");
    expect(await figure(view.container, "Nodes behind")).toBe("0");
  });
});

describe("the Models widget", () => {
  const model = (key: string, health: string, used: boolean) => ({
    key,
    harness: "claude-code",
    model: "sonnet",
    health,
    sign_in: { route: "api-key", resolves: true },
    sitting_out: null,
    last_success: null,
    waiting: null,
    used_by: used ? [{ seat: "pm", job: "executor", position: 0 }] : [],
  });

  // WHAT NEEDS THE READER LEADS: a model that cannot answer, then one nothing
  // runs on, then the rest. Mutation: drop the sort and "fine" leads.
  test("leads with a model that cannot answer, then one nothing runs on", async () => {
    mountAnswering("settings.models", {
      llm_entries: {
        reading: "member",
        node: "n0",
        nodes: [],
        alarms: null,
        executor_harnesses: ["claude-code", "opencode"],
        entries: [
          model("fine", "ready", true),
          model("idle", "ready", false),
          model("spent", "sitting_out", true),
        ],
      },
    });
    await screen.findByText(/^spent:/);
    const rows = [...document.querySelectorAll(".crewlet-list-item, li")]
      .map((li) => li.textContent ?? "")
      .filter((t) => /^(fine|idle|spent):/.test(t));
    expect(rows.map((t) => t.split(":")[0])).toEqual(["spent", "idle", "fine"]);
    expect(rows[0]).toMatch(/Sitting out/);
    expect(rows[1]).toMatch(/Unused/);
    expect(rows[2]).toMatch(/Ready/);
    expect(screen.queryByText(/each ready and in use/)).toBeNull();
  });

  test("says so when every model is ready and in use", async () => {
    mountAnswering("settings.models", {
      llm_entries: {
        reading: "member",
        node: "n0",
        nodes: [],
        alarms: null,
        executor_harnesses: ["claude-code", "opencode"],
        entries: [model("fine", "ready", true)],
      },
    });
    expect(await screen.findByText("1 model, each ready and in use.")).toBeTruthy();
  });

  // THE PAGE BY THE NAME ITS ROW HAS, or a reader looks for one that is not there.
  test("with no model, sends the reader to the page that adds one", async () => {
    mountAnswering("settings.models", {
      llm_entries: {
        reading: "member",
        node: "n0",
        nodes: [],
        alarms: null,
        executor_harnesses: ["claude-code", "opencode"],
        entries: [],
      },
    });
    expect(await screen.findByText("Add one under Settings › Models & Fleets.")).toBeTruthy();
  });
});

describe("the Secrets widget", () => {
  const row = (name: string) => ({
    name,
    key_id: "k1",
    updated_at: "2026-10-26T08:00:00Z",
    updated_by: "ops",
    source: "api",
    write_only: false,
  });

  /** The secret store holding two names or `secrets`, and the reference index answering `index()`. */
  function stubSecrets(
    index: () => Response,
    secrets: object[] = [row("USED"), row("SPARE")],
  ): () => number {
    const asked: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = new URL(String(input), "http://engine.test").pathname;
        asked.push(path);
        if (path === "/secrets") {
          return Promise.resolve(engineJson({ secrets }, 200));
        }
        if (path === "/config/references") return Promise.resolve(index());
        return new Promise<Response>(() => {});
      }),
    );
    return () => asked.filter((path) => path === "/config/references").length;
  }

  /** The "Not used" card's figure, and the names it lists. */
  const unused = (container: HTMLElement) => ({
    figure: [...container.querySelectorAll<HTMLElement>(".crewlet-statcard")]
      .find((card) => card.textContent?.includes("Not used"))
      ?.querySelector(".crewlet-statcard__number")?.textContent,
    names: [...container.querySelectorAll(".home-admin-list .crewlet-list__content")].map(
      (item) => item.textContent,
    ),
  });

  // A DEPLOYMENT WITH NO DOCUMENT YET has nothing reading any secret, as the
  // Secrets screen says: the engine's `no_active_revision` 404 is an answer,
  // never an index nobody could read. Mutation: read every refusal of the
  // index as unknown, and the card says it could not check.
  test("counts every secret unused where no company is configured yet", async () => {
    stubSecrets(() => engineJson({ error: "no_active_revision" }, 404));
    const view = mountAnswering("settings.secrets", {});
    await screen.findByText("sealed in the fleet");
    expect(unused(view.container)).toEqual({ figure: "2", names: ["USED", "SPARE"] });
  });

  // A KEY AN UNFINISHED SETUP WAITS FOR is in no field yet and is no spare. Mutation: count it.
  test("counts no key that an unfinished setup waits for", async () => {
    stubSecrets(
      () => engineJson({ references: [] }, 200),
      [row("SPARE"), { ...row("MODULE_AWS__AUTHORITY"), made_for: { name: "AWS" } }],
    );
    const view = mountAnswering("settings.secrets", {});
    await screen.findByText("sealed in the fleet");
    expect(unused(view.container)).toEqual({ figure: "1", names: ["SPARE"] });
  });

  // A WAIT THE ENGINE NAMED on the index is waited out with the pair, and
  // "Not used" is counted once it answers, never said as unchecked meanwhile.
  // Mutation: catch that refusal as the index's answer and the card says it
  // could not check, and nothing asks again until the minute's poll.
  test("reads the reference index again after the wait the engine named", async () => {
    vi.useFakeTimers();
    let refuse = true;
    const asked = stubSecrets(() => {
      if (!refuse) return engineJson({ references: [{ path: "a.token", name: "USED" }] }, 200);
      refuse = false;
      return engineJson({ error: "unavailable", detail: "catching up" }, 503, {
        "Retry-After": "2",
      });
    });
    const view = mountAnswering("settings.secrets", {});
    await afterMicrotasks();
    expect(asked()).toBe(1);
    expect(screen.queryByText("could not check")).toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(2_000 - 1));
    expect(asked()).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(1));
    await afterMicrotasks();
    expect(asked()).toBe(2);
    expect(unused(view.container)).toEqual({ figure: "1", names: ["SPARE"] });
  });
});
