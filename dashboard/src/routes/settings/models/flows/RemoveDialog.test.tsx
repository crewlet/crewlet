/**
 * Removing a model draws every place that names it from the engine's own
 * refusal and asks one question: where all of it moves. One line says what
 * uses the model, by counts and names; "Choose per seat" opens a row per
 * place, each just its name and a picker; no handle, field or config key is
 * printed; each set of moves is checked by a dry run as it changes; and a
 * confirm is asked only where the removal leaves something with no model.
 * The removal states the entry's own tag and an audit summary, and an engine
 * that answered with an error is never said not to have answered.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ToastProvider } from "@crewlethq/ui";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { Router } from "~/app/router.tsx";
import { readEntity } from "~/protocol/configWrite.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import type { ModelReference } from "~/protocol/models.ts";
import {
  apiKeyEntry,
  modelsData,
  modelsDoc,
  runs,
  seat,
} from "~/routes/settings/models/fixtures.ts";

/** A consequence line by its whole words, its chips and text read as one. */
function line(words: string): HTMLElement {
  return screen.getByText((_, el) => el?.tagName === "P" && el.textContent === words);
}
import {
  defaultChoice,
  leftWithNoModel,
  placeNames,
  refId,
  RemoveDialog,
  summaryOf,
  targetsFor,
  usedByWords,
} from "./RemoveDialog.tsx";

const removeModel = vi.hoisted(() => vi.fn());
// WHAT NAMES THE MODEL IS READ (`GET .../references`), never asked as a refused dry run.
const modelReferences = vi.hoisted(() => vi.fn());
vi.mock("../api.ts", () => ({ removeModel, modelReferences }));
// THE DOCUMENT'S TAG IS NOT THE ENTRY'S: a removal sent the document's and was
// refused 412 for every model. The entry's is the one answered here.
vi.mock("~/protocol/configWrite.ts", async (actual) => ({
  ...(await actual<typeof import("~/protocol/configWrite.ts")>()),
  readEntity: vi.fn(() =>
    Promise.resolve({ kind: "entity", entity: {}, etag: '"llm-providers-sonnet"' }),
  ),
}));

const REFS: ModelReference[] = [
  {
    at: { seat: "backend-engineer", job: "executor" },
    segments: ["roles", 0, "llm"],
    chain: ["sonnet"],
  },
  {
    at: { seat: "qa", job: "review" },
    segments: ["roles", 1, "llm_review"],
    chain: ["default", "sonnet"],
  },
  { at: { assistant: "chat" }, segments: ["assistant", "model"], chain: ["sonnet"] },
];

/** A model whose sign-in the store holds nothing for. */
const NO_VALUES = { secrets: [], kept_secrets: [] };

const refusal = {
  outcome: { kind: "problems", problems: [], derived: null, code: "validation_error", hint: "" },
  references: REFS,
};
const valid = {
  outcome: { kind: "valid", baseRevisionId: "rev-1", warnings: [], derived: null },
  references: [],
  secrets: [],
};

beforeEach(() => {
  modelReferences.mockImplementation(() =>
    Promise.resolve({ references: REFS, values: NO_VALUES }),
  );
  removeModel.mockImplementation((_key, removal: { repoint: unknown[] }) =>
    Promise.resolve(removal.repoint.length === 0 ? refusal : valid),
  );
});

afterEach(() => {
  cleanup();
  removeModel.mockReset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.location.hash = "";
});

/**
 * The dialog on `sonnet`, Ask Crewlet's model, with `big` one a helper can run
 * on or not. Every place already runs on `big` somewhere: the Backend Engineer
 * reviews on it, QA decides its intake on it, and the Advisor explains with it,
 * so it is the one model a removal may move all of them to unasked.
 */
