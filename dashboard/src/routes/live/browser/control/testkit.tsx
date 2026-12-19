/**
 * A seat's browser's controls as a page shows them, for the suites that draw
 * them: the people they name, a panel laid out as `BrowserPanel.tsx` lays it
 * out, and the way to each state they have, by the presses a person makes and
 * the answers an engine gives (`test/browserControl.ts`). Imported by tests
 * only. It imports no Node module: the layout suites run it in a browser.
 *
 * HERE RATHER THAN IN `test/`: a kit outside `routes/` that reached into a
 * screen's module would pull the screen into the entry chunk the moment
 * anything else imported it, which is what `app/lazy.test.tsx` refuses.
 */

import { useMemo, useSyncExternalStore, type ReactNode } from "react";

import { PRIVATE_ATTRIBUTE } from "~/app/assistant/fields.ts";
import { BROWSER_NOTE_MAX_CHARS } from "~/contract/browser.ts";
import type { BrowserStreamStop } from "~/protocol/browserStream.ts";
import type { BrowserView } from "~/protocol/types.ts";
import { TAKEN, controlView, refusal, type controlEngine } from "~/test/browserControl.ts";
import { browserView } from "~/test/browserStream.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import type { BrowserWatch } from "../watch.ts";
import { PANEL_ACTIONS } from "../words.ts";
import { ControlLayer } from "./ControlLayer.tsx";
import { endedWords, type ControlEnd, type NoteFate } from "./words.ts";

/** The chart the controls name people from: the reader, three colleagues, and the seat. */
export const CONTROL_ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Sam Lee", handle: "sam", kind: "human" },
    { name: "Priya Raghunathan", handle: "priya", kind: "human" },
    { name: "Tomás Ortega", handle: "tomas", kind: "human" },
    { name: "Ada", handle: "ada", kind: "agent", role: "SRE" },
  ],
  units: [],
};

/** The reader, as the engine's `viewer` answers them. */
export const CONTROL_READER = {
  login: "jane.founder",
  grants: ["admin", "worklet"],
  admin: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
};

let launches = 0;
/** A job no case has used: the control store keeps one state for each. */
export const nextLaunch = () => `0190a5c1-0000-7000-8000-${String(++launches).padStart(12, "0")}`;

/** What the panel shows its controls: a browser free to take and live, but for what is given. */
export interface Shown {
  /** The job shown, where it is no longer the page's first. */
  launchId?: string;
  /** Whether the panel has an answer yet. */
  answered?: boolean;
  /** Its answer is the status read's, beside the stream's last view: no page, and no boot. */
  read?: boolean;
  view?: Partial<BrowserView>;
  stop?: BrowserStreamStop | null;
  /** The panel's press that shows a stopped picture again, by its name. */
  again?: string | null;
  live?: boolean;
  agent?: string;
  /** The panel's own line under its picture. */
  notice?: string;
}

function watchOf(
  turnId: string,
  launchId: string,
  { answered = true, read = false, view: extra, stop = null }: Shown,
): Pick<BrowserWatch, "answer" | "screen"> {
  const view = browserView(turnId, launchId, {
    control: controlView("free"),
    may_control: true,
    ...extra,
  });
  const {
    tabs: _tabs,
    dialogs: _dialogs,
    file_chooser: _chooser,
    select: _select,
    boot: _boot,
    rev: _rev,
    ...status
  } = view;
  return {
    answer: answered ? { kind: "answer", answer: read ? status : view } : null,
    screen: {
      frame: null,
      view,
      viewRefused: false,
      received: view,
      state: stop === null ? "live" : "closed",
      stop,
      fresh: stop === null,
      again: () => {},
      halt: () => {},
      onPaint: () => () => {},
    },
  };
}

/** The panel's markup round its controls, in `BrowserPanel.tsx`'s order. */
function StandInPanel({
  picture,
  notice = "A notice of the panel's own.",
  again = null,
  children,
}: {
  picture: string;
  notice?: string | undefined;
  again?: string | null | undefined;
  children: ReactNode;
}) {
  return (
    <section
      tabIndex={-1}
      className="browser-panel"
      aria-label="Ada's browser, as its box reports it"
      {...{ [PRIVATE_ATTRIBUTE]: "" }}
    >
      <div className="browser-panel-label">
        <span className="browser-panel-name t-label">Ada's browser, as its box reports it</span>
        <button type="button">Stop watching</button>
      </div>
      <div className="browser-frame" style={{ aspectRatio: "1280 / 800" }}>
        {picture && <img src={picture} alt="" draggable={false} />}
      </div>
      {children}
      <div className="browser-notice">
        <span className="t-caption">{notice}</span>
        {again && <button type="button">{again}</button>}
      </div>
      <span className="sr-only" role="status" />
      <ul className="browser-tabs">
        <li className="browser-tab">
          <span className="browser-tab-title">Example Domain</span>
        </li>
      </ul>
    </section>
  );
}

