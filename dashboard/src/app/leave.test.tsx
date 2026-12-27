/**
 * Leaving an entry that holds work nobody could bring back.
 *
 * What these protect: while a leave guard holds, every move to another entry
 * is put to it first (a push from code, a link, Back, Forward), a held move
 * is undone at once and made again only when the guard says to leave, a
 * replace is never held because it stays on the entry, and a reload or a
 * closed tab is asked about while anything holds. Back cannot be prevented,
 * only undone, so these drive the real history the way a browser does.
 */

import { act, cleanup, fireEvent, render } from "@testing-library/react";
import { useEffect } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import {
  Router,
  useLeaveGuard,
  useNavigator,
  useRoute,
  useUnloadGuard,
  type LeaveGuard,
  type Navigator,
} from "./router.tsx";

let nav: Navigator | null = null;
let shown = "";

/** A guard that holds every move and keeps the last `leave` it was handed. */
function holdAll(): { guard: LeaveGuard; asked: string[]; leave: () => void } {
  const probe = {
    asked: [] as string[],
    leave: () => {},
    guard: ((to, leave) => {
      probe.asked.push(to.hash);
      probe.leave = leave;
      return true;
    }) as LeaveGuard,
  };
  return probe;
}

function Probe({ guard, unload = false }: { guard: LeaveGuard | null; unload?: boolean }) {
  nav = useNavigator();
  shown = useRoute().hash;
  useLeaveGuard(guard);
  useUnloadGuard(unload);
  return null;
}

function mount(guard: LeaveGuard | null, unload = false) {
  const ui = (g: LeaveGuard | null, u: boolean) => (
    <Router>
      <Probe guard={g} unload={u} />
    </Router>
  );
  const view = render(ui(guard, unload));
  return { rerender: (g: LeaveGuard | null, u = false) => view.rerender(ui(g, u)) };
}

/**
 * Runs every history traversal the page has queued, and every one those
 * queue in turn: a held move is two (the move, then the undo its guard asks
 * for from inside the move's own `popstate`), and agreeing to it is one more.
 * jsdom queues each traversal, and the events it fires, as a task on
 * `setImmediate`, which these cases fake: so when this returns, every move
 * still to come has arrived, which no wait on the real clock can promise of a
 * machine under load. React's scheduler is untouched (it kept the runtime's
 * `setImmediate` when it loaded), and the renders the events cause land
 * inside the `act`.
 */
function traverse() {
  act(() => {
    vi.runAllTimers();
  });
}

/**
 * Asserts that the page shows `hash` and the history agrees, once every
 * traversal queued so far has run (see [traverse]): an undo that was still
 * to come would have moved the page off it.
 */
function settleOn(hash: string) {
  traverse();
  expect(location.hash).toBe(hash);
  expect(shown).toBe(hash);
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setImmediate", "clearImmediate"] });
  history.replaceState(null, "", "#/company/org");
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  nav = null;
  history.replaceState(null, "", "#/");
});

test("a push from code waits for the guard, and leave makes it", () => {
  const probe = holdAll();
  mount(probe.guard);
  act(() => nav!.to(["company", "org", "roster"]));
  expect(probe.asked).toEqual(["#/company/org/roster"]);
  expect(location.hash).toBe("#/company/org");
  expect(shown).toBe("#/company/org");
  act(() => probe.leave());
  expect(location.hash).toBe("#/company/org/roster");
  expect(shown).toBe("#/company/org/roster");
  // A section is a push too.
  act(() => nav!.section("view", "table"));
  expect(probe.asked).toEqual(["#/company/org/roster", "#/company/org/roster?view=table"]);
  expect(location.hash).toBe("#/company/org/roster");
});

test("a replace stays on the entry, so no guard is asked", () => {
  const probe = holdAll();
  mount(probe.guard);
  act(() => nav!.filter({ unit: "Sales" }));
  expect(probe.asked).toEqual([]);
  expect(location.hash).toBe("#/company/org?unit=Sales");
});

test("Back and Forward are undone while held, and leave makes each", () => {
  const view = mount(null);
  act(() => nav!.to(["company", "org", "roster"]));
  act(() => nav!.to(["live", "executors"]));
  const probe = holdAll();
  view.rerender(probe.guard);

  act(() => history.back());
  traverse();
  expect(probe.asked).toEqual(["#/company/org/roster"]);
  // Undone: the page never showed the entry it was asked about.
  settleOn("#/live/executors");

  act(() => probe.leave());
  settleOn("#/company/org/roster");

  act(() => history.forward());
  traverse();
  expect(probe.asked).toEqual(["#/company/org/roster", "#/live/executors"]);
  settleOn("#/company/org/roster");
  act(() => probe.leave());
  settleOn("#/live/executors");
});

