/**
 * The builder canvas: its tree, its keys, its menus and its layout.
 *
 * What these protect:
 * - the chart is an ARIA tree whose items say their level, position and
 *   expansion, and hold nothing focusable: the pointer's buttons sit beside
 *   them, hidden and out of the tab order;
 * - the arrows, Home, End and type-ahead move one roving tab stop, Enter
 *   edits, Delete and Backspace delete (never the company, never read-only),
 *   and the ContextMenu key or Shift+F10 opens the node's menu in the canvas
 *   overlay, returning focus to the node;
 * - the Add, More and lead menus ask the Builder for exactly the action
 *   named, and the lead is chosen in place;
 * - the reporting chart is the engine's forest with the cycle group, read-only;
 * - focus lands where the Builder sends it after an add, a delete, a move, an
 *   undo and a redo, opening a collapsed unit on the way and never scrolling;
 * - a live push changes the word a seat's caption says and never the layout;
 * - the first view is the whole company, and closed branches are the address's.
 *
 * jsdom has no layout, so `LayoutObserver` reports sizes (see `viewTestkit`).
 */

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import type { AgentRow, CompanyDocument, ConfigRole, ConfigUnit } from "~/protocol/index.ts";
import { indexOrg, nameOfIn } from "~/lib/seats.ts";
import { seatLiveOf, type LiveOrg } from "~/lib/seatLive.ts";
import { withDerived } from "~/test/org.ts";
import { StructureLiveProvider } from "../structureLive.tsx";
import type { ChartKind } from "./BuilderContext.tsx";
import { CanvasView, type Adding } from "./CanvasView.tsx";
import { tagOf, writeView } from "./chartPlace.ts";
import { OrgNodeLabel } from "@crewlethq/ui";
import { COMPANY_KEY, seatKey, unitKey, type NodeKey } from "./model/keys.ts";
import type { BuilderState } from "./model/reducer.ts";
import { fixtureCompany, fixtureDerived } from "./model/testkit.ts";
import { answered, checkedEdit, PLACED, record, scopedState } from "./testState.ts";
import {
  BuilderHarness,
  LayoutObserver,
  builderSpies,
  canvasWorld,
  CARD_WIDTH,
  ROW_HEIGHT,
  chartCard,
  chartCards,
  chartLinks,
  harnessProbe,
  isCanvasViewport,
  VIEWPORT,
  nodeName,
  nodeTrailing,
  type BuilderSpies,
  type HarnessProbe,
} from "./viewTestkit.tsx";
import { CANVAS_MIN_ZOOM, focusables } from "@crewlethq/ui";
import { menuEntryLabel } from "~/testing.tsx";
import { parseHash } from "~/app/router.tsx";
import { CHART_FIT_FLOOR, CHART_LEGIBLE_ZOOM } from "~/ui/canvasView.ts";
import { afterMicrotasks } from "~/test/settle.ts";

/** The fixture with a purple Crewlet written on every agent seat that names no look. */
function withLooks(doc: CompanyDocument): CompanyDocument {
  const look = (role: ConfigRole): ConfigRole =>
    role.kind === "human" || role.avatar
      ? role
      : { ...role, avatar: { character: "crewlet", color: "purple" } };
  const unit = (u: ConfigUnit): ConfigUnit => ({
    ...u,
    ...(u.roles ? { roles: u.roles.map(look) } : {}),
    ...(u.children ? { children: u.children.map(unit) } : {}),
  });
  return { ...doc, roles: doc.roles?.map(look), units: doc.units?.map(unit) };
}

let restore: () => void;
beforeEach(() => {
  restore = LayoutObserver.install();
});
afterEach(() => {
  cleanup();
  restore();
  location.hash = "";
});

interface Mounted {
  spies: BuilderSpies;
  probe: HarnessProbe;
  rerender: (props?: { agents?: AgentRow[]; readOnly?: boolean; adding?: Adding | null }) => void;
  container: HTMLElement;
}

function mount(
  initial: BuilderState = checkedEdit(fixtureCompany()),
  {
    chart = "structure",
    readOnly = false,
    adding = null,
    selected = null,
  }: {
    chart?: ChartKind;
    readOnly?: boolean;
    adding?: Adding | null;
    selected?: NodeKey | null;
  } = {},
): Mounted {
  const spies = builderSpies();
  const probe = harnessProbe();
  const tree = (
    props: { agents?: AgentRow[]; readOnly?: boolean; adding?: Adding | null } = {},
  ) => (
    <BuilderHarness
      initial={initial}
      spies={spies}
      probe={probe}
      readOnly={props.readOnly ?? readOnly}
      agents={props.agents}
      selected={selected}
    >
      <CanvasView chart={chart} adding={props.adding === undefined ? adding : props.adding} />
    </BuilderHarness>
  );
  const utils = render(tree());
  LayoutObserver.settle();
  return {
    spies,
    probe,
    container: utils.container,
    rerender: (props) => {
      utils.rerender(tree(props));
      LayoutObserver.settle();
    },
  };
}

/** The treeitem whose name starts with `name`. */
const item = (name: string) =>
  screen
    .getAllByRole("treeitem")
    .find((el) => within(el).queryAllByText(name, { exact: true }).length > 0)!;
const press = (key: string, init: Partial<KeyboardEventInit> = {}) =>
  fireEvent.keyDown(document.activeElement ?? document.body, { key, ...init });
/**
 * A pointer press on a button, as a browser makes one: the press moves focus
 * to the button unless the view stops it, which jsdom leaves to the caller.
 */
const pointerPress = (name: string) => {
  const button = screen.getByRole("button", { name, hidden: true });
  if (fireEvent.mouseDown(button)) button.focus();
  fireEvent.click(button);
};
const focused = () => document.activeElement?.getAttribute("data-tree-id");
/** A menu item's label, without the shortcut hint beside it. */
const label = menuEntryLabel;
/**
 * What the design system calls the large icon step, and the dashed ring,
 * without this suite spelling either.
 *
 * ASKED BY DRAWING ONE EACH WAY AND TAKING THE DIFFERENCE, which is how the
 * chart harness finds the mark a card wears for somebody outside the system. A
 * class the package draws changes on a bump and is invisible to a reader;
 * spelt here, this suite would match nothing and report it as a defect in the
 * screen rather than in itself.
 */
const largeStep = (): string => {
  const zone = (props: { iconSize?: "md" | "lg" }) => {
    const { container, unmount } = render(<OrgNodeLabel name="x" icon={<i />} {...props} />);
    const classes = [...container.firstElementChild!.classList];
    unmount();
    return classes;
  };
  const plain = zone({});
  const extra = zone({ iconSize: "lg" }).filter((name) => !plain.includes(name))[0];
  if (!extra) throw new Error("the node label draws no large step this suite can find");
  return extra;
};

/** An element's text with a seat badge's initials left out: the name is printed beside them. */
const said = (el: Element): string =>
  [...el.childNodes]
    .map((node) =>
      node.nodeType === Node.TEXT_NODE
        ? (node.textContent ?? "")
        : node instanceof Element && !node.classList.contains("crewlet-avatar")
          ? said(node)
          : "",
    )
    .join("");

/** A treeitem's node name. */
const nameOf = (el: HTMLElement) => nodeName(el);
/**
 * The marks drawn on a node's caption, as the two sentences each carries: the
 * glyph's accessible name and the tooltip a pointer gets, which must agree.
 */
const markNames = (el: HTMLElement) =>
  [...el.querySelectorAll<HTMLElement>(".bnode-mark")].map((mark) => [
    mark.getAttribute("title"),
    mark.querySelector("[role='img']")?.getAttribute("aria-label"),
  ]);
/** The same, as one sentence each, for a claim about what a node says. */
const markSentences = (el: HTMLElement) => markNames(el).map(([tooltip]) => tooltip);

describe("which chart", () => {
  test("the chart the builder hands in is the one drawn, whatever the URL says", () => {
    // The Builder owns the `chart` param; a second reading here could disagree.
    location.hash = "#/company/org?chart=reporting";
    mount();
    expect(screen.getByRole("tree", { name: "Structure chart" })).toBeDefined();
    cleanup();
    location.hash = "#/company/org?chart=structure";
    mount(undefined, { chart: "reporting" });
    expect(screen.getByRole("tree", { name: "Reporting chart" })).toBeDefined();
  });
});

