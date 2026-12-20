/**
 * A seat's browser's controls: what each state draws, says and asks, and where
 * focus goes. The real control store (`store.ts`) over a faked engine, in a
 * panel laid out as `BrowserPanel.tsx` lays it out, on a faked clock.
 */

import { Profiler } from "react";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { Announcer, fakeMicrophone, fakeTransport, preloadDictation } from "@crewlethq/ui";
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from "vitest";

import { buildPageView } from "~/app/assistant/view.ts";
import { BROWSER_CONTROL_ENDS, BROWSER_NOTE_MAX_CHARS } from "~/contract/browser.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { BrowserStreamStop } from "~/protocol/browserStream.ts";
import { sessionRestored } from "~/protocol/signin.ts";
import {
  TAKEN,
  controlEngine,
  controlView,
  deferred,
  refusal,
  type Answer,
} from "~/test/browserControl.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { withDerived } from "~/test/org.ts";
import { PANEL_ACTIONS } from "../words.ts";
import {
  ASK_HEARD,
  DIALOG_TITLES,
  KEYS_HELP,
  PAUSED_WORDS,
  UNAVAILABLE_WORDS,
} from "./pageWords.ts";
import { controlOf, noteOf } from "./store.ts";
import {
  CONTROL_ORG,
  CONTROL_READER,
  CONTROL_STATES,
  controlPage,
  driven,
  held,
  hold,
  nextLaunch,
  take,
  type Driven,
  type Shown,
} from "./testkit.tsx";
import {
  ARMING_TITLE,
  ARMING_WORDS,
  ELSEWHERE_WORDS,
  END_WORDS,
  HANDING_WORDS,
  HAND_BACK_HELD,
  HELD_WORDS,
  IDLE_TITLE,
  KEPT_NEXT,
  LEAVING_NOTE_WORDS,
  LEAVING_WORDS,
  NOTE_HELPER,
  NOTE_KEPT,
  NOTE_LABEL,
  RESULT_QUESTION,
  SUSPENDED_WORDS,
  TAKE_HELD,
  TAKE_WARNING,
  UNSEEN_TITLE,
  WAITING_WORDS,
  WAYS_OUT_WORDS,
  endedTitle,
  endedWords,
  unseenWords,
  type ControlEnd,
  type NoteFate,
} from "./words.ts";

// THE KIT'S OWN MICROPHONE AND TRANSPORT, where a case gives them: the page's
// dictation is set up for no company here. The page's hook still runs first,
// so a case that gives none draws what a page does.
const dictation = vi.hoisted(() => ({ source: null as unknown }));
vi.mock("~/lib/dictation/source.ts", async (actual) => {
  const real = await actual<typeof import("~/lib/dictation/source.ts")>();
  return {
    ...real,
    useDictation: () => {
      const source = real.useDictation();
      return (dictation.source ?? source) as typeof source;
    },
  };
});

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const engine = controlEngine();
/** Where the kit's live region is drawn, apart from the page ([mounted]). */
let speaking: HTMLElement | null = null;

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "performance", "Date"],
  });
  vi.spyOn(Math, "random").mockReturnValue(1);
  engine.forget();
  engine.settle();
  vi.stubGlobal("fetch", vi.fn(engine.fetch));
});

afterEach(async () => {
  // Every store a case left live lets go and is answered, so none sends into
  // the next case.
  engine.settle();
  cleanup();
  dictation.source = null;
  window.dispatchEvent(new Event("pagehide"));
  await vi.runAllTimersAsync();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  sessionRestored();
});

/**
 * A panel of a job of its own, or of launchId's, its reader known, as a case
 * drives and leaves it; onCommit told of each commit that draws it, once its
 * layout effects have run; drawn once drawing waits for, its stream's first
 * view read before then.
 */
async function mounted(
  first: Shown = {},
  {
    launchId = nextLaunch(),
    reader = CONTROL_READER,
    onCommit = () => {},
    drawing = async () => {},
  }: {
    launchId?: string;
    reader?: typeof CONTROL_READER;
    onCommit?: () => void;
    drawing?: () => Promise<void>;
  } = {},
) {
  const client = new Store();
  client.applyOrg(withDerived(CONTROL_ORG) as never);
  const socket = new LiveSocket(client);
  socket.query = ((what: string) =>
    what === "viewer" ? Promise.resolve(reader) : new Promise(() => {})) as never;
  const { Page, show } = controlPage(TURN, launchId, first);
  await drawing();
  // THE KIT SPEAKS IN A REGION OF ITS OWN, beside the page, as the app keeps
  // it beside the screen the page outline is read from.
  speaking = render(<Announcer label="Announcements" />).container;
  const { container, unmount } = render(
    <ClientContext.Provider value={{ store: client, socket }}>
      <ViewerProvider>
        <Profiler id="panel" onRender={onCommit}>
          <Page />
        </Profiler>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  const at = driven(
    container,
    show,
    engine,
    (change) => act(change),
    (ms) => act(() => vi.advanceTimersByTimeAsync(ms)),
  );
  await at.pass();
  return { ...at, leave: unmount };
}

const layer = () => screen.queryByRole("group", { name: "Control of Ada's browser" });
/** The warning a take asks the person to confirm. */
const asked = () => screen.queryByRole("group", { name: "Take control of Ada's browser?" });
/**
 * The controls' words, part by part: no face, nothing only a screen reader
 * hears, and none of the held page's parts, which `Holding.test.tsx` reads.
 */
const drawn = () => {
  const copy = layer()?.cloneNode(true) as HTMLElement | undefined;
  const unseen =
    "[aria-hidden=true], [role=status], .crewlet-visually-hidden, .browser-control-page";
  for (const el of copy?.querySelectorAll(unseen) ?? []) el.remove();
  return [...(copy?.children ?? [])].map((el) => el.textContent).join(" | ");
};
/** A hold as it is drawn with nothing to warn of. */
const HELD = `You are controlling Ada's browser. | Hand backLet go | ${HELD_WORDS} ${WAYS_OUT_WORDS} ${LEAVING_WORDS}`;
const heard = () => within(layer()!).getByRole("status").textContent;
const button = (name: string) => screen.getByRole("button", { name });
/** The controls' presses, but the held page's. */
const buttons = () =>
  [...layer()!.querySelectorAll("button:not(.browser-control-page *)")].map((el) => el.textContent);
const isHeld = (name: string) => button(name).getAttribute("aria-disabled") === "true";
const note = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: NOTE_LABEL });
const focused = () => document.activeElement;
/** The face beside who has the browser. */
const face = () => layer()!.querySelector(".browser-control-who .crewlet-avatar");
/** The notes kept on the page, each with its label. */
const kept = () =>
  [...(layer()?.querySelectorAll(".browser-control-note-words") ?? [])].map((words) => [
    words.previousElementSibling?.textContent,
    words.textContent,
  ]);
const anyChosen = () => screen.getAllByRole<HTMLInputElement>("radio").some((el) => el.checked);
/** The renewal due next is answered that the hold ended so. */
const endsAtTheNextRenewal = (by: string) =>
  engine.answer("renew", refusal(409, "control_not_held", { ended_by: by }));

