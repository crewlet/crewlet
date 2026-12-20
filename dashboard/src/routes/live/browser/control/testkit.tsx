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

import {
  useCallback,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
  type RefObject,
} from "react";
import { vi } from "vitest";

import { PRIVATE_ATTRIBUTE } from "~/app/assistant/fields.ts";
import { BROWSER_NOTE_MAX_CHARS } from "~/contract/browser.ts";
import type { BrowserPicture } from "~/lib/useBrowserStream.ts";
import type { BrowserStreamStop } from "~/protocol/browserStream.ts";
import type { BrowserDialog, BrowserSelect, BrowserTab, BrowserView } from "~/protocol/types.ts";
import {
  TAKEN,
  applied,
  controlView,
  refusal,
  refusedAt,
  type controlEngine,
} from "~/test/browserControl.ts";
import { browserView } from "~/test/browserStream.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import type { BrowserWatch } from "../watch.ts";
import { PANEL_ACTIONS } from "../words.ts";
import { ControlLayer } from "./ControlLayer.tsx";
import type { PictureProps } from "./Holding.tsx";
import { REFUSED_WORDS, TYPING_ANSWERS, UNAVAILABLE_WORDS } from "./pageWords.ts";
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
  /** Whether the panel has an answer yet: before its first, its stream has had no view either. */
  answered?: boolean;
  /**
   * Its answer is the status read's, with no page and no boot, and its stream's
   * view is the last one shown, as it arrived: a status read is no view.
   */
  read?: boolean;
  view?: Partial<BrowserView>;
  /** The newest frame decoded, which the picture's points are read on: none unless given. */
  frame?: BrowserPicture | null;
  stop?: BrowserStreamStop | null;
  /** The panel's press that shows a stopped picture again, by its name. */
  again?: string | null;
  live?: boolean;
  agent?: string;
  /** The panel's own line under its picture. */
  notice?: string;
}

/** The newest view the panel's stream read, its job's, and when it arrived (`BrowserScreen.viewedAt`). */
interface Streamed {
  launchId: string;
  view: BrowserView;
  at: number;
}

/**
 * The stream's newest view once shown: none before the panel's first answer,
 * the last one standing while a status read answers, and else a view of what
 * is shown, arrived now.
 */
function streamed(turnId: string, launchId: string, shown: Shown, last: Streamed | null) {
  if (shown.answered === false) return null;
  if (shown.read && last?.launchId === launchId) return last;
  const view = browserView(turnId, launchId, {
    control: controlView("free"),
    may_control: true,
    ...shown.view,
  });
  return { launchId, view, at: performance.now() };
}

function watchOf(
  turnId: string,
  launchId: string,
  { answered = true, read = false, view: extra, frame = null, stop = null }: Shown,
  stream: Streamed | null,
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
    answer: answered ? { kind: "answer", answer: read ? status : (stream?.view ?? view) } : null,
    screen: {
      frame,
      view: stream?.view ?? null,
      viewedAt: stream?.at ?? 0,
      viewRefused: false,
      received: stream?.view ?? null,
      state: stop === null ? "live" : "closed",
      stop,
      fresh: stop === null,
      again: () => {},
      halt: () => {},
      onPaint: () => () => {},
    },
  };
}

/**
 * The panel's markup round its controls, in `BrowserPanel.tsx`'s order, the
 * picture taking the props the controls hand it while the pointer acts on the
 * page, and its list of the tabs giving way while the controls draw theirs.
 */
function StandInPanel({
  picture,
  acting,
  frame,
  tabsPressed,
  notice = "A notice of the panel's own.",
  again = null,
  children,
}: {
  picture: string;
  acting: PictureProps | null;
  frame: RefObject<HTMLDivElement | null>;
  tabsPressed: boolean;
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
        <span className="browser-panel-name">
          <span className="t-label">Ada's browser, as its box reports it</span>
        </span>
        <button type="button">Stop watching</button>
      </div>
      <div ref={frame} className="browser-frame" style={{ aspectRatio: "1280 / 800" }}>
        {picture && <img src={picture} alt="" draggable={false} {...acting} />}
      </div>
      {children}
      <div className="browser-notice">
        <span className="t-caption">{notice}</span>
        {again && <button type="button">{again}</button>}
      </div>
      <span className="sr-only" role="status" />
      {!tabsPressed && (
        <ul className="browser-tabs">
          <li className="browser-tab">
            <span className="browser-tab-title">Example Domain</span>
          </li>
        </ul>
      )}
    </section>
  );
}

