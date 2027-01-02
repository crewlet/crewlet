/**
 * The parts a page is built from: what a subject may say, how its row is opened, and a setting
 * that this reader may not change.
 */

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { IconButton, SettingsTable } from "@crewlethq/ui";
import { PencilGlyph } from "@crewlethq/icons/glyphs";
import { useState } from "react";
import { afterEach, beforeAll, describe, expect, test, vi } from "vitest";

import { Column, HeldAll, Part, Row, RowList, SetRow, SubjectCard, useHeld } from "./surface.tsx";
import { Router } from "~/app/router.tsx";

beforeAll(() => {
  // jsdom implements no scrolling, and a step scrolls its row into view.
  Element.prototype.scrollIntoView = () => {};
});

afterEach(() => {
  cleanup();
  location.hash = "#/";
});

const press = (key: string) => act(() => void fireEvent.keyDown(document.body, { key }));
const link = (name: string) => screen.getByRole("link", { name });

describe("a subject's second line", () => {
  // Mutation: make both sides of `Second` optional, and tsc reports the unused expectations.
  test("quiet and amber words are refused together by the type", () => {
    // @ts-expect-error amber words take the quiet ones' place
    void (<Row name="Web" quiet="Two open" waits="Waits for you" />);
    // @ts-expect-error amber words take the quiet ones' place
    void (<SubjectCard name="Web" quiet="Two open" waits="Waits for you" />);
  });

  test("a waiting row says it in words and marks the face, a quiet one does neither", () => {
    const { container } = render(
      <Router>
        <RowList label="Agents">
          <Row face={<i>A</i>} name="Ada" waits="Waits for your answer" />
          <Row face={<i>B</i>} name="Ben" quiet="Idle" />
        </RowList>
      </Router>,
    );
    const [ada, ben] = screen.getAllByRole("listitem");
    expect(within(ada!).getByText("Waits for your answer").className).toBe("surface-waits");
    expect(ada!.querySelectorAll(".surface-diamond")).toHaveLength(1);
    expect(within(ben!).getByText("Idle").className).toBe("surface-quiet");
    expect(ben!.querySelector(".surface-diamond")).toBeNull();
    expect(container.querySelectorAll("a")).toHaveLength(0);
  });

  // Mutation: draw the face's diamond beside the name's, or say the mark twice.
  test.each([
    ["a card", SubjectCard],
    ["a row", Row],
  ])("the mark of %s is drawn once, and said where no amber words say it", (_, Subject) => {
    const draw = (second: { quiet: string } | { waits: string }) => (
      <Router>
        <ul>
          <Subject face={<i>W</i>} name="Web" mark {...second} />
        </ul>
      </Router>
    );
    const { container, rerender } = render(draw({ quiet: "Two open" }));
    expect(container.querySelectorAll(".surface-diamond")).toHaveLength(1);
    expect(screen.getByText("Waits for you")).toBeTruthy();
    rerender(draw({ waits: "The plan is ready" }));
    expect(container.querySelectorAll(".surface-diamond")).toHaveLength(1);
    expect(screen.queryByText("Waits for you")).toBeNull();
    expect(screen.getByText("The plan is ready")).toBeTruthy();
  });
});

describe("a list's keys", () => {
  /** A row drawn by a component of its own, which the list can't see among its children. */
  function Late() {
    const [there, add] = useState(false);
    return (
      <>
        <button type="button" onClick={() => add(true)}>
          Add
        </button>
        {there && <Row name="Late" href="#/late" />}
      </>
    );
  }

  test("j and k step the rows that open something, in the page's order", () => {
    render(
      <Router>
        <RowList label="Teams">
          <Row name="Core" href="#/core" />
          <Row name="Not a link" />
          <Late />
          <Row name="Web" href="#/web" />
        </RowList>
      </Router>,
    );
    press("j");
    press("j");
    expect(document.activeElement).toBe(link("Web"));
    // A ROW THAT CAME IN BETWEEN is stepped too. Mutation: read the keys once, at mount.
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    press("k");
    expect(document.activeElement).toBe(link("Late"));
    press("k");
    expect(document.activeElement).toBe(link("Core"));
  });

  test("Enter opens the row the cursor is on", () => {
    render(
      <Router>
        <RowList label="Teams">
          <Row name="Core" href="#/core" />
          <Row name="Web" href="#/web" />
        </RowList>
      </Router>,
    );
    const opened = vi.fn((e: Event) => e.preventDefault());
    link("Web").addEventListener("click", opened);
    press("j");
    press("j");
    act(() => (document.activeElement as HTMLElement).blur());
    press("Enter");
    expect(opened).toHaveBeenCalledTimes(1);
  });

  test("a row's end is pressed without opening the row", () => {
    const answer = vi.fn();
    render(
      <Router>
        <RowList label="Asks">
          <Row
            name="Ship it?"
            href="#/ask"
            end={
              <button type="button" onClick={answer}>
                Yes
              </button>
            }
          />
        </RowList>
      </Router>,
    );
    const yes = screen.getByRole("button", { name: "Yes" });
    expect(yes.closest("a")).toBeNull();
    fireEvent.click(yes);
    expect(answer).toHaveBeenCalledTimes(1);
    expect(location.hash).toBe("#/");
  });
});

