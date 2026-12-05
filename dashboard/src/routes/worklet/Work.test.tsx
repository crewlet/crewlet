/**
 * What a tracker row and a board card CLAIM, and the wrong form of each.
 *
 * Every case here is a rendering that, drawn wrong, says something true about
 * a different task: a card with no blocked mark is a card somebody picks up, a
 * calendar chip on the wrong side of midnight is a deadline nobody set, and a
 * column footer that counts rows rather than the whole set tells a lead their
 * backlog is fifty items long.
 *
 * The components take an `href` and an `onOpen` rather than reaching for a
 * router, so every one of them renders here with no routing context — which is
 * also why the board can be drawn inside a peek panel.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { AppAnnouncer } from "~/app/announcer.tsx";
import { afterEach, expect, test, vi } from "vitest";
import { Work } from "./Work.tsx";
import { patchedHref } from "./ItemsView.tsx";
import { Board } from "./shapes/Board.tsx";
import { CalendarView } from "./shapes/Calendar.tsx";
import { WorkCard, PriorityMark, StatusMark, type RowChrome } from "~/components/work.tsx";
import { RowList } from "~/components/workGrid.tsx";
import { Router } from "~/app/router.tsx";
import { useClient, useConnection, useOrg } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { calendarWeeks, dayKey, dayLabel, filterPatchForGroup } from "~/lib/work.ts";
import type { QueryName, WorkGroup, WorkProjectRow, WorkSummary } from "~/protocol/index.ts";
import { installWindow } from "~/testing.tsx";
import { withDerived } from "~/test/org.ts";
import { settled } from "~/test/settle.ts";

/**
 * THE AGENTS PUSH, which the list reads for the turn running on each card:
 * empty, as no seat is working, unless a case pushes the seats' rows.
 */
const agentsPush = vi.hoisted(() => {
  let rows: unknown[] = [];
  const heard = new Set<() => void>();
  return {
    rows: () => rows,
    push: (next: unknown[]) => {
      rows = next;
      for (const fn of heard) fn();
    },
    subscribe: (fn: () => void) => {
      heard.add(fn);
      return () => void heard.delete(fn);
    },
  };
});

vi.mock("~/lib/store-hooks.ts", async () => {
  const actual =
    await vi.importActual<typeof import("~/lib/store-hooks.ts")>("~/lib/store-hooks.ts");
  const { useSyncExternalStore } = await vi.importActual<typeof import("react")>("react");
  return {
    ...actual,
    useClient: vi.fn(),
    useConnection: vi.fn(),
    useOrg: vi.fn(),
    useAgents: () => useSyncExternalStore(agentsPush.subscribe, agentsPush.rows),
  };
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
  agentsPush.push([]);
  location.hash = "#/";
});

const row = (id: string, over: Partial<WorkSummary> = {}): WorkSummary => ({
  flow: null,
  id,
  key: "ENG-" + id,
  project: "ENG",
  title: "a task called " + id,
  type: "task",
  status: "todo",
  updated: "2031-04-16T00:00:00Z",
  version: 1,
  ...over,
});

// ONE CLOCK for every case here, so a date's rendering is a function of the
// row alone — a suite that read the real clock would change its own expected
// text on New Year's Day.
const NOW = Date.parse("2031-04-16T00:00:00Z");

/** One task as a row of the grid every embedded list draws. */
const listRow = (one: WorkSummary, opts: { chrome?: RowChrome } = {}) =>
  render(
    <Router>
      <RowList rows={[one]} chrome={opts.chrome ?? {}} hrefOf={() => "#/worklet/ENG-1"} />
    </Router>,
  );

const card = (over: Partial<WorkSummary> = {}) =>
  render(<WorkCard row={row("1", over)} href="#/worklet/ENG-1" />);

// ---------------------------------------------------------------------------
// The card
// ---------------------------------------------------------------------------

// A BLOCKED CARD SAYS SO IN WORDS AND IN SHAPE. The badge is the word; the
// rail is what makes a column of forty scannable for the three that cannot
// move. A card missing either is a card somebody picks up.
test("a blocked card carries both the badge and the rail", () => {
  const { container } = card({ blocked: true });
  expect(screen.getByText("Blocked")).toBeTruthy();
  expect(container.querySelector(".work-card")?.getAttribute("data-blocked")).toBe("true");
});

test("an unblocked card carries neither", () => {
  const { container } = card();
  expect(screen.queryByText("Blocked")).toBeNull();
  expect(container.querySelector(".work-card")?.getAttribute("data-blocked")).toBeNull();
});

// THE ROW'S OWN OVERDUE FLAG, never a comparison of our own: the server
// derives it against the company's day start, and a browser re-deriving it
// from its own midnight is how one screen shows a task as overdue and another
// does not.
test("an overdue due date is marked and an on-time one is not", () => {
  const { container } = card({ due: "2031-04-01T00:00:00Z", overdue: true });
  expect(container.querySelector(".work-due.overdue")).toBeTruthy();
  cleanup();
  const plain = render(
    <WorkCard row={row("2", { due: "2031-09-01T00:00:00Z" })} href="#/worklet/ENG-2" />,
  );
  expect(plain.container.querySelector(".work-due")).toBeTruthy();
  expect(plain.container.querySelector(".work-due.overdue")).toBeNull();
});

// NOBODY IS A STATE, and the one worth seeing: an unassigned item routes to
// the project's lead, and a project with no lead routes to nobody at all. On a
// card it is the top row's last mark, beside the key, as the approved board
// draws the holder — so it is there on every card, set or not.
test("an unassigned card draws the empty seat rather than a blank", () => {
  const { container } = card();
  expect(container.querySelector(".work-card-top .seat-nobody")).toBeTruthy();
  expect(screen.getByText("Unassigned")).toBeTruthy();
  cleanup();
  const held = render(
    <WorkCard
      row={row("3", { assignee: "ada" })}
      href="#/worklet/ENG-3"
      chrome={{ seatName: () => "Ada Lovelace" }}
    />,
  );
  expect(held.container.querySelector(".seat-nobody")).toBeNull();
  expect(held.container.querySelector(".crewlet-avatar")?.textContent).toBe("AL");
});

// THE FOOT IS ITS MARKS, AND THE HOLDER IS NOT ONE OF THEM. On `.work-row`
// the dashed square is a grid cell, and a cell that vanished would take its
// column with it. On a card it floated alone in a foot with nothing else in it,
// reading as a control somebody could press — so the holder moved to the top
// row, where the approved board draws it, and a foot with none of its marks is
// not drawn at all. One fact brings it back, and never the holder with it.
test("a card with nothing set draws no foot, while the same task as a row keeps its cell", () => {
  const bare = card().container;
  expect(bare.querySelector(".work-card-foot")).toBeNull();
  expect(bare.querySelector(".work-card-top .seat-nobody")).toBeTruthy();
  cleanup();
  const asRow = listRow(row("1"));
  expect(asRow.container.querySelector(".seat-nobody")).toBeTruthy();
  cleanup();
  const dated = card({ due: "2031-09-01T00:00:00Z" }).container;
  expect(dated.querySelector(".work-card-foot")).toBeTruthy();
  expect(dated.querySelector(".work-card-foot .seat-nobody")).toBeNull();
  cleanup();
  // And a card whose only fact is that it is blocked still has a foot, which
  // is what says the predicate reads every mark rather than the assignee.
  expect(card({ blocked: true }).container.querySelector(".work-card-foot")).toBeTruthy();
});

// A CARD IS A REAL ANCHOR, so middle-click and ⌘-click open the item's own
// page. A plain click opens the peek instead, because the board is the place
// the reader is — and a modified click must fall through to the browser or
// the affordance is a lie.
test("a plain click peeks and a modified click follows the link", () => {
  const onOpen = vi.fn();
  const { container } = render(<WorkCard row={row("4")} href="#/worklet/ENG-4" onOpen={onOpen} />);
  const anchor = container.querySelector("a.work-card");
  expect(anchor?.getAttribute("href")).toBe("#/worklet/ENG-4");

  const plain = new MouseEvent("click", { bubbles: true, cancelable: true });
  anchor?.dispatchEvent(plain);
  expect(onOpen).toHaveBeenCalledTimes(1);
  expect(plain.defaultPrevented).toBe(true);

  const meta = new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true });
  anchor?.dispatchEvent(meta);
  expect(onOpen).toHaveBeenCalledTimes(1);
  expect(meta.defaultPrevented).toBe(false);
});

// THE SIZE AGREES WITH ITS NUMBER and is drawn in whichever measure it was
// given: "1 pts" was on every one-point card, and a task estimated in time
// rather than points showed no size at all.
test("a card's size is one pt, several pts, or the time it was estimated in", () => {
  expect(card({ points: 1 }).container.querySelector(".work-card-points")?.textContent).toBe(
    "1 pt",
  );
  cleanup();
  expect(card({ points: 5 }).container.querySelector(".work-card-points")?.textContent).toBe(
    "5 pts",
  );
  cleanup();
  expect(
    card({ estimate_min: 120 }).container.querySelector(".work-card-points")?.textContent,
  ).toBeTruthy();
  cleanup();
  expect(card().container.querySelector(".work-card-points")).toBeNull();
});

// THE TYPE IS ON THE ROW, so a card can draw its own mark. Before it was, a
// board could group BY a value its cards could not SHOW.
test("a card draws its type's own mark and names it for a screen reader", () => {
  card({ type: "bug" });
  expect(screen.getByText("Bug")).toBeTruthy();
});

// ---------------------------------------------------------------------------
// The board
// ---------------------------------------------------------------------------

const group = (key: string, over: Partial<WorkGroup> = {}): WorkGroup => ({
  key,
  count: 1,
  rows: [],
  ...over,
});

// THE SCREEN OWNS THE OVERFLOW ADDRESS, so the fixture supplies one that
// names a project — which is what lets the case below assert that the column
// footer renders what it was handed rather than a `#/worklet` of its own.
const overflowHref = (axis: string, key: string) =>
  `#/worklet/ENG?view=list&group_by=${axis}&group=${key}`;

// UNDER A VIEWER, as the frame mounts every board: a card's drag is a write,
// and it asks who is reading before it says whether a card can move.
const board = (groups: WorkGroup[], axis = "status") => {
  serving({});
  return render(
    <ViewerProvider>
      <Board
        groups={groups}
        axis={axis}
        chrome={{}}
        hrefOf={(r) => `#/worklet/${r.key}`}
        onOpen={() => {}}
        onOverflow={() => {}}
        overflowHref={overflowHref}
      />
    </ViewerProvider>,
  );
};

// A COLUMN'S COUNT IS OVER THE WHOLE SET and its rows are a slice, so a column
// of four hundred says four hundred and hands back fifty. The overflow has to
// be REACHABLE rather than merely counted: a board that said "350 more" with
// no way to see them is a board that hides a backlog.
test("a capped column offers its overflow and an uncapped one does not", () => {
  board([group("todo", { count: 53, rows: [row("a")] })]);
  const more = screen.getByText("52 more").closest("a")!;
  // THE SCREEN'S OWN ADDRESS, verbatim. The footer used to build
  // `href(["worklet"], …)` itself, which dropped the project segment and every
  // live filter — and a middle click follows the href rather than the
  // `onClick`, so the column of 53 opened as every project's todo column.
  expect(more.getAttribute("href")).toBe(overflowHref("status", "todo"));
  cleanup();
  board([group("todo", { count: 1, rows: [row("a")] })]);
  expect(screen.queryByText(/more$/)).toBeNull();
});