describe("the tree", () => {
  test("every node is a treeitem saying its level, position and expansion", () => {
    mount();
    expect(screen.getByRole("tree", { name: "Structure chart" })).toBeDefined();
    const shape = screen
      .getAllByRole("treeitem")
      .map((el) => [
        el.getAttribute("data-tree-id"),
        el.getAttribute("aria-level"),
        el.getAttribute("aria-posinset"),
        el.getAttribute("aria-setsize"),
        el.getAttribute("aria-expanded"),
      ]);
    expect(shape).toEqual([
      [COMPANY_KEY, "1", "1", "1", "true"],
      [seatKey("ceo"), "2", "1", "3", null],
      [unitKey("engineering"), "2", "2", "3", "true"],
      [seatKey("vp-engineering"), "3", "1", "3", null],
      [seatKey("dev"), "3", "2", "3", null],
      [unitKey("platform"), "3", "3", "3", "true"],
      [seatKey("sre"), "4", "1", "2", null],
      [seatKey("designer"), "4", "2", "2", null],
      [unitKey("sales"), "2", "3", "3", "true"],
      [seatKey("account-executive"), "3", "1", "1", null],
    ]);
  });

  /*
   * ONE COMPANY, ONE COUNT. A card counted only the seats placed directly in
   * it, so a department whose seats sit in its teams read "Department · 0
   * seats" on the chart and "department · 2 seats" on the Table. A card counts
   * what the Table counts: the seats in it and in every unit under it, and the
   * company every seat and unit it holds. Mutation: count a card's own seats.
   */
  test("a card counts the seats in it and every unit under it, as the Table does", () => {
    mount();
    const caption = (name: string) => item(name).textContent ?? "";
    // VP Engineering, Dev, SRE (in Platform) and Designer (placed by reference).
    expect(caption("Engineering")).toContain("Department · 4 seats");
    expect(caption("Platform")).toContain("Team · 2 seats");
    expect(caption("Sales")).toContain("· 1 seat");
    expect(caption("Acme")).toContain("6 seats, 3 units");
  });

  test("a treeitem holds nothing focusable, and the pointer's buttons are hidden beside it", () => {
    mount();
    for (const el of screen.getAllByRole("treeitem")) {
      expect(el.querySelectorAll("button, a, input, select, textarea, [tabindex]")).toHaveLength(0);
    }
    const tree = screen.getByRole("tree");
    // One tab stop in the whole tree: the roving one.
    expect(focusables(tree).filter((el) => el.tabIndex === 0)).toEqual([item("Acme")]);
    for (const button of tree.querySelectorAll("button")) {
      expect(button.tabIndex).toBe(-1);
      expect(button.closest("[aria-hidden='true']")).not.toBeNull();
      expect(button.closest("[role='treeitem']")).toBeNull();
    }
  });

  test("a press on a card's hidden buttons focuses the node, never the button", () => {
    const { probe } = mount();
    pointerPress("Actions for Dev");
    expect(screen.getByRole("menu", { name: "Actions for Dev" })).toBeDefined();
    press("Escape");
    // Focus in a subtree hidden from assistive technology is focus nowhere, so
    // the menu hands it back to the node rather than to the button.
    expect(document.activeElement).toBe(item("Dev"));
    expect(probe.selection).toBe(seatKey("dev"));

    pointerPress("Collapse Engineering");
    expect(document.activeElement).toBe(item("Engineering"));
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("false");

    // The lead chip is drawn in the same hidden strip. It says the words
    // itself, as the chart this is drawn from does: see `leadChipLabel`.
    // Its own span ends a long name in an ellipsis. Mutation: pass the bare
    // words as the trigger.
    expect(
      within(
        screen.getByRole("button", {
          name: "Reports to: VP Engineering for Engineering",
          hidden: true,
        }),
      ).getByText("Reports to: VP Engineering").classList,
    ).toContain("truncate");
    pointerPress("Reports to: VP Engineering for Engineering");
    press("Escape");
    expect(document.activeElement).toBe(item("Engineering"));
  });

  // A LEAD'S OWN UNIT KEEPS ITS LEAD (`model/scope.ts`): its chip says the
  // lead and offers no change, while a unit inside it offers one.
  test("in a lead's draft the unit's own lead chip offers no change", () => {
    mount(scopedState(fixtureCompany(), "engineering"));
    expect(
      screen.queryByRole("button", {
        name: "Reports to: VP Engineering for Engineering",
        hidden: true,
      }),
    ).toBeNull();
    // ITS OWN SPAN ENDS IT IN AN ELLIPSIS: the pill's label is a flex box,
    // which cut a long name mid-word. Mutation: pass the bare words.
    expect(screen.getByText("Reports to: VP Engineering").classList).toContain("truncate");
    // Platform's chip, inside the unit, still offers its lead.
    expect(
      screen
        .getAllByRole("button", { name: /^Reports to\b/, hidden: true })
        .map((b) => b.textContent),
    ).toEqual(["Reports to"]);
    // Where it sits decides who leads it too, so it does not move.
    pointerPress("Actions for Engineering");
    const menu = screen.getByRole("menu", { name: "Actions for Engineering" });
    expect(
      within(menu)
        .getByRole("menuitem", { name: /^Move to/ })
        .getAttribute("aria-disabled"),
    ).toBe("true");
  });

  test("a human seat is drawn as a person in a dashed ring, an agent seat as the Crewlet figure", () => {
    const doc = fixtureCompany();
    doc.roles![0] = { name: "CEO", kind: "human", contact: { atlassian_account_id: "acc-ceo" } };
    mount(checkedEdit(doc));
    // THE CONSOLE CHART'S MARKS: a person's glyph inside a dashed ring, and
    // the Crewlet figure at the larger step for an agent. No monogram badge:
    // the mark says what holds the seat and the name beside it says who.
    const ring = "crewlet-org-label__icon--ring";
    expect(item("CEO").querySelector(`.${ring}`)).not.toBeNull();
    expect(item("CEO").querySelector(".crewlet-avatar")).toBeNull();
    // EVERY SEAT IS A NODE OF ITS OWN, so an agent seat inside a unit wears
    // the agent's mark rather than a row that is merely not marked.
    expect(item("Dev").querySelector(`.${ring}`)).toBeNull();
    expect(item("Dev").querySelector(`.${largeStep()}`)).not.toBeNull();
    expect(item("Dev").querySelector(".crewlet-avatar")).toBeNull();
    expect(within(item("CEO")).getByText("human · @ceo")).toBeDefined();
    // No look reached the agent (it chose none and runs nowhere here), so its
    // card is neutral, as the person's is; "an agent seat is toned" covers a look.
    expect(chartCard(item("CEO")).getAttribute("data-tone")).toBeNull();
    expect(chartCard(item("Dev")).getAttribute("data-tone")).toBeNull();
  });

  // A TITLE SAYS WHAT A SEAT DOES in place of its kind, which its mark still
  // draws; the card's tooltip keeps the kind. Mutation: drop the title from
  // the caption, and the CEO's card reads "human · @ceo".
  test("a titled seat's card says what it does, and its tooltip still says its kind", () => {
    const doc = fixtureCompany();
    doc.roles![0] = { name: "Sarah", title: "Founder", handle: "ceo", kind: "human" };
    mount(checkedEdit(doc));
    expect(within(item("Sarah")).getByText("Founder · @ceo")).toBeDefined();
    expect(item("Sarah").title).toContain("Founder · human · @ceo");
    expect(within(item("Dev")).getByText("agent · @dev")).toBeDefined();
  });

  test("a root seat placed by reference is a row of its unit, and a dangling reference is marked at the root", () => {
    const doc = fixtureCompany();
    doc.roles!.push({ name: "Scout", unit: "Ghost" });
    const state = answered(checkedEdit(doc), {
      status: "clean",
      warnings: [
        {
          kind: "dangling_reference",
          ref: "unit",
          path: "roles[2].unit",
          segments: ["roles", 2, "unit"],
          seat: "scout",
          unit: "",
          from: "Scout",
          to: "Ghost",
          message: "Seat Scout names unit Ghost, which is no unit.",
        },
      ],
      derived: fixtureDerived(doc, PLACED),
    });
    mount(state);
    // A NODE IS ONE RANK TALL, so a wiring mark is a glyph on its caption
    // rather than a badge with the sentence written out. It is still named,
    // and the name is the engine's own sentence where the engine gave one.
    // Both sentences, because both readers need one: the glyph's accessible
    // name and the tooltip a pointer gets say the same thing.
    expect(markNames(item("Designer"))).toEqual([
      ["Declared at the root with a unit reference", "Declared at the root with a unit reference"],
    ]);
    expect(item("Designer").getAttribute("aria-level")).toBe("4");
    expect(item("Scout").getAttribute("aria-level")).toBe("2");
    expect(markSentences(item("Scout"))).toEqual([
      "Seat Scout names unit Ghost, which is no unit.",
    ]);
    expect(markSentences(item("SRE"))).toEqual(["Named in Desk: Who gets a ticket nobody owns"]);
  });

  /*
   * A SEAT SAYS ITS KIND ONCE. The caption under the name is where a chart
   * says what a node is, and a sentence read after it carried the kind again:
   * measured on the running build, one card announced itself as "SRE Lead,
   * Agent seat, idle, Agent seat, @sre-lead". The caption carries the kind and
   * the handle together ("agent · @dev", as the Table writes them), so no
   * hidden sentence repeats either; the whole line is still the tooltip, for a
   * card that cuts it, which is not read after the caption.
   */
  test("a seat's kind is drawn once and said once", () => {
    mount();
    const card = item("Dev");
    // Everything the card says, hidden text included, is its name and caption.
    expect(said(card)).toBe("Devagent · @dev");
    expect(card.getAttribute("title")).toBe("Dev · agent · @dev");
  });

  /*
   * A SEAT LEADS WITH ITS MARK AND A CONTAINER WITH ITS GLYPH, because the
   * chart this is drawn from sizes a mark by what it stands for: the seats
   * are what the chart is ABOUT. An agent's figure takes the large step, and a
   * person's glyph sits in a ring the size of that step; a unit or the company
   * is a plain glyph at half its zone.
   */
  test("a seat leads with its mark and a container with its glyph", () => {
    const doc = fixtureCompany();
    doc.roles![0] = { name: "CEO", kind: "human", contact: { atlassian_account_id: "acc-ceo" } };
    mount(checkedEdit(doc));
    const large = largeStep();
    expect(item("Dev").querySelector(`.${large}`)).not.toBeNull();
    expect(item("CEO").querySelector(".crewlet-org-label__icon--ring")).not.toBeNull();
    for (const container of ["Engineering", "Acme"]) {
      expect(item(container).querySelector(".crewlet-avatar"), container).toBeNull();
      const zone = item(container).querySelector("[aria-hidden='true']")!;
      expect(zone.querySelector("svg"), container).not.toBeNull();
      expect(zone.className, container).not.toContain(large);
      expect(zone.className, container).not.toContain("crewlet-org-label__icon--ring");
    }
  });

  /*
   * A NODE SAYS WHAT IT IS, NOT HOW IT IS DOING. The chart drew the engine's
   * problem count and the seat's live state in the label's trailing slot on
   * every node, which is a column of "idle" down a company where nothing is
   * running and an empty box beside every node with no problem. Neither is a
   * fact about the ORGANIZATION, which is what this chart draws.
   *
   * WHERE THEY ARE STILL READ: the toolbar counts the whole draft's problems,
   * and the table draws a live state per row. The per-node COUNT has no other
   * home on this build, which is stated here so that bringing it back is a
   * decision somebody makes rather than a regression nobody noticed.
   */
  test("a node carries no live state and no problem count", () => {
    const doc = fixtureCompany();
    const state = answered(checkedEdit(doc), {
      status: "problems",
      problems: [
        {
          path: "units[1].roles[0].name",
          segments: ["units", 1, "roles", 0, "name"],
          kind: "missing",
          message: "units[1].roles[0].name is required",
        },
      ],
      derived: fixtureDerived(doc, PLACED),
      code: "validation_error",
      hint: "",
    });
    mount(state);
    // The node the problem is on says nothing about it, and neither does any
    // other: no count, and no slot kept for one.
    expect(within(item("Account Executive")).queryByLabelText(/problem/)).toBeNull();
    for (const name of ["Account Executive", "Dev", "Engineering", "Acme"]) {
      expect(nodeTrailing(item(name))).toBeNull();
    }
    // And no seat says how it is doing.
    expect(within(item("Dev")).queryByText("offline")).toBeNull();
  });

  test("a unit whose lead names no seat is marked with the engine's warning", () => {
    const doc = fixtureCompany();
    doc.units![1]!.lead = "Ghost";
    const state = answered(checkedEdit(doc), {
      status: "clean",
      warnings: [
        {
          kind: "dangling_reference",
          ref: "lead",
          path: "units[1].lead",
          segments: ["units", 1, "lead"],
          seat: "",
          unit: "Sales",
          from: "Sales",
          to: "Ghost",
          message: "Unit Sales names lead Ghost, which is no seat.",
        },
      ],
      derived: fixtureDerived(doc, PLACED),
    });
    const { probe } = mount(state);
    expect(markSentences(item("Sales"))).toEqual([
      "Unit Sales names lead Ghost, which is no seat.",
    ]);
    expect(markSentences(item("Engineering"))).toEqual([]);
    // Still there while the check of a later edit is out.
    act(() =>
      probe.dispatch({
        type: "record",
        intent: {
          type: "updateSeat",
          target: seatKey("dev"),
          set: [{ path: ["goal"], value: "x" }],
        },
      }),
    );
    expect(markSentences(item("Sales"))).toEqual([
      "Unit Sales names lead Ghost, which is no seat.",
    ]);
  });

  test("a unit's other warnings are not read as a lead that names no seat", () => {
    const doc = fixtureCompany();
    const state = answered(checkedEdit(doc), {
      status: "clean",
      warnings: [
        {
          kind: "admission",
          ref: "",
          path: "units[1].name",
          segments: ["units", 1, "name"],
          seat: "",
          unit: "Sales",
          from: "",
          to: "",
          message: "units[1].name: another unit is also called Sales",
        },
      ],
      derived: fixtureDerived(doc, PLACED),
    });
    mount(state);
    expect(within(item("Sales")).queryByText("Lead names no seat")).toBeNull();
  });
});