function open(bigRunsAHelper: boolean) {
  const data = modelsData({
    entries: [
      apiKeyEntry({ key: "sonnet" }),
      apiKeyEntry({
        key: "big",
        helper_problem: bigRunsAHelper ? null : "Its tool runs with tools Crewlet cannot turn off.",
        used_by: [
          ...runs("backend-engineer", "review"),
          ...runs("qa", "intake"),
          { advisor: "findings", position: 0 },
        ],
      }),
      apiKeyEntry({
        key: "default",
        harness: "codex",
        helper_problem: "Its tool runs with tools Crewlet cannot turn off.",
      }),
    ],
    doc: { ...modelsDoc({}), advisor: { model: "big" } } as ReturnType<typeof modelsDoc>,
    seats: [seat("backend-engineer", "Backend Engineer"), seat("qa", "QA")],
    assistant: { key: "sonnet" },
  });
  const onDone = vi.fn();
  view = render(
    <Router>
      <RemoveDialog
        model={data.models[0]!}
        data={data}
        onClose={() => {}}
        onDone={onDone}
        onRemoved={onRemoved}
      />
    </Router>,
  );
  return onDone;
}

let view: ReturnType<typeof render>;

/** Where the dialog sends the page once the model is gone: its opener decides. */
const onRemoved = vi.fn();

const settle = () => act(async () => {});

const button = () => screen.getByRole("button", { name: "Remove model" }) as HTMLButtonElement;

/** An option's key: what stands before the model's name. */
const keyOf = (text: string | null) => (text ?? "").split(" · ")[0];

/** Picks an option of a kit Select: the list opens on a click, and an option commits on its press. */
async function pick(picker: HTMLElement, option: RegExp | string) {
  fireEvent.click(picker);
  fireEvent.mouseDown(screen.getByRole("option", { name: option }));
  await settle();
}

const ADVISOR_REF: ModelReference = {
  at: { advisor: "findings" },
  segments: ["advisor", "model"],
  chain: ["sonnet"],
};

// THE DIALOG'S READS ARE ITS OWN, made as it opens: the entry and what names
// the model, each one the engine refused naming a wait made again once that
// ends ([readEntity], [modelReferences]). Mutation: read either once, as a
// press does, and the dialog says the removal can't be checked.
test("the dialog reads the entry and what names the model again after the waits the engine named", async () => {
  const config = await vi.importActual<typeof import("~/protocol/configWrite.ts")>(
    "~/protocol/configWrite.ts",
  );
  const api = await vi.importActual<typeof import("../api.ts")>("../api.ts");
  vi.mocked(readEntity).mockImplementationOnce(config.readEntity);
  modelReferences.mockImplementationOnce(api.modelReferences);
  const refused = new Set<string>();
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      const path = new URL(String(input), location.href).pathname;
      if (!refused.has(path)) {
        refused.add(path);
        return Promise.resolve(
          engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "2" }),
        );
      }
      if (path === "/config/llm-providers/sonnet") {
        return Promise.resolve(engineJson({}, 200, { ETag: '"llm-providers-sonnet"' }));
      }
      return Promise.resolve(engineJson({ references: REFS, dependants: NO_VALUES }, 200));
    }),
  );
  vi.useFakeTimers();
  open(true);
  for (const _read of ["the entry", "what names the model"]) {
    await settle();
    expect(screen.queryByText("Used by 2 seats and Ask Crewlet.")).toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(2_000));
  }
  await settle();
  expect(screen.getByText("Used by 2 seats and Ask Crewlet.")).toBeDefined();
  expect([...refused]).toEqual([
    "/config/llm-providers/sonnet",
    "/config/llm-providers/sonnet/references",
  ]);
});