// THE LINK AND THE CLICK NAME THE SAME PLACE. Only the screen knows both
// halves of that place — the project is a path segment and the filters are
// keys beside it — so the address is a patch of where the reader already is,
// never a URL rebuilt from the three keys the control moves.
test("a patched address keeps the path it is on and the filters it is under", () => {
  expect(
    patchedHref(
      ["worklet", "ENG"],
      new URLSearchParams("assignee=ada&scope=open"),
      filterPatchForGroup("status", "todo"),
    ),
  ).toBe("#/worklet/ENG?assignee=ada&scope=open&shape=list&group_by=status&group=todo");
  // `null` IS THE KEY'S ABSENCE: a control that clears the grouping drops the
  // key rather than writing `group_by=`.
  expect(patchedHref(["worklet"], new URLSearchParams("group_by=status"), { group_by: null })).toBe(
    "#/worklet",
  );
  // AND `""` IS A VALUE, because one narrowing's value IS the empty string —
  // the column holding the rows with no value on the axis. Written as a
  // deletion, the "Unassigned" column's own overflow link loaded the whole
  // board; the engine tells the two apart with `Params.Has`, and
  // `URLSearchParams` round-trips `group=`.
  expect(patchedHref(["worklet"], new URLSearchParams(), filterPatchForGroup("assignee", ""))).toBe(
    "#/worklet?shape=list&group_by=assignee&group=",
  );
});

test("an overflow link hands the axis and the column back to the screen", () => {
  const onOverflow = vi.fn();
  serving({});
  render(
    <ViewerProvider>
      <Board
        groups={[group("ada", { count: 9, rows: [row("a")] })]}
        axis="assignee"
        chrome={{}}
        hrefOf={(r) => `#/worklet/${r.key}`}
        onOpen={() => {}}
        onOverflow={onOverflow}
        overflowHref={overflowHref}
      />
    </ViewerProvider>,
  );
  fireEvent.click(screen.getByText("8 more"));
  expect(onOverflow).toHaveBeenCalledWith("assignee", "ada");
});

// AN EMPTY COLUMN IS STILL A COLUMN, and it says it is empty: a heading over
// nothing at all reads as a column whose rows failed to arrive. This is the
// engine's own shape now — a closed axis carries every lane the scope admits
// at `count: 0` with no rows (`internal/worklet/grouping.go`), so a young
// company's open work is three lanes with one card rather than one lane.
test("a column with no rows says so rather than rendering nothing", () => {
  board([group("in_review", { count: 0, rows: [] })]);
  expect(screen.getByText("Nothing here")).toBeTruthy();
});

test("a column is headed by what its own axis means", () => {
  board([group("", { count: 3, rows: [] })], "assignee");
  expect(screen.getByText("Unassigned")).toBeTruthy();
});

// ---------------------------------------------------------------------------
// The calendar
// ---------------------------------------------------------------------------

const calendar = (rows: WorkSummary[], month = "2031-04") =>
  render(
    <CalendarView
      weeks={calendarWeeks(month, "")}
      rows={rows}
      month={month}
      chrome={{}}
      hrefOf={(r) => `#/worklet/${r.key}`}
      onOpen={() => {}}
      onMonth={() => {}}
      onToday={() => {}}
      dayHref={(day) => `#/worklet?shape=list&day=${day}`}
      onDay={() => {}}
    />,
  );

// A DAY TOO NARROW FOR A KEY SAYS HOW MANY AND GOES TO THEM. The sheet shows this
// in place of the chips (`styles/shapes.test.ts`); here, what it says and where
// it goes, and that it carries the day's state as the chips do.
test("a day's count names its tasks and links to that day's list", () => {
  const due = new Date(2031, 3, 16, 14, 0, 0).toISOString();
  const { container } = calendar([
    row("a", { due }),
    row("b", { due, overdue: true }),
    row("c", { due: new Date(2031, 3, 17, 9, 0, 0).toISOString(), status_group: "done" }),
  ]);
  const counts = [...container.querySelectorAll<HTMLAnchorElement>(".work-cal-count")];
  expect(counts).toHaveLength(2);
  const [busy, finished] = counts as [HTMLAnchorElement, HTMLAnchorElement];
  expect(busy.textContent).toBe(`2 tasks due ${dayLabel("2031-04-16")}`);
  expect(busy.getAttribute("href")).toBe("#/worklet?shape=list&day=2031-04-16");
  expect(busy.dataset.overdue).toBe("true");
  expect(finished.textContent).toBe(`1 task due ${dayLabel("2031-04-17")}`);
  expect(finished.dataset.done).toBe("true");
});

// A TASK LANDS ON THE DAY IT IS DUE, in the reader's own zone, and on no other
// day: a chip drawn on two cells is a deadline the reader cannot trust, and
// one drawn on the wrong cell is a deadline nobody set.
test("a due task appears once, on its own day", () => {
  const due = new Date(2031, 3, 16, 14, 0, 0).toISOString();
  const { container } = calendar([row("a", { due })]);
  const chips = container.querySelectorAll(".work-cal-chip");
  expect(chips).toHaveLength(1);
  const cell = chips[0]?.closest(".work-cal-cell");
  expect(cell?.querySelector(".work-cal-day")?.textContent).toBe("16");
  expect(dayKey(due, "")).toBe("2031-04-16");
});

// AN OVERDUE CHIP IS TINTED AND A FINISHED ONE IS QUIETER — and neither is
// hidden: a calendar that dropped delivered work would answer "what is due"
// with a month that forgets what was done.
test("overdue and finished chips are marked differently and both are drawn", () => {
  const due = new Date(2031, 3, 16, 9, 0, 0).toISOString();
  const { container } = calendar([
    row("late", { due, overdue: true }),
    row("shipped", { due, status: "done", status_group: "done" }),
  ]);
  expect(container.querySelectorAll(".work-cal-chip")).toHaveLength(2);
  expect(container.querySelector('.work-cal-chip[data-overdue="true"]')).toBeTruthy();
  expect(container.querySelector('.work-cal-chip[data-done="true"]')).toBeTruthy();
});

// THE CALENDAR NAMES BOTH OF THE SETS ITS WINDOW LEAVES OUT.
//
// This asserted a sentence the product cannot reach: `buildItemsParams` bounds
// the fetch to the grid's days and the engine compiles that to `due_at IS NOT
// NULL AND due_at >= ? AND due_at < ?`, so an undated row can never be in
// `rows` — the count was always zero and the clause it gated never rendered.
// Both omissions are stated unconditionally instead, because neither count is
// ours to give: neither set is in this answer and the grammar has no `due=null`
// to ask for one. The rows here all carry due dates, which is the only kind the
// query can return.
test("the calendar names both of the sets its window leaves out", () => {
  const { container } = calendar([row("a", { due: new Date(2031, 3, 16, 9, 0, 0).toISOString() })]);
  const note = container.querySelector(".work-cal-note")!;
  expect(note.textContent).toContain("Only work due in this window.");
  expect(note.textContent).toContain("Undated work is on the list.");
});

// TWO CELLS, ONE NUMERAL. April 2031 opens on 31 March and closes on 4 May, so
// `1` is drawn twice — once for April and once for May. The tint that separates
// them is a colour; this is the half that is not.
test("every cell says which date it is, so a repeated numeral is not ambiguous", () => {
  const { container } = calendar([]);
  const cells = [...container.querySelectorAll(".work-cal-cell")];
  const ones = cells.filter((c) => c.querySelector(".work-cal-day")?.textContent === "1");
  expect(ones).toHaveLength(2);
  const spoken = ones.map((c) => c.querySelector(".sr-only")?.textContent);
  expect(spoken[0]).toBe(dayLabel("2031-04-01"));
  expect(spoken[1]).toBe(dayLabel("2031-05-01"));
  expect(spoken[0]).not.toBe(spoken[1]);
  // And the numeral is not read twice over the date beside it.
  expect(ones[0]?.querySelector(".work-cal-day")?.getAttribute("aria-hidden")).toBe("true");
});

// A DAY WITH MORE THAN THE CELL HOLDS SAYS HOW MANY, rather than truncating
// to whatever fits: a cell showing three of eleven is a day that looks quiet.
// AND THE COUNT IS A WAY TO THEM — the list narrowed to that day — where it was
// a dead number, so the fourth task due on one Tuesday was reachable from
// nowhere on this shape.
test("a crowded day folds the rest into a count", () => {
  const due = new Date(2031, 3, 16, 9, 0, 0).toISOString();
  const { container } = calendar([
    row("a", { due }),
    row("b", { due }),
    row("c", { due }),
    row("d", { due }),
    row("e", { due }),
  ]);
  expect(container.querySelectorAll(".work-cal-chip")).toHaveLength(3);
  const more = screen.getByText("+2 more").closest("a")!;
  expect(more.getAttribute("href")).toBe("#/worklet?shape=list&day=2031-04-16");
  expect(more.textContent).toContain(`due ${dayLabel("2031-04-16")}`);
});

// ---------------------------------------------------------------------------
// The row
// ---------------------------------------------------------------------------

// ONE ROW SHAPE EVERYWHERE. My work rendered four of a row's facts and the
// board six, and only one of the two knew a task could be blocked.
test("a list row carries the same facts a card does", () => {
  const { container } = listRow(
    row("1", {
      blocked: true,
      priority: "urgent",
      assignee: "ada",
      due: "2031-04-01T00:00:00Z",
      overdue: true,
    }),
    { chrome: { seatName: () => "Ada Lovelace" } },
  );
  expect(screen.getByText("Blocked")).toBeTruthy();
  expect(container.querySelector('.work-prio[data-priority="urgent"]')).toBeTruthy();
  expect(container.querySelector(".work-due.overdue")).toBeTruthy();
  expect(container.querySelector(".crewlet-avatar")?.textContent).toBe("AL");
});

// A ROW IS A TABLE, so a row missing a value keeps the COLUMN. Every cell
// here is a grid track, and the marks inside them render nothing for an
// absent value — so a row that dropped the cell too would pull every column
// after it one place left, and a list of forty would have its status badges
// at forty different places. This is the assertion that the cells are the
// row's and not the marks'.
test("a row with nothing to say in a column still keeps the column", () => {
  const cells = (el: Element) => [...el.querySelectorAll('[role="row"] [role="cell"]')].length;
  // ONE LIST AT A TIME: two mounted lists are two grids on one address key.
  const bareList = listRow(row("1"));
  const bare = cells(bareList.container);
  bareList.unmount();
  const full = cells(
    listRow(row("2", { priority: "urgent", due: "2031-04-01T00:00:00Z", assignee: "ada" }), {
      chrome: { seatName: () => "Ada Lovelace" },
    }).container,
  );
  expect(bare).toEqual(full);
  // EIGHT: priority, key, status, title, due, type, who holds it, when it moved.
  expect(bare).toBe(8);
});

