/**
 * The Add dialog.
 *
 * What these protect: a name is prose two seats may share, and the identity
 * offered from it (a seat's handle, a unit's key) is free of every one the
 * draft and the saved company hold, a removed node's included; an identity
 * typed over the offer that breaks the grammar or is held is refused before
 * anything is recorded; what is added lands at the end of the parent's list
 * under a key minted for it, as the kind chosen, carrying its identity; an
 * agent is added wearing the look it was suggested or given, and nothing else
 * wears one; and a refusal keeps the dialog open instead of adding nothing
 * silently.
 */

import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { AddNodeDialog } from "./AddNodeDialog.tsx";
import { isMintedKey } from "./model/keys.ts";
import { builderReducer, INITIAL_BUILDER } from "./model/reducer.ts";
import { fixtureCompany } from "./model/testkit.ts";
import type { AddKind } from "./BuilderContext.tsx";
import type { BuilderState } from "./model/reducer.ts";
import { renderInBuilder, type HarnessOptions } from "./viewTestkit.tsx";
import { keyedState, scopedState } from "./testState.ts";
import { PEOPLED_DESK, withDesks } from "~/routes/settings/integrations/moduleFixtures.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function open(
  state: BuilderState,
  parent: string | null,
  kind?: AddKind,
  options: HarnessOptions = {},
) {
  const onClose = vi.fn();
  const view = renderInBuilder(
    state,
    <AddNodeDialog parent={parent} kind={kind} onClose={onClose} />,
    options,
  );
  return { ...view, onClose };
}

const nameBox = () => screen.getByLabelText("Name") as HTMLInputElement;
const handleBox = () => screen.getByLabelText("Handle") as HTMLInputElement;
const keyBox = () => screen.getByLabelText("Key") as HTMLInputElement;

test("an agent seat is added at the end of its unit under a minted key, carrying a handle nobody holds", () => {
  const doc = fixtureCompany();
  doc.units![1]!.roles!.push({ name: "New agent seat", handle: "new-agent-seat" });
  const view = open(keyedState(doc), "unit:sales");
  // The name is shared freely; the handle is not.
  expect(nameBox().value).toBe("New agent seat");
  expect(handleBox().value).toBe("new-agent-seat-2");
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  const op = view.state().log.ops[0];
  expect(op).toMatchObject({
    type: "addSeat",
    placement: { parent: "unit:sales", after: "seat:new-agent-seat" },
    data: { name: "New agent seat", handle: "new-agent-seat-2" },
  });
  expect(op?.type === "addSeat" && isMintedKey(op.key)).toBe(true);
  expect(view.onClose).toHaveBeenCalledTimes(1);
});

// A REMOVED SEAT'S HANDLE IS STILL ITS MEMORY AND MAILBOX, so a new seat may
// not take it before a save has made the removal the company's.
test("the handle follows the name until typed, avoids a removed seat's, and a held one is refused", () => {
  const removed = builderReducer(keyedState(fixtureCompany()), {
    type: "record",
    intent: { type: "remove", target: "seat:sre" },
  });
  const view = open(removed, null);
  expect(screen.getByText(/everything that names this seat uses its handle/)).toBeDefined();
  fireEvent.change(nameBox(), { target: { value: "SRE" } });
  expect(handleBox().value).toBe("sre-2");
  fireEvent.change(handleBox(), { target: { value: "sre" } });
  expect(screen.getByText("sre already names a seat or a unit.")).toBeDefined();
  const add = screen.getByRole("button", { name: "Add agent seat" }) as HTMLButtonElement;
  expect(add.disabled).toBe(true);
  fireEvent.change(handleBox(), { target: { value: "Site Reliability" } });
  expect(screen.getByText(/lowercase letters, digits and hyphens/)).toBeDefined();
  // A typed handle is kept whatever the name becomes.
  fireEvent.change(handleBox(), { target: { value: "reliability" } });
  fireEvent.change(nameBox(), { target: { value: "Reliability Engineer" } });
  expect(handleBox().value).toBe("reliability");
  fireEvent.click(add);
  expect(view.state().log.ops.at(-1)).toMatchObject({
    type: "addSeat",
    data: { name: "Reliability Engineer", handle: "reliability" },
  });
});

