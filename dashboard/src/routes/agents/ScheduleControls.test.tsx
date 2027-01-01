/**
 * A schedule's controls after a change saved from them: what they offer before
 * this node applies it, and the read that brings the page up to it.
 *
 * The page draws this node's applied company, read every thirty seconds, so a
 * pause saved here lands in it only once the node applies the revision. The
 * controls stopped at "saved" and went on deciding from the row as it was: a
 * schedule paused a moment ago still offered Run now, which the engine refused
 * because the schedule is switched off, and Pause again.
 */

import { act, cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { ScheduleRow } from "~/protocol/index.ts";
import { healthFrame } from "~/test/health.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import {
  engineAnswer,
  mountSettings,
  savedAnswer,
  stubEngine,
  validAnswer,
} from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { Schedules } from "./Schedules.tsx";
import { emptyCapWords, ranNow } from "./ScheduleControls.tsx";

afterEach(() => {
  cleanup();
  // WHAT WAITS ON A FAKED CLOCK IS RUN BEFORE IT GOES. jsdom asks for its frames on whatever clock
  // is installed, and one that never came holds back every later frame of this file.
  if (vi.isFakeTimers()) vi.runOnlyPendingTimers();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

const SCHEDULE = { name: "standup", cron: "0 9 * * *", task: "Run the standup." };

function row(over: Partial<ScheduleRow> = {}): ScheduleRow {
  return {
    scope_type: "role",
    scope_id: "pm",
    scope_name: "pm",
    name: "standup",
    cron: "0 9 * * *",
    timezone: "UTC",
    task: "Run the standup.",
    target: "",
    enabled: true,
    timeout_seconds: 1800,
    timeout_default: true,
    catchup: true,
    runners: ["pm"],
    next_run: "2026-06-16T09:00:00Z",
    ...over,
  };
}

/** The schedule's page, as an admin who may run it, over `served` schedules. */
async function mountPage(served: () => ScheduleRow[]) {
  const mounted = mountSettings(
    <Schedules scope={["role", "pm", "standup"]} />,
    {
      schedules: () => ({ schedules: served(), recent_runs: [] }),
      schedule_runs: { runs: [], truncated: false },
    },
    {
      hash: "#/company/schedules/role/pm/standup",
      viewer: { ...ADMIN_VIEWER, acts: ["run_schedule"] },
      org: {
        timezone: "UTC",
        roles: [{ name: "PM", handle: "pm", kind: "agent", schedules: [SCHEDULE] }],
      },
    },
  );
  await act(afterMicrotasks);
  return mounted;
}

/** The sentence a held button is described by. */
function heldReason(button: HTMLElement): string {
  return (button.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
}

test("a pause just saved holds Run now with the reason, and the page is read again once applied", async () => {
  const calls = stubEngine((call) => {
    if (call.method === "GET") {
      return engineAnswer({ name: "PM", handle: "pm", schedules: [SCHEDULE] }, 200, {
        ETag: '"r1"',
      });
    }
    if (call.path.includes("dry_run=true")) return validAnswer();
    return savedAnswer();
  });
  let served = [row()];
  const { store, asked } = await mountPage(() => served);
  const runNow = () => screen.getByRole("button", { name: /Run now/ });
  expect(runNow().getAttribute("aria-disabled")).not.toBe("true");

  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: /Pause/ }));
  });
  await act(afterMicrotasks);
  expect(calls.filter((c) => c.method === "PUT" && !c.path.includes("dry_run"))).toHaveLength(1);

  // SAVED, NOT YET APPLIED HERE: this node still serves the schedule as
  // switched on, and the controls draw the switch as saved.
  expect(runNow().getAttribute("aria-disabled")).toBe("true");
  expect(heldReason(runNow())).toContain("Paused. Resume it to run it.");
  expect(screen.getByRole("button", { name: /Resume/ })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Pause/ })).toBeNull();

  // APPLIED: the schedules are read again, and the page draws what was read.
  const before = asked.filter((q) => q === "schedules").length;
  served = [row({ enabled: false, next_run: "" })];
  await act(async () => {
    store.applyHealth(healthFrame({ applied_epoch: 5 }));
  });
  await act(afterMicrotasks);
  expect(asked.filter((q) => q === "schedules").length).toBeGreaterThan(before);
  expect(screen.getByText(/Nothing while it is paused/)).toBeTruthy();
  expect(runNow().getAttribute("aria-disabled")).toBe("true");
});