/** The controls of a job's browser in their panel, and what changes what it shows them. */
export function controlPage(turnId: string, job: string, first: Shown = {}) {
  let shown = first;
  let stream = streamed(turnId, first.launchId ?? job, first, null);
  /** The picture's props the panel holds, as the controls last handed them. */
  let held: PictureProps | null = null;
  const listeners = new Set<() => void>();
  const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => void listeners.delete(listener);
  };
  const read = () => shown;
  return {
    show: (next: Shown) => {
      shown = { ...shown, ...next };
      stream = streamed(turnId, shown.launchId ?? job, shown, stream);
      for (const listener of listeners) listener();
    },
    /** The picture's props the panel holds now: null while the pointer acts on nothing. */
    acting: () => held,
    Page: ({ picture = "" }: { picture?: string }) => {
      const now = useSyncExternalStore(subscribe, read);
      const launchId = now.launchId ?? job;
      const watch = useMemo(() => watchOf(turnId, launchId, now, stream), [launchId, now]);
      const [acting, setActing] = useState<PictureProps | null>(null);
      const onPicture = useCallback((props: PictureProps | null) => {
        held = props;
        setActing(props);
      }, []);
      const [tabsPressed, setTabsPressed] = useState(false);
      const frame = useRef<HTMLDivElement | null>(null);
      return (
        <StandInPanel
          picture={picture}
          acting={acting}
          frame={frame}
          tabsPressed={tabsPressed}
          notice={now.notice}
          again={now.again}
        >
          <ControlLayer
            turnId={turnId}
            launchId={launchId}
            agent={now.agent ?? "Ada"}
            watch={watch}
            live={now.live ?? true}
            frame={frame}
            again={now.again ?? null}
            onPicture={onPicture}
            onTabs={setTabsPressed}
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
      // A field the person writes in: never the sink, where keys go to the page.
      const field = host.querySelector<HTMLTextAreaElement>(
        "textarea:not(.browser-control-sink, [readonly])",
      )!;
      sync(() => {
        field.focus();
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(
          field,
          note,
        );
        // Typed over what it held, as the edit says: the text field sends no
        // other words as typed (`capture.ts`).
        const typed = { bubbles: true, inputType: "insertText", data: note };
        field.dispatchEvent(new InputEvent("input", typed));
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

/** A tab of the page, in front unless said otherwise. */
export function pageTab(id: string, title: string, extra: Partial<BrowserTab> = {}): BrowserTab {
  return {
    id,
    title,
    title_cut: false,
    url: `https://${id}.example.com/`,
    url_cut: false,
    front: false,
    loading: false,
    crashed: false,
    ...extra,
  };
}

/** A dialog open on a tab. */
export function pageDialog(
  id: string,
  type: BrowserDialog["type"],
  message: string,
  extra: Partial<BrowserDialog> = {},
): BrowserDialog {
  return { id, tab: "t1", type, message, cut: false, default: "", ...extra };
}

/** The tabs of a page the cases hold: Example Domain in front, and an invoice in the second. */
export const PAGE_TABS = [
  pageTab("t1", "Example Domain", { front: true, url: "https://example.com/" }),
  pageTab("t2", "Invoices · Acme Billing", { url: "https://billing.example.com/invoices" }),
];

/** A select of n options, the third chosen, every seventh unavailable, cut as the box cut it. */
export function pageSelect(n: number, cut = false): BrowserSelect {
  return {
    id: "s4",
    tab: "t1",
    cut,
    options: Array.from({ length: n }, (_, i) => ({
      value: i === 0 ? "" : `v${i}`,
      label: i === 0 ? "" : `Option ${i}`,
      selected: i === 2,
      disabled: i % 7 === 6,
    })),
  };
}

/** Holds, the page showing what extra says. */
async function holdShowing(at: Driven, extra: Partial<BrowserView>) {
  await hold(at);
  at.show({ view: held(undefined, { tabs: PAGE_TABS, ...extra }) });
  await at.pass();
}

/**
 * Holds, and sends text from the text field, the box answering it as given,
 * until the controls show words that say what the answer did.
 */
export async function typeAnswered(
  at: Driven,
  answer: ReturnType<typeof refusedAt>,
  shows: string,
) {
  await hold(at);
  at.engine.answer("input", answer);
  at.write("hello world");
  at.press("Send");
  await at.until(shows, (host) => (host.textContent ?? "").includes(shows));
}

/** Holds, and sends text the box answers that it takes no input from the dashboard. */
const boxTakingNoInput = (at: Driven) =>
  typeAnswered(
    at,
    () => refusal(409, "control_unavailable", { why: "box", play: "batch" }),
    UNAVAILABLE_WORDS,
  );

/** A page's words from right to left, longer than any line holds. */
const RTL = "يرجى تأكيد أنك تريد حذف جميع الفواتير المؤرشفة لهذا الحساب_والتي_لا_يمكن_استعادتها";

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
  // The page's words, which the person's own web browser would not write to their clipboard.
  "held, a copy left to take by hand": async (at) => {
    await hold(at);
    if (navigator.clipboard) {
      vi.spyOn(navigator.clipboard, "write").mockRejectedValue(
        new DOMException("Write permission denied.", "NotAllowedError"),
      );
    }
    at.engine.answer("input", applied("Invoice 2026-114, due 3 January"));
    at.press("Copy");
    await at.until(
      "the words to copy by hand",
      (host) => host.querySelector("textarea[readonly]") !== null,
    );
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
  "held, a page's message": (at) =>
    holdShowing(at, {
      dialogs: [pageDialog("d1", "alert", "Your session ends in 5 minutes.\nSave your work.")],
    }),
  "held, a page asks to confirm": (at) =>
    holdShowing(at, {
      dialogs: [pageDialog("d1", "confirm", "Delete 3 invoices? This cannot be undone.")],
    }),
  "held, a page's prompt": (at) =>
    holdShowing(at, {
      dialogs: [
        pageDialog("d1", "prompt", "What should the folder be called?", {
          default: "Untitled folder",
        }),
      ],
    }),
  "held, leaving a page": (at) =>
    holdShowing(at, { dialogs: [pageDialog("d1", "beforeunload", "")] }),
  "held, a dialog on another tab": (at) =>
    holdShowing(at, {
      dialogs: [pageDialog("d2", "confirm", "Send the invoice now?", { tab: "t2" })],
    }),
  "held, three dialogs on two tabs": (at) =>
    holdShowing(at, {
      dialogs: [
        pageDialog("d1", "alert", "Saved."),
        pageDialog("d2", "confirm", "Send the invoice now?", { tab: "t2" }),
        pageDialog("d3", "prompt", "Who should it go to?", { tab: "t2" }),
      ],
    }),
  "held, a page's list": (at) => holdShowing(at, { select: pageSelect(200, true) }),
  "held, a file asked for": (at) =>
    holdShowing(at, { file_chooser: { tab: "t2", multiple: true } }),
  "held, typing waits on a word": (at) =>
    typeAnswered(
      at,
      refusedAt("text", "unknown_field", { field: "p3", typed: 4 }),
      TYPING_ANSWERS.through,
    ),
  "held, typing refused": (at) =>
    typeAnswered(at, refusedAt("text", "keys_only", { typed: 2 }), REFUSED_WORDS.keys_only),
  "held, the browser restarted": async (at) => {
    await hold(at);
    at.show({ view: held(undefined, { boot: "fedcba9876543210" }) });
    await at.pass();
  },
  "held, its box taking no input": boxTakingNoInput,
  "held, its box taking no input, unused": async (at) => {
    await boxTakingNoInput(at);
    await at.pass(TAKEN.idle_warn_ms);
  },
  // A page's words from right to left, and a word no line holds, on every part.
  "held, a page's words long and right to left": (at) =>
    holdShowing(at, {
      tabs: [pageTab("t1", RTL, { front: true, title_cut: true }), pageTab("t2", "w".repeat(200))],
      dialogs: [pageDialog("d1", "confirm", `${RTL}\n${"w".repeat(400)}`, { cut: true })],
    }),
  // A name from right to left, and one word no line holds.
  "long names": async (at) => {
    at.show({
      agent: "مهندس موثوقية المواقع والاستجابة_للحوادث_والتعافي_من_الكوارث_وإدارة_المنصات",
    });
    await form(at);
  },
};