// A CUT TITLE IS STILL READ WHOLE. The title's span cuts it where the kit's own
// measure cannot see, so the column says what its cell is called on hover.
test("a list row's title cell carries the whole title on hover", () => {
  const { container } = listRow(
    row("1", { title: "A title long enough to be cut in a narrow list" }),
  );
  expect(
    container.querySelector(
      '[role="cell"][title="A title long enough to be cut in a narrow list"]',
    ),
  ).toBeTruthy();
});

// A DATE COLUMN DROPS THE YEAR IT SHARES WITH THE READER. Repeating "2031"
// down forty rows is how the one row due in 2032 goes unnoticed — and the
// full instant is still on the title, so nothing is lost.
test("a due date in this year is drawn without it, and another year keeps it", () => {
  vi.useFakeTimers({ toFake: ["Date"], now: NOW });
  try {
    const drawn = (due: string) => {
      const list = listRow(row("1", { due }));
      const text = list.container.querySelector(".work-due")?.textContent ?? "";
      list.unmount();
      return text;
    };
    expect(drawn("2031-09-01T00:00:00Z")).not.toContain("2031");
    expect(drawn("2032-09-01T00:00:00Z")).toContain("2032");
  } finally {
    vi.useRealTimers();
  }
});

// EVERY STEP IS DRAWN, `normal` INCLUDED. The approved Board draws the bars
// on every card; a list that left `normal` blank had a priority column that
// was mostly empty, where the two-bar state never appeared and a blank could
// not be told from a value that never arrived. `none` — the engine's "nobody
// said" — and an absent value are not steps on the scale, and draw nothing.
test("every step of the scale draws its mark, and no step draws none", () => {
  const marks = (priority?: string) => {
    const list = listRow(row("1", { priority }));
    const count = list.container.querySelectorAll(".work-prio").length;
    list.unmount();
    return count;
  };
  expect(marks("normal")).toBe(1);
  expect(marks("none")).toBe(0);
  expect(marks(undefined)).toBe(0);
  expect(marks("low")).toBe(1);
  expect(marks("high")).toBe(1);
});

// THE SCALE IS SIGNAL BARS, COUNTED, and urgent is the alert mark. A chevron
// pair drew it once, and a column of chevrons in a list reads as rows that
// fold. The level is the NUMBER of filled bars, so it reads with no colour;
// `urgent` is not a fourth bar; and a value this build has no step for draws
// no mark rather than borrowing one.
test("a priority is drawn as bars filled to its step, and urgent as the alert", () => {
  const drawn = (priority: string) => {
    const { container } = render(<PriorityMark priority={priority} word />);
    const mark = container.querySelector(".work-prio")!;
    const bars = mark.querySelector(".work-prio-bars");
    const out = {
      level: bars?.getAttribute("data-level") ?? null,
      bars: bars?.children.length ?? 0,
      glyph: mark.querySelectorAll(":scope > svg").length,
      word: mark.textContent,
    };
    cleanup();
    return out;
  };
  expect(drawn("low")).toEqual({ level: "1", bars: 3, glyph: 0, word: "Low" });
  expect(drawn("normal")).toEqual({ level: "2", bars: 3, glyph: 0, word: "Normal" });
  expect(drawn("high")).toEqual({ level: "3", bars: 3, glyph: 0, word: "High" });
  expect(drawn("urgent")).toEqual({ level: null, bars: 0, glyph: 1, word: "Urgent" });
  expect(drawn("critical")).toEqual({ level: null, bars: 0, glyph: 0, word: "Critical" });
});

// A STATUS READS BY ITS SHAPE: in progress is a half-filled ring and in review
// three quarters, in the same blue, and a delivered task a filled check — the
// kit's two glyphs drew both active states as the empty to-do ring.
test("a status is drawn in its own shape", () => {
  const shape = (status: string) => {
    const { container } = render(<StatusMark status={status} />);
    const mark = container.querySelector(".work-status-mark")!;
    const out = {
      shape: mark.getAttribute("data-shape"),
      paths: mark.querySelectorAll("path").length,
    };
    cleanup();
    return out;
  };
  expect(shape("todo")).toEqual({ shape: "ring", paths: 0 });
  expect(shape("in_progress")).toEqual({ shape: "half", paths: 1 });
  expect(shape("in_review")).toEqual({ shape: "most", paths: 1 });
  expect(shape("done")).toEqual({ shape: "check", paths: 1 });
});

// ---------------------------------------------------------------------------
// The screen
// ---------------------------------------------------------------------------

/** One socket answering each question with a fixture, and refusing the named
 *  ones — because a per-query refusal is exactly the state these cases are
 *  about: `socket.ts` arms a timer per query id, so one question can fail
 *  while every other on the screen answers. */
function serving(
  answers: Partial<Record<QueryName, unknown>>,
  refusing: Partial<Record<QueryName, string>> = {},
) {
  const query = vi.fn(async (what: string) => {
    const refusal = refusing[what as QueryName];
    if (refusal) throw new Error(refusal);
    return answers[what as QueryName] ?? {};
  });
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Acme",
      roles: [{ name: "Ada Okonkwo", handle: "ada", kind: "agent" }],
    }) as never,
  );
  return query;
}

// UNDER A VIEWER, as the frame mounts every screen: the trash column's
// Restore is a write control, and it asks who is reading before it says
// whether it can act.
const mountWork = () =>
  render(
    <Router>
      {/* THE SHELL'S ONE POLITE REGION, which a selection's count is said in. */}
      <AppAnnouncer />
      <ViewerProvider>
        <Work />
      </ViewerProvider>
    </Router>,
  );

// A CLOCK TICK IS NOT A NEW SCREEN. The clock at the screen's root re-rendered the
// toolbar, the lanes and every card each second, for labels that move once a
// minute. React writes an input's attributes on every update, so a re-render of
// the bar shows on its search box. The shared clock ticks on the case's clock,
// which the case moves a minute once the screen's reads have settled.
test("a clock tick redraws nothing on a board at rest", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  location.hash = "#/worklet/tasks?shape=board";
  const query = serving({
    work_items: {
      groups: [{ key: "todo", count: 1, rows: [row("1", { due: "2031-09-01T00:00:00Z" })] }],
      complete: true,
    },
  });
  mountWork();
  await screen.findByText("ENG-1", { selector: ".work-key" });
  // THE SCREEN'S READS SETTLE FIRST, which is not what is being measured.
  await settled(() => query.mock.calls.length);
  const box = screen.getByRole("searchbox", { name: /key or title/ });
  let writes = 0;
  const watch = new MutationObserver((records) => void (writes += records.length));
  watch.observe(box, { attributes: true });
  expect(vi.getTimerCount(), "the shared clock ticks on the case's clock").toBeGreaterThan(0);
  await act(() => vi.advanceTimersByTimeAsync(60_000));
  await settled(() => query.mock.calls.length);
  watch.disconnect();
  expect(writes).toBe(0);
});

// A TURN ENDING ON A TASK THE LIST DRAWS ASKS THE LIST AGAIN AS A PUSH, and
// never gives up the read out: the ends that land while it is out are answered
// by one read after it, and its answer lands, on a clock that never moves.
// Given up on every end, a list whose seats' turns ended faster than its read's
// round trip was not read again while they ended.
// Mutation: ask the list again through `refetch`, and every end gives the read
// out up for another: four reads where two are out, and none lands.
test("turns ending on a drawn task while the list's read is out cost one read after it, and that read lands", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  location.hash = "#/worklet/tasks";
  const working = (title: string) =>
    row("1", {
      title,
      assignee: "ada",
      flow: { state: "working", cause: "turn", since: null, until: null, reason: "" },
    });
  const seat = (turn: string) => ({
    handle: "ada",
    activity: "working",
    turns: [{ turn_id: turn }],
  });
  let hold = false;
  let reads = 0;
  const held: (() => void)[] = [];
  serving({});
  const query = vi.fn(async (what: string) => {
    if (what !== "work_items") return {};
    reads++;
    if (!hold) return { items: [working("the task as it was")], groups: [], complete: true };
    const answer = { items: [working("the task the turns moved")], groups: [], complete: true };
    return new Promise((resolve) => held.push(() => resolve(answer)));
  });
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  agentsPush.push([seat("t-1")]);
  mountWork();
  await settled(() => reads);
  expect(screen.getByText("the task as it was")).toBeTruthy();
  const first = reads;
  hold = true;
  for (const turn of ["t-2", "t-3", "t-4"]) {
    act(() => agentsPush.push([seat(turn)]));
    await settled(() => reads);
  }
  expect(reads, "the first end's read, still out").toBe(first + 1);
  await act(async () => held.shift()?.());
  await settled(() => reads);
  expect(screen.getByText("the task the turns moved"), "the read out lands").toBeTruthy();
  expect(reads, "and one read after it, for the ends it was sent before").toBe(first + 2);
});

// A FAILED PROJECT READ IS NOT A COMPANY THAT HAS FILED NOTHING. The empty
// state was gated on the ITEMS query — a different question, which answers
// fine while `work_projects` is refused, times out, or has simply not landed
// — so the screen stated as a fact that the company had no work, over a read
// that never happened. A reader acts on that by filing the duplicate.
test("a refused project list is said to be a refusal, not an empty company", async () => {
  serving(
    { work_items: { items: [], groups: [], complete: true } },
    { work_projects: "unavailable" },
  );
  mountWork();
  await waitFor(() =>
    expect(screen.getByText(/Still catching up\. This screen retries on its own\./)).toBeTruthy(),
  );
  expect(screen.queryByText("No work has been filed yet")).toBeNull();
});

// AND THE EMPTY STATE REPLACES THE LIST rather than following it: drawn under
// it, a company with no projects read two sentences about one blank — the
// list's "nothing matches" and this — and the first was wrong.
test("a company with no projects gets one empty state, not two", async () => {
  serving({
    work_items: { items: [], groups: [], complete: true },
    work_projects: { projects: [], total: 0, census: { active: 0, archived: 0 }, complete: true },
  });
  const { container } = mountWork();
  await waitFor(() => expect(screen.getByText("No work has been filed yet")).toBeTruthy());
  expect(screen.queryByText("Nothing matches")).toBeNull();
  expect(screen.queryByText(/Nothing is open/)).toBeNull();
  expect(container.querySelector(".work-bar")).toBeNull();
});

// AN UNFILTERED EMPTY SCOPE SAYS WHAT WOULD FILL IT. "Nothing matches" is the
// filter-miss sentence, and it was drawn over an unfiltered board — blaming a
// narrowing that did not exist, with no chip on screen to take off.
test("an empty scope says why, and only a filter says nothing matched", async () => {
  const company = {
    work_items: { items: [], groups: [], complete: true },
    work_projects: {
      projects: [
        {
          key: "ENG",
          name: "Engineering",
          unit: { resolved: true },
          lead: {},
          task_counts: { todo: 0, active: 0, done: 0, closed: 0 },
          version: 1,
        },
      ],
      total: 1,
      complete: true,
    },
  };
  serving(company);
  mountWork();
  await waitFor(() => expect(screen.getByText("Nothing is open")).toBeTruthy());
  expect(screen.queryByText("Nothing matches")).toBeNull();
  cleanup();

  location.hash = "#/worklet?scope=closed";
  serving(company);
  mountWork();
  await waitFor(() => expect(screen.getByText("Nothing has been finished yet")).toBeTruthy());
  cleanup();

  location.hash = "#/worklet?assignee=ada";
  serving(company);
  mountWork();
  await waitFor(() => expect(screen.getByText("Nothing matches")).toBeTruthy());
});