describe("a setting's row", () => {
  function Pencil() {
    const held = useHeld();
    return <IconButton icon={<PencilGlyph />} label="Change it" disabledReason={held} />;
  }

  // Mutation: draw `quiet` beside `held`, or leave the provider out.
  test("one that is held keeps its control, held, and says the reason in the line's place", () => {
    const row = (held?: string) => (
      <SettingsTable aria-label="Settings">
        <SetRow
          label="Sign-in lasts"
          quiet="Counted from the last use"
          value="8 hours"
          from={<a href="#/company">The company</a>}
          control={<Pencil />}
          held={held}
        />
      </SettingsTable>
    );
    const { rerender } = render(row());
    const control = () => screen.getByRole("button", { name: /Change it/ });
    expect(control().getAttribute("aria-disabled")).not.toBe("true");
    expect(screen.getByText("Counted from the last use")).toBeTruthy();
    expect(link("The company")).toBeTruthy();

    rerender(row("Only an admin changes this."));
    expect(control().getAttribute("aria-disabled")).toBe("true");
    expect(screen.queryByText("Counted from the last use")).toBeNull();
    expect(
      screen
        .getAllByText("Only an admin changes this.")
        .some((el) => el.className === "surface-quiet"),
    ).toBe(true);
    expect(screen.getByText("8 hours")).toBeTruthy();
  });

  const WHOLE = "Only Dana Reyes can change this.";
  const rows = (
    <SettingsTable aria-label="Settings">
      <SetRow label="Sign-in lasts" quiet="Since the last use" control={<Pencil />} />
      <SetRow label="Turns" quiet="At once" held={WHOLE} control={<Pencil />} />
      <SetRow
        label="Log level"
        quiet="Of this node"
        held="The file says it."
        control={<Pencil />}
      />
    </SettingsTable>
  );
  const disabled = () =>
    screen.getAllByRole("button").map((b) => b.getAttribute("aria-disabled") === "true");

  // Mutations: draw the part's reason in its rows, let a row's own give way to it, or leave a
  // control in a held part open.
  test("in a part that is held keeps its own line, and the part says the reason once", () => {
    render(
      <Part title="Limits" held={WHOLE}>
        {rows}
      </Part>,
    );
    const said = (words: string) =>
      screen.queryAllByText(words).filter((el) => /surface-(quiet|held)/.test(el.className));
    expect(said(WHOLE)).toHaveLength(1);
    expect(said("Since the last use")).toHaveLength(1);
    expect(said("At once")).toHaveLength(1);
    expect(said("The file says it.")).toHaveLength(1);
    expect(said("Of this node")).toHaveLength(0);
    expect(disabled()).toEqual([true, true, true]);
  });

  // Mutation: let an inner reason of none open what stands around it.
  test("is held by a page that says the reason itself, also in a part that isn't", () => {
    render(
      <HeldAll why={WHOLE}>
        <Part title="Limits">{rows}</Part>
      </HeldAll>,
    );
    expect(disabled()).toEqual([true, true, true]);
    cleanup();
    render(<Part title="Limits">{rows}</Part>);
    expect(disabled()).toEqual([false, true, true]);
  });
});

// A SECTION IS NAMED BY ITS HEADING, and a part inside a part is a level deeper.
test("a part's heading names it, and a part inside it is one level down", () => {
  render(
    <Column>
      <Part title="Agents" end={<a href="#/all">All agents</a>}>
        <Part title="Idle">Nobody</Part>
      </Part>
    </Column>,
  );
  const outer = screen.getByRole("region", { name: "Agents" });
  const inner = within(outer).getByRole("region", { name: "Idle" });
  const level = (el: HTMLElement) => Number(within(el).getAllByRole("heading")[0]!.tagName[1]);
  expect(level(inner)).toBe(level(outer) + 1);
});