describe("who has the browser", () => {
  // Mutation: offer Take whatever the picture does, draw it where nobody can
  // take the browser, or draw the agent with a person's face.
  test("Take is offered while nobody has the browser and its picture is live", async () => {
    const at = await mounted();
    expect(drawn()).toBe("Ada has control of its browser. | Take control");
    expect(isHeld("Take control")).toBe(false);
    expect(face()?.classList.contains("crewlet-avatar--agent")).toBe(true);

    at.show({ live: false });
    expect(
      screen.getByRole("button", { name: "Take control", description: TAKE_HELD.unseen }),
    ).toBeTruthy();
    expect(drawn()).toContain(TAKE_HELD.unseen);
    at.press("Take control");
    expect(asked()).toBeNull();

    at.show({ live: true, view: { control: null } });
    expect(layer()).toBeNull();
    expect(engine.sent).toEqual([]);
  });

  // Mutation: leave Take out for a reader the engine does not let take it, or
  // hold it without saying why on the page and to a pointer.
  test.each([
    ["a person the engine does not let take it", CONTROL_READER, TAKE_HELD.refused],
    [
      "a session a token signed in",
      { ...CONTROL_READER, login: "token:review" },
      TAKE_HELD.yourself,
    ],
    [
      "a service account",
      { ...CONTROL_READER, login: "svc:deploy", handle: "", kind: "machine" },
      TAKE_HELD.yourself,
    ],
  ])("Take is held for %s, and says why", async (_who, reader, why) => {
    const at = await mounted({ view: { may_control: false } }, { reader });
    expect(drawn()).toBe(`Ada has control of its browser. | Take control | ${why}`);
    const take = screen.getByRole("button", { name: "Take control", description: why });
    expect(take.title).toBe(why);
    at.press("Take control");
    expect(asked()).toBeNull();
  });

  // Mutation: name the holder by the engine's handle, draw them with an
  // agent's face, or offer Take as if the browser were free.
  test.each([
    ["sam", "held", "Sam Lee", "is controlling this browser."],
    ["priya", "taking", "Priya Raghunathan", "is taking control of this browser."],
    ["former-lead", "held", "@former-lead", "is controlling this browser."],
    ["token:review", "held", "review (API token)", "is controlling this browser."],
    ["", "held", "Somebody", "is controlling this browser."],
  ] as const)("%j %s is named as the chart names them: %s", async (holder, phase, name, doing) => {
    const control = controlView(phase, { you: false, holder, epoch: 9 });
    const at = await mounted({ view: { control } });
    expect(drawn()).toBe(`${name} ${doing} | Take control | ${TAKE_HELD.theirs}`);
    expect(isHeld("Take control")).toBe(true);
    // Isolated, so a name's direction marks reorder nothing round it.
    expect(layer()!.querySelector("bdi")?.textContent).toBe(name);
    expect(face()?.classList.contains("crewlet-avatar--human")).toBe(true);
    at.show({ view: { control, may_control: false } });
    expect(drawn()).toBe(`${name} ${doing} | Take control | ${TAKE_HELD.refused}`);
  });

  // Mutation: ask the view's `you` alone whose hold it is, or know the reader
  // by their login where the chart has their seat.
  test("the reader's hold in another tab is said to be there, and one of this page's that is over never is", async () => {
    // A login not spelled as the name, so the face says which named the reader.
    const reader = { ...CONTROL_READER, login: "ops.lead" };
    await mounted({ view: { control: controlView("held", { holder: "jane" }) } }, { reader });
    expect(drawn()).toBe(`${ELSEWHERE_WORDS} | Take control | ${TAKE_HELD.yours}`);
    expect(face()?.textContent).toBe("JF");
    cleanup();

    const at = await mounted();
    await hold(at);
    at.press("Let go");
    await at.pass();
    expect(drawn()).toBe(
      `Ada gets its browser back in a moment. | Take control | You let go of the browser. | ${TAKE_HELD.returning}`,
    );
    at.show({ view: { control: controlView("free") } });
    expect(drawn()).toBe(
      "Ada has control of its browser. | Take control | You let go of the browser.",
    );
  });

  // Mutation: judge whose hold it is by what the store knows and has not
  // published, so the page goes on calling it its own.
  test("a hold is called another tab's once the take that might have held it is answered", async () => {
    const answer = deferred();
    engine.answer("take", answer.promise);
    const at = await mounted();
    await take(at);
    at.press("Cancel");
    at.show({ view: { control: controlView("held", { holder: "jane", epoch: 9 }) } });
    expect(drawn()).toContain("Ada gets its browser back in a moment.");
    answer.give(refusal(409, "browser_held", { holder: "jane", since: "x", you: true }));
    await at.pass();
    expect(drawn()).toBe(
      `${ELSEWHERE_WORDS} | Take control | You let go of the browser. | ${TAKE_HELD.yours}`,
    );
  });

  // Mutation: count the reader or the holder among those who also watch.
  test("who else watches is named, the reader and the holder apart, and the rest counted", async () => {
    const watchers = ["sam", "jane", "priya", "token:review", "tomas", "former-lead"].map(
      (name) => ({ name, you: name === "jane" }),
    );
    const at = await mounted({ view: held("sam", { watchers, watchers_more: 3 }) });
    expect(drawn()).toContain(
      "Also watching: Priya Raghunathan, review (API token), Tomás Ortega, and 4 more",
    );
    at.show({ view: held("sam", { watchers: watchers.slice(0, 3) }) });
    expect(drawn()).toContain("Also watching: Priya Raghunathan");
    at.show({ view: held("sam", { watchers: watchers.slice(0, 2) }) });
    expect(drawn()).not.toContain("Also watching");
  });
});

describe("the warning before a take", () => {
  const warning = asked;

  // Mutation: confirm on the first press, or leave a fact out.
  test("a take is warned of and confirmed before anything is asked of the engine", async () => {
    const at = await mounted();
    at.press("Take control");
    const { typed, clicked, waits } = TAKE_WARNING;
    expect(
      screen.getByRole("group", {
        name: "Take control of Ada's browser?",
        description: [typed.lead, typed.rest, clicked.lead, clicked.rest, waits].join(" "),
      }),
    ).toBe(warning());
    expect(buttons()).toEqual(["Take control", "Cancel"]);
    await at.pass();
    expect(engine.sent).toEqual([]);

    at.press("Cancel");
    expect(warning()).toBeNull();
    expect(buttons()).toEqual(["Take control"]);
    expect(engine.sent).toEqual([]);

    await take(at);
    expect(engine.of("take")).toHaveLength(1);
  });

  // Mutation: read a check-in nobody has made yet as a connection not open.
  test("an agent with no connection to its browser is said to have none", async () => {
    const at = await mounted();
    at.press("Take control");
    const checkin = { connected: false, supervisor: "answering", since: "2026-06-15T12:00:00Z" };
    for (const [given, says] of [
      [checkin, TAKE_WARNING.unconnected],
      [{ ...checkin, connected: true }, TAKE_WARNING.waits],
      [null, TAKE_WARNING.waits],
    ]) {
      at.show({ view: { checkin: given } as Shown["view"] });
      expect(warning()?.textContent).toContain(says);
    }
  });

  // Mutation: leave the confirmation pressable whatever the view says.
  test("a browser no longer free to take holds the confirmation, and says why", async () => {
    const at = await mounted();
    at.press("Take control");
    for (const [shown, why] of [
      [{ view: held("sam") }, TAKE_HELD.taken],
      [{ view: { may_control: false } }, TAKE_HELD.refused],
      [{ view: { control: null } }, TAKE_HELD.refused],
      [{ view: {}, live: false }, TAKE_HELD.unseen],
    ] as const) {
      at.show(shown);
      expect(screen.getByRole("button", { name: "Take control", description: why })).toBeTruthy();
      at.press("Take control");
      expect(warning()).not.toBeNull();
    }
    expect(engine.sent).toEqual([]);
    at.show({ live: true });
    at.press("Take control");
    await at.pass();
    expect(engine.of("take")).toHaveLength(1);
  });
});