// AND A READ THAT ANSWERED IS ALLOWED TO CONCLUDE IT.
test("a project list that answered with nothing says the company has filed nothing", async () => {
  serving({
    work_items: { items: [], groups: [], complete: true },
    work_projects: { projects: [], total: 0, census: { active: 0, archived: 0 }, complete: true },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("No work has been filed yet")).toBeTruthy());
});

// THE FIXTURE ABOVE IS NOT WHAT THE ENGINE SENDS, WHICH IS HOW THIS SCREEN
// SHIPPED BROKEN.
//
// `readProjectRows` returned a nil slice for a company with no projects and
// `ProjectListing.Projects` carries no `omitempty`, so the wire said
// `"projects": null` — and `projects?.length === 0` is `undefined === 0`,
// which is false. Every case above hands the screen `projects: []`, because a
// fixture is written by somebody who already knows the answer, so the suite
// was green through every photograph of the real product drawing the ordinary
// list on a brand-new company.
//
// THIS ONE IS THE ENGINE'S OWN BYTES, copied from what
// `TestAnEmptyProjectListingEncodesAnEmptyArray` encodes — census, coverage
// and all — so the screen is exercised against the answer it actually gets.
// The engine's half of the fix is what makes it pass; the case is here so
// that a regression on either side of the wire goes red.
test("the engine's own empty-company answer draws the no-work panel", async () => {
  serving({
    work_items: { items: [], groups: [], complete: true },
    work_projects: {
      projects: [],
      total: 0,
      census: { active: 0, archived: 0 },
      read_level: "stale",
      log_seq: 0,
      applied_through: 0,
      log_lag: 0,
      complete: true,
    },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("No work has been filed yet")).toBeTruthy());
  expect(screen.queryByText("Nothing matches")).toBeNull();
});

// AND AN ALL-ARCHIVED COMPANY IS NOT AN EMPTY ONE.
//
// This read is the ACTIVE set — the engine's own default — so an empty answer
// is two states a reader acts on oppositely, and gated on the rows this screen
// read both as the first: a company with four archived projects holding every
// item it ever filed was told "nothing can be filed until a unit declares a
// `project` key, and this company has none", which is false twice over and is
// the opposite of what `#/worklet` said beside it. The census is what
// tells them apart, which is why the answer carries both counts whatever the
// limit.
test("a company whose every project is archived is not told it has none", async () => {
  serving({
    work_items: { items: [], groups: [], complete: true },
    work_projects: {
      projects: [],
      total: 0,
      census: { active: 0, archived: 4 },
      complete: true,
    },
  });
  mountWork();
  // THE LIST, not the first-run panel — the work is there, in projects the
  // reader has retired.
  await waitFor(() => expect(screen.getByText("Every project is archived")).toBeTruthy());
  expect(screen.queryByText("No work has been filed yet")).toBeNull();
  // AND IT GOES TO THEM. The reader's next move is the projects rather than
  // the scope switch, so the sentence is the way there.
  const link = screen.getByRole("link", { name: "See them under Archived" });
  expect(link.getAttribute("href")).toBe("#/worklet?shown=archived");
  expect(link.parentElement?.textContent).toBe("See them under Archived.");
});

// THE LIST IS HEADED BY THE AXIS THE QUERY WAS SENT ON. A saved view may
// carry `group_by` with nothing in the URL — `buildItemsParams` resolves the
// axis as the URL's OR the view's — so a list handed the URL key alone had no
// axis to label with and fell through to the raw group key: columns headed
// `ada` where the board one line above headed them "Ada Okonkwo".
test("a saved view's grouping heads the list's columns by name", async () => {
  serving({
    work_views: {
      views: [
        {
          id: "v-1",
          key: "by-owner",
          name: "By owner",
          type: "list",
          container: { kind: "workspace", id: "" },
          builtin: false,
          default: true,
          params: { group_by: "assignee" },
        },
      ],
      complete: true,
    },
    work_items: {
      items: [],
      groups: [{ key: "ada", count: 3, rows: [] }],
      complete: true,
    },
    work_projects: {
      projects: [
        {
          key: "ENG",
          name: "Engineering",
          unit: { resolved: true },
          lead: {},
          task_counts: { todo: 3, active: 0, done: 0, closed: 0 },
          version: 1,
        },
      ],
      total: 1,
      complete: true,
    },
  });
  const { container } = mountWork();
  await waitFor(() =>
    expect(container.querySelector(".crewlet-data-grid__band-head")).toBeTruthy(),
  );
  expect(container.querySelector(".crewlet-data-grid__band-head")?.textContent).toContain(
    "Ada Okonkwo",
  );
  expect(container.querySelector(".crewlet-data-grid__band-head")?.textContent).not.toContain(
    "ada",
  );
});

/** A company with one project — the listing every list-screen case needs,
 *  because a listing that answered with NONE replaces the list with the
 *  "nothing filed" state. */
const oneProject = {
  projects: [
    {
      key: "ENG",
      name: "Engineering",
      unit: { resolved: true },
      lead: {},
      task_counts: { todo: 1, active: 0, done: 0, closed: 0 },
      version: 1,
    },
  ],
  total: 1,
  complete: true,
};

/** A strip of one saved view carrying its own arrangement. */
function savedWith(params: Record<string, string>) {
  return {
    views: [
      {
        id: "v-1",
        key: "arranged",
        name: "Arranged",
        type: "list",
        container: { kind: "workspace", id: "" },
        builtin: false,
        default: true,
        params,
      },
    ],
    complete: true,
  };
}

/** The Display menu, opened. */
async function openDisplay() {
  const button = await screen.findByRole("button", { name: "Display" });
  fireEvent.click(button);
  return button;
}

// THE PICKERS SHOW WHAT THE QUERY WAS SENT WITH, not what the address holds.
// Built from the URL key alone they sat on "No grouping" over a list the
// engine had grouped by assignee — and a reader looking for the control that
// turned it off found one that already said it was off.
test("a view's own arrangement is what the display controls show", async () => {
  serving({
    work_views: savedWith({ group_by: "assignee", group_by2: "priority", sort: "due" }),
    work_items: { items: [], groups: [], complete: true },
    work_projects: oneProject,
  });
  mountWork();
  // GROUP BY IS IN THE BAR, so the arrangement is readable without opening
  // anything; a list's order is drawn on its column heads, and its Sort is in
  // Display with the orders no column carries.
  await waitFor(() =>
    expect(screen.getByRole("combobox", { name: "Group by" }).textContent).toContain("Assignee"),
  );
  await openDisplay();
  expect(screen.getByRole("combobox", { name: "Subgroup by" }).textContent).toContain("Priority");
  expect(screen.getByRole("combobox", { name: "Sort" }).textContent).toContain("Due soonest");
});

// AND TURNING ONE OFF IS A VALUE ON THE ADDRESS. `group_by=` is DELETED by the
// router, after which the view supplies the axis again — so the option did
// nothing at all, twice over: the control snapped back and the rows never
// changed.
test("turning a view's grouping off says so on the address and on the wire", async () => {
  const query = serving({
    work_views: savedWith({ group_by: "assignee", sort: "due" }),
    work_items: { items: [], groups: [], complete: true },
    work_projects: oneProject,
  });
  mountWork();
  await waitFor(() => expect(asked(query).group_by).toBe("assignee"));
  fireEvent.click(screen.getByRole("combobox", { name: "Group by" }));
  fireEvent.mouseDown(await screen.findByRole("option", { name: "No grouping" }));
  await waitFor(() => expect(location.hash).toContain("group_by=none"));
  // AND `none` NEVER REACHES THE ENGINE: it is this dashboard's word for the
  // absence of a key, not an axis the grammar has.
  await waitFor(() => expect(asked(query).group_by).toBeUndefined());
  expect(asked(query).sort).toBe("due");
});

// AN ORDINARY UNGROUPED LIST WRITES NOTHING, because there is nothing to
// override: `group_by=none` on the address of a list no view arranged is a key
// that says what the absence of it already said.
test("turning off an arrangement nobody set leaves the address clean", async () => {
  serving({
    work_views: savedWith({}),
    work_items: { items: [], groups: [], complete: true },
    work_projects: oneProject,
  });
  mountWork();
  // THE DEFAULT NAMES WHICH ORDER IT IS (across the company, the most
  // recently touched) rather than "Default", which names none. A list's Sort
  // is in Display.
  await openDisplay();
  const sort = await screen.findByRole("combobox", { name: "Sort" });
  fireEvent.click(sort);
  const option = await screen.findByRole("option", { name: "Recently updated (default)" });
  fireEvent.mouseDown(option);
  await waitFor(() =>
    expect(screen.queryByRole("option", { name: "Recently updated (default)" })).toBeNull(),
  );
  expect(location.hash).not.toContain("sort=");
});

// A COLUMN NARROWING IS NAMED BY THE AXIS IT WAS CUT ON, and that axis can be
// the view's: labelled from the URL key alone the chip read "Column is ada"
// over a board whose own heading said "Assignee · Ada Okonkwo".
test("a column chip takes its name from the effective axis", async () => {
  location.hash = "#/worklet?group=ada";
  serving({
    work_views: savedWith({ group_by: "assignee" }),
    work_items: { items: [], groups: [], complete: true },
    work_projects: oneProject,
  });
  const { container } = mountWork();
  // THE CHIP NAMES ITS AXIS ONCE THE SAVED VIEW HAS ANSWERED, which can be a
  // commit after the chips themselves are drawn: the whole chip is waited for.
  await waitFor(() => {
    const chips = container.querySelector(".work-chips")?.textContent ?? "";
    expect(chips).toContain("Assignee");
    expect(chips).toContain("Ada Okonkwo");
  });
  expect(container.querySelector(".work-chips")?.textContent).not.toContain("Column");
});

// ---------------------------------------------------------------------------
// The grid: one renderer, two column sets
// ---------------------------------------------------------------------------

/**
 * The head row as it is drawn, in order — a glyph head reading "".
 *
 * BY TEXT AND IN ORDER, because a set is not a set of names: `cols=` carries
 * the order as well as the selection, which is the whole reason the key is per
 * shape. A comparison that sorted these would pass on a table drawing the
 * list's arrangement.
 */
/**
 * The words each FIELD column's head DRAWS: a glyph column's name is said to a
 * screen reader (and on hover) rather than drawn, so it is not read here. The
 * row's picking box and its menu are no field and no column set names them:
 * the box's head holds a checkbox, and the menu's head draws no word and has
 * no hover title (its name, "More", is read but not seen), where a glyph
 * column's carries its name on hover.
 */
const heads = (container: HTMLElement) =>
  [...container.querySelectorAll(".crewlet-data-grid__th")]
    .filter((el) => !el.querySelector('input[type="checkbox"]'))
    .filter((el) =>
      Boolean(el.querySelector(".crewlet-data-grid__truncate") || el.getAttribute("title")),
    )
    .map((el) => (el.querySelector(".crewlet-data-grid__truncate")?.textContent ?? "").trim());

