/**
 * What a setting that is not a number WRITES, kind by kind: each is the
 * engine's row, changed in place through the one check and save
 * (`lib/useSettingWrite.ts`), as a merge patch of its one key; the default is
 * the key removed, a setting's own Off is a value written, and the engine's
 * refusals and warnings are said in its words before anything is stored.
 */

import { act, cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { SettingsTable } from "@crewlethq/ui";
import { AppAnnouncer } from "~/app/announcer.tsx";
import type { SettingRow } from "~/contract/settings.ts";
import type { CompanyDocument } from "~/protocol/index.ts";
import { APPLIED_SENTENCE } from "~/lib/savedToast.ts";
import { CONFIG_WRITE_REASONS } from "~/lib/useWriteAccess.ts";
import { healthFrame } from "~/test/health.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import {
  engineAnswer,
  mountSettings,
  READER_VIEWER,
  savedAnswer,
  stubEngine,
  validAnswer,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { TextSetting } from "./TextSetting.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

function row(over: Partial<SettingRow> & Pick<SettingRow, "key" | "kind">): SettingRow {
  return {
    group: "knowledge",
    value: "",
    default: "",
    set: false,
    off: false,
    has_off: false,
    ...over,
  };
}

const SKILLS = row({
  key: "knowledge.skills_container",
  kind: "container",
  value: "TS",
  default: "TS",
  has_off: true,
});
const SCOPE = row({ key: "knowledge.scope", kind: "containers", value: [], default: [] });
const ALONE = row({
  key: "advisor.acts_alone",
  group: "advisor",
  kind: "switch",
  value: true,
  default: true,
});
const ZONE = row({ key: "timezone", group: "company", kind: "zone", value: "UTC", default: "UTC" });

async function show(
  setting: SettingRow,
  label: string,
  props: Partial<Parameters<typeof TextSetting>[0]> = {},
  viewer?: Record<string, unknown>,
) {
  // THE FRAME'S LIVE REGION, as every screen has it: a list field says what
  // it added aloud.
  const mounted = mountSettings(
    <>
      <AppAnnouncer />
      <SettingsTable aria-label="Settings">
        <TextSetting
          row={setting}
          label={label}
          area="Doclet"
          reread="Reload."
          onApplied={() => {}}
          hint="Hint."
          {...props}
        />
      </SettingsTable>
    </>,
    {},
    { viewer },
  );
  await act(afterMicrotasks);
  return mounted;
}

/** An engine holding `doc`, which checks every change valid (with `warnings`) and saves it. */
function engine(doc: CompanyDocument, warnings: unknown[] = []): EngineCall[] {
  return stubEngine((call) => {
    if (call.method === "GET") return engineAnswer(doc, 200, { ETag: '"r1"' });
    if (call.path.includes("dry_run=true")) {
      // THE BASELINE CHECK (the empty patch) carries none of the change's warnings.
      const empty = JSON.stringify(call.body) === "{}";
      return validAnswer(empty ? [] : warnings);
    }
    return savedAnswer();
  });
}

const saved = (calls: EngineCall[]) =>
  calls.find((c) => c.method === "PATCH" && !c.path.includes("dry_run"));

async function press(name: string) {
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name }));
  });
}

async function submit(from: HTMLElement) {
  await act(async () => {
    fireEvent.submit(from.closest("form")!);
  });
  await act(afterMicrotasks);
}

const DOC = { name: "Acme" } as unknown as CompanyDocument;

// A SETTING'S OWN OFF IS A VALUE WRITTEN, never the default: turning tool
// skills off writes the empty key, and the default removes it. Mutation: write
// null for Off, or "" for the default, and this fails.
test("a space with an Off of its own writes the empty key for Off, and removes it for the default", async () => {
  const calls = engine(DOC);
  await show(SKILLS, "Tool skills");
  const drawn = screen.getByRole("row", { name: /Tool skills/ });
  expect(within(drawn).getByText("TS")).toBeTruthy();
  expect(within(drawn).getByText("Default")).toBeTruthy();
  await press("Change Tool skills");
  fireEvent.click(screen.getByRole("radio", { name: "Off" }));
  await submit(screen.getByRole("radio", { name: "Off" }));
  expect(saved(calls)!.body).toEqual({
    knowledge: { skills_container: "" },
    _summary: "Doclet: Tool skills set to Off (knowledge.skills_container)",
  });
});

test("a space typed for a setting with an Off is written trimmed", async () => {
  const calls = engine(DOC);
  await show({ ...SKILLS, value: "", off: true, set: true }, "Tool skills");
  expect(within(screen.getByRole("row", { name: /Tool skills/ })).getByText("Off")).toBeTruthy();
  await press("Change Tool skills");
  fireEvent.click(screen.getByRole("radio", { name: "Another space" }));
  const key = screen.getByRole("textbox", { name: "Tool skills: space key" });
  fireEvent.change(key, { target: { value: " SKL " } });
  await submit(key);
  expect(saved(calls)!.body).toMatchObject({ knowledge: { skills_container: "SKL" } });
});