describe("a take asked", () => {
  // Mutation: a wait's figures off a constant; say the box is waited for before
  // the engine has answered.
  test("says what it waits for, how long it has and what ends the wait, and can be called off", async () => {
    const answer = deferred();
    engine.answer("take", answer.promise);
    const at = await mounted();
    await take(at);
    await at.pass(3_000);
    expect(drawn()).toBe(
      "You are taking control of Ada's browser. | Take controlCancel | Asking for the browser · 3s",
    );
    expect(isHeld("Take control")).toBe(true);

    answer.give(engineJson({ ...TAKEN, arm_limit_ms: 45_000 }, 202));
    await at.pass(9_000);
    expect(drawn()).toContain(
      "Waiting for the agent's current action to end · 12sAn action still running after 45s is stopped.",
    );

    at.press("Cancel");
    await at.pass();
    expect(engine.of("release")).toHaveLength(1);
    expect(drawn()).toContain("You let go of the browser.");
  });

  // Mutation: never read the store's `overdue`, keep the wait's figures once
  // they are past, or leave out that the person may wait or cancel.
  test("past the arming limit says only that the box has not answered, and what to do", async () => {
    const at = await mounted();
    await CONTROL_STATES["taking"]!(at);
    expect(drawn()).not.toContain(ARMING_WORDS);
    await at.pass(TAKEN.arm_limit_ms);
    expect(drawn()).toBe(
      `You are taking control of Ada's browser. | Take controlCancel | ${ARMING_TITLE}${ARMING_WORDS}`,
    );
  });

  // Mutation: keep why a take is asked again to the store, or keep it once the
  // take is answered.
  test("asked again, says what became of the last try until one is answered", async () => {
    engine.answer("take", "offline", new Response("Bad gateway", { status: 502 }));
    const at = await mounted();
    await take(at);
    expect(drawn()).toContain("No answer came back from the engine. Failed to fetch.");
    await at.pass(500);
    expect(drawn()).toContain(
      "A 502 came back without the engine's JSON, so something in front of it answered.",
    );
    await at.pass(1_000);
    expect(drawn()).toContain(WAITING_WORDS);
    expect(drawn()).not.toContain("No answer came back");
  });

  // Mutation: keep the refusal out of the layer, or the authority words off a 403.
  test("a refusal says the engine's reason, and the browser can be taken again", async () => {
    const at = await mounted();
    engine.answer("take", refusal(409, "control_unavailable", { message: "Its box is too old." }));
    await take(at);
    expect(drawn()).toBe("Ada has control of its browser. | Take control | Its box is too old.");
    at.press("Take control");
    expect(drawn()).not.toContain("Its box is too old.");
  });

  // Mutation: draw nothing once the view says nobody can take the browser,
  // though the person's take was just refused.
  test("a refusal stands once the view says nobody can take the browser", async () => {
    const at = await mounted();
    engine.answer("take", refusal(409, "control_unavailable", { message: "Its box is too old." }));
    await take(at);
    at.show({ view: { control: null, may_control: false } });
    expect(drawn()).toBe("Its box is too old.");
  });
});

describe("a browser held", () => {
  // Mutation: swap the two ways out, or leave the hold's cost to the agent unsaid.
  test("says what the agent can do meanwhile, and what tells its two ways out apart", async () => {
    const at = await mounted();
    await hold(at);
    expect(drawn()).toBe(HELD);
    at.press("Let go");
    await at.pass();
    expect(engine.of("release")).toHaveLength(1);
    expect(engine.of("handBack")).toHaveLength(0);
  });

  // Mutation: word the warning with the contract's figures rather than the
  // answer's, bake what is left at render, or tell a person whose note is all
  // that is left to send to use the browser.
  test("unused, warns with the take's figures, counting down on the page's clock", async () => {
    engine.answer(
      "take",
      engineJson({ ...TAKEN, idle_warn_ms: 90_000, idle_limit_ms: 210_000 }, 202),
    );
    const at = await mounted();
    await hold(at);
    await at.pass(89_000);
    expect(drawn()).not.toContain(IDLE_TITLE);
    const warned = (left: string, then = " unless you do.") =>
      `${IDLE_TITLE}You have not used the browser for 1m 30s. Control ends in ${left}${then}`;
    await at.pass(1_000);
    expect(drawn()).toContain(warned("2 minutes"));
    await at.pass(2_000);
    expect(drawn()).toContain(warned("a minute"));
    await at.pass(60_000);
    expect(drawn()).toContain(warned("less than a minute"));
    at.press("Hand back");
    expect(drawn()).toContain(warned("less than a minute", ": hand it back before then."));
  });

  // A BOX THAT PLAYS NO INPUT LEAVES HANDING IT BACK ALL THERE IS TO DO: the
  // warning says so, again as the box is found to, with why, and the form
  // opening then changes nothing it says.
  //
  // Mutation: word the warning, or key it for the region, by the form alone.
  test("unused, warns a person whose box takes no input to hand it back", async () => {
    const at = await mounted();
    await CONTROL_STATES["held, idle"]!(at);
    engine.answer("input", () =>
      refusal(409, "control_unavailable", { why: "box", play: "batch" }),
    );
    at.write("hello");
    at.press("Send");
    await at.pass();
    const warned =
      "You have not used the browser for 4 minutes. Control ends in a minute: hand it back before then.";
    expect(drawn()).toContain(`${IDLE_TITLE}${warned}`);
    expect(heard()).toBe(`${warned} ${UNAVAILABLE_WORDS}`);
    const said = within(layer()!).getByRole("status").firstChild;
    at.press("Hand back");
    expect(within(layer()!).getByRole("status").firstChild).toBe(said);
    expect(heard()).toBe(`${warned} ${UNAVAILABLE_WORDS}`);
  });

  // Mutation: name a press the panel does not draw, or call a job's end a
  // picture to bring back.
  test("not seen here, names the panel's press that shows it again, and is still handed back", async () => {
    const ended = { error: "not_running", status: "completed" } as const;
    const cases: [BrowserStreamStop | null, string | null, boolean][] = [
      [{ code: "superseded" }, PANEL_ACTIONS.here, true],
      [{ code: "halted", motion: false }, PANEL_ACTIONS.watch, true],
      [{ code: "malformed", detail: "" }, null, true],
      [{ code: "ended", outcome: ended }, null, false],
      // A picture not live yet, its stream still open, is the panel's to say.
      [null, null, false],
    ];
    const at = await mounted();
    await hold(at);
    for (const [stop, again, says] of cases) {
      at.show({ stop, again, live: false });
      expect(buttons()).toEqual(["Hand back", "Let go"]);
      expect(drawn()).toBe(says ? `${HELD} | ${UNSEEN_TITLE}${unseenWords(again)}` : HELD);
    }
  });

  // Mutation: say first that the reader controls a browser whose box no longer
  // holds the agent off, or that the agent's calls are refused meanwhile.
  test("interrupted, says so first, and that the agent may be using it", async () => {
    const at = await mounted();
    await CONTROL_STATES["interrupted"]!(at);
    expect(drawn()).toBe(
      `Your control of Ada's browser is interrupted. | Hand backLet go | ${WAYS_OUT_WORDS} ${LEAVING_WORDS} | ${SUSPENDED_WORDS}`,
    );
  });

  // Mutation: draw the idle warning or the unseen picture's line only while
  // the box holds the agent off.
  test("interrupted, still warns of idling and of a picture not shown", async () => {
    const at = await mounted();
    await CONTROL_STATES["interrupted, not seen, unused"]!(at);
    expect(drawn()).toContain(SUSPENDED_WORDS);
    expect(drawn()).toContain(IDLE_TITLE);
    expect(drawn()).toContain(`${UNSEEN_TITLE}${unseenWords(PANEL_ACTIONS.here)}`);
  });

  // Mutation: close the form on an interruption, or end the hold by it.
  test("interrupted, keeps its ways out and what the person has written", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    const written = note().value;
    at.show({ view: { control: controlView("taking", { holder: "jane" }) } });
    await at.pass();
    expect(drawn()).toContain(SUSPENDED_WORDS);
    expect(note().value).toBe(written);
    expect(isHeld("Hand back")).toBe(false);
    at.show({ view: held() });
    await at.pass();
    expect(drawn()).not.toContain(SUSPENDED_WORDS);
    expect(note().value).toBe(written);
  });

  // Mutation: judge a view in an effect that runs after the commit drawing it,
  // which the browser may paint first: a frame of the view beside the hold it
  // ended.
  test("a view is judged in the commit that draws it, before the browser can paint", async () => {
    const launchId = nextLaunch();
    const judged: string[] = [];
    const onCommit = () => judged.push(controlOf(TURN, launchId).state().phase);
    const at = await mounted({}, { launchId, onCommit });
    await hold(at);
    judged.length = 0;
    at.show({ view: held("sam") });
    expect(judged[0]).toBe("ended");
  });

  // Mutation: read a view of a later hold as an interruption, so the page says
  // the reader still controls a browser somebody else now holds.
  test("a view of somebody's later hold ends the reader's at once, and names who has it now", async () => {
    const at = await mounted();
    await hold(at);
    engine.always("renew", () => "hang");
    at.show({ view: held("sam") });
    await at.pass();
    expect(drawn()).toBe(
      `Sam Lee is controlling this browser. | Take control | ${END_WORDS.unknown} | ${TAKE_HELD.theirs}`,
    );
  });
});