describe("keys", () => {
  test("arrows walk the visible order, Right and Left open, close and climb, Home and End jump", () => {
    const { probe } = mount();
    item("Acme").focus();
    press("ArrowDown");
    expect(focused()).toBe(seatKey("ceo"));
    press("ArrowDown");
    expect(focused()).toBe(unitKey("engineering"));
    press("ArrowLeft");
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryAllByText("Dev")).toHaveLength(0);
    press("ArrowDown");
    expect(focused()).toBe(unitKey("sales"));
    press("ArrowUp");
    press("ArrowRight");
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("true");
    press("ArrowRight");
    expect(focused()).toBe(seatKey("vp-engineering"));
    press("ArrowLeft");
    expect(focused()).toBe(unitKey("engineering"));
    press("End");
    expect(focused()).toBe(seatKey("account-executive"));
    press("Home");
    expect(focused()).toBe(COMPANY_KEY);
    // Selection follows focus, for the toolbar and the URL.
    expect(probe.selection).toBe(COMPANY_KEY);
    // The roving stop moved with it.
    expect(item("Acme").tabIndex).toBe(0);
    expect(item("CEO").tabIndex).toBe(-1);
  });

  test("typing finds a node by name, and a zoom key never starts a word", () => {
    mount();
    item("Acme").focus();
    press("p");
    expect(focused()).toBe(unitKey("platform"));
    press("0");
    expect(focused()).toBe(unitKey("platform"));
  });

  test("Enter edits, Delete and Backspace delete, and the company is never deleted", () => {
    const { spies } = mount();
    item("Dev").focus();
    press("Enter");
    expect(spies.openEditor).toHaveBeenLastCalledWith(seatKey("dev"));
    press("Delete");
    press("Backspace");
    expect(spies.openDelete.mock.calls).toEqual([[seatKey("dev")], [seatKey("dev")]]);

    // THE COMPANY HAS NO EDIT (`nodeActions.editsInPlace`): Enter on it opens
    // nothing, neither an editor nor its principles, which are the toolbar's.
    item("Acme").focus();
    press("Delete");
    expect(spies.openDelete).toHaveBeenCalledTimes(2);
    press("Enter");
    expect(spies.openEditor).toHaveBeenCalledTimes(1);
    expect(spies.openPrinciples).not.toHaveBeenCalled();

    // A chord is the Builder's (Undo), never the node's, and Shift turns
    // neither Enter nor Delete into the node's action.
    item("Dev").focus();
    press("Backspace", { metaKey: true });
    press("Delete", { shiftKey: true });
    expect(spies.openDelete).toHaveBeenCalledTimes(2);
    press("Enter", { shiftKey: true });
    expect(spies.openEditor).toHaveBeenCalledTimes(1);
  });

  // A DOUBLE-CLICK IS ENTER'S POINTER TWIN: it opens a seat's editor and does
  // nothing on the company, whose principles are written on a page of their
  // own. Mutation: let the company's activation through and it opens one.
  test("a double-click edits a seat and does nothing on the company", () => {
    const { spies } = mount();
    fireEvent.doubleClick(item("Dev"));
    expect(spies.openEditor).toHaveBeenLastCalledWith(seatKey("dev"));
    fireEvent.doubleClick(item("Acme"));
    expect(spies.openEditor).toHaveBeenCalledTimes(1);
    expect(spies.openPrinciples).not.toHaveBeenCalled();
  });

  test("read-only, a node can still be opened but never deleted", () => {
    const { spies } = mount(undefined, { readOnly: true });
    item("Dev").focus();
    press("Delete");
    expect(spies.openDelete).not.toHaveBeenCalled();
    press("Enter");
    expect(spies.openEditor).toHaveBeenCalledWith(seatKey("dev"));
    // AND THE BRANCH CARRIES NOTHING. The Add under a card is the one control
    // whose whole purpose is a change, so on a draft nobody may change it is
    // absent rather than present and refusing: there is no reading of it to
    // keep, unlike Delete in a menu, where the entry says the action exists.
    expect(screen.queryByRole("button", { name: /^Add to /, hidden: true })).toBeNull();
  });

  test("the ContextMenu key and Shift+F10 open the node's menu in the overlay, and Escape returns", () => {
    const { container, spies } = mount();
    const dev = item("Dev");
    dev.focus();
    press("ContextMenu");
    const menu = screen.getByRole("menu", { name: "Actions for Dev" });
    // Over the chart rather than in it, so the zoom neither scales nor clips it.
    expect(canvasWorld(container).contains(menu)).toBe(false);
    /*
     * NEITHER OF THE TWO THE CARD DRAWS BESIDE IT. Edit and Delete are buttons
     * on this card's own right edge and the keys that do them are Enter and
     * Delete, so a menu offering them again is one action with two entries
     * (`nodeActions.cardMenu`). The two moves among the siblings are here
     * because this is the surface that draws the siblings in that order.
     */
    expect(within(menu).getAllByRole("menuitem").map(label)).toEqual([
      "Open seat",
      "Edit reports",
      "Move to",
      "Move up",
      "Move down",
    ]);
    press("Escape");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(dev);

    press("F10", { shiftKey: true });
    fireEvent.click(screen.getByRole("menuitem", { name: "Move to" }));
    expect(spies.openMove).toHaveBeenCalledWith(seatKey("dev"));
    expect(document.activeElement).toBe(dev);

    // Edit is the card's own control and Enter, not a menu entry; Edit reports
    // opens the same form at the seat's reports and is only in the menu.
    press("Enter");
    expect(spies.openEditor).toHaveBeenLastCalledWith(seatKey("dev"));
    press("ContextMenu");
    fireEvent.click(screen.getByRole("menuitem", { name: "Edit reports" }));
    expect(spies.openEditor).toHaveBeenLastCalledWith(seatKey("dev"), "reports");
  });
});

/*
 * WHAT A POINTER GETS ON A NODE, and where each of them sits.
 *
 * A node is one rank tall, so its right edge splits into two cells and no
 * more: Edit and Delete, which are also what Enter and Delete do. What is
 * about a node's CHILDREN rather than about the node (expand, add) hangs on
 * the branch below it, where the children come off. Everything else is the
 * node's own menu, which the ContextMenu key opens and the toolbar mirrors,
 * and this is the suite that says a control moved rather than went away.
 */
/*
 * ALT WITH AN ARROW MOVES A NODE among the siblings it is drawn beside, which
 * the outline already bound and the chart did not. This is the view where a
 * reader reaches for it first: a chart draws siblings left to right in exactly
 * the order the move changes, and passing one can change which seat manages
 * this one.
 */
describe("moving a node among its siblings", () => {
  const order = (probe: HarnessProbe) =>
    probe.state.draft.units[0]!.roles.map((seat) => seat.data.name);

  test("Alt and an arrow move the node the keyboard is on", () => {
    const { probe } = mount();
    expect(order(probe)).toEqual(["VP Engineering", "Dev"]);
    item("Dev").focus();
    press("ArrowUp", { altKey: true });
    expect(order(probe)).toEqual(["Dev", "VP Engineering"]);
    press("ArrowDown", { altKey: true });
    expect(order(probe)).toEqual(["VP Engineering", "Dev"]);
  });

  /* The arrows without Alt are the tree's own, and still walk the chart. */
  test("an arrow alone still moves the reader rather than the node", () => {
    const { probe } = mount();
    item("Dev").focus();
    press("ArrowUp");
    expect(order(probe)).toEqual(["VP Engineering", "Dev"]);
    expect(focused()).not.toBe(seatKey("dev"));
  });

  /* A draft nobody may write is drawn and records nothing. */
  test("a read-only draft is moved by nothing", () => {
    const { probe } = mount(checkedEdit(fixtureCompany()), { readOnly: true });
    item("Dev").focus();
    press("ArrowUp", { altKey: true });
    expect(order(probe)).toEqual(["VP Engineering", "Dev"]);
  });
});

describe("what a node offers a pointer", () => {
  /**
   * Every control the chart draws for a node, by its accessible name: the
   * label an icon-only control carries, else the words on it.
   */
  const controls = (name: string) => {
    const card = chartCard(item(name));
    return [...card.querySelectorAll("button")].map(
      (b) => b.getAttribute("aria-label") ?? b.textContent,
    );
  };

  test("the node's own edge carries Edit and Delete, and nothing else", () => {
    const { spies } = mount();
    expect(controls("Engineering")).toEqual([
      // THE EXPANDER FIRST, on the node's leading edge, which is where every
      // hierarchy a reader has used puts a disclosure. It shared the branch
      // strip with the Add, where the add pill splitting open into its three
      // kinds covered it, and that is the one gesture a reader makes next to
      // it.
      "Collapse Engineering",
      "Edit Engineering",
      "Delete Engineering",
      "Actions for Engineering",
      // The lead along the bottom edge, which stays drawn: it is a fact about
      // the organization rather than a tool for changing it. The X inside it
      // is the tool, and it is quiet with the rest of them.
      "Reports to: VP Engineering for Engineering",
      "Clear the lead of Engineering",
      // And the branch below is the Add, alone.
      "Add to Engineering",
    ]);
    pointerPress("Edit Engineering");
    expect(spies.openEditor).toHaveBeenCalledWith(unitKey("engineering"));
    pointerPress("Delete Engineering");
    expect(spies.openDelete).toHaveBeenCalledWith(unitKey("engineering"));
  });

  /* The company cannot be deleted, so it is not offered and does not refuse. */
  test("the company has no Delete and no Edit, and a read-only draft has no Delete at all", () => {
    mount();
    // Nor an Edit: the company's principles are the toolbar's alone.
    expect(controls("Acme")).toEqual(["Collapse Acme", "Actions for Acme", "Add to Acme"]);
    cleanup();
    mount(undefined, { readOnly: true });
    expect(controls("Engineering")).toEqual([
      "Collapse Engineering",
      "Edit Engineering",
      "Actions for Engineering",
    ]);
    // The lead is still READ on a read-only draft; it is simply not a control.
    expect(
      within(chartCard(item("Engineering"))).getByText("Reports to: VP Engineering"),
    ).toBeDefined();
  });

  /*
   * A SEAT TAKES NO CHILD, so its branch carries nothing: the band collapses
   * rather than drawing an empty strip under every leaf of the chart.
   */
  test("a seat has the two actions and no branch controls", () => {
    mount();
    expect(controls("Dev")).toEqual(["Edit Dev", "Delete Dev", "Actions for Dev"]);
  });

  /*
   * THE MENU IS STILL THERE FOR THE KEY THAT OPENS IT. Its trigger is drawn
   * nowhere, and what it offers is everything the card does not already reach:
   * the three kinds, whose pill on the branch is pointer-only, and the moves.
   * Edit and Delete are not in it, because the card draws both and the keys
   * Enter and Delete do both.
   */
  test("the ContextMenu key opens what the card does not already reach", () => {
    mount();
    item("Engineering").focus();
    press("ContextMenu");
    expect(screen.getAllByRole("menuitem").map((m) => label(m))).toEqual([
      "Add unit",
      "Add agent seat",
      "Add human seat",
      "Move to",
      "Move up",
      "Move down",
    ]);
  });
});

/*
 * AN AGENT SEAT IS TONED, AND NOTHING ELSE IS. The console org chart this is
 * drawn from paints an agent seat in its purple, on its card and on the
 * branch arriving at it, and keeps every unit, the company and a person's
 * seat on the chart's neutral surface. ONE HUE FOR ONE KIND, never a hash of
 * a key: an agent seat used to carry one of six hues hashed from its key, a
 * legend a reader could never decode and a renamed seat changed. The mutation
 * that drops `cardTone` turns this red on the first agent seat it leaves
 * neutral, and one that tones anything else on the first card it tints.
 */