/** The controls of a job's browser in their panel, and what changes what it shows them. */
export function controlPage(turnId: string, job: string, first: Shown = {}) {
  let shown = first;
  const listeners = new Set<() => void>();
  const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => void listeners.delete(listener);
  };
  const read = () => shown;
  return {
    show: (next: Shown) => {
      shown = { ...shown, ...next };
      for (const listener of listeners) listener();
    },
    Page: ({ picture = "" }: { picture?: string }) => {
      const now = useSyncExternalStore(subscribe, read);
      const launchId = now.launchId ?? job;
      const watch = useMemo(() => watchOf(turnId, launchId, now), [launchId, now]);
      return (
        <StandInPanel picture={picture} notice={now.notice} again={now.again}>
          <ControlLayer
            turnId={turnId}
            launchId={launchId}
            agent={now.agent ?? "Ada"}
            watch={watch}
            live={now.live ?? true}
            again={now.again ?? null}
          />
        </StandInPanel>
      );
    },
  };
}

/** The controls as a case drives them: what the engine answers, the panel shows and the person does. */
export interface Driven {
  engine: ReturnType<typeof controlEngine>;
  show: (next: Shown) => void;
  /** Focuses the button so named and presses it, as a pointer or a key does. */
  press: (name: string) => void;
  choose: (answer: string) => void;
  write: (note: string) => void;
  /** Passes ms of the page's clock, running what falls due. */
  pass: (ms?: number) => Promise<unknown>;
  /**
   * Lets the page run until the controls show what reached looks for: an
   * answer a timer asked for is read in tasks of its own, after the clock
   * has passed. Throws, naming what, where they never do.
   */
  until: (what: string, reached: (host: HTMLElement) => boolean) => Promise<void>;
}

/** How many times [Driven.until] lets the page run before it gives up. */
const UNTIL_STEPS = 50;

/** Drives the controls in host, each change applied by `sync`: `act` in jsdom, `flushSync` in a browser. */
export function driven(
  host: HTMLElement,
  show: (next: Shown) => void,
  engine: Driven["engine"],
  sync: (change: () => void) => void,
  pass: (ms: number) => Promise<unknown>,
): Driven {
  const named = <E extends HTMLElement>(selector: string, name: string): E => {
    const found = [...host.querySelectorAll<E>(selector)].find((el) => el.textContent === name);
    if (!found) throw new Error(`the controls have no ${selector} named ${name}`);
    return found;
  };
  const pressed = (el: HTMLElement) =>
    sync(() => {
      el.focus();
      el.click();
    });
  return {
    engine,
    show: (next) => sync(() => show(next)),
    press: (name) => pressed(named("button", name)),
    choose: (answer) => pressed(named("label", answer).querySelector("input")!),
    write: (note) => {
      const field = host.querySelector("textarea")!;
      sync(() => {
        field.focus();
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(
          field,
          note,
        );
        field.dispatchEvent(new Event("input", { bubbles: true }));
      });
    },
    pass: (ms = 0) => pass(ms),
    until: async (what, reached) => {
      for (let step = 0; step < UNTIL_STEPS; step++) {
        if (reached(host)) return;
        await pass(0);
      }
      throw new Error(`the controls never showed ${what}`);
    },
  };
}

/** Waits until the controls say control ended so. */
export const endedSo = (at: Driven, end: ControlEnd, fate: NoteFate | null = null) =>
  at.until(`control ended ${end}`, (host) =>
    (host.textContent ?? "").includes(endedWords(end, fate, TAKEN)),
  );

/** A view of a hold, the reader's unless `holder` names somebody else. */
export const held = (holder?: string, extra: Partial<BrowserView> = {}): Partial<BrowserView> => ({
  control: controlView("held", holder ? { you: false, holder, epoch: 9 } : { holder: "jane" }),
  ...extra,
});

/** Asks, confirms and is answered. */
export async function take(at: Driven) {
  at.press("Take control");
  at.press("Take control");
  await at.pass();
}

/** Takes, and the view shows the box holding the agent off. */
export async function hold(at: Driven) {
  await take(at);
  at.show({ view: held() });
  await at.pass();
}

/** Holds, and opens the hand-back's form. */
async function form(at: Driven) {
  await hold(at);
  at.press("Hand back");
}

const free = { view: { control: controlView("free") } };
const NOTE = "Signed in with the test account.\nThe invoice page is open in the second tab.";