test("an agent is added wearing the look it was suggested: a character no agent wears yet", () => {
  // Every agent in the fixture chose nothing and none is running here, so no
  // character is worn yet; six of them have moved the colour once round the six.
  const view = open(keyedState(fixtureCompany()), "unit:sales");
  expect(screen.getByRole("radio", { name: "Crewlet", checked: true })).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  const op = view.state().log.ops[0];
  expect(op?.type === "addSeat" && op.data.avatar).toEqual({
    character: "crewlet",
    color: "purple",
  });
});

test("an agent is added wearing the character and colour its author chose", () => {
  const view = open(keyedState(fixtureCompany()), "unit:sales");
  fireEvent.click(screen.getByRole("radio", { name: "Foxlet" }));
  fireEvent.click(
    within(screen.getByRole("radiogroup", { name: "Colour" })).getByRole("radio", { name: "Rose" }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  const op = view.state().log.ops[0];
  expect(op?.type === "addSeat" && op.data.avatar).toEqual({ character: "foxlet", color: "rose" });
});

test("a person and a unit are offered no look and added without one", () => {
  for (const kind of ["human", "unit"] as const) {
    const view = open(keyedState(fixtureCompany()), null, kind);
    expect(screen.queryByRole("radiogroup", { name: "Character" }), kind).toBeNull();
    expect(screen.queryByRole("radiogroup", { name: "Colour" }), kind).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: kind === "human" ? "Add human seat" : "Add unit" }),
    );
    const op = view.state().log.ops[0];
    expect(op && "data" in op && "avatar" in op.data, kind).toBe(false);
    cleanup();
  }
});

test("a unit is added with its key and type at the company root; a key any node holds is not offered", () => {
  const view = open(keyedState(fixtureCompany()), null, "unit");
  expect(screen.getByText(/everything that names this unit uses its key/)).toBeDefined();
  fireEvent.change(nameBox(), { target: { value: "Sales" } });
  expect(keyBox().value).toBe("sales-2");
  // ONE NAMESPACE: a unit keyed like a seat is a unit no manages entry can name.
  fireEvent.change(nameBox(), { target: { value: "Dev" } });
  expect(keyBox().value).toBe("dev-2");
  fireEvent.change(nameBox(), { target: { value: "Legal" } });
  fireEvent.click(screen.getByRole("radio", { name: "Department" }));
  fireEvent.click(screen.getByRole("button", { name: "Add unit" }));
  expect(view.state().log.ops[0]).toMatchObject({
    type: "addUnit",
    placement: { parent: "company", after: "unit:sales" },
    data: { name: "Legal", id: "legal", type: "department" },
  });
});

test("a name somebody typed stays when they choose another kind", () => {
  open(keyedState(fixtureCompany()), "unit:sales");
  fireEvent.change(nameBox(), { target: { value: "Closer" } });
  fireEvent.click(screen.getByRole("radio", { name: "Human seat" }));
  expect(nameBox().value).toBe("Closer");
});

test("choosing another kind moves an untouched default name along, and asks for no account where no app has one", () => {
  const view = open(keyedState(fixtureCompany()), "unit:engineering");
  fireEvent.click(screen.getByRole("radio", { name: "Human seat" }));
  expect(nameBox().value).toBe("New human seat");
  // Counted, since a box for no app's account would carry no name to look for.
  expect(screen.getByRole("dialog").querySelectorAll("input:not([type=radio])")).toHaveLength(2);
  expect(screen.getByText(/Once you connect an app that knows them/)).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Add human seat" }));
  expect(view.state().log.ops[0]).toMatchObject({
    type: "addSeat",
    data: {
      name: "New human seat",
      handle: "new-human-seat",
      kind: "human",
    },
  });
});

// AN APP THAT ASKS PEOPLE FOR THEIR ACCOUNT asks here too, in its own words, and what
// is typed goes under its connection.
test("a person's account at a connected app is offered, and written under its connection", async () => {
  stubEngine((call) =>
    call.path === "/modules"
      ? engineAnswer({ modules: [PEOPLED_DESK] }, 200)
      : engineAnswer({}, 404),
  );
  const view = open(keyedState(withDesks(fixtureCompany())), "unit:engineering", "human", {
    viewer: ADMIN_VIEWER as unknown as NonNullable<HarnessOptions["viewer"]>,
  });
  // A SECOND ACCOUNT TO GIVE makes it a choice, once the installed apps are read.
  fireEvent.click(await screen.findByLabelText("Contact"));
  fireEvent.mouseDown(await screen.findByRole("option", { name: "Desk member ID (desk_eu)" }));
  expect(screen.getByText("Profile")).toBeDefined();
  fireEvent.change(screen.getByLabelText("Desk member ID (desk_eu)"), {
    target: { value: " d-2 " },
  });
  fireEvent.click(screen.getByRole("button", { name: "Add human seat" }));
  const op = view.state().log.ops[0];
  expect(op?.type === "addSeat" && op.data.contact).toEqual({ accounts: { desk_eu: "d-2" } });
});