test("one line says what uses the model, and no handle, field or config key is printed", async () => {
  open(true);
  expect(await screen.findByText("Used by 2 seats and Ask Crewlet.")).toBeDefined();
  await settle();
  const said = document.body.textContent ?? "";
  expect(said).not.toMatch(
    /backend-engineer|llm_review|roles\[|assistant\.model|providers\.llm|Ready to remove|Every change in the revision/,
  );
  // NO PER-PLACE ROWS until they are asked for, and no caption under any.
  expect(screen.queryByRole("list", { name: "Each place" })).toBeNull();
  expect(said).not.toContain("runs the model with no tools of its own");
  // The first ask carried no repoints: the engine's refusal drew the places.
  // M-021: THE LIST IS READ, never asked as a dry run with no moves, which the
  // engine refuses 422 and every browser logs as a failed request.
  expect(modelReferences).toHaveBeenCalledWith("sonnet", expect.anything());
  expect(removeModel.mock.calls.every((c) => c[1].repoint.length > 0)).toBe(true);
});

test("the one choice moves every place, and each set of moves is checked by a dry run", async () => {
  open(true);
  const choice = await screen.findByRole("combobox", { name: "Move them to" });
  await settle();
  // big fits every place (codex's default cannot run Ask Crewlet), so all of it moves there.
  expect(choice.textContent).toContain("big");
  const checked = removeModel.mock.calls.at(-1)!;
  expect(checked[1]).toEqual({
    repoint: REFS.map((r) => ({ at: r.at, to: "big" })),
    deleteSecrets: [],
  });
  expect(checked[2]).toMatchObject({ etag: '"llm-providers-sonnet"', dryRun: true });

  // ONLY WHAT FITS EVERY PLACE is offered, then Leave unset.
  fireEvent.click(choice);
  // EACH MODEL NAMED IN FULL, its key first: "big · claude-sonnet-5".
  expect(screen.getAllByRole("option").map((o) => keyOf(o.textContent))).toEqual([
    "big",
    "Leave unset",
  ]);
  fireEvent.mouseDown(screen.getByRole("option", { name: "Leave unset" }));
  await settle();
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({
    repoint: REFS.map((r) => ({ at: r.at, to: null })),
    deleteSecrets: [],
  });
});

test("Choose per seat opens a row per place, just its name and a picker, and a row overrides the one choice", async () => {
  open(true);
  const toggle = await screen.findByRole("button", { name: "Choose per seat" });
  await settle();
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(toggle);
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  const list = screen.getByRole("list", { name: "Each place" });
  // A SEAT WITH ONE JOB ON THE MODEL IS ITS NAME ALONE: no "Coding" under it.
  expect(
    within(list)
      .getAllByRole("listitem")
      .map((li) => li.querySelector(".models-repoint__name")?.textContent),
  ).toEqual(["Backend Engineer", "QA", "Ask Crewlet"]);
  expect(list.textContent).not.toMatch(/Coding|Reviewing|Chat|no tools of its own/);

  await pick(screen.getByRole("combobox", { name: "Where QA moves" }), /^default/);
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({
    repoint: [
      { at: REFS[0]!.at, to: "big" },
      { at: REFS[1]!.at, to: "default" },
      { at: REFS[2]!.at, to: "big" },
    ],
    deleteSecrets: [],
  });
  // A SPLIT READS AS ONE: the one choice no longer names a model.
  expect(screen.getByRole("combobox", { name: "Move them to" }).textContent).toContain(
    "Different for each",
  );
  // …and choosing it again moves every place once more.
  await pick(screen.getByRole("combobox", { name: "Move them to" }), /^big/);
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({
    repoint: REFS.map((r) => ({ at: r.at, to: "big" })),
    deleteSecrets: [],
  });
});

// M-021: A SEAT'S JOBS IN THE PAGE'S OWN CATEGORIES (Coding, Reviews,
// Routines).
test("a seat that runs on the model for more than one job is told apart by the page's categories", () => {
  const refs: ModelReference[] = [
    { at: { seat: "qa", job: "executor" }, segments: ["roles", 1, "llm"], chain: ["sonnet"] },
    { at: { seat: "qa", job: "review" }, segments: ["roles", 1, "llm_review"], chain: ["sonnet"] },
    { at: { seat: "pm", job: "review" }, segments: ["roles", 2, "llm_review"], chain: ["sonnet"] },
    { at: { seat: "ds", job: "intake" }, segments: ["roles", 3, "llm_intake"], chain: ["sonnet"] },
    { at: { seat: "ds", job: "executor" }, segments: ["roles", 3, "llm"], chain: ["sonnet"] },
    { at: { seat: "ops", job: "review" }, segments: ["roles", 4, "llm_review"], chain: ["sonnet"] },
    REFS[2]!,
    ADVISOR_REF,
  ];
  const names = placeNames(refs, [
    seat("qa", "QA"),
    seat("pm", "Product Manager"),
    seat("ds", "Design Systems"),
    seat("ops", "Ops"),
  ]);
  expect(refs.map((r) => names.get(refId(r)))).toEqual([
    "QA, coding",
    "QA, reviews",
    "Product Manager",
    "Design Systems, routines",
    "Design Systems, coding",
    "Ops",
    "Ask Crewlet",
    "The Advisor",
  ]);
});

test("when everything moves to another model, the button alone removes it, with the entry's tag and a summary", async () => {
  const onDone = open(true);
  await screen.findByRole("combobox", { name: "Move them to" });
  await settle();
  // NO TYPED NAME, NO BOX TO TICK: nothing is left with no model.
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(button().disabled).toBe(false);
  removeModel.mockResolvedValueOnce({
    outcome: { kind: "saved", revisionId: "rev-2", epoch: 3, warnings: [], derived: null },
    references: [],
    secrets: [],
  });
  await act(async () => {
    fireEvent.click(button());
  });
  const sent = removeModel.mock.calls.at(-1)!;
  expect(sent[1]).toEqual({
    repoint: REFS.map((r) => ({ at: r.at, to: "big" })),
    deleteSecrets: [],
  });
  expect(sent[2]).toEqual({
    etag: '"llm-providers-sonnet"',
    dryRun: false,
    summary: "Remove the model sonnet and move 3 uses to big",
  });
  expect(onDone).toHaveBeenCalled();
  expect(onRemoved).toHaveBeenCalledTimes(1);
});

test("leaving something with no model asks for one confirm, which names what is lost", async () => {
  open(true);
  await pick(await screen.findByRole("combobox", { name: "Move them to" }), "Leave unset");
  // SEATS LEFT UNSET FALL BACK on the company's other models; Ask Crewlet is off.
  const confirm = screen.getByRole("checkbox", { name: "Turn Ask Crewlet off" });
  expect(button().disabled).toBe(true);
  fireEvent.click(confirm);
  expect(button().disabled).toBe(false);
  // A DIFFERENT LOSS ASKS AGAIN: moving Ask Crewlet back clears the confirm.
  await pick(screen.getByRole("combobox", { name: "Move them to" }), /^big/);
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(button().disabled).toBe(false);
});

// NO MODEL FITS EVERY PLACE: each place opens on a model it already runs on,
// and a place with none waits for the person's choice, which holds Remove.
test("where no model fits every place, each place opens on a model it already runs on, or waits", async () => {
  open(false);
  const list = await screen.findByRole("list", { name: "Each place" });
  await settle();
  // ASK CREWLET HAS NO MODEL IT CAN RUN ON ALREADY: it waits, and nothing is checked yet.
  expect(
    within(list).getByRole("combobox", { name: "Where Ask Crewlet moves" }).textContent,
  ).toContain("Choose a model");
  expect(removeModel).not.toHaveBeenCalled();
  expect(button().disabled).toBe(true);
  await pick(
    within(list).getByRole("combobox", { name: "Where Ask Crewlet moves" }),
    "Leave unset",
  );
  // Coding to the model the seat already reviews on, the backup to the model
  // ahead of it, and Ask Crewlet, by the person's choice, to none.
  expect(removeModel.mock.calls.at(-1)![1].repoint).toEqual([
    { at: REFS[0]!.at, to: "big" },
    { at: REFS[1]!.at, to: "default" },
    { at: { assistant: "chat" }, to: null },
  ]);
  expect(screen.getByRole("checkbox", { name: "Turn Ask Crewlet off" })).toBeDefined();
  expect(button().disabled).toBe(true);
});

// M-013: NO SILENT MOVE TO A MODEL NOBODY CHOSE. With nothing these places
// already run on, the dialog asks; the healthiest model is no reason alone.
test("with no model the places already use, the removal asks for one and holds the button", async () => {
  modelReferences.mockImplementation(() => Promise.resolve({ references: [REFS[0]!] }));
  const data = modelsData({
    entries: [
      apiKeyEntry({ key: "sonnet" }),
      apiKeyEntry({ key: "healthy" }),
      apiKeyEntry({ key: "other" }),
    ],
    doc: modelsDoc({}),
    seats: [seat("backend-engineer", "Backend Engineer")],
  });
  view = render(
    <Router>
      <RemoveDialog
        model={data.models[0]!}
        data={data}
        onClose={() => {}}
        onDone={() => {}}
        onRemoved={onRemoved}
      />
    </Router>,
  );
  const choice = await screen.findByRole("combobox", { name: "Move it to" });
  await settle();
  expect(choice.textContent).toContain("Choose a model");
  expect(removeModel).not.toHaveBeenCalled();
  expect(button().disabled).toBe(true);
  await pick(choice, /^healthy/);
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({
    repoint: [{ at: REFS[0]!.at, to: "healthy" }],
    deleteSecrets: [],
  });
  expect(button().disabled).toBe(false);
});

test("a model nothing uses says so in one line, and the button removes it", async () => {
  modelReferences.mockImplementation(() => Promise.resolve({ references: [], values: NO_VALUES }));
  removeModel.mockImplementation(() => Promise.resolve(valid));
  open(true);
  expect(await screen.findByText("Nothing uses this model.")).toBeDefined();
  await settle();
  expect(screen.queryByRole("combobox")).toBeNull();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(button().disabled).toBe(false);
});

test("a set of moves the engine refuses is said inline in its words, and nothing can be removed", async () => {
  removeModel.mockImplementation((_key, removal: { repoint: { to: string | null }[] }) =>
    Promise.resolve(
      removal.repoint.length === 0
        ? refusal
        : removal.repoint.some((r) => r.to === null)
          ? {
              outcome: {
                kind: "problems",
                problems: [{ path: "", message: "QA still needs a model to review with." }],
                derived: null,
                code: "validation_error",
                hint: "",
              },
              references: [],
            }
          : valid,
    ),
  );
  open(true);
  await pick(await screen.findByRole("combobox", { name: "Move them to" }), "Leave unset");
  const title = screen.getByText("This cannot be removed as it stands");
  expect(title.closest(".crewlet-callout")?.textContent).toContain(
    "QA still needs a model to review with.",
  );
  fireEvent.click(screen.getByRole("checkbox", { name: "Turn Ask Crewlet off" }));
  expect(button().disabled).toBe(true);
});

test("a removal that has started finishes after the dialog closed, and moves nothing on screen", async () => {
  const onDone = open(true);
  await screen.findByRole("combobox", { name: "Move them to" });
  await settle();
  let answer!: (value: unknown) => void;
  let sent: unknown = "unset";
  removeModel.mockImplementationOnce((_k, _r, _o, signal?: AbortSignal) => {
    sent = signal;
    return new Promise((resolve) => (answer = resolve));
  });
  fireEvent.click(button());
  window.location.hash = "#/somewhere-else";
  view.unmount();
  // NO SIGNAL: closing the dialog cannot stop a removal part way.
  expect(sent).toBeUndefined();
  await act(async () =>
    answer({
      outcome: { kind: "saved", revisionId: "rev-2", epoch: 3, warnings: [], derived: null },
      references: [],
      secrets: [],
    }),
  );
  expect(onDone).not.toHaveBeenCalled();
  expect(onRemoved).not.toHaveBeenCalled();
  expect(window.location.hash).toBe("#/somewhere-else");
});

test("every request of a removal carries the entry's own tag, never the document's", async () => {
  open(true);
  await screen.findByRole("combobox", { name: "Move them to" });
  await settle();
  expect(removeModel.mock.calls.length).toBeGreaterThan(0);
  for (const call of removeModel.mock.calls) expect(call[2].etag).toBe('"llm-providers-sonnet"');
});

/**
 * "DID NOT ANSWER" ONLY WHERE THE ENGINE'S ANSWER NEVER ARRIVED: the owner's
 * removal said it while the engine's log showed the engine answering. A
 * gateway's page is not the engine's answer either; a 5xx the engine wrote is.
 */
const UNSETTLED = [
  [0, false, "the engine did not answer within 30 seconds", "The engine did not answer."],
  [504, false, "a 504 came back without the engine's JSON", "The engine did not answer."],
  [500, true, "store: disk full", "The engine failed: store: disk full."],
  // A PROXY'S 403 OR 413, as the classifier reads one without the engine's mark.
  [403, false, "blocked by policy", "The engine did not answer."],
  [413, false, "blocked by policy", "The engine did not answer."],
] as const;

test.each(UNSETTLED)(
  "a check answered with status %i (by the engine: %s) says what happened, and that nothing was removed",
  async (status, answered, detail, said) => {
    modelReferences.mockResolvedValue({
      refused: { kind: "unsettled", answered, status, detail },
    });
    const words = new RegExp(`^${said.replace(/[.()]/g, "\\$&")} Nothing was removed\\.$`);
    open(true);
    const title = await screen.findByText("The removal could not be prepared");
    expect(
      title.closest(".crewlet-callout")?.textContent?.replace(title.textContent ?? "", ""),
    ).toMatch(words);
  },
);

test.each(UNSETTLED)(
  "a removal answered with status %i (by the engine: %s) says what happened, and that it may have landed",
  async (status, answered, detail, said) => {
    open(true);
    await screen.findByRole("combobox", { name: "Move them to" });
    await settle();
    removeModel.mockResolvedValueOnce({
      outcome: { kind: "unsettled", answered, status, detail },
      references: [],
    });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Remove model" }));
    });
    // NOT TITLED "Not removed": it may have been.
    expect(screen.queryByText("Not removed")).toBeNull();
    const title = await screen.findByText("Not known whether it was removed");
    expect(
      title.closest(".crewlet-callout")?.textContent?.replace(title.textContent ?? "", ""),
    ).toBe(
      `${said} sonnet may or may not have been removed. Close this and look at the list before trying again.`,
    );
  },
);