/** What the list draws with nothing chosen: the compact row, as columns. */
const LIST_SET = ["", "Key", "Status", "Title", "Due", "Type", "Assignee", "Updated"];

/** And the table's: one field per column, the identity first. */
const TABLE_SET = [
  "Key",
  "Type",
  "Title",
  "Status",
  "Priority",
  "Assignee",
  "Project",
  "Due",
  "Updated",
];

// TWO DEFAULT SETS, ONE RENDERER. The list and the table were two components
// over one answer, so every rule the grid had — one track list, a capped shrink
// column, the card a row becomes on a phone, the cursor `j` and `k` walk — the
// list simply did not have. What is left of the difference is which columns are
// on and in what order.
test("the list and the table are the same grid drawn in two column sets", async () => {
  serving({ work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true } });
  const asList = mountWork();
  await waitFor(() => expect(asList.container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(heads(asList.container)).toEqual(LIST_SET);
  cleanup();

  location.hash = "#/worklet?shape=table";
  serving({ work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true } });
  const asTable = mountWork();
  await waitFor(() => expect(asTable.container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(heads(asTable.container)).toEqual(TABLE_SET);
  // ONE GRID, both times: the list is not a hand-rolled panel any more, so it
  // has a head row at all and every column of it is sized by the same tracks.
  expect(asTable.container.querySelectorAll(".crewlet-data-grid").length).toBe(1);
});

// EVERY ROW CAN BE PICKED AND CARRIES ITS MENU, on both grid shapes: the
// task's own gestures (move, trash) are a row's, and a selection is what the
// bar over the grid acts on.
test("each row of the list can be picked and carries its own menu", async () => {
  serving({
    work_items: { items: [row("1"), row("2")], groups: [], total_hint: 2, complete: true },
  });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(screen.getAllByRole("button", { name: /^More for / })).toHaveLength(2);
  fireEvent.click(screen.getAllByRole("checkbox", { name: /^Select / })[0]!);
  expect(await screen.findByRole("toolbar", { name: "Selected tasks" })).toBeTruthy();
});

// `cols=` SELECTS WITHIN THE ACTIVE SET, and a name that set does not hold is
// ignored rather than drawn or refused. `restore` is a real column — the trash
// listing's — so this is the shape a stale link actually takes rather than a
// nonsense word.
test("cols narrows within the active set and ignores what the set does not hold", async () => {
  location.hash = "#/worklet?cols.list=key,title,restore";
  serving({ work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true } });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(heads(container)).toEqual(["Key", "Title"]);
});

// AND A `cols=` NAMING NOTHING THE SET HOLDS LEAVES THE DEFAULT STANDING,
// rather than a grid with no columns at all.
test("a cols naming nothing this set draws falls back to the default set", async () => {
  location.hash = "#/worklet?cols.list=restore,removed_by";
  serving({ work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true } });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(heads(container)).toEqual(LIST_SET);
});

// THE KEY IS PER SHAPE, which is what stops one arrangement destroying the
// other. `cols=` carries an ORDER and that order is the SET's, so a value
// written against the table and read against the list draws the list's columns
// in the table's arrangement — a row nobody asked for, and one no validation
// can catch, because every name in it is legal in both sets.
test("each shape keeps its own column arrangement", async () => {
  location.hash = "#/worklet?shape=table&cols.list=key,title";
  serving({ work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true } });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".crewlet-data-grid")).toBeTruthy());
  // The list's narrowing is on the address and the table pays no attention.
  expect(heads(container)).toEqual(TABLE_SET);
  cleanup();

  location.hash = "#/worklet?shape=table&cols.table=key,title";
  serving({ work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true } });
  const own = mountWork();
  await waitFor(() => expect(own.container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(heads(own.container)).toEqual(["Key", "Title"]);
});

// AND THE DISPLAY MENU OFFERS COLUMNS ON BOTH GRID SHAPES. It offered them on
// the table alone, under a rule that read "the column set belongs to the table,
// which is the one shape with columns" — which described the implementation
// rather than the product: the only thing making it true was that the list was
// a different component with no columns to give.
test("the Display menu offers the active set's columns on the list too", async () => {
  serving({
    work_views: savedWith({}),
    work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true },
    work_projects: oneProject,
  });
  mountWork();
  await openDisplay();
  await waitFor(() => expect(screen.getByText("Columns")).toBeTruthy());
  // THROUGH THE DOCUMENT, not the mount's own container: the menu is a
  // `Popover`, so its panel is portalled out of the tree the screen rendered.
  const boxes = [...document.querySelectorAll(".crewlet-column-chooser__choice")].map(
    (el) => el.textContent ?? "",
  );
  // THE WHOLE VOCABULARY, not only what is drawn: the four the compact set
  // leaves off are choices here rather than columns a reader has to switch
  // shape to reach.
  expect(boxes).toEqual([
    "Priority",
    "Key",
    "Status",
    "Title",
    "Project",
    "Due",
    "Start",
    "Points",
    "Estimate",
    "Type",
    "Assignee",
    "Updated",
  ]);
  const ticked = [
    ...document.querySelectorAll<HTMLInputElement>(".crewlet-column-chooser__choice input"),
  ]
    .map((box, at) => (box.checked ? boxes[at] : null))
    .filter(Boolean);
  // AND THE TICKS ARE THE DEFAULT SET until somebody moves one.
  expect(ticked).toEqual([
    "Priority",
    "Key",
    "Status",
    "Title",
    "Due",
    "Type",
    "Assignee",
    "Updated",
  ]);
});

// A BAND SAYS BOTH NUMBERS, on either shape. The engine's count is over the
// whole group and the rows under it are a page, so a heading reading `3` over
// two visible rows is the number a person plans against — the rule the grid's
// own bands already kept and the hand-rolled list restated.
test("a grouped answer draws bands with the engine's count on both shapes", async () => {
  const grouped = {
    work_items: {
      items: [],
      groups: [{ key: "todo", count: 3, rows: [row("1"), row("2")] }],
      total_hint: 3,
      complete: true,
    },
  };
  for (const shape of ["list", "table"]) {
    location.hash = `#/worklet?shape=${shape}&group_by=status`;
    serving(grouped);
    const { container } = mountWork();
    await waitFor(() =>
      expect(container.querySelector(".crewlet-data-grid__band-head")).toBeTruthy(),
    );
    const band = container.querySelector(".crewlet-data-grid__band-head")!;
    expect(band.textContent, shape).toContain("To do");
    expect(band.textContent, shape).toContain("2 of 3");
    expect(container.querySelectorAll(".crewlet-data-grid__row").length, shape).toBe(2);
    cleanup();
  }
});

// A SECOND AXIS IS A BAND INSIDE A BAND, on either shape — and the table drew
// NEITHER. `buildItemsParams` sends `group_by2` for both, the answer comes back
// with the rows under `subgroups` rather than under `groups[].rows`, and a grid
// that read only `rows` drew one empty heading per group with every row of the
// answer nowhere on the screen.
test("a twice-grouped answer nests its bands and keeps its rows", async () => {
  const nested = {
    work_items: {
      items: [],
      groups: [
        {
          key: "todo",
          count: 2,
          rows: [],
          subgroups: [{ key: "ada", count: 2, rows: [row("1", { assignee: "ada" }), row("2")] }],
        },
      ],
      total_hint: 2,
      complete: true,
    },
  };
  for (const shape of ["list", "table"]) {
    location.hash = `#/worklet?shape=${shape}&group_by=status&group_by2=assignee`;
    serving(nested);
    const { container } = mountWork();
    await waitFor(() =>
      expect(container.querySelectorAll(".crewlet-data-grid__row").length).toBe(2),
    );
    const bands = [...container.querySelectorAll(".crewlet-data-grid__band-head")].map(
      (el) => el.textContent,
    );
    expect(bands.length, shape).toBe(2);
    expect(bands[0], shape).toContain("To do");
    expect(bands[1], shape).toContain("Ada Okonkwo");
    // THE OUTER BAND COUNTS WHAT IS UNDER IT, sub-bands included — read off
    // its own `rows` it reported every twice-grouped group as holding nothing.
    expect(bands[0], shape).toContain("2");
    cleanup();
  }
});

// THE END OF A COMPLETE ANSWER IS SAID ON BOTH SHAPES. The list closed with it
// and the table closed with "N loaded" — a count the toolbar three lines above
// already carries — so the one shape a reader picks to compare a field was the
// one that could not tell them whether they were looking at all of it.
test("the foot says the end of it on both shapes", async () => {
  for (const shape of ["list", "table"]) {
    location.hash = `#/worklet?shape=${shape}`;
    serving({
      work_items: { items: [row("1"), row("2")], groups: [], total_hint: 2, complete: true },
    });
    const { container } = mountWork();
    await waitFor(() => expect(container.querySelector(".crewlet-data-grid__foot")).toBeTruthy());
    expect(container.querySelector(".crewlet-data-grid__foot")?.textContent, shape).toBe(
      "That is all of it · 2 items",
    );
    cleanup();
  }
});

// ---------------------------------------------------------------------------
// The table, and the trash
// ---------------------------------------------------------------------------

/** The builtin strip as the engine mints it, with one tab chosen as default. */
function strip(defaultKey: string) {
  const rows = [
    { key: "list", name: "List", type: "list", params: {} },
    { key: "table", name: "Table", type: "table", params: {} },
    {
      key: "trash",
      name: "Trash",
      type: "table",
      params: { removed: "true", show_closed: "true" },
    },
  ];
  return {
    views: rows.map((v) => ({
      ...v,
      container: { kind: "workspace", id: "" },
      builtin: true,
      default: v.key === defaultKey,
    })),
    complete: true,
  };
}

/** What `work_items` was actually asked, which is the claim most of these make. */
function asked(query: ReturnType<typeof serving>): Record<string, unknown> {
  // THE CALL'S SECOND ARGUMENT, which the stub's own signature does not
  // declare — `serving` takes the question alone, because every other case
  // here asks only which questions were put. The parameters are the whole
  // claim of the cases below, so they are read off the recorded call.
  const calls = query.mock.calls as unknown as [string, Record<string, unknown>?][];
  return calls.findLast(([what]) => what === "work_items")?.[1] ?? {};
}

// THE TRASH ASKS FOR REMOVED WORK WHATEVER STATE IT WAS IN.
//
// This is the end of the round trip `seededScope` sits in the middle of. The
// tab's own parameters say `removed=true, show_closed=true`; the scope segment
// is seeded from those parameters and then WRITES ITS GROUP BACK over them.
// Seeded `open` — which is what a view naming no `status_group` used to get —
// it wrote `status_group=not_started,active`, so the one tab whose whole job is
// "what did my assistant delete" answered with the removed tasks that were
// still open and hid every removal of anything already done. Silently: the
// rows it showed were real.
test("the trash asks for removed work without re-narrowing it to open", async () => {
  const query = serving({
    work_views: strip("trash"),
    work_items: { items: [], groups: [], complete: true },
    work_activity: { records: [], complete: true },
  });
  mountWork();
  await waitFor(() => expect(asked(query).removed).toBe("true"));
  expect(asked(query).show_closed).toBe("true");
  expect(asked(query).status_group).toBeUndefined();
});