describe("an agent seat is toned, and nothing else is", () => {
  const byKind = (container: HTMLElement) => {
    const cards = chartCards(container);
    // An agent seat's caption is its kind and handle: "agent · @dev".
    const agent = (card: HTMLElement) => (card.textContent ?? "").includes("agent · @");
    return { agents: cards.filter(agent), others: cards.filter((card) => !agent(card)) };
  };

  test("on the structure chart every agent seat, and only an agent seat, is purple", () => {
    const doc = withLooks(fixtureCompany());
    doc.roles![0] = { name: "CEO", kind: "human", contact: { atlassian_account_id: "acc-ceo" } };
    const { container } = mount(checkedEdit(doc));
    const { agents, others } = byKind(container);
    // The chart really drew both kinds, so each loop below is a statement
    // about cards rather than about a chart that drew none.
    expect(agents.length).toBeGreaterThan(0);
    expect(others.length).toBeGreaterThan(0);
    for (const card of agents)
      expect(card.getAttribute("data-tone"), card.textContent ?? "").toBe("purple");
    for (const card of others)
      expect(card.getAttribute("data-tone"), card.textContent ?? "").toBeNull();
    // The branch into an agent seat carries its tone, and the rest are neutral.
    const branches = [...chartLinks(container).querySelectorAll("path")];
    const toned = branches.filter((path) => path.hasAttribute("data-tone"));
    expect(toned.length).toBeGreaterThan(0);
    expect(toned.length).toBeLessThan(branches.length);
    for (const path of toned) expect(path.getAttribute("data-tone")).toBe("purple");
  });

  test("on the reporting chart the same rule holds", () => {
    const { container } = mount(checkedEdit(withLooks(fixtureCompany())), { chart: "reporting" });
    const { agents, others } = byKind(container);
    expect(agents.length).toBeGreaterThan(0);
    for (const card of agents)
      expect(card.getAttribute("data-tone"), card.textContent ?? "").toBe("purple");
    for (const card of others)
      expect(card.getAttribute("data-tone"), card.textContent ?? "").toBeNull();
  });

  /*
   * AND THE BRANCHES ARE THE DESIGN SYSTEM'S ELBOWS, the orthogonal connector
   * the live chart draws: two charts of one organization in two drawings read
   * as two products. A cubic is the `C` command of an SVG path, which an elbow
   * (lines and the arcs of its corners) never uses.
   */
  test("the branches are elbows, never the console's single cubic", () => {
    const { container } = mount();
    const drawn = [...chartLinks(container).querySelectorAll("path")].map(
      (path) => path.getAttribute("d") ?? "",
    );
    expect(drawn.length).toBeGreaterThan(0);
    expect(drawn.filter((d) => /[Cc]/.test(d))).toEqual([]);
  });
});

/*
 * THE FIRST VIEW IS WHOLE, AND CAN BE READ. The canvas fits what it draws on
 * its first layout, and a company too wide to read at half size opens on its
 * top ranks rather than smaller (`chartPlace.ts`). Expand all still fits every
 * card: the chart hands the kit a fit floor under the kit's own (`minZoom`,
 * `ui/canvasView.ts`), so no company is cut at both edges. It replaced a
 * legibility floor that opened a wide company at 85%, cut at its edges, with
 * the reader left to find the rest. It is shown
 * WITHOUT being selected, so nothing carries the selection's ring or actions
 * on a chart nobody has touched. Which branches the reader closed are kept in
 * the address (`?closed=`), so a return draws the chart as it was left.
 */
describe("the first view", () => {
  /** The chart's scale and where a card is drawn, in the viewport's pixels. */
  const placed = (container: HTMLElement, card: HTMLElement) => {
    const world = transformOf(canvasWorld(container));
    const c = translate(card);
    const k = world.k;
    const left = world.x + c.x * k;
    const top = world.y + c.y * k;
    const right = left + CARD_WIDTH * k;
    return { scale: k, left, right, top, middle: (left + right) / 2 };
  };
  const drawn = (container: HTMLElement, name: string) => placed(container, chartCard(item(name)));
  /** The canvas's viewport stood at `width`, as the chart is about to measure it. */
  const standAt = (width: number) => {
    const plain = LayoutObserver.sizer;
    LayoutObserver.sizer = (el) =>
      isCanvasViewport(el) ? { width, height: VIEWPORT.height } : plain(el);
  };
  const settled = async () => {
    await afterMicrotasks();
    act(() => LayoutObserver.settle());
  };

  /** A company whose whole fit is well below half size in a canvas this narrow. */
  const wide = () => {
    // LOPSIDED, as a real company is: a deep team wider than everything else.
    const doc = fixtureCompany();
    doc.units![0]!.children![0]!.roles!.push(
      { name: "SRE 2", goal: "Keep it up" },
      { name: "SRE 3", goal: "Keep it up" },
      { name: "SRE 4", goal: "Keep it up" },
    );
    return doc;
  };
  const closedInAddress = () => parseHash(location.hash).query.get("closed");
  const everyCardInside = (container: HTMLElement, width: number) => {
    for (const card of chartCards(container)) {
      const at = placed(container, card);
      expect(at.left, card.textContent ?? "").toBeGreaterThanOrEqual(0);
      expect(at.right, card.textContent ?? "").toBeLessThanOrEqual(width);
    }
  };

  /*
   * TOO WIDE TO READ, IT OPENS ON ITS TOP RANKS, every card it draws whole and
   * at a size a name can be read at, where it opened whole at a fifth of that:
   * 27% at 1440px and 8% on a phone for fourteen seats. The answer is written
   * where a reader's own closing is, so a return finds it. Shown, not chosen.
   * Mutation: drop the opening from `useChartPlace`, and the scale goes red.
   */
  test("a company too wide to read opens on its top ranks, and whole", async () => {
    const width = 500;
    standAt(width);
    const { container, probe } = mount(checkedEdit(wide()));
    await settled();
    const company = drawn(container, "Acme");
    expect(company.scale).toBeGreaterThanOrEqual(CHART_LEGIBLE_ZOOM);
    expect(closedInAddress()).toBeTruthy();
    expect(screen.getAllByRole("treeitem").map(nameOf)).not.toContain("SRE 4");
    everyCardInside(container, width);
    expect(probe.selection).toBeNull();
  });

  /*
   * EXPAND ALL IS THE READER'S ANSWER, and it fits every card however small:
   * below the kit's own floor, and it stays open on a reload, which finds the
   * view in the address. Mutation: drop `minZoom` from the canvas and the fit
   * stops at the kit's own floor, with the company's cards past both edges.
   */
  test("Expand all fits a company too wide for the kit's own floor, below that floor", async () => {
    const width = 200;
    standAt(width);
    const { container, probe } = mount(checkedEdit(wide()));
    await settled();
    act(() => probe.view!.expandAll());
    await settled();
    expect(closedInAddress()).toBeNull();
    const company = drawn(container, "Acme");
    expect(company.scale).toBeLessThan(CANVAS_MIN_ZOOM);
    expect(company.scale).toBeGreaterThanOrEqual(CHART_FIT_FLOOR);
    expect(chartCards(container).length).toBeGreaterThan(10);
    everyCardInside(container, width);
  });

  /*
   * A NODE THE ADDRESS SELECTED STAYS IN SIGHT: a link naming a seat under a
   * branch the opening would close keeps that branch's path open. Mutation:
   * close every branch of the rank whatever is selected.
   */
  test("the opening keeps the selected node's path open", async () => {
    standAt(500);
    mount(checkedEdit(wide()), { selected: "seat:dev" as NodeKey });
    await settled();
    expect(closedInAddress()).toBeTruthy();
    expect(screen.getAllByRole("treeitem").map(nameOf)).toContain("Dev");
  });

  /*
   * AN ADD ALREADY OPEN KEEPS THE CHART WHOLE: its ghost and form stand on it,
   * and closing branches under them would move what they are anchored to.
   * Mutation: open on the top ranks with a ghost placed.
   */
  test("the opening leaves a chart with an add open whole", async () => {
    standAt(500);
    mount(checkedEdit(wide()), { adding: adding(null).request });
    await settled();
    expect(closedInAddress()).toBeNull();
    expect(screen.getAllByRole("treeitem").map(nameOf)).toContain("SRE 4");
  });

  /*
   * WHAT THE ADDRESS SAYS IS WHAT A RETURN DRAWS. A reader who opened it all,
   * came back, or was linked to a place is never closed down again; pressing
   * the sidebar's row, which reaches the bare address with the chart up, is a
   * fresh arrival. Mutation: answer the opening on every mount, or never again
   * after the first.
   */
  test("a return is left as it was, and the bare address is a fresh arrival", async () => {
    standAt(500);
    const saved = writeView({ k: 0.2, x: 0, y: 0 }, tagOf("structure|all|"));
    history.replaceState(null, "", `#/company/org?zoom=${saved}`);
    const { container } = mount(checkedEdit(wide()));
    await settled();
    expect(closedInAddress()).toBeNull();
    expect(chartCards(container).length).toBeGreaterThan(10);

    await act(async () => {
      history.replaceState(null, "", "#/company/org");
      window.dispatchEvent(new Event("crewlet:route"));
    });
    await settled();
    expect(closedInAddress()).toBeTruthy();
  });

  /*
   * A FIT NOBODY MOVED FOLLOWS THE BOX. Narrowing the window from 1440px to
   * 1024px, or opening a panel beside the chart, kept the old zoom and cut 380px
   * of the company off with no sign it continued; widening it left the chart
   * off centre. A view the reader moved is theirs and holds. Mutation: drop
   * `refitOnResize` from the canvas and the first half goes red.
   */
  test("an untouched chart fits again when its box changes, and a moved one holds", async () => {
    const { container } = mount();
    await settled();
    const before = drawn(container, "Acme").scale;
    const width = Math.round(VIEWPORT.width * 0.75);
    standAt(width);
    await settled();
    expect(drawn(container, "Acme").scale).toBeLessThan(before);
    everyCardInside(container, width);

    fireEvent.click(screen.getByRole("button", { name: "Zoom in" }));
    await settled();
    const moved = drawn(container, "Acme").scale;
    standAt(VIEWPORT.width);
    await settled();
    expect(drawn(container, "Acme").scale).toBe(moved);
  });

  test("a draft that fits the canvas is drawn whole, and nothing is selected", async () => {
    const { container, probe } = mount();
    await settled();
    for (const name of ["Acme", "Dev", "Designer"]) {
      const card = drawn(container, name);
      expect(card.left, name).toBeGreaterThanOrEqual(0);
      expect(card.right, name).toBeLessThanOrEqual(VIEWPORT.width);
    }
    expect(probe.selection).toBeNull();
  });

  /*
   * WHICH BRANCHES ARE CLOSED IS THE ADDRESS'S, so a Back, a reload or a seat
   * page's crumb draws the chart as the reader left it: a chart mounted on
   * that address opens with the branch closed, and opening it again takes it
   * out. Mutation: keep the closed branches in the canvas's own state and the
   * chart mounted again opens Engineering.
   */
  test("a closed branch is kept in the address, and a return draws it closed", () => {
    const closed = () => parseHash(location.hash).query.get("closed");
    mount();
    pointerPress("Collapse Engineering");
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("false");
    expect(closed()).toBe(unitKey("engineering"));

    cleanup();
    mount();
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("false");
    expect(screen.getAllByRole("treeitem").map(nameOf)).not.toContain("Dev");
    expect(item("Sales").getAttribute("aria-expanded")).toBe("true");
    pointerPress("Expand Engineering");
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("true");
    expect(closed()).toBeNull();
  });
});

