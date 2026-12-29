/**
 * The sheet that a setting is changed in, around a form of one field: what fills it, what it says
 * where nothing can, and what a save comes to. What a real form asks for is its own suite's.
 */

import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { useSettingWrite } from "~/lib/useSettingWrite.ts";
import {
  engineAnswer,
  mountSettings,
  savedAnswer,
  stubEngine,
  validAnswer,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import { SettingSheet, type SettingWords } from "./SettingSheet.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
  location.hash = "";
});

const WORDS: SettingWords = {
  unopened: "The name could not be opened",
  reread: "Reload to see the name as it is now.",
  unchanged: "It is called that already.",
  unsaved: "Your change to the name isn’t saved.",
};

const onClose = vi.fn();
const onReload = vi.fn();

function NameSheet() {
  const write = useSettingWrite({ reread: WORDS.reread });
  return (
    <SettingSheet
      title="Name"
      subtitle="What the company is called."
      icon={null}
      words={WORDS}
      write={write}
      fill={({ name }) => (name ? { was: name, draft: { name } } : "The company has no name.")}
      plan={({ name }, was) =>
        name === ""
          ? { name: "Write a name." }
          : (now) =>
              now.name !== was
                ? "conflict"
                : name === was
                  ? null
                  : { patch: { name }, summary: "Change the name" }
      }
      place={([problem]) =>
        problem?.path === "name"
          ? { fields: { name: problem.message } }
          : { fields: {}, rest: problem?.message }
      }
      onClose={onClose}
      onReload={onReload}
    >
      {({ draft, busy, errorOf, set }) => (
        <>
          <input
            aria-label="Company"
            aria-invalid={errorOf("name") !== undefined}
            value={draft.name}
            disabled={busy}
            onChange={(e) => set({ name: e.target.value })}
          />
          <p>{errorOf("name")}</p>
        </>
      )}
    </SettingSheet>
  );
}

/** The sheet over a company called `name()`, whose engine answers a check and a save so. */
function open(
  name: () => unknown,
  check: (call: EngineCall) => Response = () => validAnswer(),
  save: () => Response | Promise<Response> = savedAnswer,
): EngineCall[] {
  const calls = stubEngine((call) =>
    call.method === "GET"
      ? engineAnswer({ name: name() }, 200, { ETag: '"r1"' })
      : call.path.includes("dry_run")
        ? check(call)
        : save(),
  );
  mountSettings(<NameSheet />, {});
  return calls;
}

const company = () => screen.findByRole<HTMLInputElement>("textbox", { name: "Company" });
const button = (name: string) => screen.getByRole<HTMLButtonElement>("button", { name });
/** Presses Save from the button itself, which has the focus then as it has for a reader. */
const save = () => {
  button("Save").focus();
  fireEvent.click(button("Save"));
};
const sent = (calls: EngineCall[]) => calls.filter((call) => call.method !== "GET");
/** What stands on the foot. */
const foot = () => document.querySelector(".modal-outcome")!.textContent;
/** An answer that never came. */
const lost = (): never => {
  throw new TypeError("Failed to fetch");
};