describe("the panels that show it", () => {
  // Mutation: never count a panel in, so a hold outlives the page it was taken on.
  test("a hold lives while a panel of its job is on the page, and is let go with the last", async () => {
    const launchId = nextLaunch();
    const at = await mounted({}, { launchId });
    const other = await mounted({}, { launchId });
    await take(at);
    for (const panel of [at, other]) panel.show({ view: held() });
    at.leave();
    await other.pass();
    expect(drawn()).toContain("You are controlling Ada's browser.");
    expect(engine.of("release")).toEqual([]);

    other.leave();
    await other.pass();
    expect(engine.of("release")).toHaveLength(1);
  });

  // Mutation: read a panel with no answer yet as a view that shows no hold.
  test("moved to another page, a hold stands while that page's panel has no answer yet", async () => {
    const launchId = nextLaunch();
    const at = await mounted({}, { launchId });
    await hold(at);
    const next = await mounted({ answered: false }, { launchId });
    at.leave();
    await next.pass();
    expect(drawn()).toBe(HELD);
    expect(engine.sent.map((sent) => sent.kind)).toEqual(["take"]);
  });

  // THE STORE HEARS EACH VIEW'S BOOT, which the person's input goes under,
  // from whichever panel's stream named it; a status answer names none, and
  // tells the store nothing (its module doc).
  //
  // Mutation: feed the store the panel's answer, or a panel's last view again
  // as a status answer comes, as if it had just arrived, though another panel's
  // newer view has overtaken it.
  test("each view's boot reaches the store, and a status answer leaves it", async () => {
    const launchId = nextLaunch();
    const store = controlOf(TURN, launchId);
    const first = await mounted({ view: { boot: "0123456789abcdef" } }, { launchId });
    expect(store.boot()).toBe("0123456789abcdef");
    const second = await mounted({}, { launchId });
    second.show({ view: { boot: "fedcba9876543210" } });
    expect(store.boot()).toBe("fedcba9876543210");
    first.show({ read: true });
    expect(store.boot()).toBe("fedcba9876543210");
  });

  // CONTROLS DRAWN LATE ARE HANDED THEIR PANEL'S LAST VIEW AS IT ARRIVED:
  // one another panel's newer view overtook before they were drawn tells the
  // store nothing.
  //
  // Mutation: tell the store a panel's view as arriving as the controls are
  // drawn.
  test("controls drawn late never let their panel's older view override a newer one", async () => {
    const launchId = nextLaunch();
    const store = controlOf(TURN, launchId);
    await mounted(
      { view: { boot: "0123456789abcdef" } },
      {
        launchId,
        // Read by another panel a second after this panel's own, before its controls are drawn.
        drawing: async () => {
          await act(() => vi.advanceTimersByTimeAsync(1_000));
          store.viewed(controlView("free"), "fedcba9876543210", performance.now());
        },
      },
    );
    expect(store.boot()).toBe("fedcba9876543210");
  });

  // Mutation: keep the form as the job changes, so one job's note goes back with
  // another's browser.
  test("another job's browser starts afresh, with no form open and no note", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    at.show({ launchId: nextLaunch(), view: {} });
    await at.pass();
    expect(drawn()).toBe("Ada has control of its browser. | Take control");
    await hold(at);
    at.press("Hand back");
    expect(note().value).toBe("");
  });
});