// AN EMPTY REACH IS EVERY SPACE, the default: the list is the whole value
// (a merge patch replaces a list), and emptied it removes the key.
test("a list of spaces is written whole, and an empty one is the default", async () => {
  const calls = engine(DOC);
  await show(SCOPE, "Search reaches", {
    words: (v) => (Array.isArray(v) && v.length > 0 ? v.join(", ") : "Every space"),
    choices: ["ENG", "PROD"],
  });
  expect(
    within(screen.getByRole("row", { name: /Search reaches/ })).getByText("Every space"),
  ).toBeTruthy();
  await press("Change Search reaches");
  const field = screen.getByRole("combobox");
  fireEvent.change(field, { target: { value: "ENG" } });
  fireEvent.keyDown(field, { key: "Enter" });
  fireEvent.change(field, { target: { value: "OPS" } });
  fireEvent.keyDown(field, { key: "Enter" });
  await submit(field);
  expect(saved(calls)!.body).toEqual({
    knowledge: { scope: ["ENG", "OPS"] },
    _summary: "Doclet: Search reaches set to ENG, OPS (knowledge.scope)",
  });
});

// A SWITCH HAS THREE SETTINGS: the engine's default (said with its value), On
// and Off. Mutation: write true for the default, and a company that went back
// to it keeps today's value under a later build's default.
test("a switch writes On and Off, and removes the key for the default", async () => {
  const calls = engine({ ...DOC, advisor: { acts_alone: false } } as unknown as CompanyDocument);
  await show({ ...ALONE, value: false, set: true }, "Acts by itself", { area: "Advisor" });
  const drawn = screen.getByRole("row", { name: /Acts by itself/ });
  expect(within(drawn).getByText("Off")).toBeTruthy();
  // The source says provenance alone; the editor names the default.
  expect(within(drawn).getByText("Changed")).toBeTruthy();
  await press("Change Acts by itself");
  const back = screen.getByRole("radio", { name: "Default (On)" });
  fireEvent.click(back);
  await submit(back);
  expect(saved(calls)!.body).toEqual({
    advisor: { acts_alone: null },
    _summary: "Advisor: Acts by itself back to the default (advisor.acts_alone)",
  });
});

// A CHOICE IS SAID BY THE NAME A PERSON KNOWS and written by the document's, with its default
// listed once and a value whose name does not say what it does saying so. The save is said by
// what it does, without the key. Mutation: draw the value, write the title, list Default beside
// the choice it is, or confirm the save by the revision's summary.
test("a choice is named by its title and writes its value", async () => {
  const calls = engine(DOC);
  const { store } = await show(
    row({
      key: "tracker.backend",
      group: "tracker",
      kind: "choice",
      value: "worklet",
      default: "worklet",
      choices: [
        { value: "worklet", title: "Worklet" },
        { value: "acme_tracker", title: "Acme Tracker" },
        { value: "none", title: "None" },
      ],
    }),
    "Work tracker",
    {
      area: "Acme Tracker",
      applied: "It counts from now on.",
      choiceHints: { none: "Your company keeps no tasks" },
    },
  );
  expect(
    within(screen.getByRole("row", { name: /Work tracker/ })).getByText("Worklet"),
  ).toBeTruthy();
  await press("Change Work tracker");
  const field = screen.getByRole("combobox", { name: "Work tracker" });
  await act(async () => {
    fireEvent.click(field);
  });
  expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
    "Worklet (default)",
    "Acme Tracker",
    "NoneYour company keeps no tasks",
  ]);
  await act(async () => {
    fireEvent.mouseDown(screen.getByRole("option", { name: "Acme Tracker" }));
  });
  await submit(field);
  expect(saved(calls)!.body).toEqual({
    tracker: { backend: "acme_tracker" },
    _summary: "Acme Tracker: Work tracker set to Acme Tracker (tracker.backend)",
  });
  expect(toastText()).toContain("Work tracker set to Acme Tracker");
  expect(toastText()).not.toContain("tracker.backend");
  await act(async () => {
    store.applyHealth(healthFrame({ applied_epoch: 5 }));
  });
  await act(afterMicrotasks);
  expect(toastText()).toContain("It counts from now on.");
  expect(toastText()).not.toContain(APPLIED_SENTENCE);
});