// A link is an entry the browser makes itself, with no place stamped on it:
// it is the one after the entry the reader was on, and undone like Back.
test("a link is held and undone, and leave follows it", () => {
  const probe = holdAll();
  mount(probe.guard);
  const link = document.createElement("a");
  link.href = "#/company/integrations";
  document.body.appendChild(link);
  try {
    fireEvent.click(link);
    traverse();
    expect(probe.asked).toEqual(["#/company/integrations"]);
    settleOn("#/company/org");
    act(() => probe.leave());
    settleOn("#/company/integrations");
  } finally {
    link.remove();
  }
});

// THE ANSWER CAN COME BEFORE THE UNDO: the question is drawn as the move is held,
// and the page is on the entry it went to until the undo arrives. An agreed Back
// that is counted from there goes two entries back, and an agreed link nowhere.
// Mutation: make the agreed move at once, whatever is still being undone.
test.each([
  ["from inside the question", true],
  ["before the undo has arrived", false],
])("a move agreed to %s is made once it is undone", (_, atOnce) => {
  const view = mount(null);
  act(() => nav!.to(["company", "org", "roster"]));
  act(() => nav!.to(["live", "executors"]));
  const probe = holdAll();
  view.rerender((to, leave) => {
    probe.guard(to, leave);
    if (atOnce) leave();
    return true;
  });
  /** Runs `move` up to its question, and agrees there. */
  const agreed = (move: () => void) => {
    const asked = probe.asked.length;
    act(move);
    for (let i = 0; i < 10 && probe.asked.length === asked; i++) {
      act(() => {
        vi.advanceTimersToNextTimer();
      });
    }
    if (!atOnce) act(() => probe.leave());
  };

  agreed(() => history.back());
  expect(probe.asked).toEqual(["#/company/org/roster"]);
  settleOn("#/company/org/roster");

  agreed(() => {
    location.hash = "#/company/integrations";
  });
  expect(probe.asked).toEqual(["#/company/org/roster", "#/company/integrations"]);
  settleOn("#/company/integrations");

  // AND THE NEXT MOVE IS ASKED ABOUT AGAIN: one agreement makes one move.
  act(() => history.back());
  traverse();
  expect(probe.asked.at(-1)).toBe("#/company/org/roster");
  expect(probe.asked).toHaveLength(3);
});

// BACK PRESSED AGAIN BEFORE THE FIRST IS UNDONE: the undo then lands one entry
// short. jsdom never lets a move overtake one that is queued, so this case keeps
// the undo back until the second press has arrived.
// Mutation: ignore every move until the page is where the undo was to take it.
test("a second Back that comes before the undo is undone with the first", () => {
  const view = mount(null);
  act(() => nav!.to(["company", "org", "roster"]));
  act(() => nav!.to(["live", "executors"]));
  const probe = holdAll();
  view.rerender(probe.guard);
  const undos: number[] = [];
  const go = vi.spyOn(history, "go").mockImplementation((step = 0) => {
    undos.push(step);
  });
  act(() => history.back());
  traverse();
  act(() => history.back());
  traverse();
  expect(location.hash).toBe("#/company/org");
  expect(undos).toEqual([1]);
  go.mockRestore();
  act(() => history.go(undos[0]));
  settleOn("#/live/executors");
  expect(probe.asked).toEqual(["#/company/org/roster"]);
  act(() => probe.leave());
  settleOn("#/company/org/roster");
});

// A SCREEN MAY NOTE WHERE ITS READER IS at any moment, which gives the router a
// new address for the entry it stands on.
// Mutation: call the move undone only at the address the entry had.
test("a place noted before the undo does not keep later moves from being asked about", () => {
  const view = mount(null);
  act(() => nav!.to(["company", "org", "roster"]));
  act(() => nav!.to(["live", "executors"]));
  const probe = holdAll();
  view.rerender((to, leave) => {
    nav!.note({ at: "3" });
    return probe.guard(to, leave);
  });
  act(() => history.back());
  settleOn("#/live/executors");
  act(() => history.back());
  settleOn("#/live/executors");
  expect(probe.asked).toHaveLength(2);
});