// AND THE SAME TRASH FROM ITS OWN ADDRESS. `removed=true` arrives on a link
// somebody sent as often as from the Filter menu, and the wider scope was
// written only by the menu's gesture — so the address opened on Show = Open,
// "1 in Open", with every removal of finished work hidden. The widening is the
// scope's DEFAULT under the trash now, whichever way the reader arrived.
test("the trash opened by its address asks for removed work in every state", async () => {
  location.hash = "#/worklet?removed=true";
  const query = serving({
    work_views: strip("list"),
    work_items: { items: [], groups: [], complete: true },
    work_activity: { records: [], complete: true },
  });
  mountWork();
  await waitFor(() => expect(asked(query).removed).toBe("true"));
  expect(asked(query).status_group).toBeUndefined();
});

// THE TRASH'S HEADS DRAW THE ORDER ITS ROWS ARE IN: the engine orders a
// removed listing by removal, newest first, when nothing names an order, and
// the trash names none. Read from the company's default instead, Updated read
// "descending" over rows in removal order, and two presses on it silently
// handed the rows back to removal order.
test("the trash draws its removal order on the Removed head", async () => {
  location.hash = "#/worklet?removed=true&shape=table";
  const query = serving({
    work_views: strip("table"),
    work_items: {
      items: [row("1", { removed: true } as Partial<WorkSummary>)],
      groups: [],
      complete: true,
    },
    work_activity: { records: [], complete: true },
  });
  mountWork();
  await waitFor(() => expect(asked(query).removed).toBe("true"));
  // NO ORDER IS SENT: the engine's own removal order applies.
  expect(asked(query).sort).toBeUndefined();
  const head = (name: string) =>
    screen.getAllByRole("columnheader").find((h) => h.textContent?.startsWith(name));
  await waitFor(() => expect(head("Removed")?.getAttribute("aria-sort")).toBe("descending"));
  expect(head("Updated")?.getAttribute("aria-sort")).toBeNull();
  // AND THE PICKER NAMES THE SAME DEFAULT.
  await openDisplay();
  expect(screen.getByRole("combobox", { name: "Sort" }).textContent).toContain(
    "Recently removed (default)",
  );
});

// AND THE ORDINARY TABLE IS AN ORDINARY BOARD QUESTION. Same tab strip, same
// screen, and none of the trash's parameters — so a reader on Table is not
// quietly looking at deleted work.
test("the table tab asks for live work, the way the list does", async () => {
  const query = serving({
    work_views: strip("table"),
    work_items: { items: [], groups: [], complete: true },
    work_activity: { records: [], complete: true },
  });
  mountWork();
  await waitFor(() => expect(query.mock.calls.some(([what]) => what === "work_items")).toBe(true));
  expect(asked(query).removed).toBeUndefined();
  expect(asked(query).status_group).toBe("not_started,active");
});

// WHO REMOVED IT COMES FROM THE HISTORY, because the row does not carry it.
//
// A list row is deliberately not a document read per card, so it has no
// tombstone on it: the removal is a fact about the COMMIT and lives in
// `work_activity`. A trash that drew the rows alone could say what is in the
// bin and not one thing about how it got there — which is the entire question
// somebody opens it with.
test("a removed row names who removed it, from the feed rather than the row", async () => {
  serving({
    work_views: strip("trash"),
    work_items: {
      items: [row("t-1", { key: "ENG-9", title: "the wrong subtree" })],
      groups: [],
      complete: true,
    },
    work_activity: {
      records: [
        {
          id: "h-1",
          log_seq: 9,
          log_stream: "CREWLET_WORK_LOG",
          log_generation: 1,
          at: "2031-04-15T00:00:00Z",
          effective_at: "2031-04-15T00:00:00Z",
          kind: "removed",
          actor: "ada",
          // THE ENGINE'S OWN VOCABULARY. `worklet.AuthorKind` mints `agent`,
          // `human`, `operator` and `system` and nothing else — this fixture
          // said `seat`, which is what the cell it exercises used to compare
          // against, so the two agreed with each other and neither agreed with
          // the wire.
          actor_kind: "agent",
          subject_kind: "task",
          subject_id: "t-1",
          subject_key: "ENG-9",
          notified: false,
        },
      ],
      complete: true,
    },
  });
  mountWork();
  // WAITED FOR ON THE NAME, not on the row. The rows and the feed are two
  // queries and the name comes from the SECOND — so waiting for the row and
  // then asserting the name synchronously passes only while the feed happens
  // to resolve in the same tick, which is what made this case flake.
  await waitFor(() => expect(screen.getAllByText("Ada Okonkwo").length).toBeGreaterThan(0));
  expect(screen.getByText("the wrong subtree")).toBeTruthy();
  // And the way back is on the row, as a control made as the reader — drawn
  // whoever is reading, and disabled with the reason where they cannot act.
  expect(screen.getByRole("button", { name: "Restore ENG-9" })).toBeTruthy();
});

// A ROW THE FEED'S PAGE DOES NOT REACH SAYS SO.
//
// The rows and the history page independently, so a task removed long enough
// ago has no entry on the loaded page. "Removed by nobody" is not a fact this
// product can state, and a blank cell in a date column reads as "just now".
test("a removal older than the loaded history draws a dash, not a blank", async () => {
  const { container } = (() => {
    serving({
      work_views: strip("trash"),
      work_items: {
        items: [row("t-2", { key: "ENG-10", title: "removed long ago" })],
        groups: [],
        complete: true,
      },
      work_activity: { records: [], complete: true },
    });
    return mountWork();
  })();
  await waitFor(() => expect(screen.getByText("removed long ago")).toBeTruthy());
  const dashed = [...container.querySelectorAll(".crewlet-empty-value")].filter((el) =>
    (el.textContent ?? "").includes("older than the loaded history"),
  );
  expect(dashed.length).toBeGreaterThan(0);
});

// A PURGE HAS NO ROW AT ALL, AND IS STILL ON THE SCREEN.
//
// A removal hides a task and a restore brings it back at any age. A purge
// destroys the rows, so there is nothing for the grid to list and the history
// entry is the only evidence the work ever existed. Drawn nowhere, an emptied
// trash is indistinguishable from a company that has removed nothing.
test("a purged task appears in its own band, marked irreversible", async () => {
  serving({
    work_views: strip("trash"),
    work_items: { items: [], groups: [], complete: true },
    work_activity: {
      records: [
        {
          id: "h-2",
          log_seq: 11,
          log_stream: "CREWLET_WORK_LOG",
          log_generation: 1,
          at: "2031-04-14T00:00:00Z",
          effective_at: "2031-04-14T00:00:00Z",
          kind: "purged",
          actor: "U0FOUNDER",
          actor_kind: "operator",
          subject_kind: "task",
          subject_id: "t-3",
          subject_key: "ENG-11",
          excerpt: "duplicate of **ENG-4**",
          notified: false,
        },
      ],
      complete: true,
    },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("Purged")).toBeTruthy());
  // WITHIN THE BAND. The same record also reaches the screen's ordinary
  // activity feed — one is a page of the whole log and the other is the three
  // tombstone kinds — and a purge honestly belongs in both, so the assertions
  // that are about THIS band have to be scoped to it.
  const band = screen.getByText("Purged").closest(".crewlet-card") as HTMLElement;
  expect(band).toBeTruthy();
  // FLATTENED, like the feed's. An operator's own reason is free text, so it can
  // carry markdown too, and an excerpt rendered two ways on one screen is the
  // drift a shared helper exists to stop.
  expect(within(band).getByText("duplicate of ENG-4")).toBeTruthy();
  expect(band.textContent).not.toContain("**");
  // ITS OWN BAND, SAYING IT IS IRREVERSIBLE, once rather than on every row.
  expect(within(band).getByText(/can.t be restored/)).toBeTruthy();
  // NO LINK. The task is gone, so an anchor would lead to a NotFound on every
  // row — and the key is the entry's own, because there is no task row left to
  // resolve one from.
  // BY ROLE, not by walking up from a span: a wrapper element's own
  // `closest("a")` is null whether or not the anchor is INSIDE it, which is an
  // assertion that passes either way.
  expect(within(band).getByText("ENG-11")).toBeTruthy();
  expect(within(band).queryByRole("link", { name: "ENG-11" })).toBeNull();
  // AND AN EMPTY TRASH IS NOT "NOTHING MATCHES": the band above IS the answer
  // on a company whose removals have all been purged.
  expect(screen.queryByText("Nothing matches")).toBeNull();
});

// ---------------------------------------------------------------------------
// The filter bar
// ---------------------------------------------------------------------------

// THE BAR IS A TOOLBAR, and `toolbar` is not a synonym for "the row of
// controls at the top": `.screen:has(.toolbar)` is what publishes
// `--sticky-top`, which is the offset every other sticky band in the same
// scroller starts at — the grid's column heads and a list's group bands among
// them. Hand-rolled, this bar restated every one of `.toolbar`'s declarations
// and omitted the class, so the property stayed at its 0px default and the
// table's own header parked underneath an opaque band. See
// styles/sticky.test.ts for the other half of this; a class name is the only
// part of it the DOM can see.
test("the bar declares itself the screen's toolbar", async () => {
  serving({ work_items: { items: [], groups: [], complete: true } });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".work-bar")).toBeTruthy());
  expect(container.querySelector(".work-bar")?.classList.contains("toolbar")).toBe(true);
});

// ONE ROW, ONE READING ORDER: what is drawn (the shapes and the views), what
// narrows it (the chips ending in "+ Filter"), how it is arranged (which work,
// Group by), how much there is, then the substring box and Display. A second
// row cost every Work screen a row of height above the list.
// Mutation: split the row in two again, or reorder it, and this goes red.
test("one toolbar row holds the drawing, the chips, the arrangement, the count and the tools", async () => {
  location.hash = "#/worklet/tasks?priority=high";
  serving({ work_items: { items: [], groups: [], complete: true } });
  const { container } = mountWork();
  await waitFor(() =>
    expect(container.querySelector(".work-summary")?.textContent).toContain("in Open"),
  );
  const rows = container.querySelectorAll(".work-view > .toolbar");
  expect(rows).toHaveLength(1);
  const bar = rows[0] as HTMLElement;
  expect(container.querySelector(".work-tabs")).toBeNull();
  const filters = within(bar).getByRole("group", { name: "Filters" });
  const read = [
    within(bar).getByRole("radiogroup", { name: "Draw as" }),
    within(bar).getByRole("radiogroup", { name: "Saved views" }),
    within(filters).getByText("Priority"),
    within(filters).getByRole("button", { name: "Filter" }),
    within(bar).getByRole("combobox", { name: "Which work" }),
    within(bar).getByRole("combobox", { name: "Group by" }),
    bar.querySelector(".work-summary")!,
    within(bar).getByRole("searchbox", { name: /key or title/ }),
    within(bar).getByRole("button", { name: "Display" }),
  ];
  for (let at = 1; at < read.length; at++) {
    expect(
      read[at - 1]!.compareDocumentPosition(read[at]!) & Node.DOCUMENT_POSITION_FOLLOWING,
      `item ${at} follows item ${at - 1}`,
    ).toBeTruthy();
  }
  // "+ FILTER" IS IN THE ROW ONCE, and the order is Display's, not the row's.
  expect(within(bar).getAllByRole("button", { name: "Filter" })).toHaveLength(1);
  expect(within(bar).queryByRole("combobox", { name: "Sort" })).toBeNull();
  // AND NO PICKER PER FIELD. A control per field is what the Filter menu
  // replaces, and one left behind would be a second way to set the same key.
  expect(within(bar).queryByLabelText("Status")).toBeNull();
  expect(within(bar).queryByLabelText("Assignee")).toBeNull();
});