describe("menus", () => {
  /*
   * THE ADD ON A BRANCH SPLITS rather than opening a menu. What can go under a
   * node is three things, so the mark grows into the three where it stands: in
   * the chart rather than over it, which is the opposite of what a menu does
   * and is the point, because the choice a reader presses is within a few
   * pixels of the mark they pointed at. Each section names the node, so the
   * nine on this chart are nine controls a reader can tell apart.
   */
  test("the Add on a branch splits into the kinds, each asking the right parent", () => {
    const { spies, container } = mount();
    const press = (name: string) =>
      fireEvent.click(screen.getByRole("button", { name, hidden: true }));
    press("Add to Platform");
    expect(
      canvasWorld(container).contains(
        screen.getByRole("button", { name: "Add human seat to Platform", hidden: true }),
      ),
    ).toBe(true);
    press("Add human seat to Platform");
    expect(spies.openAdd).toHaveBeenLastCalledWith(unitKey("platform"), "human");
    press("Add to Acme");
    press("Add unit to Acme");
    expect(spies.openAdd).toHaveBeenLastCalledWith(null, "unit");
  });

  /*
   * AND THE KEYBOARD NEVER NEEDS IT. The branch strip is pointer-only and out
   * of the tab order, so the same three kinds have to be somewhere a key
   * reaches: they are the first entries of the node's own menu, which is one
   * list with the pill's sections (`nodeActions.addSections`).
   */
  test("the same three kinds are in the node's own menu, for the keyboard", () => {
    const { spies } = mount();
    item("Platform").focus();
    press("ContextMenu");
    expect(screen.getAllByRole("menuitem").map(label).slice(0, 3)).toEqual([
      "Add unit",
      "Add agent seat",
      "Add human seat",
    ]);
    fireEvent.click(screen.getByRole("menuitem", { name: "Add human seat" }));
    expect(spies.openAdd).toHaveBeenLastCalledWith(unitKey("platform"), "human");
  });

  test("a seat this draft created has no screen to open, and read-only disables every change", () => {
    const added = record(checkedEdit(fixtureCompany()), {
      type: "addSeat",
      key: "new:s1",
      placement: { parent: unitKey("sales"), after: null },
      data: { name: "Closer", handle: "closer" },
    });
    mount(added, { readOnly: true });
    item("Closer").focus();
    press("ContextMenu");
    const names = screen
      .getAllByRole("menuitem")
      .map((m) => [label(m), m.getAttribute("aria-disabled") === "true"]);
    /*
     * READ-ONLY DISABLES, IT DOES NOT HIDE. Edit and Delete are the card's own
     * two controls rather than menu entries, and they carry the refusal there;
     * a seat that exists only in the draft has no screen, so Open seat is
     * absent rather than disabled. The two moves are DRAWN AND REFUSED like
     * the rest: a seat this draft added to a unit has siblings to pass, and
     * whether the posture allows the write is the same question every other
     * entry here answers with `aria-disabled`.
     */
    expect(names).toEqual([
      ["Edit reports", false],
      ["Move to", true],
      ["Move up", true],
      ["Move down", true],
    ]);
  });

  test("the lead is chosen in place: No one says what it inherits, and a member becomes the lead", () => {
    const { probe } = mount(
      checkedEdit(fixtureCompany(), {
        units: { "units[0].children[0]": { lead: "vp-engineering", lead_inherited: true } },
        seats: { "roles[1]": { placed_by_ref: true, unit_path: "units[0].children[0]" } },
      }),
    );
    const chip = screen.getByRole("button", {
      name: /^Reports to: VP Engineering \(inherited\) for /,
      hidden: true,
    });
    fireEvent.click(chip);
    const answers = screen.getAllByRole("menuitemradio");
    expect(
      answers.map((a) => [
        a.querySelector(".crewlet-menu__label")?.textContent,
        a.getAttribute("aria-checked"),
      ]),
    ).toEqual([
      ["No one (inherits VP Engineering)", "true"],
      ["SRE", "false"],
      ["Designer", "false"],
    ]);
    fireEvent.click(screen.getByRole("menuitemradio", { name: "SRE" }));
    const platform = probe.state.draft.units[0]!.children[0]!;
    expect(platform.data.lead).toBe("sre");
    expect(within(item("Platform")).getByText("Reports to SRE.")).toBeDefined();
    // Engineering's own lead is unchanged, and so is what the check said of it.
    expect(within(item("Engineering")).getByText("Reports to VP Engineering.")).toBeDefined();
    // Now declared, the choice says so, and No one offers the parent's lead.
    fireEvent.click(screen.getByRole("button", { name: /^Reports to: SRE for /, hidden: true }));
    expect(
      screen
        .getAllByRole("menuitemradio")
        .map((a) => [
          a.querySelector(".crewlet-menu__label")?.textContent,
          a.getAttribute("aria-checked"),
        ]),
    ).toEqual([
      ["No one (inherits VP Engineering)", "false"],
      ["SRE", "true"],
      ["Designer", "false"],
    ]);
    press("Escape");

    // Engineering cleared: it inherits what no check of this draft has
    // reported yet, and says so rather than that a check is running.
    act(() =>
      probe.dispatch({
        type: "record",
        intent: { type: "setLead", target: unitKey("engineering") },
      }),
    );
    expect(
      within(item("Engineering")).getByText("Reports to: known after the check."),
    ).toBeDefined();
    expect(
      screen.getByRole("button", {
        name: /^Reports to: known after the check for /,
        hidden: true,
      }),
    ).toBeDefined();
  });

  /*
   * ONE PRESS TAKES A LEAD AWAY. Through the menu it is a press, a list and a
   * choice, for the answer a reader is most likely to want after setting the
   * wrong one; the chart this is drawn from puts a small X inside the pill for
   * exactly that.
   */
  test("the X inside the pill clears a declared lead in one press", () => {
    const { spies } = mount();
    const engineering = within(chartCard(item("Engineering")));
    fireEvent.click(
      engineering.getByRole("button", { name: "Clear the lead of Engineering", hidden: true }),
    );
    expect(spies.dispatched).toEqual([
      {
        type: "record",
        intent: { type: "setLead", target: unitKey("engineering"), lead: undefined },
      },
    ]);
  });

  /*
   * AND ONLY WHERE A PRESS WOULD CHANGE THE DRAFT. A lead the engine derived
   * from an ancestor is not written on this unit, so there is nothing here to
   * take away; a unit with none has nothing either. Drawn everywhere it would
   * be a control that refuses on two thirds of the units in a chart.
   */
  test("a unit with no declared lead of its own is offered no X", () => {
    mount();
    // Sales declares none, and inherits nothing the chart can name yet.
    expect(
      within(chartCard(item("Sales"))).queryByRole("button", {
        name: /^Clear the lead/,
        hidden: true,
      }),
    ).toBeNull();
  });

  test("a read-only draft has no X at all", () => {
    mount(checkedEdit(fixtureCompany()), { readOnly: true });
    expect(screen.queryByRole("button", { name: /^Clear the lead/, hidden: true })).toBeNull();
  });

  test("a lead declared outside the unit is still the checked answer, and another seat is chosen in the editor", () => {
    const doc = fixtureCompany();
    doc.units![1]!.lead = "CEO";
    const { spies } = mount(checkedEdit(doc));
    const sales = within(chartCard(item("Sales")));
    fireEvent.click(sales.getByRole("button", { name: /^Reports to: CEO for /, hidden: true }));
    expect(
      screen
        .getAllByRole("menuitemradio")
        .map((a) => [
          a.querySelector(".crewlet-menu__label")?.textContent,
          a.getAttribute("aria-checked"),
        ]),
    ).toEqual([
      ["No one", "false"],
      ["Account Executive", "false"],
      ["CEO", "true"],
    ]);
    fireEvent.click(screen.getByRole("menuitem", { name: /Choose another seat/ }));
    // At the unit's Leadership, where a lead outside the unit is chosen.
    expect(spies.openEditor).toHaveBeenCalledWith(unitKey("sales"), "leadership");
  });

  test("choosing the answer already chosen records nothing and is refused nowhere", () => {
    const { probe, spies } = mount();
    // Engineering declares VP Engineering; Sales declares no lead.
    fireEvent.click(
      screen.getByRole("button", {
        name: "Reports to: VP Engineering for Engineering",
        hidden: true,
      }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: "VP Engineering" }));
    expect(screen.queryByRole("menu")).toBeNull();
    const sales = within(chartCard(item("Sales")));
    // An empty pill still says the words: "Reports to", as that chart writes it.
    fireEvent.click(sales.getByRole("button", { name: "Reports to for Sales", hidden: true }));
    fireEvent.click(screen.getByRole("menuitemradio", { name: "No one" }));
    expect(spies.dispatched).toEqual([]);
    expect(probe.state.refusal).toBeNull();
  });
});

describe("the reporting chart", () => {
  const loop: CompanyDocument = {
    name: "Loop",
    roles: [
      { name: "Chief", manages: ["Ops"] },
      { name: "Ops" },
      { name: "A", manages: ["B"] },
      { name: "B", manages: ["A"] },
    ],
  };
  const derivedLoop = {
    seats: {
      "roles[1]": { manager: "chief" },
      "roles[2]": { manager: "b" },
      "roles[3]": { manager: "a" },
    },
  };

  /*
   * THE EXPANDER IS BESIDE THE NODE ON BOTH CHARTS, and nothing hangs on the
   * branch here at all: the reporting chart adds nothing, so the strip under a
   * card would be an empty band on every node of it. Both charts of one
   * organization draw one shape, which is the rule this whole module exists
   * for, and the cycle GROUP is a node a reader collapses like any other.
   */
  test("a node's expander is drawn beside it, and the branch carries nothing", () => {
    const { container } = mount(checkedEdit(loop, derivedLoop), { chart: "reporting" });
    for (const name of ["Chief", "Reporting cycle", "A"]) {
      const collapse = within(chartCard(item(name))).getByRole("button", {
        name: `Collapse ${name === "Reporting cycle" ? "the reporting cycles" : name}`,
        hidden: true,
      });
      // Beside the treeitem, never inside it: a tree's items hold nothing
      // focusable, and the whole chart is held to that a few cases above.
      expect(collapse.closest("[role='treeitem']")).toBeNull();
    }
    // A LEAF HAS NONE. Ops is the bottom of its branch, so its card is drawn
    // with no disclosure rather than with an empty one.
    expect(
      within(chartCard(item("Ops"))).queryByRole("button", {
        name: /^(Collapse|Expand) /,
        hidden: true,
      }),
    ).toBeNull();
    // And it still collapses, from the control that is there.
    pointerPress("Collapse Chief");
    expect(item("Chief").getAttribute("aria-expanded")).toBe("false");
    // Nothing hangs on a branch of this chart: it adds nothing, so a strip
    // there would be an empty band under every node of it.
    expect(
      within(container).queryAllByRole("button", { name: /^Add /, hidden: true }),
    ).toHaveLength(0);
  });

  test("draws the forest with no-manager tops and the cycle group, and changes nothing itself", () => {
    const { spies, probe } = mount(checkedEdit(loop, derivedLoop), { chart: "reporting" });
    expect(screen.getByRole("tree", { name: "Reporting chart" })).toBeDefined();
    const shape = screen
      .getAllByRole("treeitem")
      .map((el) => [el.getAttribute("aria-level"), nameOf(el)]);
    expect(shape).toEqual([
      ["1", "Chief"],
      ["2", "Ops"],
      ["1", "Reporting cycle"],
      ["2", "A"],
      ["3", "B"],
    ]);
    // A TOP OF THE FOREST IS DRAWN BY BEING ONE, so what it says about having
    // no manager is said to a reader who cannot see where it sits. A seat in a
    // cycle is NOT drawn by where it sits, since every seat in a loop has one
    // above it, so that one is a glyph on the caption as well.
    expect(within(item("Chief")).getByText("No manager.")).toBeDefined();
    expect(markSentences(item("B"))).toEqual(["In a reporting cycle of 2 seats"]);
    expect(within(item("B")).getByText("In a reporting cycle of 2 seats.")).toBeDefined();

    item("B").focus();
    press("Delete");
    expect(spies.openDelete).not.toHaveBeenCalled();
    press("Enter");
    // Enter is the menu's first entry here, Edit reports, so the editor opens
    // at the seat's reports.
    expect(spies.openEditor).toHaveBeenCalledWith(seatKey("b"), "reports");
    press("ContextMenu");
    expect(screen.getAllByRole("menuitem").map((m) => m.textContent)).toEqual([
      expect.stringMatching(/^Edit reports/),
      "Open seat",
    ]);
    press("Escape");

    // The group heading is no node of the draft, so reaching it selects
    // nothing: the selection is what the toolbar acts on and the URL names.
    item("Chief").focus();
    press("ArrowDown");
    expect(probe.selection).toBe(seatKey("ops"));
    press("ArrowDown");
    expect(nameOf(document.activeElement as HTMLElement)).toBe("Reporting cycle");
    expect(probe.selection).toBe(seatKey("ops"));
  });

  test("says its lines are the last check's once the draft has moved past it", () => {
    const { probe, container } = mount(checkedEdit(loop, derivedLoop), { chart: "reporting" });
    const note = () => screen.queryByText("From the last check.");
    expect(note()).toBeNull();
    act(() =>
      probe.dispatch({
        type: "record",
        intent: { type: "setManages", target: seatKey("chief"), manages: [] },
      }),
    );
    // Drawn OVER the canvas rather than in it, so it neither resizes the
    // viewport the layout is measured against nor moves when the chart pans.
    const shown = note()!;
    expect(canvasWorld(container).contains(shown)).toBe(false);
    expect(container.contains(shown)).toBe(true);
    expect(shown.textContent).not.toMatch(/current check/);
    // The chart itself is still the last check's forest.
    expect(nameOf(item("Ops"))).toBe("Ops");
  });

  test("says there is nobody to draw when the checked draft holds no seat", () => {
    mount(checkedEdit({ name: "Fresh" }, {}), { chart: "reporting" });
    expect(screen.getByText("No seats to report on")).toBeDefined();
    expect(screen.queryByRole("tree")).toBeNull();
  });

  test("says it is waiting for the engine before any check has described the draft", () => {
    const loaded = checkedEdit(loop, derivedLoop);
    const unchecked: BuilderState = { ...loaded, check: { ...loaded.check, derived: null } };
    mount(unchecked, { chart: "reporting" });
    expect(screen.getByText("Reporting lines appear after the check")).toBeDefined();
    expect(screen.queryByRole("tree")).toBeNull();
  });
});

