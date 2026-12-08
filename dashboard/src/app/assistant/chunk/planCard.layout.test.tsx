/**
 * A plan card's focus, in a real browser. Focus a press landed on the content
 * of the step under way stays in the card once that step is read done: the
 * done step keeps its content in place, its words drawn under its title, and
 * Chromium lets go of it inside the commit that takes its focus stop away,
 * where React dispatches no event. jsdom moves no focus there at all.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import type { AssistantCardEvent, AssistantPlanCard } from "~/contract/assistant.ts";
import { eventually } from "~/test/settle.ts";

const { call } = vi.hoisted(() => ({ call: vi.fn() }));
vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
}));

const { Announcer } = await import("@crewlethq/ui");
const { Router } = await import("~/app/router.tsx");
const { CardBlock, threadPlansOf } = await import("./blocks.tsx");
const { AssistantControlContext } = await import("../control.ts");
const { resetRunnerForTest } = await import("./planRunner.ts");
const { resetLeaseForTest } = await import("./planLease.ts");

const CHECK = "POST /assistant/cards/{id}/plan/check";
const READ = "GET /assistant/cards/{id}/plan";
const users = "https://play.google.com/console/developers/users-and-permissions";

const TITLES: Record<string, string> = {
  a: "Invite the company reader",
  b: "Invite the release reader",
  c: "Invite the finance reader",
};

/**
 * What a done step still draws: its browser run's line (a step its run did,
 * which its watch checks on its own), or its check's words (a step the
 * person did, which nothing watches).
 */
type Shows = "run line" | "check's words";

/** A walked-through plan of outside steps `ids`, the ones in `done` done. */
function card(ids: readonly string[], done: ReadonlySet<string>, shows: Shows): AssistantPlanCard {
  return {
    plan_id: "0193a5c0-0000-7000-8000-00000000a001",
    source: "setup",
    setup: "integration",
    kind: "google_play",
    title: "Set up Google Play",
    from: "From Google Play's own setup",
    revision: 1,
    stopped: false,
    mode: "guide",
    steps: ids.map((id) => ({
      id,
      title: TITLES[id]!,
      where: "Play Console",
      kind: "outside",
      state: done.has(id) ? "done" : "checking",
      reopenable: false,
      watch: "check",
      outside: {
        integration: "google_play",
        place: "users",
        root: "home",
        path: "developers/users-and-permissions",
        declared: true,
        label: ["Play Console", "Users and permissions"],
        url: users,
        host: "play.google.com",
      },
      browser: { sites: ["play.google.com"], url: users },
      ...(shows === "run line"
        ? {
            run: {
              turn_id: `run-${id}`,
              outcome: "done" as const,
              said: `Invited ${TITLES[id]}.`,
              at: "2026-12-01T09:00:00Z",
              attempt: 1,
            },
          }
        : done.has(id)
          ? { check: { outcome: "done" as const, said: `Found ${TITLES[id]}.`, at: "" } }
          : {}),
    })),
  } as AssistantPlanCard;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  flushSync(() => root.unmount());
  host.remove();
  call.mockReset();
  resetRunnerForTest();
  resetLeaseForTest();
  sessionStorage.clear();
});

function draw(plan: AssistantPlanCard) {
  const own: AssistantCardEvent = {
    card_id: "plan-1",
    message_id: "m",
    card: { type: "plan", plan },
  };
  flushSync(() =>
    root.render(
      <AssistantControlContext.Provider
        value={{
          open: true,
          unavailable: null,
          toggle: () => {},
          ask: () => {},
          askAbout: () => {},
        }}
      >
        <Router>
          <Announcer label="Announcements" />
          <CardBlock
            event={own}
            local={undefined}
            on={
              {
                approve: vi.fn(),
                decline: vi.fn(),
                prepareAgain: vi.fn(),
                openHere: vi.fn(),
                ask: vi.fn(),
                askForPlan: vi.fn(async () => null),
                undo: vi.fn(),
              } as never
            }
            opened={false}
            plans={threadPlansOf([own], [])}
          />
        </Router>
      </AssistantControlContext.Provider>,
    ),
  );
}

const item = (id: string) =>
  [...host.querySelectorAll("li")].find((li) => li.textContent?.includes(TITLES[id]!))!;
const taskOf = (id: string) => item(id).querySelector<HTMLElement>("[data-step-task]");

// FOCUS NEVER FALLS TO THE PAGE FROM A STEP READ DONE: step a's press lands
// focus on step b's content, and b, read done by its own check or by a read
// as the person comes back to the tab, keeps that content to draw its run's
// line or its check's words, now no focus stop; focus goes on to the step
// after it, else to the plan's title. Mutation: count focus lost only where
// what held it left the document, or forget it at the browser's blur, and
// focus falls to the page.
test.each([
  { shows: "run line", by: "its own check", after: false },
  { shows: "run line", by: "its own check", after: true },
  { shows: "run line", by: "a read", after: false },
  { shows: "run line", by: "a read", after: true },
  { shows: "check's words", by: "a read", after: false },
  { shows: "check's words", by: "a read", after: true },
] as const)(
  "focus on a step read done by $by, showing its $shows, goes on (a step after it: $after)",
  async ({ shows, by, after }) => {
    const ids = after ? ["a", "b", "c"] : ["a", "b"];
    const done = new Set<string>();
    let pressed = false;
    let readDone = false;
    let release: (() => void) | null = null;
    call.mockImplementation(async (route: string, body: { step?: string } | null) => {
      // THE PERSON'S CHECK reads step a done; step b's own is held, then read done.
      if (route === CHECK && body?.step === "a" && pressed) done.add("a");
      if (route === CHECK && body?.step === "b" && by === "its own check") {
        await new Promise<void>((resolve) => (release = resolve));
        done.add("b");
      }
      if (route === READ && readDone) done.add("b");
      return card(ids, done, shows);
    });
    const checksOf = (id: string) =>
      call.mock.calls.filter(([route, body]) => route === CHECK && body?.step === id).length;
    draw(card(ids, done, shows));
    // A STEP ITS RUN DID IS CHECKED ON ITS OWN AT ONCE: its press waits for that check's answer.
    const press = await eventually(() => {
      const button = [...item("a").querySelectorAll("button")].find((b) =>
        b.textContent?.startsWith("Check"),
      );
      expect(button?.getAttribute("aria-busy")).toBeNull();
      if (shows === "run line") expect(checksOf("a")).toBeGreaterThan(0);
      return button!;
    });
    pressed = true;
    press.focus();
    press.click();
    const landed = await eventually(() => {
      expect(document.activeElement).toBe(taskOf("b"));
      return taskOf("b")!;
    });
    if (by === "its own check") {
      await eventually(() => expect(release).not.toBeNull());
      release!();
    } else {
      readDone = true;
      window.dispatchEvent(new Event("focus"));
    }
    await eventually(() => expect(landed.hasAttribute("data-step-task")).toBe(false));
    // THE DONE STEP STILL DRAWS ITS CONTENT, in the node that held focus.
    expect(landed.isConnected).toBe(true);
    const next = after ? taskOf("c") : host.querySelector("h3");
    await eventually(() => expect(document.activeElement).toBe(next));
  },
);