// ON A PHONE THE ARRANGEMENT FOLDS INTO DISPLAY: the bar's one line cut Group
// by at the edge and put Sort past it, so at a phone's width which work, Group
// by and Sort open from Display and the bar keeps the chips and the count.
// Mutation: keep them in the bar at every width and the bar holds them.
test("on a phone, which work, Group by and Sort are in Display, not the bar", async () => {
  const screenWidth = installWindow(390);
  try {
    serving({ work_items: { items: [], groups: [], complete: true } });
    const { container } = mountWork();
    await waitFor(() => expect(container.querySelector(".work-bar")).toBeTruthy());
    const bar = container.querySelector(".work-bar") as HTMLElement;
    expect(within(bar).queryByRole("combobox", { name: "Group by" })).toBeNull();
    expect(within(bar).queryByRole("combobox", { name: "Sort" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Display" }));
    const panel = await screen.findByRole("dialog", { name: "Display" });
    expect(within(panel).getByRole("combobox", { name: "Which work" })).toBeTruthy();
    expect(within(panel).getByRole("combobox", { name: "Group by" })).toBeTruthy();
    expect(within(panel).getByRole("combobox", { name: "Sort" })).toBeTruthy();
  } finally {
    screenWidth.restore();
  }
});

// ON A PHONE THE BAR'S RUN SCROLLS, AND SAYS SO: the edge with more past it
// carries the attribute the sheet fades, because a control cut at the edge
// ("No g") with nothing to say more was past it read as a broken label. The
// RUN fades, never the sticky band it sits on. (The shapes no longer scroll:
// drawn as glyphs in the kit's segmented row they fit on a phone's line.)
test("a list scroller wider than its box marks the edge with more past it", async () => {
  const had = {
    scroll: Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollWidth"),
    client: Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth"),
  };
  const widths = (el: HTMLElement) => (el.classList.contains("work-bar-run") ? [745, 356] : [0, 0]);
  Object.defineProperty(HTMLElement.prototype, "scrollWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return widths(this)[0];
    },
  });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return widths(this)[1];
    },
  });
  try {
    location.hash = "#/worklet/tasks?status=in_progress";
    serving({ work_items: { items: [], groups: [], complete: true } });
    const { container } = mountWork();
    await waitFor(() => expect(container.querySelector(".work-bar-run")).toBeTruthy());
    await waitFor(() =>
      expect(container.querySelector(".work-bar-run")?.hasAttribute("data-more-end")).toBe(true),
    );
    expect(container.querySelector(".work-bar")?.hasAttribute("data-more-end")).toBe(false);
  } finally {
    for (const [key, d] of [
      ["scrollWidth", had.scroll],
      ["clientWidth", had.client],
    ] as const) {
      if (d) Object.defineProperty(HTMLElement.prototype, key, d);
      else delete (HTMLElement.prototype as unknown as Record<string, unknown>)[key];
    }
  }
});

// A CHIP IS DRAWN ONLY WHERE A FILTER IS APPLIED, so an unfiltered list's chip
// row is "+ Filter" alone — which is the whole difference from a bar of
// controls that were all drawn whether or not they were set.
test("an unfiltered list draws no chips, and a filtered one says the whole narrowing", async () => {
  serving({ work_items: { items: [], groups: [], complete: true } });
  const bare = mountWork();
  await waitFor(() => expect(bare.container.querySelector(".work-bar")).toBeTruthy());
  expect(bare.container.querySelector(".crewlet-filter-pill__field")).toBeNull();
  cleanup();

  location.hash = "#/worklet?assignee=ada&blocked=true";
  serving({ work_items: { items: [], groups: [], complete: true } });
  const filtered = mountWork();
  await waitFor(() => expect(filtered.container.querySelector(".work-chips")).toBeTruthy());
  const chips = filtered.container.querySelector(".work-chips") as HTMLElement;
  // The company's own word for the person, not the handle the URL carries.
  expect(within(chips).getByText("Ada Okonkwo")).toBeTruthy();
  expect(within(chips).getByText("Blocked")).toBeTruthy();
  // And one control that takes them all off.
  expect(within(chips).getByText("Clear")).toBeTruthy();
});

// TAKING A CHIP OFF CLEARS THE ONE KEY IT NAMES and nothing else, which is
// what makes a chip removable without a table of removers beside the table of
// chips.
test("removing a chip clears its own key and leaves the rest", async () => {
  location.hash = "#/worklet?assignee=ada&priority=high";
  serving({ work_items: { items: [], groups: [], complete: true } });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".work-chips")).toBeTruthy());
  const chips = container.querySelector(".work-chips") as HTMLElement;
  fireEvent.click(within(chips).getByLabelText("Remove the Assignee is Ada Okonkwo filter"));
  await waitFor(() => expect(location.hash).not.toContain("assignee=ada"));
  expect(location.hash).toContain("priority=high");
});

// THE SAVED VIEWS ARE THE STRIP AND THE SHAPES ARE NOT. A saved view is a
// QUERY somebody arranged; a shape is how any query is drawn. Mixed into one
// strip they read as the same kind of thing, and a company with four saved
// views had a strip of nine.
test("the strip holds what somebody saved, never the five shapes", async () => {
  serving({
    work_views: {
      views: [
        ...["list", "board", "table"].map((key) => ({
          id: "",
          key,
          name: key[0]!.toUpperCase() + key.slice(1),
          type: key,
          container: { kind: "workspace", id: "" },
          builtin: true,
          default: key === "board",
          params: {},
        })),
        {
          id: "v-1",
          key: "overdue-by-owner",
          name: "Overdue, by owner",
          type: "list",
          container: { kind: "workspace", id: "" },
          builtin: false,
          pinned: true,
          params: { group_by: "assignee" },
        },
        {
          id: "v-2",
          key: "unpinned",
          name: "Somebody else's triage",
          type: "list",
          container: { kind: "workspace", id: "" },
          builtin: false,
          params: {},
        },
      ],
      complete: true,
    },
    work_items: { items: [], groups: [], complete: true },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("Overdue, by owner")).toBeTruthy());
  // THE VIEWS THIS READER PINNED, behind the container's own list — and not
  // the ones they did not, which are one link away in the inventory.
  const strip = screen.getByRole("radiogroup", { name: "Saved views" });
  expect(
    within(strip)
      .getAllByRole("radio")
      .map((el) => el.textContent),
  ).toEqual(["All tasks", "Overdue, by owner"]);
});

// AND THE SHAPE IS ITS OWN KEY, so switching a saved view to another drawing
// keeps the view. They were one key, so a reader who wanted their saved board
// as a list lost the filters that made it theirs.
test("the shape is a key beside the view rather than the same one", async () => {
  location.hash = "#/worklet?view=overdue-by-owner&shape=list";
  const query = serving({
    work_views: {
      views: [
        {
          id: "v-1",
          key: "overdue-by-owner",
          name: "Overdue, by owner",
          type: "board",
          container: { kind: "workspace", id: "" },
          builtin: false,
          params: { assignee: "ada" },
        },
      ],
      complete: true,
    },
    work_items: { items: [], groups: [], complete: true },
  });
  mountWork();
  // THE VIEW'S OWN FILTER SURVIVED the shape override, which is the whole
  // point of the two keys.
  await waitFor(() => expect(asked(query).assignee).toBe("ada"));
  // And a list is a paged question rather than a set of columns.
  expect(asked(query).limit).toBe(100);
  expect(asked(query).group_by).toBeUndefined();
});

// ---------------------------------------------------------------------------
// The sparse state
// ---------------------------------------------------------------------------

/** A project row, for the one fact these cases need from the directory. */
const listedProject = (counts = { todo: 0, active: 0, done: 0, closed: 0 }): WorkProjectRow => ({
  key: "ENG",
  name: "Engineering",
  unit: { resolved: true },
  lead: {},
  task_counts: counts,
  version: 1,
});

// THE LANDING SHAPE IS THE LIST, and nothing in the engine decides it: no
// builtin view is marked `default`, so this fallback is what every company that
// has saved nothing lands on. A board's information is the comparison ACROSS
// its lanes, so at one item it is one 292px card in a 1500px field — where a
// list degrades to one full-width row and is still a list.
test("a container with no default view opens on the list", async () => {
  const query = serving({
    work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true },
  });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".crewlet-data-grid")).toBeTruthy());
  // A LIST IS A PAGED QUESTION rather than a set of columns, which is the half
  // of this that reaches the engine.
  expect(asked(query).limit).toBe(100);
  expect(asked(query).group_by).toBeUndefined();
  expect(asked(query).group_limit).toBeUndefined();
  // And the shape row says which shape is on without anything opening.
  expect(screen.getByRole("radio", { name: "List", checked: true })).toBeTruthy();
  expect(container.querySelector(".work-board")).toBeNull();
});

// A BOARD IS THE WORKFLOW, NOT THE OCCUPIED PART OF IT — and the ENGINE says
// so: `work_items` carries every column the query's own predicate admits, the
// empty ones at `count: 0` with an empty row list, so the one-item company
// gets the denominator the comparison a board exists for needs. What is left
// here is the DRAWING: a zero lane is a head with its count and a body saying
// it is empty, rather than a heading over nothing.
test("a board draws every declared lane the scope admits, and says which are empty", async () => {
  // THE OPEN SEGMENT, chosen: a board opens on Recent, whose Done lane holds
  // the week's deliveries — see the case after this one.
  location.hash = "#/worklet?shape=board&scope=open";
  serving({
    work_items: {
      items: [],
      // AS THE ENGINE SENDS IT on the Open segment: the three open statuses,
      // and no Done lane, because the query excluded finished work.
      groups: [
        { key: "todo", count: 1, rows: [row("1")] },
        { key: "in_progress", count: 0, rows: [] },
        { key: "in_review", count: 0, rows: [] },
      ],
      total_hint: 1,
      complete: true,
    },
  });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".work-board")).toBeTruthy());
  const heads = [...container.querySelectorAll(".work-col-head")].map((el) => el.textContent ?? "");
  expect(heads.length).toBe(3);
  expect(heads[0]).toContain("To do");
  expect(heads[1]).toContain("In progress");
  expect(heads[2]).toContain("In review");
  // A ZERO LANE CARRIES ITS OWN COUNT and says it is empty, rather than being a
  // heading over nothing.
  expect(heads[1]).toContain("0");
  expect(container.querySelectorAll(".work-col-empty").length).toBe(2);
  // AND NO DEAD DONE LANE: the Open segment's query cannot return one, so
  // drawing it would be a column the reader can never fill from here.
  expect(heads.some((head) => head.includes("Done"))).toBe(false);
});

// AN OPEN SET IS NOT A BOARD. A lane per possible assignee is every handle the
// company could ever hold, so an assignee board is still the answer's own.
test("an assignee board draws only the columns the answer carried", async () => {
  location.hash = "#/worklet?shape=board&group_by=assignee";
  serving({
    work_items: {
      items: [],
      groups: [{ key: "ada", count: 1, rows: [row("1", { assignee: "ada" })] }],
      total_hint: 1,
      complete: true,
    },
  });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".work-board")).toBeTruthy());
  expect(container.querySelectorAll(".work-col-head").length).toBe(1);
});