describe("handing the browser back", () => {
  const choice = (name: string) => screen.getByRole<HTMLInputElement>("radio", { name });
  const enter = (el: HTMLElement) =>
    act(
      () =>
        void el.dispatchEvent(
          new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }),
        ),
    );

  // WHY A PRESS IS HELD IS READ RIGHT UNDER THE PRESSES, and the held page,
  // how its picture is used first, only after it.
  //
  // Mutation: draw the held page between the presses and why one is held.
  test("why Hand back is held is read right under the presses, the held page after it", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    const parts = [...layer()!.children];
    const row = parts.findIndex((el) => el.classList.contains("browser-control-row"));
    expect(row).toBeGreaterThan(0);
    expect(parts[row + 1]?.textContent).toBe(HAND_BACK_HELD.unanswered);
    expect(parts[row + 2]?.className).toBe("browser-control-page");
    expect(parts[row + 2]?.textContent).toContain(KEYS_HELP);
  });

  // THE IDLE WARNING STANDS ABOVE THE HELD PAGE, where the other facts of
  // control stand, so it is in view wherever the picture is, never under the
  // page's text field and tabs.
  //
  // Mutation: draw the idle warning after the held page.
  test("the idle warning stands above the held page", async () => {
    const at = await mounted();
    await CONTROL_STATES["held, idle"]!(at);
    const parts = [...layer()!.children];
    const warning = parts.findIndex((el) => el.textContent?.startsWith(IDLE_TITLE));
    const page = parts.findIndex((el) => el.classList.contains("browser-control-page"));
    expect(warning).toBeGreaterThan(0);
    expect(warning).toBeLessThan(page);
  });

  // Mutation: choose Done to begin with, or send on a choice.
  test("asks what the person did, answers nothing for them, and sends nothing by an answer", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    expect(screen.getByRole("group", { name: "Hand Ada's browser back" })).toBeTruthy();
    expect([choice("Done").checked, choice("Couldn't").checked]).toEqual([false, false]);
    expect(
      screen.getByRole("button", { name: "Hand back", description: HAND_BACK_HELD.unanswered }),
    ).toBeTruthy();
    at.press("Hand back");
    at.write("Signed in.");
    enter(note());
    await at.pass();
    expect(engine.of("handBack")).toEqual([]);

    at.choose("Couldn't");
    await at.pass();
    expect(engine.of("handBack")).toEqual([]);
    expect(isHeld("Hand back")).toBe(false);
    at.press("Hand back");
    await at.pass();
    expect(engine.of("handBack").map((sent) => sent.body)).toEqual([
      expect.objectContaining({ result: "couldnt", note: "Signed in." }),
    ]);
  });

  // Mutation: leave a field unnamed, the note's purpose or count unread, its
  // bound unmarked, or the composer's send words its own.
  test("names each field, says what the note is for and how long it is, and marks one too long", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    expect(screen.getByRole("group", { name: RESULT_QUESTION })).toBeTruthy();
    expect([...note().labels].map((label) => label.textContent).join(" ")).toContain("optional");
    const describedBy = (field: HTMLElement) =>
      (field.getAttribute("aria-describedby") ?? "")
        .split(" ")
        .map((id) => document.getElementById(id)?.textContent ?? "")
        .join(" ");
    expect(describedBy(note())).toContain(NOTE_HELPER);
    expect(describedBy(note())).toContain(`0 of ${BROWSER_NOTE_MAX_CHARS} characters`);
    expect(describedBy(note())).toContain("Enter to hand back");
    expect(note().getAttribute("aria-invalid")).not.toBe("true");
    at.write("x".repeat(BROWSER_NOTE_MAX_CHARS + 1));
    expect(note().getAttribute("aria-invalid")).toBe("true");
  });

  // Mutation: hand back on any Enter, or on none.
  test("Enter in the note hands it back, and Shift+Enter does not", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    act(
      () =>
        void note().dispatchEvent(
          new KeyboardEvent("keydown", {
            key: "Enter",
            shiftKey: true,
            bubbles: true,
            cancelable: true,
          }),
        ),
    );
    await at.pass();
    expect(engine.of("handBack")).toEqual([]);
    enter(note());
    await at.pass();
    expect(engine.of("handBack").map((sent) => sent.body)).toEqual([
      expect.objectContaining({
        result: "done",
        note: expect.stringContaining("Signed in with the test account.") as string,
      }),
    ]);
  });

  // Mutation: count what was typed rather than what is sent, or cap the field.
  test("the note is counted as it is sent, and one past the bound is kept and waits", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    at.choose("Done");
    // A tab is stripped before it is sent, and a character of two units is one.
    const typed = `\t\u{1f512}${"b".repeat(BROWSER_NOTE_MAX_CHARS - 1)}`;
    at.write(typed);
    expect(noteOf(typed).left).toBe(0);
    expect(layer()!.querySelector(".crewlet-character-count")?.textContent).toContain(
      `${BROWSER_NOTE_MAX_CHARS} of ${BROWSER_NOTE_MAX_CHARS} characters`,
    );
    expect(isHeld("Hand back")).toBe(false);

    at.write(`${typed}c`);
    expect(note().value).toBe(`${typed}c`);
    expect(note().maxLength).toBe(-1);
    expect(
      screen.getByRole("button", { name: "Hand back", description: HAND_BACK_HELD.long }),
    ).toBeTruthy();
    enter(note());
    await at.pass();
    expect(engine.of("handBack")).toEqual([]);
  });

  // Mutation: trim or otherwise change what the person wrote.
  test("the note is sent as it was written, its spaces and lines kept", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    at.choose("Done");
    const written = "  Signed in.\n\nThe invoice is open.  ";
    at.write(written);
    at.press("Hand back");
    await at.pass();
    expect(engine.of("handBack").map((sent) => sent.body?.note)).toEqual([written]);
  });

  // Mutation: leave a press that does nothing while it is out, the words
  // editable, or a reason for a press nobody can make drawn under the row.
  test("while its answer is out it keeps its words and holds its presses, in every panel of the job", async () => {
    const launchId = nextLaunch();
    const at = await mounted({}, { launchId });
    const other = await mounted({}, { launchId });
    // A third panel's form open, and nothing chosen in it.
    const third = await mounted({}, { launchId });
    const answer = deferred();
    engine.answer("handBack", answer.promise);
    await CONTROL_STATES["the form, filled in"]!(at);
    for (const panel of [other, third]) panel.show({ view: held() });
    await other.pass();
    third.press("Hand back");
    at.press("Hand back");
    await at.pass();

    const [sent, unanswered] = screen.getAllByRole<HTMLTextAreaElement>("textbox");
    expect([sent!.readOnly, unanswered!.readOnly]).toEqual([true, true]);
    expect(screen.getAllByRole("radio").every((el) => (el as HTMLInputElement).disabled)).toBe(
      true,
    );
    const presses = screen
      .getAllByRole("button", { name: /^(Hand back|Keep control|Let go)$/ })
      .map((el) => [el.textContent, el.getAttribute("aria-disabled")]);
    expect(presses).toEqual([
      ["Hand back", "true"],
      ["Keep control", "true"],
      ["Hand back", "true"],
      ["Let go", "true"],
      ["Hand back", "true"],
      ["Keep control", "true"],
    ]);
    const says = [...document.querySelectorAll(".browser-control-says")].map((p) => p.textContent);
    expect(says).toEqual([
      LEAVING_NOTE_WORDS,
      `${HELD_WORDS} ${WAYS_OUT_WORDS} ${LEAVING_WORDS}`,
      LEAVING_NOTE_WORDS,
    ]);
    at.press("Hand back");
    other.press("Let go");
    third.press("Hand back");
    await at.pass();
    expect([engine.of("handBack").length, engine.of("release").length]).toEqual([1, 0]);
    answer.give(engineJson({ note: "delivered" }, 200));
    await at.pass();
    expect(screen.queryByRole("textbox")).toBeNull();
  });

  // Mutation: close or clear the form on a refusal.
  test("refused, says why, keeps every word, and can be sent again", async () => {
    const at = await mounted();
    await CONTROL_STATES["the hand-back refused"]!(at);
    expect(drawn()).toContain("The engine says unavailable.");
    expect(choice("Done").checked).toBe(true);
    const written = note().value;
    expect(written).not.toBe("");
    at.press("Hand back");
    await at.pass();
    const [, again] = engine.of("handBack");
    expect(again?.body).toMatchObject({ result: "done", note: written });
  });

  // Mutation: keep a refusal under the row for the rest of the hold.
  test("a refusal is put away by the person's next press", async () => {
    const at = await mounted();
    await CONTROL_STATES["the hand-back refused"]!(at);
    at.press("Keep control");
    expect(drawn()).not.toContain("The engine says unavailable.");
    await at.pass(120_000);
    at.press("Hand back");
    expect(drawn()).not.toContain("The engine says unavailable.");
  });

  // Mutation: forget what was written when the person goes back to the browser.
  test("Keep control closes the form and keeps what it says", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    const written = note().value;
    at.press("Keep control");
    expect(buttons()).toEqual(["Hand back", "Let go"]);
    expect(screen.queryByRole("textbox", { name: NOTE_LABEL })).toBeNull();
    at.press("Hand back");
    expect(note().value).toBe(written);
    expect(choice("Done").checked).toBe(true);
    expect(engine.of("handBack")).toEqual([]);
  });

  // Mutation: keep the last hold's answer, or its form open, for the next take.
  test("a later take's form opens only when asked, with no answer chosen", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    at.choose("Couldn't");
    endsAtTheNextRenewal("lapsed");
    await at.pass(TAKEN.renew_every_ms);
    at.show({ view: {} });
    await hold(at);
    expect(buttons()).toEqual(["Hand back", "Let go"]);
    at.press("Hand back");
    expect(anyChosen()).toBe(false);
  });
});