// A CONTACT IS OPTIONAL: the engine admits a human seat with none, and the
// person is then reached through the dashboard.
test("a human seat is added with no contact when none is typed", () => {
  const view = open(keyedState(fixtureCompany()), "unit:engineering", "human");
  fireEvent.click(screen.getByRole("button", { name: "Add human seat" }));
  const op = view.state().log.ops[0];
  expect(op?.type === "addSeat" && op.data).toEqual({
    name: "New human seat",
    handle: "new-human-seat",
    kind: "human",
  });
});

// A CONTACT IDENTITY IS HOW ANOTHER SYSTEM FINDS A PERSON, which the engine
// refuses a lead to set on any seat, one they add included.
test("a lead adds a person with no contact identity, and is told why none is asked for", async () => {
  stubEngine((call) =>
    call.path === "/modules"
      ? engineAnswer({ modules: [PEOPLED_DESK] }, 200)
      : engineAnswer({}, 404),
  );
  const company = withDesks(fixtureCompany());
  const view = open(scopedState(company, "engineering"), "unit:engineering", "human");
  expect(screen.queryByLabelText("Contact")).toBeNull();
  expect(screen.getByText(/adding one takes Admin access/)).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Add human seat" }));
  expect(view.state().log.ops[0]).toMatchObject({ type: "addSeat", data: { kind: "human" } });
  cleanup();

  open(keyedState(company), "unit:engineering", "human", {
    viewer: ADMIN_VIEWER as unknown as NonNullable<HarnessOptions["viewer"]>,
  });
  expect(await screen.findByLabelText("Contact")).toBeDefined();
});

// A KEY COMES FROM THE BUILDER'S ONE SOURCE, the same that mints every write
// id, so a suite that injects a source knows exactly which key an Add mints.
test("an added node's key is minted from the Builder's key source", () => {
  const view = open(keyedState(fixtureCompany()), null);
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  // The harness keeps the dialog open, so a second press is a second node,
  // under the next handle, since the first now holds the one offered.
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  expect(view.state().log.ops.map((op) => op.type === "addSeat" && op.key)).toEqual([
    "new:test1",
    "new:test2",
  ]);
});

test("a unit that has left the draft takes nothing, and says so", () => {
  const view = open(keyedState(fixtureCompany()), "unit:gone");
  expect(
    screen.getByText("That unit is no longer in the draft, so nothing can be added to it."),
  ).toBeDefined();
  const add = screen.getByRole("button", { name: "Add agent seat" }) as HTMLButtonElement;
  expect(add.disabled).toBe(true);
  fireEvent.click(add);
  expect(view.state().log.ops).toHaveLength(0);
});

test("a refusal keeps the dialog open and adds nothing", () => {
  const view = open(INITIAL_BUILDER, null);
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  expect(screen.getByText(/has not loaded yet/)).toBeDefined();
  expect(view.state().log.ops).toHaveLength(0);
  expect(view.onClose).not.toHaveBeenCalled();
});

// AND IT IS SPOKEN, NOT ONLY DRAWN. The dialog asks the reducer whether it
// would take the operation before it dispatches, so a refusal never reaches
// the reducer's state and never reaches the builder's own live region, which
// speaks for a recorded operation. This paragraph is the whole report: without
// the role a reader presses the one button, the dialog does not move, and
// nothing tells them why.
test("a refusal is announced", () => {
  open(INITIAL_BUILDER, null);
  fireEvent.click(screen.getByRole("button", { name: "Add agent seat" }));
  expect(screen.getByRole("alert").textContent).toMatch(/has not loaded yet/);
});

// A disabled button is not a reason: without the note the operator fills the
// dialog in and nothing on screen says the builder is what is in the way.
test("a read-only builder adds nothing, and says why the button is unavailable", () => {
  open(keyedState(fixtureCompany()), null, "agent", { readOnly: true });
  expect(
    (screen.getByRole("button", { name: "Add agent seat" }) as HTMLButtonElement).disabled,
  ).toBe(true);
  expect(screen.getByText("The org can’t be changed right now.")).toBeDefined();
});