// A DEFAULT IS A RECOMMENDATION: it never sends a seat's job to a model that
// cannot answer while one that can is eligible, and it keeps the job on the
// removed model's harness where it can.
test("a place's default is a model it already runs on, the one likeliest to answer, or none", () => {
  const data = modelsData({
    entries: [
      apiKeyEntry({ key: "sonnet" }),
      apiKeyEntry({ key: "a-refused", health: "rejected" }),
      apiKeyEntry({ key: "b-sitting", health: "sitting_out" }),
      apiKeyEntry({ key: "c-codex", harness: "codex" }),
      apiKeyEntry({ key: "d-ready" }),
    ],
    doc: modelsDoc({}),
    seats: [seat("qa", "QA")],
  });
  const ref: ModelReference = {
    at: { seat: "qa", job: "review" },
    segments: ["roles", 0, "llm_review"],
    chain: ["sonnet"],
  };
  // NOTHING IT RUNS ON ALREADY: no default, the person chooses.
  expect(defaultChoice(ref, "sonnet", data.models)).toBeUndefined();
  // Among models it already runs on, the one likeliest to answer.
  const used = () => new Set(["a-refused", "d-ready"]);
  expect(defaultChoice(ref, "sonnet", data.models, used)).toEqual({ to: "d-ready" });
  // Its own backup still wins, whatever the list order.
  expect(defaultChoice({ ...ref, chain: ["sonnet", "c-codex"] }, "sonnet", data.models)).toEqual({
    to: "c-codex",
  });
});