describe("dictating the note", () => {
  /** Passes the page's clock a step at a time, as the transport's words come. */
  const listen = async (at: Driven) => {
    for (let step = 0; step < 10; step++) await at.pass(200);
  };
  beforeAll(async () => {
    await preloadDictation();
  });
  beforeEach(() => {
    const transport = fakeTransport({
      script: ["Signed in with the test account."],
      pace: 20,
      loop: false,
      flushDelay: 10,
    });
    dictation.source = { transport, microphone: fakeMicrophone() };
  });

  // Mutation: let Hand back send the note while words are still being dictated
  // into it, which the note it sends would leave out.
  test("Hand back waits while words are dictated, and sends them once accepted", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    at.choose("Done");
    await act(async () => button("Dictate").click());
    await listen(at);
    expect(
      screen.getByRole("button", { name: "Hand back", description: HAND_BACK_HELD.dictating }),
    ).toBeTruthy();
    expect(drawn()).toContain(HAND_BACK_HELD.dictating);
    at.press("Hand back");
    await at.pass();
    expect(engine.of("handBack")).toEqual([]);

    await act(async () => button("Accept dictation").click());
    await listen(at);
    expect(isHeld("Hand back")).toBe(false);
    at.press("Hand back");
    await at.pass();
    expect(engine.of("handBack").map((sent) => sent.body?.note)).toEqual([
      expect.stringContaining("Signed in with the test account."),
    ]);
  });

  // Mutation: leave the microphone working while the hand-back is out.
  test("the microphone is held while the hand-back is out", async () => {
    const at = await mounted();
    await CONTROL_STATES["the hand-back out"]!(at);
    expect(
      screen.getByRole("button", { name: "Dictate", description: HANDING_WORDS }),
    ).toBeTruthy();
  });
});

describe("how control ended", () => {
  // Mutation: draw no words for an end, say one the person asked for as news,
  // or one they did not ask for as a warning.
  test.each([...BROWSER_CONTROL_ENDS])("an end the engine calls %s is said", async (end) => {
    const at = await mounted();
    await hold(at);
    endsAtTheNextRenewal(end);
    await at.pass(TAKEN.renew_every_ms);
    expect(drawn()).toContain(endedWords(end, null, TAKEN));
    const asked = end === "released" || end === "handed_back";
    expect(layer()!.querySelector(".crewlet-callout") === null).toBe(asked);
    expect(layer()!.querySelector(".crewlet-callout--info") === null).toBe(asked);
  });

  test.each<[ControlEnd, () => void, (at: Driven) => Promise<unknown>]>([
    ["unheld", () => endsAtTheNextRenewal(""), hold],
    ["signed_out", () => engine.answer("renew", refusal(401, "sign_in_required")), hold],
    ["missed", () => {}, async (at) => CONTROL_STATES["missed"]!(at)],
  ])("an end read off another answer, %s, is said", async (end, answers, reach) => {
    answers();
    const at = await mounted();
    await reach(at);
    await at.pass(TAKEN.renew_every_ms);
    expect(drawn()).toContain(endedWords(end, null, TAKEN));
    expect(drawn()).toContain(endedTitle(end, null) ?? "");
  });

  // Mutation: say a note reached the agent whatever became of it, drop the
  // words of one that did not, or label them as another fate's.
  test.each<[NoteFate, ControlEnd, () => Response]>([
    ["delivered", "handed_back", () => engineJson({ note: "delivered" }, 200)],
    ["undelivered", "handed_back", () => engineJson({ note: "undelivered" }, 200)],
    ["unknown", "handed_back", () => engineJson({ note: "unknown" }, 200)],
    ["not_delivered", "lapsed", () => refusal(409, "control_not_held", { ended_by: "lapsed" })],
    ["shown_to_nobody", "revoked", () => refusal(403, "forbidden")],
  ])(
    "a note %s is said to be, with its words where they did not arrive",
    async (fate, end, answer) => {
      const at = await mounted();
      await CONTROL_STATES["the form, filled in"]!(at);
      const written = note().value;
      engine.answer("handBack", answer());
      at.press("Hand back");
      await at.pass();
      expect(drawn()).toContain(`${endedTitle(end, fate) ?? ""}${endedWords(end, fate, TAKEN)}`);
      const lost = fate !== "delivered";
      expect(layer()!.querySelector(".crewlet-callout--warning") !== null).toBe(lost);
      const label = fate === "unknown" ? NOTE_KEPT.unknown : NOTE_KEPT.lost;
      expect(kept()).toEqual(lost ? [[label, written]] : []);
    },
  );

  // Mutation: drop a note whose hand-back may have reached the agent because
  // its writer let go once no answer came.
  test("a note sent with no answer back stays on the page after Let go, and goes into the next hand-back", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    const written = note().value;
    engine.always("handBack", () => "offline");
    at.press("Hand back");
    await at.pass(TAKEN.ttl_ms);
    at.press("Keep control");
    at.press("Let go");
    await at.pass();
    expect(drawn()).toContain(
      `${endedTitle("released", "unknown")}${endedWords("released", "unknown", TAKEN)}`,
    );
    expect(kept()).toEqual([[NOTE_KEPT.unknown, written]]);
    at.show({ view: {} });
    await hold(at);
    at.press("Hand back");
    expect(note().value).toBe(written);
  });

  // Mutation: draw a kept note only beside the end that left it, so the next
  // press takes it off the page, or keep it once a form has it.
  test("a note the agent never got stays on the page until a hand-back's form opens with it", async () => {
    const at = await mounted();
    await CONTROL_STATES["lapsed, a note unsent"]!(at);
    const unsent = kept();
    expect(unsent).toEqual([[NOTE_KEPT.unsent, expect.stringContaining("Signed in")]]);
    expect(drawn()).toContain(KEPT_NEXT.it);

    // Asked and called off, refused, and with somebody else holding the
    // browser, it stays.
    at.press("Take control");
    expect(kept()).toEqual(unsent);
    at.press("Cancel");
    expect(kept()).toEqual(unsent);
    engine.answer("take", refusal(409, "control_unavailable", { message: "Its box is too old." }));
    await take(at);
    expect(drawn()).toContain("Its box is too old.");
    expect(kept()).toEqual(unsent);
    at.show({ view: held("sam") });
    expect(kept()).toEqual(unsent);
    at.show({ view: {} });
    await hold(at);
    expect(kept()).toEqual(unsent);

    at.press("Hand back");
    expect(note().value).toBe(unsent[0]![1]);
    expect(kept()).toEqual([]);
    expect(anyChosen()).toBe(false);
    at.choose("Done");
    at.press("Hand back");
    await at.pass();
    at.show({ view: {} });
    await hold(at);
    at.press("Hand back");
    expect(note().value).toBe("");
  });

  // Mutation: label the note being written as the one a hand-back carried, or
  // a note never sent as one that was.
  test("each note kept is labelled with what became of it", async () => {
    // A hand-back whose answers were lost, its note changed in the form after.
    const at = await mounted();
    await CONTROL_STATES["lapsed, a lost note and one unsent"]!(at);
    expect(kept()).toEqual([
      [NOTE_KEPT.lost, expect.stringContaining("Signed in")],
      [NOTE_KEPT.unsent, "A second thought, never sent."],
    ]);
    expect(drawn()).toContain(KEPT_NEXT.unsent);
    cleanup();

    // Handed back with no note, its answer lost, and a note written after.
    const later = await mounted();
    await CONTROL_STATES["the form"]!(later);
    later.choose("Done");
    engine.always("handBack", () => "offline");
    later.press("Hand back");
    await later.pass(TAKEN.ttl_ms);
    later.write("Written after.");
    endsAtTheNextRenewal("lapsed");
    await later.pass(TAKEN.renew_every_ms);
    expect(kept()).toEqual([[NOTE_KEPT.unsent, "Written after."]]);
  });

  // Mutation: keep the box's words as typed rather than as a hand-back carries
  // them, so the note sent is kept twice, or a blank box is kept as a note.
  test("a note is kept once, as a hand-back carries it, and a blank one not at all", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    at.choose("Done");
    // A pasted tab, which a hand-back strips, and a last line feed.
    at.write("Signed in with the test account.\tThe invoice page is open.\n");
    engine.always("handBack", () => "offline");
    at.press("Hand back");
    await at.pass(TAKEN.ttl_ms);
    endsAtTheNextRenewal("lapsed");
    await at.pass(TAKEN.renew_every_ms);
    expect(kept()).toEqual([
      [NOTE_KEPT.lost, "Signed in with the test account.The invoice page is open."],
    ]);
    cleanup();

    const blank = await mounted();
    await CONTROL_STATES["the form"]!(blank);
    blank.write(" \n\t\n ");
    endsAtTheNextRenewal("lapsed");
    await blank.pass(TAKEN.renew_every_ms);
    expect(drawn()).toContain(endedWords("lapsed", null, TAKEN));
    expect(kept()).toEqual([]);
  });

  // Mutation: show a note its writer chose not to send as one that was lost.
  test("a note its writer let go without is neither shown nor sent later", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    at.press("Keep control");
    at.press("Let go");
    await at.pass();
    expect(kept()).toEqual([]);
    at.show({ view: {} });
    await hold(at);
    at.press("Hand back");
    expect(note().value).toBe("");
  });

  // Mutation: tell a person whose hold ended with the agent's job that the
  // agent gets its browser back.
  test("a hold that ended with the job says nothing of the agent getting it back", async () => {
    const at = await mounted();
    await hold(at);
    engine.answer("renew", refusal(409, "not_running"));
    await at.pass(TAKEN.renew_every_ms);
    expect(drawn()).toBe(`Take control | ${END_WORDS.job_ended} | ${TAKE_HELD.refused}`);
  });
});