test("a guard that lets a move go is not in its way, and no guard holds nothing", () => {
  const asked: string[] = [];
  const view = mount((to) => {
    asked.push(to.hash);
    return false;
  });
  act(() => nav!.to(["company", "org", "roster"]));
  expect(asked).toEqual(["#/company/org/roster"]);
  expect(shown).toBe("#/company/org/roster");
  view.rerender(null);
  act(() => history.back());
  settleOn("#/company/org");
  expect(asked).toEqual(["#/company/org/roster"]);
});

// TWO ENTRIES OF ONE ADDRESS, as a link to the page it is on makes them: a
// browser fires one event for the move between them, where any other has two.
// Mutation: leave the undo standing that a move nobody held had no use for.
test("a move between two entries of one address is followed, and so is the next", () => {
  mount(null);
  act(() => nav!.to(["company", "org", "roster"]));
  act(() => nav!.to(["company", "org", "roster"]));
  act(() => history.back());
  settleOn("#/company/org/roster");
  act(() => history.back());
  settleOn("#/company/org");
});

// An editor's question is asked over the builder's: the guard that began to
// hold last is asked first, and agreeing to it asks the next one down, so an
// editor that lets its form go never also lets the builder's work go unasked.
test("the guard that began to hold last is asked first, and every guard before the move", () => {
  const outer = holdAll();
  const inner = holdAll();
  function Nested({ holding }: { holding: boolean }) {
    nav = useNavigator();
    shown = useRoute().hash;
    useLeaveGuard(outer.guard);
    return <Inner holding={holding} />;
  }
  function Inner({ holding }: { holding: boolean }) {
    useLeaveGuard(holding ? inner.guard : null);
    return null;
  }
  const ui = (holding: boolean) => (
    <Router>
      <Nested holding={holding} />
    </Router>
  );
  const view = render(ui(false));
  view.rerender(ui(true));
  act(() => nav!.to(["company", "org", "roster"]));
  expect(inner.asked).toEqual(["#/company/org/roster"]);
  expect(outer.asked).toEqual([]);
  act(() => inner.leave());
  expect(outer.asked).toEqual(["#/company/org/roster"]);
  expect(shown).toBe("#/company/org");
  act(() => outer.leave());
  expect(shown).toBe("#/company/org/roster");
});

test("a reload or a closed tab asks while a leave or an unload guard holds, and only then", () => {
  const unload = () => {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
  };
  const view = mount(null);
  expect(unload()).toBe(false);
  view.rerender(holdAll().guard);
  expect(unload()).toBe(true);
  view.rerender(null, true);
  expect(unload()).toBe(true);
  view.rerender(null, false);
  expect(unload()).toBe(false);
});

// LISTENING ONLY WHILE SOMETHING HOLDS: some browsers keep a page with a
// `beforeunload` listener out of their back-forward cache, which would have
// every dashboard screen load from scratch on a Back from another site.
test("the page listens for a reload only while something holds work", () => {
  const added = vi.spyOn(window, "addEventListener");
  const removed = vi.spyOn(window, "removeEventListener");
  const unloads = (spy: typeof added) =>
    spy.mock.calls.filter(([type]) => type === "beforeunload").length;
  try {
    const view = mount(null);
    expect(unloads(added)).toBe(0);
    view.rerender(holdAll().guard, true);
    expect(unloads(added)).toBe(1);
    view.rerender(null, false);
    expect(unloads(removed)).toBe(1);
  } finally {
    added.mockRestore();
    removed.mockRestore();
  }
});

// A SCREEN MAY NAVIGATE IN ITS OWN FIRST EFFECT, which React runs before the
// router's. After a reload the entry stands wherever the session had got to,
// so the move takes its place from the entry, not from a router that has yet
// to adopt it: stamped with another place, every Back after it would be
// undone in the wrong direction.
test("a move made before the router adopts its entry keeps the entry's place", () => {
  // A router that has stood on the session's first entry, as a fresh page's has.
  history.replaceState(null, "", "#/");
  render(<Router>{null}</Router>);
  cleanup();

  history.replaceState({ crewletIndex: 3 }, "", "#/company/org");
  function Early() {
    const navigator = useNavigator();
    useEffect(() => navigator.filter({ unit: "Sales" }), [navigator]);
    return null;
  }
  render(
    <Router>
      <Early />
      <Probe guard={null} />
    </Router>,
  );
  expect(location.hash).toBe("#/company/org?unit=Sales");
  expect((history.state as { crewletIndex?: unknown }).crewletIndex).toBe(3);
  act(() => nav!.to(["company", "org", "roster"]));
  expect((history.state as { crewletIndex?: unknown }).crewletIndex).toBe(4);
});