/** Every state the controls draw, and the way to each from a browser free to take. */
export const CONTROL_STATES: Record<string, (at: Driven) => void | Promise<void>> = {
  free: () => {},
  "free, not live": (at) => at.show({ live: false }),
  "free, the take refused": async (at) => {
    at.engine.answer(
      "take",
      refusal(409, "control_unavailable", {
        message: "This browser cannot be taken: its box cannot hold the agent off.",
      }),
    );
    await take(at);
  },
  asked: (at) => at.press("Take control"),
  "asked, the agent not connected": (at) => {
    const checkin = { connected: false, supervisor: "answering", since: "2026-06-15T12:00:00Z" };
    at.show({ view: { checkin } as Partial<BrowserView> });
    at.press("Take control");
  },
  "asked, taken meanwhile": (at) => {
    at.press("Take control");
    at.show({ view: held("sam") });
  },
  "taking, unanswered": async (at) => {
    at.engine.answer("take", "hang");
    await take(at);
    await at.pass(3_000);
  },
  taking: async (at) => {
    await take(at);
    await at.pass(12_000);
  },
  "taking, late": async (at) => {
    await take(at);
    await at.pass(TAKEN.arm_limit_ms + TAKEN.renew_every_ms);
  },
  held: hold,
  "held, others watching": async (at) => {
    await hold(at);
    const watchers = ["jane", "sam", "token:review", "priya", "tomas"].map((name) => ({
      name,
      you: name === "jane",
    }));
    at.show({ view: held(undefined, { watchers, watchers_more: 2 }) });
  },
  "held, idle": async (at) => {
    await hold(at);
    await at.pass(TAKEN.idle_warn_ms);
  },
  "held, not seen": async (at) => {
    await hold(at);
    at.show({ stop: { code: "superseded" }, again: PANEL_ACTIONS.here, live: false });
  },
  interrupted: async (at) => {
    await hold(at);
    at.show({ view: { control: controlView("taking", { holder: "jane" }) } });
    await at.pass();
  },
  "interrupted, not seen, unused": async (at) => {
    await hold(at);
    await at.pass(TAKEN.idle_warn_ms);
    at.show({ stop: { code: "superseded" }, again: PANEL_ACTIONS.here, live: false });
    at.show({ view: { control: controlView("taking", { holder: "jane" }) } });
    await at.pass();
  },
  "the form": form,
  "the form, filled in": async (at) => {
    await form(at);
    at.choose("Done");
    at.write(NOTE);
  },
  "the form, its note too long": async (at) => {
    await form(at);
    at.choose("Couldn't");
    at.write("The site asked for a code. ".repeat(BROWSER_NOTE_MAX_CHARS / 20));
  },
  "the hand-back out": async (at) => {
    await form(at);
    at.choose("Done");
    at.write(NOTE);
    at.engine.answer("handBack", "hang");
    at.press("Hand back");
    await at.pass();
  },
  "the hand-back refused": async (at) => {
    await form(at);
    at.choose("Done");
    at.write(NOTE);
    at.engine.answer("handBack", refusal(503, "unavailable"));
    at.press("Hand back");
    await at.pass();
  },
  "let go, the view behind": async (at) => {
    await hold(at);
    at.press("Let go");
    await at.pass();
  },
  "let go": async (at) => {
    await hold(at);
    at.press("Let go");
    await at.pass();
    at.show(free);
  },
  "handed back": async (at) => {
    await form(at);
    at.choose("Done");
    at.write(NOTE);
    at.press("Hand back");
    await at.pass();
    at.show(free);
  },
  "handed back, its note lost": async (at) => {
    await form(at);
    at.choose("Done");
    at.write(NOTE);
    at.engine.answer("handBack", engineJson({ note: "undelivered" }, 200));
    at.press("Hand back");
    await at.pass();
    at.show(free);
  },
  "lapsed, a note unsent": async (at) => {
    await form(at);
    at.write(NOTE);
    at.engine.answer("renew", refusal(409, "control_not_held", { ended_by: "lapsed" }));
    await at.pass(TAKEN.renew_every_ms);
    await endedSo(at, "lapsed");
    at.show(free);
  },
  // Handed back with no answer, the store gives up and the person writes on.
  "lapsed, a lost note and one unsent": async (at) => {
    await form(at);
    at.choose("Done");
    at.write(NOTE);
    at.engine.always("handBack", () => "offline");
    at.press("Hand back");
    await at.pass(TAKEN.ttl_ms);
    at.write("A second thought, never sent.");
    at.engine.answer("renew", refusal(409, "control_not_held", { ended_by: "lapsed" }));
    await at.pass(TAKEN.renew_every_ms);
    await endedSo(at, "lapsed", "not_delivered");
    at.show(free);
  },
  missed: async (at) => {
    at.engine.answer("take", "offline", refusal(409, "control_not_held", { ended_by: "lapsed" }));
    await take(at);
    await at.pass(1_000);
    await endedSo(at, "missed");
  },
  "the job over": async (at) => {
    await hold(at);
    at.engine.answer("renew", refusal(409, "not_running"));
    await at.pass(TAKEN.renew_every_ms);
    await endedSo(at, "job_ended");
    at.show({ view: { control: null, may_control: false } });
  },
  "somebody's": (at) =>
    at.show({ view: held("sam", { watchers: [{ name: "priya", you: false }] }) }),
  "somebody's the chart has not": (at) => at.show({ view: held("former-lead") }),
  "theirs in another tab": (at) =>
    at.show({ view: { control: controlView("held", { holder: "jane", epoch: 9 }) } }),
  // A name from right to left, and one word no line holds.
  "long names": async (at) => {
    at.show({
      agent: "مهندس موثوقية المواقع والاستجابة_للحوادث_والتعافي_من_الكوارث_وإدارة_المنصات",
    });
    await form(at);
  },
};