describe("where focus goes", () => {
  // Mutation: leave focus on the press, which a repeated Enter presses again, or
  // land it on Take once control has ended.
  test("a press moves it to what its state asks next", async () => {
    const at = await mounted();
    at.press("Take control");
    expect(focused()).toBe(screen.getByRole("group", { name: "Take control of Ada's browser?" }));
    at.press("Cancel");
    expect(focused()).toBe(button("Take control"));
    await take(at);
    expect(focused()).toBe(button("Take control"));
    at.show({ view: held() });
    await at.pass();
    // The press it was on is the one that goes on from here.
    expect(focused()).toBe(button("Hand back"));
    at.press("Hand back");
    expect(focused()).toBe(screen.getByRole("radio", { name: "Done" }));
    at.press("Keep control");
    expect(focused()).toBe(button("Hand back"));
    at.press("Let go");
    expect(focused()).toBe(layer());
  });

  // Mutation: focus the first answer whatever was chosen.
  test("a form opened again is entered at the answer already given", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form"]!(at);
    at.choose("Couldn't");
    at.press("Keep control");
    at.press("Hand back");
    expect(focused()).toBe(screen.getByRole("radio", { name: "Couldn't" }));
  });

  // Mutation: land focus on every change, whoever made it.
  test("a state that changes by itself leaves it where the person has it", async () => {
    const at = await mounted();
    await take(at);
    const elsewhere = button("Stop watching");
    act(() => elsewhere.focus());
    at.show({ view: held() });
    await at.pass();
    expect(buttons()).toEqual(["Hand back", "Let go"]);
    expect(focused()).toBe(elsewhere);
    await at.pass(TAKEN.idle_warn_ms);
    endsAtTheNextRenewal("lapsed");
    await at.pass(TAKEN.renew_every_ms);
    expect(drawn()).toContain(endedWords("lapsed", null, TAKEN));
    expect(focused()).toBe(elsewhere);
  });

  // Mutation: let the browser drop focus on the body as its control goes.
  test("a control that goes with its state hands it to the controls, not the page", async () => {
    const at = await mounted();
    await CONTROL_STATES["the form, filled in"]!(at);
    act(() => note().focus());
    endsAtTheNextRenewal("idle");
    await at.pass(TAKEN.renew_every_ms);
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(focused()).toBe(layer());
  });

  // Mutation: scroll on a change nobody pressed for, or keep what a press asks
  // out of view, Cancel's among them.
  test("a press scrolls what it asks into view, and a change by itself scrolls nothing", async () => {
    const focusing = vi.spyOn(HTMLElement.prototype, "focus");
    /** Whether each landing since the last look kept the page where it was. */
    const still = () => {
      const landed = focusing.mock.calls.flatMap(([options]) =>
        options ? [options.preventScroll] : [],
      );
      focusing.mockClear();
      return landed;
    };
    const at = await mounted();
    at.press("Take control");
    expect(still()).toEqual([false]);
    // The warning folds away above the Take it hands focus to.
    at.press("Cancel");
    expect([still(), focused()]).toEqual([[false], button("Take control")]);
    at.press("Take control");
    still();
    at.press("Take control");
    await at.pass();
    expect(still()).toEqual([false]);
    at.press("Cancel");
    await at.pass();
    expect([still(), focused()]).toEqual([[false], layer()]);

    at.show({ view: {} });
    await CONTROL_STATES["the form, filled in"]!(at);
    act(() => note().focus());
    still();
    endsAtTheNextRenewal("idle");
    await at.pass(TAKEN.renew_every_ms);
    expect(still()).toEqual([true]);
  });
});