/*
 * THE SHAPE OF THE CHART, which is the whole of why this builder draws the
 * console's org chart node rather than a panel. A rank of an organization is a
 * row a reader scans across: two units of one company sit on one line whether
 * or not one of them carries a lead along its bottom edge, and a seat beside a
 * unit does too. The LAYOUT is the design system's, and what this case asserts
 * is that the builder asked for that layout, which it does by the appearance it
 * draws in: a chart of panels would hang each card under its own parent, and a
 * unit with a lead would drop its whole subtree half a card below its
 * neighbour's.
 */
describe("the shape of the chart", () => {
  const boxOf = (name: string) => chartCard(item(name));
  const topOf = (name: string) =>
    Number(/translate\((-?[\d.]+)px, (-?[\d.]+)px\)/.exec(boxOf(name).style.transform)![2]);

  /*
   * A UNIT THAT CARRIES A LEAD IS TALLER than one that does not, and in a
   * browser that is what makes this question real. Every card is one row to the
   * default sizer, so this case says which cards are tall itself: Engineering
   * has a lead in the fixture and Sales has none.
   */
  const LEAD_STRIP = ROW_HEIGHT / 2;
  const withLeadStrip = () => {
    const plain = LayoutObserver.sizer;
    LayoutObserver.sizer = (el) => {
      const size = plain(el);
      // A card is what the default sizer measured at the card width; the one
      // that says who leads it is half a row taller than the rest.
      if (!size || size.width !== CARD_WIDTH) return size;
      const led = el.textContent?.includes("Reports to: VP Engineering") === true;
      return led ? { ...size, height: size.height + LEAD_STRIP } : size;
    };
  };

  test("every node of a depth is drawn on one line, whatever its card holds", () => {
    withLeadStrip();
    mount();
    // Engineering is half a row taller than Sales and they are still one rank:
    // the taller card sets the rank's height and the shorter is centred in it,
    // so their two tops differ by exactly half the difference.
    expect(topOf("Sales") - topOf("Engineering")).toBe(LEAD_STRIP / 2);
    // The rank below starts under the TALLER of the two rather than under each
    // card's own bottom, so the seats of both units are on one line.
    expect(topOf("VP Engineering")).toBe(topOf("Platform"));
    expect(topOf("Account Executive")).toBe(topOf("Platform"));
    expect(topOf("Platform")).toBeGreaterThan(topOf("Engineering"));
  });
});

describe("focus", () => {
  const boxOf = (name: string) => chartCard(item(name));

  test("focusing a node inside a collapsed unit opens it and never scrolls", () => {
    const { probe } = mount();
    item("Engineering").focus();
    press("ArrowLeft");
    expect(screen.queryAllByText("Dev")).toHaveLength(0);
    const focus = vi.spyOn(HTMLElement.prototype, "focus");
    act(() => probe.view!.focusNode(seatKey("dev")));
    LayoutObserver.settle();
    expect(focused()).toBe(seatKey("dev"));
    expect(focus).toHaveBeenCalledWith({ preventScroll: true });
    focus.mockRestore();
  });

  test("lands where the Builder sends it after an add, a delete, a move, an undo and a redo", () => {
    const { probe } = mount();
    const follow = () => {
      act(() => probe.view!.focusNode(probe.state.last!.focus));
      LayoutObserver.settle();
      return focused();
    };

    act(() =>
      probe.dispatch({
        type: "record",
        intent: {
          type: "addSeat",
          key: "new:s1",
          placement: { parent: unitKey("sales"), after: seatKey("account-executive") },
          data: { name: "Closer", handle: "closer" },
        },
      }),
    );
    LayoutObserver.settle();
    expect(follow()).toBe("new:s1");

    act(() =>
      probe.dispatch({ type: "record", intent: { type: "remove", target: seatKey("dev") } }),
    );
    LayoutObserver.settle();
    // The previous sibling, else the parent.
    expect(follow()).toBe(seatKey("vp-engineering"));

    act(() =>
      probe.dispatch({
        type: "record",
        intent: {
          type: "move",
          target: seatKey("sre"),
          to: { parent: unitKey("sales"), after: null },
        },
      }),
    );
    LayoutObserver.settle();
    expect(follow()).toBe(seatKey("sre"));
    expect(item("SRE").getAttribute("aria-level")).toBe("3");

    act(() => probe.dispatch({ type: "undo" }));
    LayoutObserver.settle();
    expect(follow()).toBe(seatKey("sre"));
    expect(item("SRE").getAttribute("aria-level")).toBe("4");

    act(() => probe.dispatch({ type: "undo" }));
    LayoutObserver.settle();
    expect(follow()).toBe(seatKey("dev"));

    act(() => probe.dispatch({ type: "redo" }));
    LayoutObserver.settle();
    expect(follow()).toBe(seatKey("vp-engineering"));
    expect(boxOf("VP Engineering")).toBeDefined();
  });

  test("a relayout keeps the node the operator acted on where it was on screen", () => {
    const { probe, container } = mount();
    const place = (name: string) => {
      const world = translate(canvasWorld(container));
      const box = translate(boxOf(name));
      return { world: box, screen: { x: world.x + box.x, y: world.y + box.y } };
    };
    const before = place("Acme");

    // A seat added at the top of the company widens the row beneath it, so
    // the company card moves in the world. The new seat had no place before
    // the relayout, so the card that held it, the company, is kept still.
    act(() =>
      probe.dispatch({
        type: "record",
        intent: {
          type: "addSeat",
          key: "new:s9",
          placement: { parent: COMPANY_KEY, after: null },
          data: { name: "Advisor", handle: "advisor" },
        },
      }),
    );
    LayoutObserver.settle();
    const after = place("Acme");
    expect(after.world).not.toEqual(before.world);
    // Within a twentieth of a pixel: each offset is read back at six significant digits.
    expect(after.screen.x).toBeCloseTo(before.screen.x, 1);
    expect(after.screen.y).toBeCloseTo(before.screen.y, 1);
  });

  test("collapse all keeps the company open, and expand all opens everything", () => {
    const { probe } = mount();
    act(() => probe.view!.collapseAll());
    expect(item("Acme").getAttribute("aria-expanded")).toBe("true");
    expect(item("Engineering").getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryAllByText("Dev")).toHaveLength(0);
    act(() => probe.view!.expandAll());
    expect(item("Platform").getAttribute("aria-expanded")).toBe("true");
    expect(item("SRE")).toBeDefined();
  });
});