// MOVING THE CLOCK IS CONFIRMED: the engine's check warns of it in its own
// words, the save waits for a second press, and only then is it stored.
// Mutation: save on a warned check, and this fails.
test("a zone the engine warns about is saved only after Save anyway", async () => {
  const warning =
    "This moves the company's clock from UTC to Europe/Berlin. Every budget's day, week and month will start at midnight in Europe/Berlin.";
  const calls = engine(DOC, [
    {
      kind: "advisory",
      ref: "",
      path: "timezone",
      segments: ["timezone"],
      seat: "",
      unit: "",
      from: "",
      to: "",
      message: warning,
      introduced: true,
    },
  ]);
  await show(ZONE, "Time zone");
  await press("Change Time zone");
  // A SEARCHABLE SELECT IS OPENED BY ITS BUTTON; its search field is the combobox.
  fireEvent.click(screen.getByRole("button", { name: "Time zone" }));
  fireEvent.change(await screen.findByRole("combobox"), { target: { value: "Berlin" } });
  fireEvent.mouseDown(await screen.findByRole("option", { name: "Europe/Berlin" }));
  await submit(screen.getByRole("button", { name: "Save" }));
  expect(screen.getByText(warning)).toBeTruthy();
  expect(saved(calls)).toBeUndefined();
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Save anyway" }));
  });
  await act(afterMicrotasks);
  expect(saved(calls)!.body).toEqual({
    timezone: "Europe/Berlin",
    _summary: "Doclet: Time zone set to Europe/Berlin (timezone)",
  });
});

// WHAT IS ALREADY WRITTEN IS NOT SENT: Save is held on it, with the reason.
test("Save is held on the value the document already writes", async () => {
  const calls = engine(DOC);
  await show({ ...SKILLS, value: "SKL", set: true }, "Tool skills");
  await press("Change Tool skills");
  const save = screen.getByRole("button", { name: "Save" });
  expect(save.getAttribute("aria-disabled")).toBe("true");
  expect(save.getAttribute("aria-describedby")).toBeTruthy();
  const reason = document.getElementById(save.getAttribute("aria-describedby")!.split(" ").pop()!);
  expect(reason?.textContent).toBe("This is the tool skills already.");
  await submit(save);
  expect(calls).toEqual([]);
});

// A tap on a held pencil opens its reason, which is how touch is told.
test("a reader without the grant is told why on a tap of the held pencil", async () => {
  await show(SKILLS, "Tool skills", {}, READER_VIEWER);
  const pencil = screen.getByRole("button", { name: "Change Tool skills" });
  fireEvent.pointerDown(pencil, { pointerType: "touch" });
  fireEvent.pointerLeave(pencil, { pointerType: "touch" });
  expect(screen.getByRole("tooltip", { hidden: true }).textContent).toBe(
    `Change Tool skills. ${CONFIG_WRITE_REASONS.no_grant}`,
  );
});

// The held reason is the kit tooltip's, so keyboard focus shows it, not hover alone.
test("a reader without the grant sees the pencil held, and its reason on keyboard focus", async () => {
  await show(SKILLS, "Tool skills", {}, READER_VIEWER);
  const pencil = screen.getByRole("button", { name: "Change Tool skills" });
  expect(
    pencil.getAttribute("aria-disabled") ?? String((pencil as HTMLButtonElement).disabled),
  ).toBe("true");
  // Focus as Tab gives it: the key first, so the focus is the keyboard's.
  fireEvent.keyDown(document.body, { key: "Tab" });
  act(() => pencil.focus());
  expect(screen.getByRole("tooltip", { hidden: true }).textContent).toBe(
    `Change Tool skills. ${CONFIG_WRITE_REASONS.no_grant}`,
  );
});

// A RESET THE ENGINE WARNS OF opens the panel on the default, where the
// warning is read and Save anyway stores it. Mutation: store the reset on a
// warned check, or leave the warning unsaid, and this fails.
test("a reset the engine warns about opens the panel, and is stored only after Save anyway", async () => {
  const warning = "This moves the company's clock from Europe/Berlin to UTC.";
  const calls = engine({ name: "Acme", timezone: "Europe/Berlin" } as unknown as CompanyDocument, [
    {
      kind: "advisory",
      ref: "",
      path: "timezone",
      segments: ["timezone"],
      seat: "",
      unit: "",
      from: "",
      to: "",
      message: warning,
      introduced: true,
    },
  ]);
  await show({ ...ZONE, value: "Europe/Berlin", set: true }, "Time zone");
  const zone = screen.getByRole("row", { name: /Time zone/ });
  fireEvent.click(within(zone).getByRole("button", { name: "Reset to default" }));
  expect(zone.textContent).toContain("Reset to UTC?");
  await act(async () => {
    fireEvent.click(within(zone).getByRole("button", { name: "Reset" }));
  });
  await act(afterMicrotasks);
  expect(saved(calls)).toBeUndefined();
  expect(screen.getByText(warning)).toBeTruthy();
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Save anyway" }));
  });
  await act(afterMicrotasks);
  expect(saved(calls)!.body).toEqual({
    timezone: null,
    _summary: "Doclet: Time zone back to the default (timezone)",
  });
});