// THE STRIP IS DRAWN WHETHER OR NOT ANYBODY HAS SAVED ANYTHING. Its first tab
// is the container's own list — a real destination, and the one thing that
// names this page inside its own content column — so gating the whole strip on
// somebody else's saved query left the toolbar as the top edge of the screen.
test("the strip and its way into the inventory survive a company that saved nothing", async () => {
  serving({ work_items: { items: [], groups: [], complete: true } });
  mountWork();
  await waitFor(() =>
    expect(screen.getByRole("radio", { name: "All tasks", checked: true })).toBeTruthy(),
  );
  // A REAL ANCHOR, middle-clickable like every other way out of a screen.
  const more = screen.getByRole("link", { name: "All saved views" });
  expect(more.tagName).toBe("A");
  // THE KIT'S TIP SAYS IT on hover and focus; no native title beside it.
  expect(more.hasAttribute("title")).toBe(false);
  fireEvent.keyDown(document.body, { key: "Tab" });
  act(() => more.focus());
  expect(screen.getByRole("tooltip").textContent).toBe("All saved views");
  expect(more.getAttribute("href")).toBe("#/worklet/views");
  // AND NO COUNT ON THE CONTAINER TAB. The engine's total is over the FILTER
  // rather than over the container, so a number here would read as the
  // container's size and be the size of whatever is narrowed.
  expect(screen.getByRole("radio", { name: "All tasks" }).textContent).toBe("All tasks");
});

// (a) A NARROWING THAT MATCHED NOTHING CARRIES THE CONTROL THAT REMOVES IT,
// rather than a sentence describing one.
test("a filtered list that matched nothing offers to clear the filters", async () => {
  location.hash = "#/worklet?assignee=ada";
  serving({
    work_items: { items: [], groups: [], total_hint: 0, complete: true },
    work_projects: { projects: [listedProject()], total: 1, complete: true },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("Nothing matches")).toBeTruthy());
  fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
  await waitFor(() => expect(location.hash).not.toContain("assignee=ada"));
});

// (b) NOTHING IN THIS SCOPE IS NOT A FILTER THAT MATCHED NOTHING. "Widen them"
// named a control that is not on the screen: a chip row exists only when a
// filter does, so an unfiltered list had nothing to widen and nothing to clear.
test("an unfiltered list with nothing open names the scope switch, not the filters", async () => {
  serving({
    work_items: { items: [], groups: [], total_hint: 0, complete: true },
    work_projects: { projects: [listedProject()], total: 1, complete: true },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("Nothing is open")).toBeTruthy());
  expect(screen.queryByText("Nothing matches")).toBeNull();
  // AND IT CLAIMS NO NUMBER AT WORKSPACE SCOPE: `work_items` counts what
  // MATCHED, so how much finished work sits behind the other segment is not in
  // this answer at all. It names the switch and says nothing about what is
  // behind it, where a project's own counted sentence can say exactly.
  expect(screen.queryByText(/\d+ finished items? (is|are) under Closed/)).toBeNull();
  expect(screen.getByText(/Finished work is under Closed/)).toBeTruthy();
});

// (c) AND A COMPANY THAT HAS FILED NOTHING GETS ONE PANEL, not two stacked.
// The page holds the wider fact — the project list — and the list holds the
// rows, so neither can gate the other's sentence without being told.
test("a first-run company gets the page's own panel and no second one from the list", async () => {
  serving({
    work_items: { items: [], groups: [], total_hint: 0, complete: true },
    work_projects: { projects: [], total: 0, census: { active: 0, archived: 0 }, complete: true },
  });
  mountWork();
  await waitFor(() => expect(screen.getByText("No work has been filed yet")).toBeTruthy());
  expect(screen.queryByText("Nothing is open")).toBeNull();
  expect(screen.queryByText("Nothing matches")).toBeNull();
});

// A LIST THAT REACHED ITS END AND ONE THAT WAS CUT OFF ended the same way:
// rows, then page ground. The count in the bar is silent once everything
// matching is on screen (`totalHint`) and a cursor is invisible, so the reader
// of a page could not tell whether there was another one. A cut-off list ends
// in the way to the rest instead, with what is loaded out of how many match.
test("a complete list closes with the end of it and an incomplete one does not", async () => {
  serving({
    work_items: { items: [row("1"), row("2")], groups: [], total_hint: 2, complete: true },
  });
  const whole = mountWork();
  await waitFor(() =>
    expect(whole.container.querySelector(".crewlet-data-grid__foot")).toBeTruthy(),
  );
  expect(whole.container.querySelector(".crewlet-data-grid__foot")?.textContent).toBe(
    "That is all of it · 2 items",
  );
  cleanup();

  serving({
    work_items: {
      items: [row("1"), row("2")],
      groups: [],
      total_hint: 240,
      next_cursor: "c1",
      complete: true,
    },
  });
  const paged = mountWork();
  await waitFor(() => expect(paged.container.querySelector(".crewlet-data-grid")).toBeTruthy());
  expect(paged.container.textContent).not.toContain("That is all of it");
  expect(screen.getByRole("button", { name: "Load more" })).toBeTruthy();
  expect(paged.container.textContent).toContain("2 of 240 loaded");
});

// AND A NARROWING CHANGES THE NOUN AND NOTHING ELSE. It never says how many the
// filter hides: the engine's `total_hint` is counted over the same predicate as
// the rows, so the unfiltered total is not in this answer and synthesising it
// would take a second query at a second instant.
test("a narrowed list says its rows are the ones that match, and counts nothing else", async () => {
  location.hash = "#/worklet?assignee=ada";
  serving({
    work_items: { items: [row("1")], groups: [], total_hint: 1, complete: true },
  });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector(".crewlet-data-grid__foot")).toBeTruthy());
  expect(container.querySelector(".crewlet-data-grid__foot")?.textContent).toBe(
    "That is all of it · 1 item matches",
  );
});

// THE UNSET COLUMN IS A COLUMN, and its overflow has to reach it. `group=` with
// nothing after it is the engine's own key for the rows with no value on the
// axis (`Params.Has` is what tells it from an absent key) — and every writer on
// this screen read an empty value as "no key": the query builder dropped it,
// `useParam` could not say it, and the address writer deleted it. So following
// "2 more" out of Unassigned loaded the whole board, which is the one column
// overflow a lead actually follows.
test("the unset column's overflow narrows to that column rather than the whole board", async () => {
  location.hash = "#/worklet?shape=board&group_by=assignee";
  const query = serving({
    work_items: {
      items: [],
      groups: [{ key: "", count: 3, rows: [row("1")] }],
      total_hint: 3,
      complete: true,
    },
  });
  const { container } = mountWork();
  await waitFor(() => expect(container.querySelector("a.work-col-more")).toBeTruthy());
  const more = container.querySelector("a.work-col-more") as HTMLAnchorElement;
  // THE LINK CARRIES THE KEY WITH NOTHING AFTER IT, which is what a middle
  // click follows.
  expect(more.getAttribute("href")).toContain("group_by=assignee");
  expect(more.getAttribute("href")).toMatch(/[?&]group=(&|$)/);
  // AND THE CLICK NAMES THE SAME PLACE, down to the key being present.
  fireEvent.click(more);
  await waitFor(() => expect(location.hash).toContain("shape=list"));
  expect(new URLSearchParams(location.hash.split("?")[1]).has("group")).toBe(true);
  // Which reaches the wire as a narrowing rather than as nothing.
  await waitFor(() => expect(asked(query).group).toBe(""));
  expect(asked(query).group_by).toBe("assignee");
  // And the chip says which column it is, in the axis's own word — the same
  // resolver the column head it came from uses, so the two cannot disagree.
  const chips = container.querySelector(".work-chips") as HTMLElement;
  expect(within(chips).getByText("Unassigned")).toBeTruthy();
  expect(within(chips).getByText("Assignee")).toBeTruthy();
});

// EVERY ROW IS REACHABLE. The list stopped at its first page: the hundred-and-
// first task in a project was on no screen, and the foot said only that more
// existed. "Load more" follows the answer's own cursor, and the rows after it
// are drawn below the first page's.
test("rows past the first page are reachable", async () => {
  const pages: Record<string, unknown> = {
    "": {
      items: [row("1"), row("2")],
      groups: [],
      total_hint: 3,
      next_cursor: "c-2",
      complete: true,
    },
    "c-2": { items: [row("3")], groups: [], total_hint: 3, complete: true },
  };
  const query = vi.fn(async (what: string, params?: Record<string, unknown>) =>
    what === "work_items" ? pages[String(params?.cursor ?? "")] : {},
  );
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(withDerived({ name: "Acme", roles: [] }) as never);
  mountWork();
  await waitFor(() => expect(screen.getByText("a task called 2")).toBeTruthy());
  expect(screen.queryByText("a task called 3")).toBeNull();
  expect(screen.getByText("2 of 3 loaded")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Load more" }));
  await waitFor(() => expect(screen.getByText("a task called 3")).toBeTruthy());
  // THE SAME QUESTION, from where the first page stopped.
  const next = (query.mock.calls as unknown as [string, Record<string, unknown>?][]).find(
    ([what, params]) => what === "work_items" && params?.cursor === "c-2",
  );
  expect(next?.[1]?.limit).toBe(100);
  // AND THE LIST IS WHOLE: no way to more, and the foot says it is all of it.
  await waitFor(() => expect(screen.queryByRole("button", { name: "Load more" })).toBeNull());
});

// A CURSOR THE ENGINE REFUSES STARTS THE LIST AGAIN. A list sorted by the org
// chart or the type catalogue refuses a cursor minted before either changed,
// as `bad_params`, and pressing "Load more" again would be refused for ever.
// The list goes back to its first page, asks it again for a cursor of the
// order as it is now, and the foot says why.
test("a refused cursor starts the list again from the top and says so", async () => {
  const query = vi.fn(async (what: string, params?: Record<string, unknown>) => {
    if (what !== "work_items") return {};
    if (params?.cursor) throw new Error("bad_params");
    return {
      items: [row("1"), row("2")],
      groups: [],
      total_hint: 3,
      next_cursor: "c-2",
      complete: true,
    };
  });
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(withDerived({ name: "Acme", roles: [] }) as never);
  mountWork();
  await waitFor(() => expect(screen.getByText("a task called 2")).toBeTruthy());
  const firstPages = () =>
    (query.mock.calls as unknown as [string, Record<string, unknown>?][]).filter(
      ([what, params]) => what === "work_items" && !params?.cursor,
    ).length;
  const asked = firstPages();
  fireEvent.click(screen.getByRole("button", { name: "Load more" }));
  await waitFor(() =>
    expect(
      screen.getByText("This list changed since it was loaded, so it starts again from the top."),
    ).toBeTruthy(),
  );
  expect(screen.queryByText("Couldn’t load more. Try again.")).toBeNull();
  await waitFor(() => expect(firstPages()).toBeGreaterThan(asked));
  expect(screen.getByRole("button", { name: "Load more" })).toBeTruthy();
});