describe("live state", () => {
  /** Structure's live reading of a running company in which Dev's agent is `activity`. */
  const liveWith = (activity: string): LiveOrg => {
    const index = indexOrg(
      withDerived({
        name: "Acme",
        units: [
          { id: "engineering", name: "Engineering", roles: [{ name: "Dev", handle: "dev" }] },
        ],
      }),
    );
    const nameOf = nameOfIn(index);
    const row = { id: "dev", agent_id: "dev", role: "Dev", handle: "dev", activity } as AgentRow;
    const live = new Map(
      index.seats.map((seat) => [
        seat.handle,
        seatLiveOf(seat, row, { now: Date.now(), nameOf, controllable: false, ask: null }),
      ]),
    );
    return { index, live, loaded: true, nameOf };
  };

  /*
   * A PUSH CHANGES A DOT AND NEVER THE CHART. A seat's card draws its live state as
   * a dot on its mark, where Structure provides the running company, and nothing a
   * push changes is on the card's line of text, whose width is the card's: every
   * card, branch and the view are where they were. Mutation: key the fit on the live
   * reading and the view moves; put the word back in the caption and the first
   * assertion on it fails.
   */
  test("a live push changes a card's dot and never moves the chart", () => {
    const spies = builderSpies();
    const probe = harnessProbe();
    const tree = (live: LiveOrg) => (
      <BuilderHarness initial={checkedEdit(fixtureCompany())} spies={spies} probe={probe}>
        <StructureLiveProvider value={live}>
          <CanvasView chart="structure" />
        </StructureLiveProvider>
      </BuilderHarness>
    );
    const { rerender, container } = render(tree(liveWith("idle")));
    LayoutObserver.settle();
    const layout = () => ({
      boxes: chartCards(container).map((b) => [b, b.style.transform]),
      world: canvasWorld(container).style.transform,
      links: chartLinks(container).innerHTML,
    });
    const before = layout();
    const caption = () => item("Dev").querySelector(".crewlet-org-label__caption")?.textContent;
    const dot = () => item("Dev").querySelector(".crewlet-org-label__status .crewlet-status-dot");
    expect(item("Dev").textContent).not.toContain("Working");
    expect(caption()).toBe("agent · @dev");
    expect(dot()).not.toBeNull();

    rerender(tree(liveWith("working")));
    LayoutObserver.settle();
    // THE WORD IS READ WITH THE NODE AND IN ITS TOOLTIP, and the caption stays as it was.
    expect(item("Dev").textContent).toContain("Working");
    expect(item("Dev").title).toContain("Working");
    expect(caption()).toBe("agent · @dev");
    expect(dot()?.className).toContain("crewlet-status-dot--info");
    expect(layout()).toEqual(before);
  });

  /* THE TWO THAT CARRY NO DOT, and their cards take no room for one in either case. */
  test("a person's seat, and a seat with no state yet, draw no dot", () => {
    const { container } = render(
      <BuilderHarness
        initial={checkedEdit(fixtureCompany())}
        spies={builderSpies()}
        probe={harnessProbe()}
      >
        <CanvasView chart="structure" />
      </BuilderHarness>,
    );
    LayoutObserver.settle();
    expect(container.querySelector(".crewlet-org-label__status")).toBeNull();
  });

  /*
   * THE LEGEND IN THE CANVAS FILTERS THE CHART. A pressed key greys every seat
   * it leaves out and is kept in the address the Table's chips read; a filter
   * only the Table offers (problems) greys nothing here, where no key would
   * say why. Mutation: read `show` unmapped in the chart and the last case
   * greys Dev; drop `cardDimmed` and a key greys nothing.
   */
  test("a legend key greys the seats it leaves out, and a Table-only filter greys none", () => {
    const mountAt = (hash: string) => {
      history.replaceState(null, "", hash);
      const { container } = render(
        <BuilderHarness
          initial={checkedEdit(fixtureCompany())}
          spies={builderSpies()}
          probe={harnessProbe()}
        >
          <StructureLiveProvider value={liveWith("working")}>
            <CanvasView chart="structure" />
          </StructureLiveProvider>
        </BuilderHarness>,
      );
      LayoutObserver.settle();
      return () => chartCards(container).filter((c) => c.hasAttribute("data-dimmed")).length;
    };
    const dimmed = mountAt("#/company/org");
    expect(dimmed()).toBe(0);
    const legend = screen.getByRole("group", { name: "Filter by status" });
    const working = within(legend).getByRole("button", { name: "Working, 1 agent" });
    fireEvent.click(working);
    expect(working.getAttribute("aria-pressed")).toBe("true");
    expect(parseHash(location.hash).query.get("show")).toBe("working");
    expect(chartCard(item("Dev")).hasAttribute("data-dimmed")).toBe(false);
    expect(dimmed()).toBeGreaterThan(0);
    // A second press on the pressed key shows every agent again.
    fireEvent.click(working);
    expect(dimmed()).toBe(0);
    cleanup();

    const dimmedThere = mountAt("#/company/org?show=problems");
    expect(dimmedThere()).toBe(0);
    const keys = within(screen.getByRole("group", { name: "Filter by status" })).getAllByRole(
      "button",
    );
    expect(keys.map((k) => k.getAttribute("aria-pressed"))).not.toContain("true");
  });
});

// ---------------------------------------------------------------------------
// The chart's own chrome
// ---------------------------------------------------------------------------

/*
 * WHAT ACTS ON THE CANVAS IS DRAWN BESIDE IT. The chart this is drawn from
 * keeps its zoom bar and its key hint in the canvas's own corner; measured on
 * this build, the chart switch and the fullscreen toggle had ended up in the
 * page's toolbar 800px from the bar they belong to. The fullscreen toggle ends
 * the zoom bar, and the Reporting view switch is a bar of its own in the
 * opposite corner. The page still OWNS them, because one acts on the
 * builder's whole container and the other writes the builder's own section
 * param; this view says where they are drawn.
 */
describe("the chart's chrome", () => {
  /*
   * FOUND BY WHAT A READER MEETS rather than by what the package calls it: the
   * bar is whatever holds the canvas's own zoom controls, and the group is the
   * column that bar sits in.
   */
  const bar = () => screen.getByRole("button", { name: "Zoom out" }).parentElement!;
  const group = () => bar().parentElement!;

  test("what the page hands in is drawn in the canvas's own control group", () => {
    const spies = builderSpies();
    const probe = harnessProbe();
    render(
      <BuilderHarness initial={checkedEdit(fixtureCompany())} spies={spies} probe={probe}>
        <CanvasView
          chart="structure"
          chrome={{
            controls: <button type="button">Fullscreen</button>,
            start: <span data-testid="chart-switch">Reporting view</span>,
          }}
        />
      </BuilderHarness>,
    );
    LayoutObserver.settle();
    // In the BAR, after the four controls the canvas draws itself.
    expect([...bar().querySelectorAll("button")].map((b) => b.getAttribute("aria-label"))).toEqual([
      "Zoom out",
      "Zoom is 100 percent. Set a zoom level",
      "Zoom in",
      "Fit to view",
      null,
    ]);
    expect(bar().textContent).toContain("Fullscreen");
    // And the switch is a bar of its own, drawn as the zoom bar is, in the
    // opposite corner rather than in the zoom bar's group.
    const start = screen.getByTestId("chart-switch").parentElement!;
    expect(start.className).toBe(bar().className);
    expect(group().contains(start)).toBe(false);
    expect(start.parentElement!.parentElement).toBe(group().parentElement);
    expect(start.textContent).toBe("Reporting view");
  });

  test("a chart the page hands nothing draws the bar and an empty region", () => {
    mount();
    // The bar, and the region the way out of fullscreen is said in, which is
    // empty until there is something to say and drawn as nothing while it is.
    expect([...group().children]).toEqual([bar(), within(group()).getByRole("status")]);
    expect(within(group()).getByRole("status").textContent).toBe("");
  });

  /*
   * A READER WHO CANNOT LEAVE A SCREEN IS STUCK ON IT. Fullscreen takes the
   * browser's own chrome with it, so the only way back is a key, and the
   * builder said nothing about which: searched on the running build, no
   * element anywhere matched "press esc".
   */
  test("the way out of fullscreen is drawn and announced while the page is in it", () => {
    const { container } = mount();
    // The region is there and says nothing, which is what makes what it says
    // next an announcement rather than a surface appearing.
    expect(within(group()).getByRole("status").textContent).toBe("");

    const element = container.querySelector("div")!;
    Object.defineProperty(document, "fullscreenElement", {
      configurable: true,
      value: element,
    });
    act(() => {
      document.dispatchEvent(new Event("fullscreenchange"));
    });
    const note = within(group()).getByRole("status");
    // The key twice, which is `Kbd`: the glyph a reader sees and the word a
    // screen reader is given for it.
    expect(note.textContent).toBe("PressEscEscto leave fullscreen");
    // Said in the chart's own region and nowhere else: the application's one
    // live region (the harness mounts it, as the frame does) says nothing of it.
    expect(
      screen.getAllByRole("status").filter((s) => s.textContent?.includes("leave fullscreen")),
    ).toEqual([note]);

    Object.defineProperty(document, "fullscreenElement", { configurable: true, value: null });
    act(() => {
      document.dispatchEvent(new Event("fullscreenchange"));
    });
    expect(within(group()).getByRole("status").textContent).toBe("");
  });
});

/*
 * THE CHART STEPS BACK, AND STAYS PUT. A surface about one node pushes the
 * chart back behind it, and the view the reader chose is the view they keep:
 * the node is the one they just pressed, so it is already on screen, and an
 * edit that zoomed in on it and back out again was two zooms nobody asked for.
 */
describe("a surface opened about one node", () => {
  const mountAbout = (about: string | null) => {
    const spies = builderSpies();
    const probe = harnessProbe();
    const tree = (node: string | null) => (
      <BuilderHarness initial={checkedEdit(fixtureCompany())} spies={spies} probe={probe}>
        <CanvasView chart="structure" about={node} />
      </BuilderHarness>
    );
    const utils = render(tree(about));
    LayoutObserver.settle();
    return {
      container: utils.container,
      show: (node: string | null) => {
        utils.rerender(tree(node));
        LayoutObserver.settle();
      },
    };
  };
  /* The canvas is the box its own viewport is drawn in, found by what it IS:
     a focusable group announced as a canvas. */
  const canvas = () =>
    screen.getByRole("group", { name: "Structure chart" }).closest("[data-dimmed]")!;

  test("the chart is pushed back while it is open and drawn plainly when it is not", () => {
    const { show } = mountAbout(null);
    expect(canvas().getAttribute("data-dimmed")).toBe("false");
    show(unitKey("engineering"));
    expect(canvas().getAttribute("data-dimmed")).toBe("true");
    show(null);
    expect(canvas().getAttribute("data-dimmed")).toBe("false");
  });

  test("the view stays where the reader left it while it is open and after it closes", () => {
    const { container, show } = mountAbout(null);
    const view = () => canvasWorld(container).style.transform;
    const before = view();
    show(unitKey("engineering"));
    expect(view()).toBe(before);
    show(null);
    expect(view()).toBe(before);
  });
});

// ---------------------------------------------------------------------------
// Returning to the chart
// ---------------------------------------------------------------------------

/*
 * A RETURN PUTS THE VIEW BACK. A Back, a crumb or a reload mounts the chart
 * again, on a company loaded again, and the view the address saved is laid
 * back as it was. Its tag once carried the fit count and the loaded company,
 * which start again on every mount, so every return refitted instead.
 * Mutation: tag the view with what refits the chart, and the second mount
 * opens at its fit.
 */
describe("returning to the chart", () => {
  test("a remount on a fresh load of the company lays the saved view back", () => {
    const saved = writeView({ k: 1.5, x: -40, y: 25 }, tagOf("structure|all|"));
    const view = () => {
      const { container } = mount(checkedEdit(fixtureCompany()));
      LayoutObserver.settle();
      const transform = canvasWorld(container).style.transform;
      cleanup();
      return transform;
    };
    history.replaceState(null, "", "#/company/org");
    const fitted = view();
    history.replaceState(null, "", `#/company/org?zoom=${saved}`);
    const first = view();
    history.replaceState(null, "", `#/company/org?zoom=${saved}`);
    const again = view();
    expect(first).toContain("scale(1.5)");
    expect(again).toBe(first);
    expect(fitted).not.toBe(first);
  });
});

// ---------------------------------------------------------------------------
// Adding a node in the chart
// ---------------------------------------------------------------------------

/*
 * WHAT THESE PROTECT. Picking a kind from the Add stands the ghost of the node
 * about to exist in the chart and opens the engine's own add form from it,
 * rather than a dialog over a blurred chart:
 *
 * - the ghost hangs off the parent it will hang off, in the rank it will land in;
 * - the form is drawn outside the transformed world, so it is read at the
 *   screen's scale whatever the chart's zoom;
 * - the tree is untouched by it: the counts a screen reader is told, the keys
 *   and the selection are what they were;
 * - focus goes into the form and comes back to the node it was added to;
 * - Escape cancels, and the chart is given back;
 * - every refusal, every help and the collision suggestion the dialog could
 *   show are still shown, and the add it records is the same operation.
 */

/** An add of `kind` under `parent`, and what the chart was told about closing it. */
function adding(parent: string | null, kind: "unit" | "agent" | "human" = "agent") {
  const closed: number[] = [];
  const request: Adding = {
    parent,
    kind,
    opening: 1,
    onClose: () => closed.push(1),
  };
  return { request, closed };
}

/** The ghost, found the way a reader meets it: a named card in the chart. */
const ghost = (name: string) => screen.getByRole("group", { name });
/** The form the ghost opens, in the canvas's untransformed layer. */
const addForm = (name: string) => screen.getByRole("dialog", { name });

