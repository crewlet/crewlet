/**
 * The sheet that a setting is changed in, around a form of one field: what fills it, what it says
 * where nothing can, and what a save comes to. What a real form asks for is its own suite's.
 */

import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { useSettingWrite } from "~/lib/useSettingWrite.ts";
import {
  engineAnswer,
  mountSettings,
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
  unread: "The name could not be read",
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
      place={(problems) => ({ fields: {}, rest: problems.map((p) => p.message).join(" ") })}
      onClose={onClose}
      onReload={onReload}
    >
      {({ draft, busy, errorOf, set }) => (
        <>
          <input
            aria-label="Company"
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

/** The sheet over a company called `name()`, whose engine answers a check with `check`. */
function open(name: () => unknown, check: () => Response = () => validAnswer()): EngineCall[] {
  const calls = stubEngine((call) =>
    call.method === "GET"
      ? engineAnswer({ name: name() }, 200, { ETag: '"r1"' })
      : call.path.includes("dry_run")
        ? check()
        : engineAnswer({ error: "internal" }, 500),
  );
  mountSettings(<NameSheet />, {});
  return calls;
}

const company = () => screen.findByRole<HTMLInputElement>("textbox", { name: "Company" });
const save = () => fireEvent.click(screen.getByRole("button", { name: "Save" }));
const sent = (calls: EngineCall[]) => calls.filter((call) => call.method !== "GET");

// WHY THERE IS NO FORM stands where the fields would, with nothing to save and the way on.
test.each([
  ["the document has nothing for it", () => "", /^The company has no name\.$/],
  [
    "nobody can read the document",
    () => {
      throw new TypeError("Failed to fetch");
    },
    // NOTHING WAS WRITTEN, so nothing may have landed either.
    /^The name could not be read\. The engine did not answer\.$/,
  ],
])("a sheet says why it has no fields where %s", async (_, name, why) => {
  open(name);
  expect(await screen.findByText("The name could not be opened")).toBeTruthy();
  expect(screen.getByText(why)).toBeTruthy();
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(screen.getByRole<HTMLButtonElement>("button", { name: "Save" }).disabled).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Reload" }));
  expect(onReload).toHaveBeenCalledOnce();
  expect(onClose).toHaveBeenCalledOnce();
});

test("what the form itself finds wrong is said at its field, and nothing is sent", async () => {
  const calls = open(() => "Example");
  fireEvent.change(await company(), { target: { value: "" } });
  save();
  expect(screen.getByText("Write a name.")).toBeTruthy();
  expect(sent(calls)).toEqual([]);
  // GONE WITH THE NEXT KEY: it was said of what stood there at the press.
  fireEvent.change(await company(), { target: { value: "E" } });
  expect(screen.queryByText("Write a name.")).toBeNull();
});

// THE FORM SAYS WHAT BELONGS TO NONE OF ITS FIELDS, on the foot. Mutation: leave out what `place`
// has left over, and the reader is sent to a marked field that isn't there.
test("a refusal that belongs to no field is said on the foot in the form's words", async () => {
  const taken = { path: "name", segments: ["name"], kind: "invalid", message: "It is taken." };
  open(
    () => "Example",
    () => engineAnswer({ error: "invalid_patch", detail: "name", problems: [taken] }, 400),
  );
  fireEvent.change(await company(), { target: { value: "Example Inc." } });
  save();
  const said = (await screen.findByText("Nothing was saved")).closest<HTMLElement>(
    ".modal-outcome",
  )!;
  expect(within(said).getByText("It is taken.")).toBeTruthy();
  expect(screen.queryByText("Fix the fields marked above.")).toBeNull();
});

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