describe("what is heard", () => {
  // Mutation: say a figure that only counts, or a fact again because another
  // came true.
  test("each change is said once as it happens", async () => {
    const answer = deferred();
    engine.answer("take", answer.promise);
    const at = await mounted();
    const said = [heard()];
    const listening = new MutationObserver(() => said.push(heard()));
    listening.observe(within(layer()!).getByRole("status"), {
      childList: true,
      characterData: true,
      subtree: true,
    });
    await take(at);
    await at.pass(5_000);
    answer.give(engineJson(TAKEN, 202));
    await at.pass(5_000);
    at.show({ view: held() });
    await at.pass(TAKEN.idle_warn_ms);
    // Counting down says nothing more.
    await at.pass(30_000);
    at.show({ view: { control: controlView("taking", { holder: "jane" }) } });
    await at.pass();
    at.show({ view: held() });
    await at.pass();
    at.press("Let go");
    await at.pass();
    at.show({ view: {} });
    await at.pass();
    listening.disconnect();
    expect(said.filter((words) => words !== "")).toEqual([
      "You are taking control of Ada's browser.",
      "Waiting for the agent's current action to end.",
      "You are controlling Ada's browser.",
      "You have not used the browser for 4 minutes. Control ends in a minute unless you do.",
      `Your control of Ada's browser is interrupted. ${SUSPENDED_WORDS}`,
      "You are controlling Ada's browser.",
      "You let go of the browser.",
      "Ada has control of its browser.",
    ]);
  });

  // Mutation: say what was true as the panel's first answer arrives.
  test("nothing is said as the first answer arrives, and the next change is", async () => {
    const at = await mounted({ answered: false });
    expect(layer()).toBeNull();
    at.show({ answered: true });
    expect(drawn()).toBe("Ada has control of its browser. | Take control");
    expect(heard()).toBe("");
    at.show({ view: held("sam") });
    expect(heard()).toBe("Sam Lee is controlling this browser.");
  });

  // Mutation: fill the region again with a fact still true as another goes,
  // which says it again.
  test("a fact going empties the region rather than say again what is still true", async () => {
    const at = await mounted();
    await hold(at);
    endsAtTheNextRenewal("idle");
    at.show({ view: { control: controlView("free") } });
    await at.pass();
    expect(heard()).toBe(`${endedWords("idle", null, TAKEN)} Ada has control of its browser.`);
    at.press("Take control");
    expect(heard()).toBe("");
  });

  // Mutation: warn of idling again as what is left counts down, or never again
  // as the form opens, which changes what to do before its end.
  test("the idle warning is said as it comes and as the hand-back's form opens", async () => {
    const at = await mounted();
    await CONTROL_STATES["held, idle"]!(at);
    expect(heard()).toBe(
      "You have not used the browser for 4 minutes. Control ends in a minute unless you do.",
    );
    await at.pass(30_000);
    at.press("Hand back");
    expect(heard()).toBe(
      "You have not used the browser for 4 minutes. Control ends in less than a minute: hand it back before then.",
    );
  });

  // A HOLD'S START IS SAID WHOLE: what the held page says comes a layout pass
  // after the hold is drawn, and said alone then, it would take the place of
  // who has the browser before a screen reader read it.
  //
  // Mutation: let the region say the layer's facts before the page's are in.
  test("a hold that starts with news of the page says it with who has the browser", async () => {
    const at = await mounted();
    await take(at);
    at.show({ live: false });
    at.show({ view: held() });
    await at.pass();
    expect(heard()).toBe(`You are controlling Ada's browser. ${PAUSED_WORDS.blind}`);
  });

  // A CHANGE IS SAID WHOLE: the held page's facts of it come a layout pass
  // after the layer's, and said apart, the page's going or coming back would
  // take the layer's news away before a screen reader read it.
  //
  // Mutation: let the region say the layer's facts before the page's of the
  // same change are in.
  const asking = CONTROL_STATES["held, a page asks to confirm"]!;
  const handBack = (answer: Answer) => async (at: Driven) => {
    at.press("Hand back");
    at.choose("Done");
    engine.answer("handBack", answer);
    at.press("Hand back");
    await at.pass();
  };
  test.each<[string, (at: Driven) => void | Promise<void>, (at: Driven) => Promise<void>, string]>([
    [
      "interrupted, the picture not live",
      async (at) => {
        await hold(at);
        at.show({ live: false });
        await at.pass();
      },
      async (at) => {
        at.show({ view: { control: controlView("taking", { holder: "jane" }) } });
        await at.pass();
      },
      `Your control of Ada's browser is interrupted. ${SUSPENDED_WORDS}`,
    ],
    ["the hand-back out, the page asking", asking, handBack("hang"), HANDING_WORDS],
    [
      "not seen, the page asking",
      asking,
      async (at) => {
        at.show({ stop: { code: "superseded" }, again: PANEL_ACTIONS.here, live: false });
        await at.pass();
      },
      `${UNSEEN_TITLE}. ${unseenWords(PANEL_ACTIONS.here)}`,
    ],
    [
      "the hand-back refused, the page asking",
      asking,
      handBack(refusal(503, "unavailable")),
      `The engine says unavailable. ${DIALOG_TITLES.confirm}. ${ASK_HEARD}`,
    ],
  ])("%s: the layer's news is said with the page's", async (_name, before, change, words) => {
    const at = await mounted();
    await before(at);
    await change(at);
    expect(heard()).toBe(words);
  });

  // Mutation: raise a refusal as an alert, or leave one of these unsaid.
  test.each([
    ["taking, late", `${ARMING_TITLE}. ${ARMING_WORDS}`],
    ["held, not seen", `${UNSEEN_TITLE}. ${unseenWords(PANEL_ACTIONS.here)}`],
    ["the hand-back out", HANDING_WORDS],
    ["the hand-back refused", "The engine says unavailable."],
  ])("%s: said as it comes, politely, by the one region", async (state, words) => {
    const at = await mounted();
    await CONTROL_STATES[state]!(at);
    expect(heard()).toBe(words);
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("in every state", () => {
  // Mutation: make Take the primary press before it is asked, never, or once
  // control has ended.
  test("Take is a plain press until it is asked, and again once control has ended", async () => {
    const at = await mounted();
    const primary = () => button("Take control").classList.contains("crewlet-btn--primary");
    expect(primary()).toBe(false);
    at.press("Take control");
    expect(primary()).toBe(true);
    await take(at);
    at.show({ view: held() });
    await at.pass();
    at.press("Let go");
    await at.pass();
    expect(primary()).toBe(false);
  });

  // Mutation: a role of dialog, a form, a second primary action, a part drawn
  // outside the panel, or anything between who has the browser and the row but
  // what a press asks. The page outline holds nothing at all: a part drawn
  // outside the panel's private root need hold no word of the browser's to be
  // a leak, since a press, an option or a tab's title is named by its words.
  test.each(Object.entries(CONTROL_STATES))("%s", async (_name, reach) => {
    const at = await mounted();
    await reach(at);
    await at.pass();
    const controls = document.querySelector<HTMLElement>(".browser-control-layer")!;
    // Inline, named, and no dialog: one covers the page and ends the stream.
    expect(controls.getAttribute("aria-label")).toMatch(/^Control of .+'s browser$/);
    expect(
      document.querySelectorAll("dialog, form, [role$=dialog], [aria-modal], [popover]"),
    ).toHaveLength(0);
    // One primary action, in a row of two at most, first.
    const row = [...controls.querySelectorAll(".browser-control-row button")];
    const primary = [...controls.querySelectorAll(".crewlet-btn--primary")];
    expect(row.length).toBeLessThanOrEqual(2);
    expect(primary.every((el) => el === row[0])).toBe(true);
    // Who has it is the first line, then what a press asks, then the row: nothing
    // the engine says stands above it, so none of it moves a button.
    const parts = [...controls.children].map((el) => el.className);
    expect(parts.indexOf("browser-control-who")).toBeLessThanOrEqual(0);
    if (row.length > 0) {
      const above = parts.slice(0, parts.indexOf("browser-control-row"));
      expect(above).toEqual(["browser-control-who", "browser-control-ask"].slice(0, above.length));
    }
    // Inside the panel's private root, and nowhere else on the page.
    const panel = controls.closest("[data-assistant-private]")!;
    expect(panel.className).toBe("browser-panel");
    expect(buildPageView(document.body, speaking)).toEqual({ nodes: [] });
    expect(within(controls).getAllByRole("status")).toHaveLength(1);
  });
});