// WHY THERE IS NO FORM stands where the fields would, with nothing to save and the way on.
test.each([
  ["the document has nothing for it", () => "", /^The company has no name\.$/],
  // NOTHING WAS WRITTEN, so nothing may have landed either.
  ["nobody can read the document", lost, /^The engine did not answer\. Reload to try again\.$/],
])("a sheet says why it has no fields where %s", async (_, name, why) => {
  open(name);
  expect(await screen.findByText("The name could not be opened")).toBeTruthy();
  expect(screen.getByText(why)).toBeTruthy();
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(button("Save").disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Reload" }));
  expect(onReload).toHaveBeenCalledOnce();
  expect(onClose).toHaveBeenCalledOnce();
});

const refusal = (path: string) => () =>
  engineAnswer(
    {
      error: "invalid_patch",
      detail: path,
      problems: [{ path, segments: [path], kind: "invalid", message: "It is taken." }],
    },
    400,
  );

// THE FIELD MAY BE OUT OF SIGHT of the button that was pressed. Mutations: only mark it, and a
// press at the end of a long form is told nothing; leave the focus, and the reader has to find it.
test.each([
  ["the form itself", "", "Write a name."],
  ["the engine", "Example Inc.", "It is taken."],
])("what %s refuses of a field is said there and on the foot, and it is gone to", async (...of) => {
  const [who, typed, why] = of;
  const calls = open(() => "Example", refusal("name"));
  const field = await company();
  fireEvent.change(field, { target: { value: typed } });
  save();
  expect(await screen.findByText(why)).toBeTruthy();
  expect(foot()).toBe("Nothing was savedFix the fields marked above.");
  await waitFor(() => expect(document.activeElement).toBe(field));
  expect(sent(calls)).toHaveLength(who === "the engine" ? 2 : 0);
  // GONE WITH THE NEXT KEY: it was said of what stood there at the press.
  fireEvent.change(field, { target: { value: "E" } });
  expect(screen.queryByText(why)).toBeNull();
  expect(foot()).toBe("");
});

// THE FORM SAYS WHAT BELONGS TO NONE OF ITS FIELDS, on the foot. Mutation: leave out what `place`
// has left over, and the reader is sent to a marked field that isn't there.
test("a refusal that belongs to no field is said on the foot in the form's words", async () => {
  open(() => "Example", refusal("roles[0]"));
  fireEvent.change(await company(), { target: { value: "Example Inc." } });
  save();
  await screen.findByText("Nothing was saved");
  expect(foot()).toBe("Nothing was savedIt is taken.");
});

// A WARNING IS OF THE CHANGE THAT WAS CHECKED. Mutation: keep it as a field is edited, and "Save
// anyway" stores the value the warning was about, not the one that stands there.
test("an edit after a warning is checked again, and it is what gets saved", async () => {
  const warned = { path: "name", message: "It is a long one." };
  const calls = open(
    () => "Example",
    ({ body }) => validAnswer((body as { name?: string }).name === "Example Inc." ? [warned] : []),
  );
  fireEvent.change(await company(), { target: { value: "Example Inc." } });
  save();
  expect(await screen.findByRole("button", { name: "Save anyway" })).toBeTruthy();
  fireEvent.change(await company(), { target: { value: "Example Ltd." } });
  save();
  const stored = () => sent(calls).filter((call) => !call.path.includes("dry_run"));
  await waitFor(() => expect(stored()).toHaveLength(1));
  expect(stored()[0]!.body).toMatchObject({ name: "Example Ltd." });
});

// LEAVING ABORTS THE REQUEST and says nothing of what it came to. Mutation: let Escape or Cancel
// through, and the sheet is gone while its save is out.
test("the sheet stays until a save that is out has its answer", async () => {
  let answer = (_: Response) => {};
  const calls = open(
    () => "Example",
    () => validAnswer(),
    () => new Promise((settle) => (answer = settle)),
  );
  fireEvent.change(await company(), { target: { value: "Example Inc." } });
  save();
  await waitFor(() => expect(sent(calls)).toHaveLength(3));
  fireEvent.keyDown(await company(), { key: "Escape" });
  fireEvent.click(button("Cancel"));
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(onClose).not.toHaveBeenCalled();
  answer(engineAnswer({ error: "draining" }, 503));
  await waitFor(() => expect(button("Cancel").disabled).toBe(false));
  expect(onClose).not.toHaveBeenCalled();
});

// ONLY A SAVE MAY HAVE LANDED. Mutation: ask the same of both before the sheet is left, and a
// reader whose save did land is told that the change isn't saved.
test.each([
  {
    of: "check",
    engine: [lost],
    says: "Nothing was savedThe engine did not answer. Nothing was saved. Try again.",
    asks: "Discard your changes?",
    why: "Your change to the name isn’t saved.",
    leaves: "Discard changes",
  },
  {
    of: "save",
    engine: [() => validAnswer(), lost],
    says: "Couldn’t confirm the saveThe engine did not answer. The change may or may not have landed. Reload before trying again.Reload",
    asks: "Close this form?",
    why: "The engine didn’t say whether your changes were saved. If they weren’t, closing loses them.",
    leaves: "Close it",
  },
] as const)(
  "where the answer to a $of was lost, the sheet says what that leaves open",
  async (c) => {
    open(() => "Example", ...c.engine);
    fireEvent.change(await company(), { target: { value: "Example Inc." } });
    save();
    await waitFor(() => expect(foot()).toBe(c.says));
    fireEvent.click(button("Cancel"));
    const asks = await screen.findByRole("alertdialog", { name: c.asks });
    expect(within(asks).getByText(c.why)).toBeTruthy();
    fireEvent.click(within(asks).getByRole("button", { name: c.leaves }));
    expect(onClose).toHaveBeenCalledOnce();
  },
);

test("saving what stands there already says so, and closing it asks nothing", async () => {
  const calls = open(() => "Example");
  await company();
  save();
  expect(await screen.findByText("It is called that already.")).toBeTruthy();
  expect(sent(calls)).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(onClose).toHaveBeenCalledOnce();
});

test("closing it asks before what was typed is lost", async () => {
  open(() => "Example");
  fireEvent.change(await company(), { target: { value: "Example Inc." } });
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  const asks = await screen.findByRole("alertdialog", { name: "Discard your changes?" });
  expect(within(asks).getByText("Your change to the name isn’t saved.")).toBeTruthy();
  expect(onClose).not.toHaveBeenCalled();
  fireEvent.click(within(asks).getByRole("button", { name: "Discard changes" }));
  expect(onClose).toHaveBeenCalledOnce();
});

// A TOUCHED FIELD IS NO CHANGE. Mutation: ask whenever the draft was set, and this asks.
test("closing it asks nothing once what was typed is taken back", async () => {
  open(() => "Example");
  fireEvent.change(await company(), { target: { value: "Example Inc." } });
  fireEvent.change(await company(), { target: { value: "Example" } });
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(onClose).toHaveBeenCalledOnce();
});

// THE FIELDS STAY FILLED FROM WHAT WAS. Mutation: reload the page alone, and the sheet stands
// there with the same refusal, which every other save from it meets again.
test("a conflict's Reload leaves the sheet for the page, asking before it does", async () => {
  let name = "Example";
  const calls = open(() => name);
  const field = await company();
  name = "Example Ltd.";
  fireEvent.change(field, { target: { value: "Example Inc." } });
  save();
  fireEvent.click(await screen.findByRole("button", { name: "Reload" }));
  const asks = await screen.findByRole("alertdialog", { name: "Discard your changes?" });
  expect(onReload).not.toHaveBeenCalled();
  fireEvent.click(within(asks).getByRole("button", { name: "Discard changes" }));
  expect(onReload).toHaveBeenCalledOnce();
  expect(onClose).toHaveBeenCalledOnce();
  expect(sent(calls)).toEqual([]);
});