describe("adding a node in the chart", () => {
  test("the ghost stands in the chart, under the node it is added to", () => {
    const view = mount();
    const branches = () => chartLinks(view.container).querySelectorAll("path").length;
    const before = branches();
    view.rerender({ adding: adding(unitKey("engineering")).request });
    const card = ghost("Add to Engineering");
    // A card of the chart, placed by the same layout as every other one, and
    // below the parent it hangs from.
    expect(translate(chartCard(card)).y).toBeGreaterThan(
      translate(chartCard(item("Engineering"))).y,
    );
    // AND THE BRANCH INTO IT IS DRAWN, which is what makes this a chart saying
    // where the node goes rather than a form that happens to be drawn nearby.
    expect(branches()).toBe(before + 1);
  });

  /*
   * THE FORM IS AT THE SCREEN'S SCALE. Inside the ghost it took the chart's
   * zoom: 27% on arrival by a link, 62% through the Add, unreadable. It stands
   * in the canvas's own layer, outside the transformed world, and is no modal:
   * the chart stays there to read and pan. The ghost says what is being added,
   * as it is typed. Mutation: draw the form in the ghost and the first
   * assertion goes red.
   */
  test("the form opens outside the zoomed world, and the ghost names the node as it is typed", () => {
    const view = mount();
    view.rerender({ adding: adding(unitKey("engineering")).request });
    const form = addForm("Add to Engineering");
    expect(canvasWorld(view.container).contains(form)).toBe(false);
    expect(view.container.querySelector(".crewlet-canvas")!.contains(form)).toBe(true);
    expect(form.getAttribute("aria-modal")).toBe("false");
    fireEvent.change(within(form).getByLabelText("Name"), { target: { value: "Tooling lead" } });
    expect(within(ghost("Add to Engineering")).getByText("Tooling lead")).toBeDefined();
  });

  /*
   * A PRESS ON THE CHART IS NOT AN ANSWER. The reader pans to read what they
   * are adding to, so a press outside the panel leaves the form, and what has
   * been typed, where it is. Mutation: close on the panel's `outside` dismissal.
   */
  test("a press on the chart keeps the form and what has been typed", () => {
    const { request, closed } = adding(unitKey("engineering"));
    const view = mount(undefined, { adding: request });
    const form = addForm("Add to Engineering");
    fireEvent.change(within(form).getByLabelText("Name"), { target: { value: "Tooling lead" } });
    fireEvent.pointerDown(canvasWorld(view.container));
    expect(closed).toHaveLength(0);
    expect(within(addForm("Add to Engineering")).getByLabelText("Name")).toHaveProperty(
      "value",
      "Tooling lead",
    );
  });

  /*
   * A SECOND ADD WHILE A GHOST STANDS OPENS ITS FORM TOO, and takes focus. The
   * canvas asks for focus once per ghost id and the form opens on that focus,
   * so an id shared by every opening left a fresh form closed, focus on the
   * Add that opened it. Mutation: use one id for every opening.
   */
  test("a second add opens its own form and takes focus", () => {
    const view = mount();
    view.rerender({ adding: { ...adding(unitKey("engineering")).request, opening: 1 } });
    expect(addForm("Add to Engineering")).toBeDefined();
    item("Engineering").focus();
    view.rerender({ adding: { ...adding(unitKey("engineering")).request, opening: 2 } });
    const form = addForm("Add to Engineering");
    expect(document.activeElement).toBe(within(form).getByRole("radio", { name: "Agent seat" }));
  });

  test("the tree is what it was: the ghost is no node of the draft", () => {
    const shape = () =>
      screen
        .getAllByRole("treeitem")
        .map((el) =>
          [
            el.getAttribute("data-tree-id"),
            el.getAttribute("aria-level"),
            el.getAttribute("aria-posinset"),
            el.getAttribute("aria-setsize"),
          ].join("/"),
        );
    const view = mount();
    const before = shape();
    view.rerender({ adding: adding(unitKey("engineering")).request });
    expect(ghost("Add to Engineering")).toBeDefined();
    expect(shape()).toEqual(before);
  });

  test("no key of the chart lands on the ghost", () => {
    mount(undefined, { adding: adding(unitKey("engineering")).request });
    item("Engineering").focus();
    press("ArrowDown");
    const reached: (string | null | undefined)[] = [];
    for (let step = 0; step < 12; step += 1) {
      reached.push(focused());
      press("ArrowDown");
    }
    expect(reached.every((id) => id !== undefined && id !== null)).toBe(true);
    // Every stop is a node of the draft. The ghost has no `data-tree-id` at
    // all, so a stop on it would read as nothing here.
    expect(
      reached.every(
        (id) => id!.startsWith("seat:") || id!.startsWith("unit:") || id === COMPANY_KEY,
      ),
    ).toBe(true);
  });

  test("focus goes into the form and back to the node it was added to", () => {
    const view = mount();
    item("Engineering").focus();
    view.rerender({ adding: adding(unitKey("engineering")).request });
    /*
     * ON THE KIND, which is the question the add is asking. Everything else in
     * the form follows from the answer: the name is pre-filled with one free
     * FOR THAT KIND and changes when the kind does, the unit type exists only
     * for a unit and the contact identity only for a human seat. A reader who
     * wants what was offered presses the primary control without touching the
     * name at all.
     *
     * AND THE DIALOG OPENS ON THE SAME CONTROL. One set of fields opening on
     * two different ones, because a ghost is hidden on the tick its form
     * mounts and a dialog is not, is worse than either answer: the note at the
     * top of `AddNodeDialog.tsx` is where that is decided.
     */
    expect(document.activeElement).toBe(
      within(addForm("Add to Engineering")).getByRole("radio", { name: "Agent seat" }),
    );
    view.rerender({ adding: null });
    expect(focused()).toBe(unitKey("engineering"));
  });

  test("Escape in the form closes the add", () => {
    const { request, closed } = adding(unitKey("engineering"));
    mount(undefined, { adding: request });
    fireEvent.keyDown(within(addForm("Add to Engineering")).getByLabelText("Name"), {
      key: "Escape",
    });
    expect(closed).toHaveLength(1);
  });

  test("the chart eases onto the ghost and gives the view back", () => {
    const view = mount();
    const world = () => canvasWorld(view.container).style.transform;
    const before = world();
    view.rerender({ adding: adding(unitKey("engineering")).request });
    expect(world()).not.toBe(before);
    view.rerender({ adding: null });
    expect(world()).toBe(before);
  });

  /*
   * THE SAME ADD, RECORDED THE SAME WAY. The ghost is a shell around the form
   * the dialog also draws, so what it records is the reducer's own operation
   * with the key the builder minted: a second, quieter add drawn in the chart is
   * exactly what this arrangement must not become.
   */
  test("the form records the add and closes", () => {
    const { request, closed } = adding(unitKey("engineering"), "unit");
    const view = mount(undefined, { adding: request });
    const form = addForm("Add to Engineering");
    fireEvent.change(within(form).getByLabelText("Name"), { target: { value: "Tooling" } });
    fireEvent.click(within(form).getByRole("button", { name: "Add unit" }));
    expect(closed).toHaveLength(1);
    const recorded = view.spies.dispatched.at(-1);
    expect(recorded).toMatchObject({
      type: "record",
      intent: { type: "addUnit", placement: { parent: unitKey("engineering") } },
    });
  });

  /*
   * EVERY REFUSAL THE DIALOG COULD SHOW IS STILL SHOWN. A name may be shared,
   * and the handle offered from it is free of every one the company holds; a
   * handle typed over it that some seat already answers to is refused in the
   * chart's form, or the chart's add would record what the dialog refuses.
   */
  test("a shared name offers a free handle, and a held handle is refused, in the chart's form", () => {
    mount(undefined, { adding: adding(unitKey("engineering")).request });
    const form = addForm("Add to Engineering");
    fireEvent.change(within(form).getByLabelText("Name"), { target: { value: "Dev" } });
    const handle = within(form).getByLabelText("Handle") as HTMLInputElement;
    expect(handle.value).toBe("dev-2");
    fireEvent.change(handle, { target: { value: "dev" } });
    expect(within(form).getByText("dev already names a seat or a unit.")).toBeDefined();
    expect(within(form).getByRole("button", { name: "Add agent seat" })).toHaveProperty(
      "disabled",
      true,
    );
  });

  test("a read-only draft says so in the form and records nothing", () => {
    const { request } = adding(unitKey("engineering"));
    const view = mount(undefined, { adding: request, readOnly: true });
    const form = addForm("Add to Engineering");
    expect(within(form).getByRole("button", { name: "Add agent seat" })).toHaveProperty(
      "disabled",
      true,
    );
    expect(view.spies.dispatched).toHaveLength(0);
  });

  /*
   * A GHOST ON A BRANCH THAT IS NOT THERE IS NOT DRAWABLE, so the chart draws
   * none. The Builder is what falls back to the dialog in that case, where the
   * refusal saying so is drawn; here the guard is only that the chart does not
   * hang a form off nothing.
   */
  test("no ghost where the parent has left the draft", () => {
    const view = mount();
    const cards = chartCards(view.container).length;
    view.rerender({ adding: adding(unitKey("gone")).request });
    /*
     * NOT ONE MORE CARD ON THE CHART, which is the only honest way to ask
     * this. A ghost whose parent is no card of the chart hangs off nothing, so
     * the layout never places it and it is drawn at `visibility: hidden`: every
     * query by role then answers "absent" whether the chart drew it or not,
     * and a guard written that way passed with the form drawn off the company
     * instead of the missing unit. What the chart may not do is draw a card
     * for it at all.
     */
    expect(chartCards(view.container)).toHaveLength(cards);
    expect(screen.getAllByRole("treeitem").length).toBeGreaterThan(0);
  });

  test("the company's own add is named after the company", () => {
    mount(undefined, { adding: adding(null).request });
    expect(ghost("Add to Acme")).toBeDefined();
  });

  /*
   * AND THE FORM SAYS WHERE, ON SCREEN. The canvas eases onto the ghost, and
   * at the company's root the ghost is a card wide of the parent at the end
   * of a long branch: arriving from Org chart › Add seat, the root and the
   * siblings the node joins were off the canvas and nothing drawn said where
   * it would land. Said once to a screen reader, which the region's own name
   * already tells on the way in.
   */
  test("the form names the parent it adds to, and says it once to a screen reader", () => {
    const view = mount(undefined, { adding: adding(null).request });
    const said = within(addForm("Add to Acme")).getByText("Add to Acme");
    expect(said.getAttribute("aria-hidden")).toBe("true");
    view.rerender({ adding: { ...adding(unitKey("engineering")).request, opening: 2 } });
    expect(within(addForm("Add to Engineering")).getByText("Add to Engineering")).toBeDefined();
  });
});

/** Where the layout put a card, read off the transform the chart writes. */
function translate(card: HTMLElement): { x: number; y: number } {
  const { x, y } = transformOf(card);
  return { x, y };
}

/**
 * An element's `translate(x, y) scale(k)`, read back as the CSSOM serializes
 * it: a zero y is dropped (`translate(24px)`), and numbers keep six
 * significant digits, as a browser writes them.
 */
function transformOf(element: HTMLElement): { x: number; y: number; k: number } {
  const n = String.raw`(-?[\d.]+(?:e[+-]?\d+)?)`;
  const match = new RegExp(
    String.raw`^translate\(${n}px(?:,\s*${n}px)?\)(?:\s*scale\(${n}\))?$`,
  ).exec(element.style.transform);
  if (!match) throw new Error(`not placed: ${element.style.transform}`);
  return { x: Number(match[1]), y: Number(match[2] ?? 0), k: Number(match[3] ?? 1) };
}