// THE ADVISOR'S MODEL IS MOVED LIKE ASK CREWLET'S: named in the one line, a
// row of its own, and running with no model the one confirm names.
test("the Advisor's model moves with the rest, or runs with no model once confirmed", async () => {
  modelReferences.mockImplementation(() => Promise.resolve({ references: [...REFS, ADVISOR_REF] }));
  open(true);
  expect(await screen.findByText("Used by 2 seats, Ask Crewlet, and the Advisor.")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Choose per seat" }));
  const picker = screen.getByRole("combobox", { name: "Where The Advisor moves" });
  fireEvent.click(picker);
  // EACH MODEL NAMED IN FULL, its key first: "big · claude-sonnet-5".
  expect(screen.getAllByRole("option").map((o) => keyOf(o.textContent))).toEqual([
    "big",
    "Leave unset",
  ]);
  fireEvent.mouseDown(screen.getByRole("option", { name: "Leave unset" }));
  await settle();
  expect(screen.getByRole("checkbox", { name: "Run the Advisor with no model" })).toBeDefined();
  await pick(screen.getByRole("combobox", { name: "Move them to" }), "Leave unset");
  expect(
    screen.getByRole("checkbox", {
      name: "Turn Ask Crewlet off and run the Advisor with no model",
    }),
  ).toBeDefined();
});

test("seats stop only where no model is left to fall back on", () => {
  const two = (models: string[]) =>
    modelsData({
      entries: models.map((key) => apiKeyEntry({ key })),
      doc: modelsDoc({}),
      seats: [seat("backend-engineer", "Backend Engineer"), seat("qa", "QA")],
    }).models;
  const none = Object.fromEntries(REFS.map((r) => [refId(r), { to: null }]));
  // ANOTHER MODEL IS LEFT: the seats run on the company's fallback, Ask Crewlet is off.
  expect(leftWithNoModel(REFS, none, "sonnet", two(["sonnet", "big"]))).toBe(
    "Turn Ask Crewlet off",
  );
  // THE LAST MODEL: the seats have nothing to run on.
  expect(leftWithNoModel(REFS, none, "sonnet", two(["sonnet"]))).toBe(
    "Turn Ask Crewlet off and leave 2 seats with no model until one is added",
  );
  expect(leftWithNoModel(REFS.slice(0, 2), none, "sonnet", two(["sonnet", "big"]))).toBeNull();
});

test("the audit summary says each move once, and Ask Crewlet turned off", () => {
  expect(
    summaryOf("sonnet", {
      repoint: [
        { at: REFS[0]!.at, to: "big" },
        { at: REFS[1]!.at, to: null },
        { at: REFS[2]!.at, to: null },
      ],
      deleteSecrets: [],
    }),
  ).toBe("Remove the model sonnet, move 1 use to big, leave 1 unset, and turn Ask Crewlet off");
});

// A CHECK OF EMAIL AND A FLEET ARE PLACES OF THEIR OWN: each was a seat with no
// name, both under one id, so one choice answered for two and a check was offered
// a model no check can run on.
test("a check of email and a fleet are named as themselves, and no choice answers for two", () => {
  const { models } = modelsData({
    entries: [
      apiKeyEntry({ key: "sonnet" }),
      apiKeyEntry({ key: "big" }),
      apiKeyEntry({
        key: "codex",
        helper_problem: "Its tool runs with tools Crewlet cannot turn off.",
      }),
    ],
  });
  const refs: ModelReference[] = [
    REFS[0]!,
    { at: { email: "check" }, segments: ["email", "checks", "model"], chain: ["sonnet"] },
    {
      at: { email: "second_check" },
      segments: ["email", "checks", "second_model"],
      chain: ["sonnet"],
    },
    {
      at: { fleet: "crew" },
      segments: ["providers", "llm_fleets", "crew", "members"],
      chain: ["sonnet", "big"],
    },
    {
      at: { fleet: "alone" },
      segments: ["providers", "llm_fleets", "alone", "members"],
      chain: ["sonnet"],
    },
  ];
  const fleets = [
    { key: "crew", name: "Crew" },
    { key: "alone", name: "Alone" },
  ];
  expect(usedByWords(refs, fleets)).toBe(
    "Used by 1 seat, the check of every email, the second check of an email, the fleet Crew, and the fleet Alone.",
  );
  const names = placeNames(refs, [seat("backend-engineer", "Backend Engineer")], fleets);
  expect(refs.map((r) => names.get(refId(r)))).toEqual([
    "Backend Engineer",
    "The check of every email",
    "The second check of an email",
    "The fleet Crew",
    "The fleet Alone",
  ]);
  expect(targetsFor(refs[1]!, "sonnet", models).map((m) => m.key)).toEqual(["big"]);
  expect(targetsFor(refs[2]!, "sonnet", models).map((m) => m.key)).toEqual(["big"]);

  const none = Object.fromEntries(refs.map((r) => [refId(r), { to: null }]));
  expect(leftWithNoModel(refs, none, "sonnet", models, fleets)).toBe(
    "Leave the check of every email with no model, leave the second check of an email with no model, and leave the fleet Alone with no model until one is added",
  );
  expect(
    summaryOf("sonnet", {
      repoint: refs.map((r) => ({ at: r.at, to: null })),
      deleteSecrets: [],
    }),
  ).toBe(
    "Remove the model sonnet, leave 1 unset, leave the check of every email with no model, and leave the second check of an email with no model",
  );
});

/** The dialog on `sonnet` with nothing naming it, its stored values as the engine lists them. */
function openHolding(values: {
  secrets: string[];
  kept_secrets: { name: string; read_by: string[] }[];
}) {
  modelReferences.mockImplementation(() => Promise.resolve({ references: [], values }));
  const data = modelsData({
    entries: [apiKeyEntry({ key: "sonnet" }), apiKeyEntry({ key: "big" })],
  });
  const onDone = vi.fn();
  view = render(
    <ToastProvider>
      <Router>
        <RemoveDialog
          model={data.models[0]!}
          data={data}
          onClose={() => {}}
          onDone={onDone}
          onRemoved={onRemoved}
        />
      </Router>
    </ToastProvider>,
  );
  return onDone;
}

const SONNET_VALUES = {
  secrets: ["ANTHROPIC_API_KEY_SONNET"],
  kept_secrets: [{ name: "ANTHROPIC_API_KEY", read_by: ["providers.llm.big.auth.api_key"] }],
};

/**
 * ITS OWN SECRETS GO WITH IT BY DEFAULT, said in one line naming them; one
 * something else uses stays, and says so. Unticked, none is asked to go.
 */
test("a model's own secrets are deleted with it by default, and a shared one stays", async () => {
  removeModel.mockImplementation(() => Promise.resolve(valid));
  openHolding(SONNET_VALUES);
  const own = await screen.findByRole("checkbox", {
    name: "Delete its secret ANTHROPIC_API_KEY_SONNET",
  });
  await settle();
  expect((own as HTMLInputElement).checked).toBe(true);
  // THE NAME IS A CHIP inside the line that says it stays.
  const kept = line("ANTHROPIC_API_KEY stays: something else still uses it.");
  expect(kept.querySelector("code")?.textContent).toBe("ANTHROPIC_API_KEY");
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({
    repoint: [],
    deleteSecrets: ["ANTHROPIC_API_KEY_SONNET"],
  });

  fireEvent.click(own);
  await settle();
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({ repoint: [], deleteSecrets: [] });
  fireEvent.click(own);
  await settle();
  removeModel.mockResolvedValueOnce({
    outcome: { kind: "saved", revisionId: "rev-2", epoch: 3, warnings: [], derived: null },
    references: [],
    secrets: [{ name: "ANTHROPIC_API_KEY_SONNET", outcome: "deleted" }],
  });
  await act(async () => {
    fireEvent.click(button());
  });
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({
    repoint: [],
    deleteSecrets: ["ANTHROPIC_API_KEY_SONNET"],
  });
  expect(await screen.findByText("Deleted ANTHROPIC_API_KEY_SONNET.")).toBeDefined();
});

/**
 * A CALLER WHO MAY NOT DELETE SECRETS is told they stay and where they are
 * deleted, and the model is removed without them: the engine refused the
 * values alone, so the same removal keeping them is allowed.
 */
test("a caller who may not delete secrets is told they stay and where, and removes the model alone", async () => {
  const guarded = {
    outcome: { kind: "guarded", code: "unauthorized" },
    references: [],
    secrets: [],
  };
  removeModel.mockImplementation((_k, removal: { deleteSecrets: string[] }) =>
    Promise.resolve(removal.deleteSecrets.length > 0 ? guarded : valid),
  );
  openHolding({ secrets: ["ANTHROPIC_API_KEY_SONNET"], kept_secrets: [] });
  await waitFor(() =>
    line(
      "Its secret ANTHROPIC_API_KEY_SONNET stays: you can't delete secrets. An admin can delete it in Settings › Secrets.",
    ),
  );
  await settle();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(button().disabled).toBe(false);
  removeModel.mockResolvedValueOnce({
    outcome: { kind: "saved", revisionId: "rev-2", epoch: 3, warnings: [], derived: null },
    references: [],
    secrets: [],
  });
  await act(async () => {
    fireEvent.click(button());
  });
  expect(removeModel.mock.calls.at(-1)![1]).toEqual({ repoint: [], deleteSecrets: [] });
});

/** A VALUE THE ENGINE COULD NOT DELETE is said once the model is gone, with where to delete it. */
test("a secret that may not have been deleted is said after the removal", async () => {
  removeModel.mockImplementation(() => Promise.resolve(valid));
  const onDone = openHolding({ secrets: ["ANTHROPIC_API_KEY_SONNET"], kept_secrets: [] });
  await screen.findByRole("checkbox");
  await settle();
  removeModel.mockResolvedValueOnce({
    outcome: { kind: "saved", revisionId: "rev-2", epoch: 3, warnings: [], derived: null },
    references: [],
    secrets: [{ name: "ANTHROPIC_API_KEY_SONNET", outcome: "failed" }],
  });
  await act(async () => {
    fireEvent.click(button());
  });
  await waitFor(() => expect(onDone).toHaveBeenCalled());
  expect(
    await screen.findByText(
      "ANTHROPIC_API_KEY_SONNET may not have been deleted: delete it in Settings › Secrets.",
    ),
  ).toBeDefined();
});
