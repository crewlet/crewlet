// EMAIL'S PAGE, LAID OUT on a wide screen, a tablet and a phone in light and dark: nothing runs
// out sideways, and the long key of a DNS entry is drawn whole. And in the lower windows that
// people have, a press that the engine refuses says so where it can be seen.
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import type { EmailStatusAnswer } from "~/contract/email.ts";
import { REDACTED } from "~/lib/format.ts";
import { modelEntry } from "~/routes/settings/models/fixtures.ts";
import { laidOut } from "~/test/laidOut.ts";
import { ellipsed, overflowing } from "~/test/layout.tsx";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { Integrations } from "../Directory.tsx";
import {
  companyWith,
  EMAIL_SETTINGS,
  ENTRIES,
  OFF,
  OPEN,
  refusal,
  SPENT,
  STOPPED,
  UNSET,
  WAITING,
} from "./fixtures.ts";

function open(
  status: EmailStatusAnswer,
  email: Record<string, unknown> | undefined = status === UNSET ? undefined : EMAIL_SETTINGS,
) {
  const company = companyWith(email);
  stubEngine((call) =>
    call.path === "/email/stop"
      ? engineAnswer(
          { error: "unavailable", detail: "The store that holds the stop can't be reached." },
          503,
        )
      : call.path.includes("dry_run")
        ? engineAnswer(
            refusal([
              ["providers", "llm", "big", "run_in"],
              "conflict",
              "providers.llm.big.run_in: conflicting settings: email can't be on while the commands of an agent run on the engine's own machine, and `big` says `direct`",
            ]),
            400,
          )
        : call.path === "/config"
          ? engineAnswer(company, 200, { ETag: '"r1"' })
          : engineAnswer({ tools: [], modules: [], external_url: null }, 200),
  );
  mountSettings(
    <Integrations kind="email" />,
    {
      integrations: { integrations: [], tools: [], traffic_known: true, traffic_since: null },
      email_status: status,
      config: company,
      fleet: { nodes: [] },
      llm_entries: {
        reading: "admin",
        node: "node-a",
        nodes: [{ id: "node-a", reported: true }],
        entries: [modelEntry({ key: "big" }), modelEntry({ key: "other" })],
        alarms: [],
        executor_harnesses: ["claude-code"],
      },
      llm_fleets: { fleets: [], assignments: [] },
    },
    {
      hash: "#/company/integrations/email",
      org: { timezone: "UTC", roles: [{ handle: "maya", name: "Maya", kind: "agent" }] },
    },
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const SIZES = [1440, 768, 390].flatMap((width) =>
  (["light", "dark"] as const).map((theme) => [width, theme] as const),
);

const STATES: [string, EmailStatusAnswer, string][] = [
  ["nothing set up", UNSET, "Set up email"],
  ["off", OFF, "Turn on email"],
  ["waiting", WAITING, "Stop email"],
  ["on", OPEN, "Stop email"],
  ["a budget used up", SPENT, "Stop email"],
  ["stopped", STOPPED, "Let email go on"],
];

describe.each(SIZES)("at %ipx in %s", (width, theme) => {
  test.each(STATES)("%s: nothing runs out sideways", async (_, status, act) => {
    await page.viewport(width, 1000);
    document.documentElement.setAttribute("data-theme", theme);
    open(status);
    await screen.findByRole("button", { name: act });
    if (status !== UNSET) await screen.findByRole("button", { name: "Edit addresses" });
    await document.fonts.ready;
    // THE PAGE'S OWN BOX, not the body: the field that a sheet measured its text in stays there.
    const drawn = document.querySelector(".crewlet-list-detail")!;
    expect(drawn.getBoundingClientRect().right).toBeLessThanOrEqual(width);
    expect(overflowing(drawn)).toEqual([]);
  });

  test.each([
    ["Set up email", UNSET],
    ["Edit addresses", OPEN],
    ["Edit checks", OPEN],
    ["Edit relay", OPEN],
    ["Edit budgets", OPEN],
    ["Stop email", OPEN],
    ["Let email go on", STOPPED],
  ])("behind “%s” nothing runs out sideways", async (name, status) => {
    await page.viewport(width, 1000);
    document.documentElement.setAttribute("data-theme", theme);
    open(status);
    fireEvent.click(await screen.findByRole("button", { name }));
    const asked = (await screen.findByRole("button", { name: "Cancel" })).closest(
      "[role='dialog'], [role='alertdialog']",
    )!;
    await waitFor(() => expect(asked.querySelector("label, p")).toBeTruthy());
    expect(overflowing(asked)).toEqual([]);
  });

  test("what keeps email off is listed with the way to it, and runs out nowhere", async () => {
    await page.viewport(width, 1000);
    document.documentElement.setAttribute("data-theme", theme);
    open(OFF);
    fireEvent.click(await screen.findByRole("button", { name: "Turn on email" }));
    const way = await screen.findByRole("link", { name: "Open the model big" });
    const listed = way.closest(".crewlet-callout")!;
    expect(listed.textContent).toContain(
      "the commands of an agent run on the engine's own machine",
    );
    expect(overflowing(listed)).toEqual([]);
  });

  test("the key of an entry is drawn whole, in as many lines as it takes", async () => {
    await page.viewport(width, 1000);
    document.documentElement.setAttribute("data-theme", theme);
    open(WAITING);
    const key = ENTRIES.find((e) => e.test === "dkim")!.value!;
    const copy = await screen.findByRole("button", { name: "Copy the value of TXT, for DKIM" });
    const drawn = copy.closest(".crewlet-copyable")!;
    expect(drawn.textContent).toContain(key);
    expect(ellipsed(drawn)).toBe(false);
  });
});

type Press = [
  name: string,
  status: EmailStatusAnswer,
  typed: [field: RegExp, value: string] | null,
  press: string,
];

/** Everything here that can be refused: its button, how email stands, what is typed, the press. */
const PRESSES: Press[] = [
  ["Set up email", UNSET, [/^Contact/, "https://example.com/post"], "Save"],
  ["Edit addresses", OPEN, [/^Contact/, "https://example.com/post"], "Save"],
  ["Edit checks", OPEN, [/^What must never leave/, "Prices of next year."], "Save"],
  ["Edit relay", OPEN, [/^Port/, "2525"], "Save"],
  ["Edit budgets", OPEN, [/^A day/, "50"], "Save"],
  ["Turn off email", OPEN, null, "Turn off email"],
  ["Stop email", OPEN, [/^Why/, "A trial."], "Stop email"],
  ["Let email go on", STOPPED, null, "Let email go on"],
];
const WHY = /run on the engine's own machine|holds the stop/;

/** Makes the press, and answers with its dialog's parts once the reason stands there. */
async function refuse([name, status, typed, press]: Press) {
  const relay = { host: "smtp.example.net", username: "example", password: REDACTED };
  open(status, { ...EMAIL_SETTINGS, enabled: true, relay });
  fireEvent.click(await screen.findByRole("button", { name }));
  const cancel = await screen.findByRole("button", { name: "Cancel" });
  const dialog = cancel.closest<HTMLElement>("[role='dialog'], [role='alertdialog']")!;
  const body = dialog.querySelector(".crewlet-modal__body")!;
  const foot = dialog.querySelector<HTMLElement>(".crewlet-modal__footer")!;
  if (typed) {
    const [field] = await within(dialog).findAllByLabelText(typed[0]);
    fireEvent.change(field!, { target: { value: typed[1] } });
  }
  fireEvent.click(within(foot).getByRole("button", { name: press }));
  const said = (await within(dialog).findByText(WHY)).closest(".crewlet-callout")!;
  // THE SHEET MAY STILL BE COMING IN, and nothing in it stands where it will.
  await laidOut();
  return { body, foot, said };
}

// A PRESS ANSWERED OUT OF SIGHT is one made again. Mutation: draw what a save came to at the end
// of the sheet's body, and the reasons are below the window.
describe.each([
  [1440, 780],
  [390, 740],
])("in a window of %i by %i", (width, height) => {
  test.each(PRESSES)("“%s”, refused, has the whole reason in view", async (...press) => {
    await page.viewport(width, height);
    const { body, foot, said } = await refuse(press);
    for (const at of [0, body.scrollHeight]) {
      body.scrollTop = at;
      const { top, bottom } = said.getBoundingClientRect();
      expect(top).toBeGreaterThanOrEqual(body.getBoundingClientRect().top);
      expect(bottom).toBeLessThanOrEqual(foot.getBoundingClientRect().top);
    }
  });
});

// THE LONGEST FORM IS MENDED WITH THE REASON STANDING OVER ITS END: whatever has the focus is
// seen from its first line on. Mutation: tell the body nothing of the reason's height (`keepClear`
// of `components/Modal.tsx`), and in each of these windows a field is typed into unseen.
test.each([
  [1440, 780],
  [1366, 625],
  [390, 740],
  [844, 390],
])("a refused “Set up email” hides no field that has the focus, in %i by %i", async (...size) => {
  await page.viewport(...size);
  const { body } = await refuse(PRESSES[0]!);
  body.querySelector("input")!.focus();
  let passed = 0;
  for (; body.contains(document.activeElement); passed++) {
    const field = document.activeElement!;
    const { left, top, width, height } = field.getBoundingClientRect();
    const seen = document.elementFromPoint(left + width / 2, top + Math.min(height / 2, 12));
    expect((field.closest(".crewlet-form-field") ?? field).contains(seen), field.id).toBe(true);
    await userEvent.tab();
  }
  expect(passed).toBeGreaterThanOrEqual(7);
});