// AN EDIT'S READ IS THE DIALOG'S OWN, made as it opens: one the engine
// refused naming a wait is made again once that ends ([readEntity]), and the
// form opens on what it answered. Mutation: read the seat once, as a press
// does, and the dialog holds Save on the refusal for good.
test("an edit reads its schedule again after the wait the engine named", async () => {
  let refuse = true;
  const calls = stubEngine((call) => {
    if (!call.path.startsWith("/config/roles/pm")) return validAnswer();
    if (!refuse) {
      return engineAnswer({ name: "PM", handle: "pm", schedules: [SCHEDULE] }, 200, {
        ETag: '"r1"',
      });
    }
    refuse = false;
    return engineAnswer({ error: "unavailable", detail: "catching up" }, 503, {
      "Retry-After": "2",
    });
  });
  await mountPage(() => [row()]);
  vi.useFakeTimers();
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: /Edit/ }));
  });
  await act(afterMicrotasks);
  const save = () => screen.getByRole("button", { name: "Save" });
  expect(heldReason(save())).toContain("Reading the schedule…");
  await act(() => vi.advanceTimersByTimeAsync(2_000));
  await act(afterMicrotasks);
  expect(calls.filter((c) => c.path.startsWith("/config/roles/pm"))).toHaveLength(2);
  expect(save().getAttribute("aria-disabled")).not.toBe("true");
  expect(screen.getByDisplayValue("Run the standup.")).toBeTruthy();
});

/** The schedule's Edit, open over an engine whose seat reads as `r1` and which answers its writes so. */
async function openEdit(respond: Parameters<typeof stubEngine>[0]) {
  const calls = stubEngine((call) =>
    call.method === "GET"
      ? engineAnswer({ name: "PM", handle: "pm", schedules: [SCHEDULE] }, 200, { ETag: '"r1"' })
      : respond(call),
  );
  await mountPage(() => [row()]);
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: /Edit/ }));
  });
  await act(afterMicrotasks);
  return { asked: () => calls.some((c) => c.method === "PUT") };
}

/** What the open dialog says on its foot. */
const foot = () => document.querySelector(".modal-outcome")!.textContent;

// THE FIELD MAY BE OUT OF SIGHT of the button that was pressed. Mutations: only mark it, and the
// press seems to have done nothing; leave the focus, and the reader has to find it.
test.each([
  ["the form itself", " ", "Say what the run should do."],
  ["the engine", "Run it.", "It names no seat."],
])("a field %s refuses is named on the dialog's foot, and gone to", async (...of) => {
  const [who, typed, why] = of;
  const segments = ["roles", 0, "schedules", 0, "task"];
  const { asked } = await openEdit(() =>
    engineAnswer(
      {
        error: "invalid_config",
        detail: why,
        problems: [
          { path: segments.join("."), segments, kind: "invalid", message: why, seat: "pm" },
        ],
      },
      400,
    ),
  );
  const task = screen.getByDisplayValue("Run the standup.");
  fireEvent.change(task, { target: { value: typed } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(await screen.findByText(why)).toBeTruthy();
  expect(foot()).toBe("Nothing was savedFix what is marked above.");
  await waitFor(() => expect(document.activeElement).toBe(task));
  expect(asked()).toBe(who === "the engine");
  // GONE WITH THE MARK, once the field holds something else.
  fireEvent.change(task, { target: { value: "Run it at noon." } });
  expect(foot()).toBe("");
});

// WHAT CAME OF A SAVE IS HEARD: Escape closes the form, and not over a save that is out.
// Mutation: leave the dialog dismissable, and the save is given up without a word.
test("the form stays open while a save is out", async () => {
  await openEdit(() => new Promise<Response>(() => {}));
  fireEvent.change(screen.getByDisplayValue("Run the standup."), { target: { value: "Run it." } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await act(afterMicrotasks);
  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
  await act(afterMicrotasks);
  expect(screen.getByText("Checking the change with the engine…")).toBeTruthy();
});

// AN EMPTY TIME LIMIT IS THE ENGINE'S DEFAULT, read from the schedules answer:
// the form kept "30 minutes" as a copy of the constant, which nothing tied to
// the engine's figure.
test("the form says what an empty time limit means from the engine's own default", () => {
  expect(emptyCapWords(2700)).toBe("Empty is the engine’s 45 minutes.");
  expect(emptyCapWords(1800)).toBe("Empty is the engine’s 30 minutes.");
  // NOT READ YET: no figure is guessed.
  expect(emptyCapWords(undefined)).toBe("Empty is the engine’s default.");
});

// A SEAT THE COMPANY DOES NOT HOLD HAS NO RUN TO LOOK AT. The engine answers
// `not_ready` for it and claims nothing, where `unknown` is a send that nobody
// confirmed. Mutation: say both in one sentence, and a person looks for a run
// that was never started.
test("a run by hand says apart who is no agent of the company and whose send is unconfirmed", () => {
  const ran = (...runs: [string, string][]) =>
    ranNow({ runs: runs.map(([handle, status]) => ({ handle, status })) });
  expect(ran(["pm", "fired"], ["qa", "not_ready"], ["ops", "unknown"])).toBe(
    "Sent to @pm. @qa is not an agent in the company, so nothing was sent. " +
      "Not confirmed for @ops: its runs say whether it arrived.",
  );
  expect(ran(["qa", "not_ready"], ["ops", "not_ready"])).toBe(
    "@qa and @ops are not agents in the company, so nothing was sent.",
  );
  expect(ran(["pm", "paused"], ["ops", "paused"])).toBe(
    "@pm and @ops are paused and were not woken.",
  );
});
