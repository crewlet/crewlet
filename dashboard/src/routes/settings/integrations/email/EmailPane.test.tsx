/**
 * Email's page as an administrator meets it: one sentence and one button for each state, a
 * refusal at its field, the stop where the settings can't be changed, and a DNS entry copied
 * whole.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import type { EmailBudget, EmailStatusAnswer } from "~/contract/email.ts";
import { REDACTED } from "~/lib/format.ts";
import { QueryError } from "~/protocol/index.ts";
import { DEFAULT_FLEET_EMPTY, modelEntry } from "~/routes/settings/models/fixtures.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import {
  engineAnswer,
  mountSettings,
  READER_VIEWER,
  savedAnswer,
  stubEngine,
  validAnswer,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import { Integrations } from "../Directory.tsx";
import {
  budget,
  companyWith,
  DOMAIN,
  EMAIL_SETTINGS,
  ENTRIES,
  OFF,
  OPEN,
  refusal,
  SERVER,
  SPENT,
  STOP,
  STOPPED,
  UNSET,
  WAITING,
  server,
  tests,
  worker,
} from "./fixtures.ts";

/** A company whose settings a system renders: its administrator may read them and no more. */
const ENFORCED = {
  ...ADMIN_VIEWER,
  config_managed_by: ["crewlet-operator"],
  config_writer: false,
};

const ORG = {
  timezone: "UTC",
  roles: [{ handle: "maya", name: "Maya", kind: "agent" }],
};

const MODELS = {
  reading: "admin",
  node: "node-a",
  nodes: [{ id: "node-a", reported: true }],
  entries: [
    modelEntry({ key: "big" }),
    modelEntry({ key: "other" }),
    modelEntry({ key: "coder", helper_problem: "It can only write code." }),
  ],
  alarms: [],
  executor_harnesses: ["claude-code"],
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** The REST surface: the document with `email`, and what `more` answers before it. */
function engine(
  email: Record<string, unknown> | undefined,
  more: (call: EngineCall) => Response | undefined = () => undefined,
): EngineCall[] {
  return stubEngine(
    (call) =>
      more(call) ??
      (call.path.startsWith("/config") && call.method === "GET"
        ? engineAnswer(companyWith(email), 200, { ETag: '"r1"' })
        : call.path.startsWith("/config") && call.path.includes("dry_run")
          ? validAnswer()
          : call.path.startsWith("/config")
            ? savedAnswer()
            : engineAnswer({}, 200)),
  );
}

async function open(
  status: EmailStatusAnswer | (() => unknown),
  email: Record<string, unknown> | undefined = EMAIL_SETTINGS,
  viewer: Record<string, unknown> = ADMIN_VIEWER,
  more: Record<string, unknown> = {},
) {
  const mounted = mountSettings(
    <Integrations kind="email" />,
    {
      integrations: { integrations: [], traffic_known: true },
      email_status: status,
      config: companyWith(email),
      fleet: { nodes: [] },
      llm_entries: MODELS,
      llm_fleets: { fleets: [DEFAULT_FLEET_EMPTY], assignments: [] },
      ...more,
    },
    { hash: "#/company/integrations/email", viewer, org: ORG },
  );
  await screen.findByRole("heading", { name: "Email" });
  return mounted;
}

const button = (name: string | RegExp) => screen.findByRole("button", { name });
const failing = () => Promise.reject(new QueryError("query_failed"));

/** The block on top, by its sentence: what it says besides, line by line, and its one button. */
async function top(sentence: string) {
  const block = (await screen.findByText(sentence)).closest<HTMLElement>("[aria-live]")!;
  return {
    lines: [...block.querySelectorAll("p")].map((p) => p.textContent),
    act: within(block).queryByRole("button")?.textContent,
  };
}

/** What a stop costs. NOTHING ENDS ONE BY ITSELF, so it says that others don't wait for ever. */
const KEEPS =
  "What your agents wrote is kept. Emails to them wait at the other mail servers, which give up after some days.";

describe("each state has one sentence and one button", () => {
  beforeEach(() => void engine(EMAIL_SETTINGS));

  test.each<[string, EmailStatusAnswer, Record<string, unknown> | undefined, string, string]>([
    [
      "nothing set up",
      UNSET,
      undefined,
      "Give every agent an email address of its own",
      "Set up email",
    ],
    ["half set up", OFF, { domain: DOMAIN }, "Email isn’t set up completely", "Finish the setup"],
    ["set up and off", OFF, EMAIL_SETTINGS, "Email is set up, and off", "Turn on email"],
    [
      "something missing",
      WAITING,
      EMAIL_SETTINGS,
      "Email is on, and waits for 2 things",
      "Stop email",
    ],
    ["open", OPEN, EMAIL_SETTINGS, "Email is on", "Stop email"],
    [
      "stopped",
      STOPPED,
      EMAIL_SETTINGS,
      "Email is stopped: nothing comes in and nothing leaves",
      "Let email go on",
    ],
  ])("%s", async (_, status, email, sentence, act) => {
    await open(status, email);
    expect((await top(sentence)).act).toBe(act);
  });

  // WHAT THE CHECKS DO, said where somebody decides about email: ONE model reads every email.
  test("nothing set up says who reads the emails, and what email takes", async () => {
    await open(UNSET, undefined);
    const { lines } = await top("Give every agent an email address of its own");
    expect(lines).toEqual([
      "Agents answer whoever writes to them, and in the company’s own work they also write first. One model reads every email that an agent is to read or has written, before it goes any further, and a second one has to agree before one that comes in is refused.",
      expect.stringMatching(
        /^It takes a domain for the agents, a server with a public address and two models\./,
      ),
    ]);
  });

  test("stopped says who stopped it and why, and what waiting costs", async () => {
    await open(STOPPED);
    const { lines } = await top("Email is stopped: nothing comes in and nothing leaves");
    expect(lines).toEqual([expect.stringMatching(/^Ana Ito stopped it/), KEEPS]);
    expect(lines[0]).toContain(STOP.reason);
    cleanup();
    // WHO TURNS IT ON AGAIN has two things to do, and is told of both.
    await open({ ...STOPPED, enabled: false });
    const off = await top("Email is stopped: nothing comes in and nothing leaves");
    expect(off.lines.slice(1)).toEqual([KEEPS, "Email is off in the settings as well."]);
  });

  // A PRESS THAT IS ALWAYS REFUSED is not offered, and the engine's reason stands in its place.
  const CANT = {
    why: "no_company",
    said: "This node runs no company yet.",
    do: "Give it a company's settings.",
  };
  test("one that can't be turned on says why, and offers no press for it", async () => {
    await open({ ...OFF, off: [CANT] });
    const { lines, act } = await top("Email is set up, and off");
    expect(lines[0]).toBe("This node runs no company yet. Give it a company's settings.");
    expect(act).toBeUndefined();
    expect(screen.getByText("What is missing")).toBeTruthy();
    expect(screen.queryByText(/^Nothing of this keeps you/)).toBeNull();
    cleanup();
    await open({ ...UNSET, off: [CANT] }, {});
    const unset = await top("Give every agent an email address of its own");
    expect(unset.lines[0]).toContain("runs no company yet");
    expect(unset.act).toBe("Set up email");
  });
});

describe("while it waits, the top says whether email is taken and whether it leaves", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-28T12:12:00Z") });
    engine(EMAIL_SETTINGS);
  });
  afterEach(() => vi.useRealTimers());
  const SHUT = { state: "shut", takes: false, works: false, sends: false } as const;
  const no = { answer: "no", said: "It isn't so." } as const;
  const NOBODY = "Email is on, and no server takes any yet";
  const ONE = "Email is on, and waits for 1 thing";
  const BY_ITSELF =
    "No server takes email now, and what your agents write waits. " +
    "Each opens its door by itself when its tests say yes.";
  const GOES_ON = BY_ITSELF.replace("waits", "leaves all the same");
  const NO_SAY =
    "The DNS only has to lead to the server for that. The other entries, the reverse name and the way out keep no door shut, but nothing your agents write leaves without them.";
  const NONE_TAKEN =
    "The door is open, but no email is taken until this is in order. It goes on by itself then.";
  const HELD = "What your agents write waits, and leaves by itself once this is in order.";
  // THAT ONE CAME IN IS SAID WITH ITS TIME: the way in may be gone since, as an MX entry can.
  const ALL_THE_SAME = [
    "Email is taken all the same.",
    "The last one from outside came 3 hours ago.",
  ];
  const NOBODY_CAN_SAY =
    "Email is taken, but nobody can say yet whether others get in from outside. What to do stands below.";

  test.each<[string, Partial<EmailStatusAnswer>, string, string[]]>([
    [
      "every server still asks its tests",
      { leaves: false, nodes: [server("node-a", { ...SHUT, tests: [] })] },
      NOBODY,
      ["Each mail server tests itself now, which takes a minute or two."],
    ],
    [
      "a test shuts the door",
      { leaves: false, nodes: [server("node-a", { ...SHUT, tests: tests({ port: no }) })] },
      ONE,
      [BY_ITSELF, NO_SAY],
    ],
    [
      "a test shuts the door that is about new emails alone",
      {
        nodes: [server("node-a", { state: "shut", takes: false, tests: tests({ port: no }) })],
      },
      ONE,
      [GOES_ON, NO_SAY],
    ],
    [
      "the second model is away, which only what comes in needs",
      { nodes: [server("node-a", { takes: false, tests: tests({ check_second_model: no }) })] },
      ONE,
      [NONE_TAKEN],
    ],
    [
      "the first model is away, which reads what leaves as well",
      {
        leaves: false,
        nodes: [server("node-a", { takes: false, tests: tests({ check_model: no }) })],
      },
      ONE,
      [NONE_TAKEN, HELD],
    ],
    [
      "the way out is shut",
      { leaves: false, nodes: [server("node-a", { sends: false, tests: tests({ out_25: no }) })] },
      ONE,
      [...ALL_THE_SAME, HELD],
    ],
    [
      "no DNS server answers, without which nothing goes either way",
      {
        leaves: false,
        nodes: [
          server("node-a", {
            takes: false,
            sends: false,
            tests: tests({ dns_answers: { answer: "cant_tell" } }),
          }),
        ],
      },
      ONE,
      [NONE_TAKEN, HELD],
    ],
    [
      "nobody can say yet whether the way out is open",
      { leaves: false, nodes: [server("node-a", { sends: false, tests: tests().slice(0, 6) })] },
      "Email is on, and nothing leaves yet",
      [...ALL_THE_SAME, "What your agents write waits until the last tests have answered."],
    ],
    [
      "a test of the way out can't tell again, which holds nothing back",
      { nodes: [server("node-a", { tests: tests({ out_25: { answer: "cant_tell" } }) })] },
      ONE,
      ALL_THE_SAME,
    ],
    [
      "nobody was seen to get in",
      { way_in: WAITING.way_in, nodes: [server("node-a", { tests: tests({ memory: no }) })] },
      ONE,
      [NOBODY_CAN_SAY],
    ],
    [
      "the company is on hold",
      { on: false, leaves: false, off: [{ why: "held", said: "The company is on hold." }] },
      ONE,
      ["Nothing comes in and nothing leaves until then."],
    ],
    [
      "the server that answers hasn't heard yet that the stop is lifted",
      { on: false, leaves: false, off: [{ why: "stopped", said: "Ana Ito stopped email." }] },
      NOBODY,
      ["Nothing comes in and nothing leaves until then."],
    ],
  ])("%s", async (_, more, sentence, lines) => {
    await open({ ...OPEN, ...more });
    expect(await top(sentence)).toEqual({ lines, act: "Stop email" });
  });

  test("the other tests follow once the mail server's name leads to a server", async () => {
    const FOLLOW = /^The other tests follow once the mail server’s name leads to a server of yours/;
    const past = { ...SHUT, tests: [{ name: "address", ...no }] };
    await open({ ...OPEN, nodes: [server("node-a", past)] });
    expect(await screen.findByText(FOLLOW)).toBeTruthy();
    cleanup();
    await open({ ...OPEN, nodes: [server("node-a"), server("node-b", past)] });
    expect(await screen.findByText("Email is on")).toBeTruthy();
    expect(screen.queryByText(FOLLOW)).toBeNull();
  });
});

describe("while how email stands can't be asked", () => {
  const again = () => act(async () => void document.dispatchEvent(new Event("visibilitychange")));

  test("an older answer stays, under the failure and with its age", async () => {
    engine(EMAIL_SETTINGS);
    let asked = 0;
    await open(() => (asked++ === 0 ? OPEN : failing()));
    expect(await screen.findByText("Email is on")).toBeTruthy();
    expect(screen.queryByText(/^What stands here was read/)).toBeNull();
    await again();
    expect(await screen.findByText(/^This didn’t load/)).toBeTruthy();
    expect(screen.getByText(/^What stands here was read/)).toBeTruthy();
    expect(screen.getByText("Email is on")).toBeTruthy();
  });

  test("an answer that a later Crewlet gives is no yes, and takes nothing down", async () => {
    engine(EMAIL_SETTINGS);
    const later = { answer: "later" as "no", said: "It is asked again tonight." };
    await open({ ...OPEN, nodes: [server("node-a", { tests: tests({ room: later }) })] });
    const row = (await screen.findByText("It is asked again tonight.")).closest("li")!;
    expect(row.textContent).toMatch(/Can’t tell$/);
    expect(await button("Stop email")).toBeTruthy();
  });
});

const refusing = (...problems: Parameters<typeof refusal>) =>
  engineAnswer(refusal(...problems), 400);
const field = (name: string) => screen.findByRole<HTMLInputElement>("textbox", { name });
const type = (into: HTMLElement, value: string) => fireEvent.change(into, { target: { value } });
const saves = (calls: EngineCall[]) =>
  calls.filter((c) => c.method === "PATCH" && !c.path.includes("dry_run"));

/** What a save changes, without the summary that goes with it. */
function written({ body }: EngineCall): unknown {
  const { _summary: _, ...patch } = body as Record<string, unknown>;
  return patch;
}

describe("the form that sets email up", () => {
  test("asks for what email needs in the guide's order, and names the mail server", async () => {
    const calls = engine(undefined);
    await open(UNSET, {});
    fireEvent.click(await button("Set up email"));
    const domain = await field("Domain");
    expect(document.activeElement).toBe(domain);
    const sheet = screen.getByRole("dialog", { name: "Set up email" });
    const labels = [...sheet.querySelectorAll("label")].map((l) => l.textContent);
    expect(labels).toEqual([
      "Domain",
      "Mail server’s name",
      "Contact",
      "Postmaster",
      "Reads every email",
      "Has to agree to a no",
      "Below every email (optional)",
    ]);
    type(domain, DOMAIN);
    expect((await field("Mail server’s name")).value).toBe(SERVER);
    // WHAT IS MISSING IS ASKED FOR at each field, before the engine is.
    fireEvent.click(await button("Save"));
    expect(await screen.findByText("Choose an agent.")).toBeTruthy();
    expect((await field("Contact")).getAttribute("aria-invalid")).toBe("true");
    expect(domain.getAttribute("aria-invalid")).toBeNull();
    expect(calls.filter((c) => c.method === "PATCH")).toEqual([]);
  });

  test("says at the two models what each of them does", async () => {
    engine(EMAIL_SETTINGS);
    await open(OFF);
    fireEvent.click(await button("Edit checks"));
    const sheet = await screen.findByRole("dialog");
    expect(sheet.textContent).toContain(
      "One model reads every email that an agent is to read or has written. A second one has to agree before one that comes in is refused.",
    );
    expect(sheet.textContent).toContain(
      "Every email that an agent is to read or has written, before it goes any further. It alone reads what leaves, so choose the more careful of your two models.",
    );
    expect(sheet.textContent).toContain(
      "It has to agree before an email that comes in is refused. Best from another maker than the first.",
    );
    const never = await screen.findByLabelText(/^What must never leave/);
    const described = never.getAttribute("aria-describedby")!.split(" ");
    expect(described.map((id) => document.getElementById(id)?.textContent).join(" ")).toContain(
      "The model that reads every email is shown it with each one that goes to somebody outside.",
    );
  });

  test("offers the company's agents, fleets, and the models that can check", async () => {
    engine(undefined);
    await open(UNSET, {});
    fireEvent.click(await button("Set up email"));
    await field("Domain");
    fireEvent.click(screen.getByRole("combobox", { name: "Postmaster" }));
    fireEvent.mouseDown(await screen.findByRole("option", { name: /Maya/ }));
    expect(screen.getByRole("combobox", { name: "Postmaster" }).textContent).toContain("Maya");
    fireEvent.click(screen.getByRole("combobox", { name: "Has to agree to a no" }));
    const options = (await screen.findAllByRole("option")).map((o) => [
      o.textContent!.match(/default-fleet|^big|^other|^coder/)?.[0],
      o.getAttribute("aria-disabled") === "true",
    ]);
    expect(options).toEqual([
      ["default-fleet", false],
      ["big", false],
      ["other", false],
      ["coder", true],
    ]);
  });

  test("has what the engine refuses at its field, and nothing is saved", async () => {
    const words = "an agent of this company can't be the contact";
    const calls = engine(EMAIL_SETTINGS, (call) =>
      call.path.includes("dry_run") && JSON.stringify(call.body).includes("maya@")
        ? refusing([["email", "contact"], "invalid", `email.contact: ${words}`])
        : undefined,
    );
    await open(OFF);
    fireEvent.click(await button("Edit addresses"));
    const contact = await field("Contact");
    type(contact, `maya@${DOMAIN}`);
    fireEvent.click(await button("Save"));
    const said = await screen.findByText(/^An agent of this company can't be the contact$/i);
    expect(contact.getAttribute("aria-invalid")).toBe("true");
    expect(contact.getAttribute("aria-describedby")!.split(" ")).toContain(
      said.closest("[id]")!.id,
    );
    expect(screen.getByText("Fix what is marked above.")).toBeTruthy();
    expect(saves(calls)).toEqual([]);
  });

  test("saves what changed over the version it read", async () => {
    const calls = engine(EMAIL_SETTINGS);
    await open(OFF);
    fireEvent.click(await button("Edit budgets"));
    const [day] = await screen.findAllByRole<HTMLInputElement>("textbox", { name: "A day" });
    // AN EMPTY BUDGET IS THE ENGINE'S OWN, and one figure leaves the other two without a limit.
    expect(day!.placeholder).toBe("200");
    expect(screen.getByText("It is 200 a day while all three are empty.")).toBeTruthy();
    type(day!, "50");
    expect(day!.placeholder).toBe("No limit");
    expect(screen.queryByText("It is 200 a day while all three are empty.")).toBeNull();
    fireEvent.click(await button("Save"));
    await waitFor(() => expect(saves(calls)).toHaveLength(1));
    const [save] = saves(calls);
    expect(written(save!)).toEqual({ email: { budget: { received: { day: 50 } } } });
    expect(save!.headers.get("If-Match")).toBe('"r1"');
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  test("keeps the relay's stored password where the field is emptied again", async () => {
    const relay = { host: "smtp.example.com", username: "u", password: REDACTED };
    const calls = engine({ ...EMAIL_SETTINGS, relay });
    await open(OFF, { ...EMAIL_SETTINGS, relay });
    fireEvent.click(await button("Edit relay"));
    const password = await screen.findByLabelText<HTMLInputElement>("Password");
    type(password, "another");
    type(password, "");
    type(await field("Relay’s name"), "smtp2.example.com");
    fireEvent.click(await button("Save"));
    await waitFor(() => expect(saves(calls)).toHaveLength(1));
    expect(written(saves(calls)[0]!)).toEqual({ email: { relay: { host: "smtp2.example.com" } } });
  });

  test("asks before what was typed is thrown away, and closes unasked without it", async () => {
    engine(EMAIL_SETTINGS);
    await open(OFF);
    fireEvent.click(await button("Edit addresses"));
    fireEvent.click(await button("Cancel"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.click(await button("Edit addresses"));
    type(await field("Contact"), "jane@example.com");
    fireEvent.click(await button("Cancel"));
    expect(await screen.findByRole("alertdialog")).toBeTruthy();
    expect((await field("Contact")).value).toBe("jane@example.com");
  });

  test("saves over a warning only on a second press, which says so", async () => {
    const calls = engine(EMAIL_SETTINGS, (call) =>
      call.path.includes("dry_run") && JSON.stringify(call.body).includes("jane@")
        ? validAnswer([{ path: "email", message: "it is a warning" }])
        : undefined,
    );
    await open(OFF);
    fireEvent.click(await button("Edit addresses"));
    type(await field("Contact"), "jane@example.com");
    fireEvent.click(await button("Save"));
    const anyway = await button("Save anyway");
    expect(saves(calls)).toEqual([]);
    fireEvent.click(anyway);
    await waitFor(() => expect(saves(calls)).toHaveLength(1));
  });
});

describe("turning it on", () => {
  test("writes the switch alone", async () => {
    const calls = engine(EMAIL_SETTINGS);
    await open(OFF);
    // WHAT IS MISSING STANDS BESIDE IT and keeps nobody from it.
    expect(
      await screen.findByText("Nothing of this keeps you from turning email on."),
    ).toBeTruthy();
    // A FILE THAT SAYS OTHERWISE would turn it off again at the next import.
    expect((await top("Email is set up, and off")).lines.join()).toContain(
      "write enabled: true below email there too",
    );
    fireEvent.click(await button("Turn on email"));
    await waitFor(() => expect(saves(calls)).toHaveLength(1));
    expect(written(saves(calls)[0]!)).toEqual({ email: { enabled: true } });
  });

  test("lets no other change cut it off while it is being saved", async () => {
    let answer: (response: Response) => void = () => {};
    const calls = engine(EMAIL_SETTINGS, (call) =>
      saves([call]).length > 0
        ? (new Promise<Response>((resolve) => (answer = resolve)) as unknown as Response)
        : undefined,
    );
    await open(OFF);
    fireEvent.click(await button("Turn on email"));
    await waitFor(() => expect(saves(calls)).toHaveLength(1));
    const edit = await button("Edit relay");
    expect(edit.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(edit);
    expect(screen.queryByRole("dialog")).toBeNull();
    await act(async () => answer(savedAnswer()));
    expect((await button("Edit relay")).getAttribute("aria-disabled")).not.toBe("true");
  });

  test("says where the rule is set that keeps email off", async () => {
    engine(EMAIL_SETTINGS, (call) =>
      call.path.includes("dry_run") && JSON.stringify(call.body).includes("enabled")
        ? refusing(
            [
              ["providers", "sandbox", "default_run_in"],
              "conflict",
              "providers.sandbox.default_run_in: conflicting settings: email can't be on while agents run `direct` by default",
            ],
            // A MODEL'S KEY MAY HOLD A DOT, so its path alone says nobody which one it is.
            [
              ["providers", "llm", "big-5.1", "run_in"],
              "conflict",
              "providers.llm.big-5.1.run_in: conflicting settings: email can't be on while `big-5.1` runs `direct`",
            ],
          )
        : undefined,
    );
    await open(OFF);
    fireEvent.click(await button("Turn on email"));
    const said = (await screen.findByText("Email can’t be turned on yet")).closest(
      "[aria-live]",
    ) as HTMLElement;
    expect(said.textContent).toContain("Email can't be on while agents run direct by default");
    const links = within(said).getAllByRole("link");
    expect(links.map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
      ["Open the configuration", "#/settings/config"],
      ["Open the model big-5.1", "#/settings/models/big-5.1"],
    ]);
  });
});

test("turning it off asks once, and leaves the focus on the button that stays", async () => {
  const on = { ...EMAIL_SETTINGS, enabled: true };
  const calls = engine(on);
  await open(OPEN, on);
  const off = await button("Turn off email");
  off.focus();
  fireEvent.click(off);
  const dialog = await screen.findByRole("alertdialog", { name: "Turn off email?" });
  expect(dialog.textContent).toContain("write enabled: false below email there too");
  expect(saves(calls)).toEqual([]);
  fireEvent.click(within(dialog).getByRole("button", { name: "Turn off email" }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
  expect(written(saves(calls)[0]!)).toEqual({ email: { enabled: false } });
  expect(document.activeElement).toBe(await button("Stop email"));
});

describe("the stop", () => {
  const stopped = (call: EngineCall) =>
    call.path === "/email/stop" && call.method === "PUT"
      ? engineAnswer({ stop: { ...STOP, reason: "a trial" }, already: false }, 200)
      : undefined;
  const ON = { ...EMAIL_SETTINGS, enabled: true };

  /** Presses the stop, with a reason, and gives its dialog back. */
  async function press() {
    fireEvent.click(await button("Stop email"));
    const dialog = await screen.findByRole("alertdialog");
    type(within(dialog).getByRole("textbox", { name: "Why" }), "a trial");
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop email" }));
    return dialog;
  }

  test("asks once, wants a reason, and is said at once", async () => {
    const calls = engine(EMAIL_SETTINGS, stopped);
    await open(OPEN);
    const act = await button("Stop email");
    act.focus();
    fireEvent.click(act);
    const dialog = await screen.findByRole("alertdialog", { name: "Stop email on every server?" });
    expect(dialog.textContent).toContain(KEEPS);
    const stop = within(dialog).getByRole("button", { name: "Stop email" });
    stop.focus();
    fireEvent.click(stop);
    expect(await screen.findByText("Write why, for whoever finds email stopped.")).toBeTruthy();
    const foot = dialog.querySelector(".modal-outcome")!;
    expect(foot.textContent).toBe("Email wasn’t stoppedFix what is marked above.");
    const why = within(dialog).getByRole("textbox", { name: "Why" });
    await waitFor(() => expect(document.activeElement).toBe(why));
    type(why, " a trial ");
    expect(foot.textContent).toBe("");
    fireEvent.click(stop);
    // THE ENGINE STILL ANSWERS THAT EMAIL IS ON, for some seconds: the page doesn't.
    expect(await screen.findByText(/^Email is stopped: nothing comes in/)).toBeTruthy();
    expect(calls.filter((c) => c.path === "/email/stop").map((c) => c.body)).toEqual([
      { reason: "a trial" },
    ]);
    // THE FOCUS IS BACK ON THE ONE BUTTON, which offers the way back now.
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Let email go on"));
  });

  test("says in its dialog that it failed, and stays there to be tried again", async () => {
    engine(EMAIL_SETTINGS, (call) =>
      call.path === "/email/stop"
        ? engineAnswer({ error: "unavailable", detail: "the store can't be reached" }, 503)
        : undefined,
    );
    await open(OPEN);
    const dialog = await press();
    expect(await within(dialog).findByText(/store can't be reached/i)).toBeTruthy();
    expect(within(dialog).getByRole<HTMLTextAreaElement>("textbox").value).toBe("a trial");
  });

  test("that somebody else made already is told as theirs", async () => {
    engine(EMAIL_SETTINGS, (call) =>
      call.path === "/email/stop" ? engineAnswer({ stop: STOP, already: true }, 200) : undefined,
    );
    await open(OPEN);
    await press();
    expect(await screen.findByText(/Ana Ito stopped it/)).toBeTruthy();
    // DRAWN AND READ OUT, so the words stand there twice.
    const said = "Email is stopped already, and that stop stays as it is";
    expect(screen.getAllByText(said).length).toBeGreaterThan(0);
  });

  test("that somebody else lifted already is lifted, which is no failure", async () => {
    engine(EMAIL_SETTINGS, (call) =>
      call.path === "/email/stop"
        ? engineAnswer({ error: "not_found", detail: "no stop stands" }, 404)
        : undefined,
    );
    await open(STOPPED);
    fireEvent.click(await button("Let email go on"));
    const dialog = await screen.findByRole("dialog", { name: "Let email go on?" });
    // WHAT FOLLOWS takes the servers' tests a while, and may be a no.
    expect(dialog.textContent).toContain(
      "Each mail server tests itself again, which takes a minute or two.",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Let email go on" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.queryByText(/no stop stands/i)).toBeNull();
    expect(await button("Stop email")).toBeTruthy();
  });

  test("is lifted as the stop that was on screen, never one set since", async () => {
    const later = { ...STOP, by: "Noor", reason: "Another reason.", version: 9 };
    const calls = engine(EMAIL_SETTINGS, (call) => {
      if (call.path !== "/email/stop") return undefined;
      return call.headers.get("If-Match") === '"9"'
        ? engineAnswer({ lifted: true }, 200)
        : engineAnswer(
            { error: "version_moved", detail: "Another stop stands.", stop: later },
            412,
          );
    });
    await open(STOPPED);
    expect((await screen.findByText(/Ana Ito stopped it/)).textContent).toContain(STOP.reason);
    fireEvent.click(await button("Let email go on"));
    const dialog = await screen.findByRole("dialog", { name: "Let email go on?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Let email go on" }));
    expect(await within(dialog).findByText(/Another stop stands/)).toBeTruthy();
    expect(within(dialog).getByText(/Noor stopped it/)).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Let email go on" }));
    expect(await screen.findByText("Email is on, and no server takes any yet")).toBeTruthy();
    expect(
      calls.filter((c) => c.method === "DELETE").map((c) => c.headers.get("If-Match")),
    ).toEqual(['"7"', '"9"']);
  });

  test("stands where another system writes the settings, which are only read there", async () => {
    engine(ON, stopped);
    const { store } = await open(OPEN, ON, ENFORCED);
    await press();
    expect(await button("Let email go on")).toBeTruthy();
    expect(screen.getByText(EMAIL_SETTINGS.contact)).toBeTruthy();
    const changes = () => screen.queryByRole("button", { name: /^Edit|^Turn/ });
    expect(changes()).toBeNull();
    // WHERE THEY ARE WRITTEN is said once, over the page.
    expect(screen.getByText(/crewlet-operator/)).toBeTruthy();
    // A CONNECTION THAT DROPS says nothing of who writes them.
    act(() => store.setConnected(false));
    expect(changes()).toBeNull();
  });

  test("offers nothing to turn on where another system writes the settings", async () => {
    engine(EMAIL_SETTINGS);
    await open(OFF, EMAIL_SETTINGS, ENFORCED);
    expect(
      await screen.findByText("It is set up and turned on where the company is described."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Turn on|Edit|Stop/ })).toBeNull();
  });

  test("is there while what is known of the other integrations can't be read", async () => {
    engine(EMAIL_SETTINGS, stopped);
    await open(OPEN, EMAIL_SETTINGS, ADMIN_VIEWER, { integrations: failing });
    expect(await screen.findByText(/^This didn’t load/)).toBeTruthy();
    expect(await button("Stop email")).toBeTruthy();
  });

  test("waits for no settings", async () => {
    engine(EMAIL_SETTINGS, stopped);
    await open(OPEN, EMAIL_SETTINGS, ADMIN_VIEWER, { config: () => new Promise(() => {}) });
    expect(await button("Stop email")).toBeTruthy();
  });

  // WHAT THE PRESS DID IS ALL THAT IS KNOWN THERE, and the way back is offered with it.
  test.each([
    ["an administrator", ADMIN_VIEWER],
    ["one whose settings another system writes", ENFORCED],
  ])("is there for %s where how email stands can't be read", async (_, viewer) => {
    engine(ON, stopped);
    await open(failing, ON, viewer);
    // WHAT KEEPS IT FROM BEING READ MAY KEEP THE STOP FROM GOING THROUGH, so neither is promised.
    expect(await top("Email is on in the settings")).toEqual({
      lines: [
        "How it stands can’t be read now. The stop may go through all the same, and the page says whether it did.",
      ],
      act: "Stop email",
    });
    await press();
    const now = await top("Email is stopped: nothing comes in and nothing leaves");
    expect(now.lines).toEqual([expect.stringContaining("a trial"), KEEPS]);
    expect((await button("Let email go on")).getAttribute("aria-disabled")).not.toBe("true");
  });

  test("is offered unless something was read that says email is off", async () => {
    engine(EMAIL_SETTINGS, stopped);
    await open(failing, ON, ADMIN_VIEWER, { config: failing });
    expect((await top("Whether email is on can’t be read")).act).toBe("Stop email");
    cleanup();
    await open(failing, EMAIL_SETTINGS);
    expect(await screen.findByText(/^This didn’t load/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Stop email" })).toBeNull();
  });
});

describe("what is missing", () => {
  beforeEach(() => void engine(EMAIL_SETTINGS));

  test("has the no before what nobody can tell, each in words", async () => {
    await open(WAITING);
    const rows = within((await screen.findByText("What is missing")).closest("section")!)
      .getAllByRole("listitem")
      .map((li) => li.textContent!);
    expect(rows).toHaveLength(3);
    expect(rows[0]).toMatch(/^The DNS entries.* has no entry, so nobody can.*Looked at .*No$/);
    expect(rows[1]).toMatch(/^The way out.*Can’t tell$/);
    // WHAT NO TEST CAN SEE stands last, since nothing waits for it.
    expect(rows[2]).toMatch(/^An email from outside.*mailbox elsewhere.*Can’t tell$/);
    // ONE SERVER IS NOT NAMED, since there is no other.
    expect(rows.join()).not.toContain("node-a");
    expect(screen.queryByText("Mail servers")).toBeNull();
  });

  test("asks nobody for an email from outside before a server's door is open", async () => {
    const shut = server("node-a", { state: "shut", takes: false, works: false, sends: false });
    await open({ ...WAITING, nodes: [shut] });
    expect(await screen.findByText("Email is on, and no server takes any yet")).toBeTruthy();
    expect(screen.queryByText("An email from outside")).toBeNull();
  });

  test("draws each of several mail servers, and no server's no among the tests that say yes", async () => {
    const aside = server("node-b", {
      state: "shut",
      takes: false,
      works: false,
      sends: false,
      tests: [{ name: "address", answer: "no", said: "It points to node-a." }],
    });
    await open({ ...OPEN, nodes: [server("node-a"), aside, worker("node-c")] });
    const servers = within((await screen.findByText("Mail servers")).closest("section")!)
      .getAllByRole("listitem")
      .map((li) => li.textContent);
    expect(servers).toEqual([
      expect.stringMatching(/^node-aIt takes email, and sends it\. Door open since /),
      expect.stringMatching(/^node-bIt stands aside: .* leads to node-a\. Door shut since /),
    ]);
    fireEvent.click(await button(/^Tests that say yes/));
    expect(screen.queryByText("It points to node-a.")).toBeNull();
    expect(screen.queryByText("What is missing")).toBeNull();
  });

  test("names the servers of a fleet that agree in one line", async () => {
    const shut = server("node-a", {
      takes: false,
      tests: [{ name: "port", answer: "no", said: "Something else listens there." }],
    });
    await open({
      ...OPEN,
      nodes: ["a", "b", "c", "d"].map((n) => ({ ...shut, node: `node-${n}` })),
    });
    expect(await screen.findByText("On node-a, node-b, node-c and 1 other server")).toBeTruthy();
    expect(screen.getAllByText("Something else listens there.")).toHaveLength(1);
  });

  test("ends with an email from outside, once all else is there", async () => {
    await open({ ...OPEN, way_in: WAITING.way_in });
    expect(await screen.findByText("Email is on")).toBeTruthy();
    expect(screen.getByText("An email from outside")).toBeTruthy();
    expect(screen.getByText(/write to an agent from a mailbox elsewhere/)).toBeTruthy();
  });
});

describe("the DNS entries", () => {
  const written: string[] = [];
  beforeEach(() => {
    engine(EMAIL_SETTINGS);
    written.length = 0;
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: (t: string) => (written.push(t), Promise.resolve()) },
    });
  });
  afterEach(() => void Reflect.deleteProperty(navigator, "clipboard"));

  test("are copied whole, one by one, in pieces and all at once", async () => {
    await open(WAITING);
    const dkim = ENTRIES.find((e) => e.test === "dkim")!;
    fireEvent.click(await button("Copy the value of TXT, for DKIM"));
    await waitFor(() => expect(written).toEqual([dkim.value]));
    fireEvent.click(await button(/^In 2 pieces/));
    fireEvent.click(await button("Copy piece 2 of TXT, for DKIM"));
    await waitFor(() => expect(written[1]).toBe(dkim.split![1]));
    // ONLY WHAT IS STILL TO BE MADE IS DRAWN, and the others are one press away.
    expect(screen.queryByRole("button", { name: "Copy the value of PTR" })).toBeNull();
    fireEvent.click(await button(/^The other entries/));
    fireEvent.click(await button("Copy the value of PTR"));
    await waitFor(() => expect(written[2]).toBe(SERVER));
    fireEvent.click(await button("Copy all as text"));
    await waitFor(() => expect(written[3]!.split("\n")).toHaveLength(ENTRIES.length));
    expect(written[3]).toContain(dkim.value!);
    expect(await button("Copied all entries")).toBeTruthy();
  });

  test("are folded once every one stands, but for the one that is advice", async () => {
    await open(OPEN);
    const fold = await button(/^Every entry that email needs stands/);
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(fold);
    expect(await screen.findByText("Not needed")).toBeTruthy();
  });

  test("say where the value is found that no server knows, with nothing to copy", async () => {
    const { value: _, ...unknown } = ENTRIES.find((e) => e.test === "a")!;
    const find = "This server's public IPv4 address: its host shows it.";
    await open({ ...OPEN, entries: [{ ...unknown, find, answer: "cant_tell" }] });
    expect(await screen.findByText(find)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Copy the value/ })).toBeNull();
  });

  test("say that they come while the key is made", async () => {
    await open({ ...OFF, entries: [] });
    expect(await screen.findByText(/^They come within a minute/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Copy/ })).toBeNull();
  });
});

describe("what came and went", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-28T12:00:00Z") });
    engine(EMAIL_SETTINGS);
  });
  afterEach(() => vi.useRealTimers());

  test("is said on top, and against each budget", async () => {
    await open(OPEN);
    expect(await screen.findByText("12 emails came and 9 went today.")).toBeTruthy();
    expect(screen.getAllByRole("meter").map((m) => m.getAttribute("aria-valuetext"))).toEqual([
      "12 of 200",
      "9 of 1,000, and 3 kept for answers",
    ]);
  });

  const MONTH = { period: "month", resets_at: "2027-02-01T00:00:00Z" } as const;
  const MAYA = { agent: "maya", setting: "email.seat_budget.sent.day" };
  const TODAY = "Tue, Dec 29, 01:00";
  const NEXT = "Mon, Feb 1, 2027, 01:00";
  const NO_ANSWER = "New emails aren’t taken either, since no answer to them could go out.";
  // THE ENGINE SAYS WHETHER ONE MORE WAITS OR IS REFUSED, and until when: the page only words it.
  test.each<[string, EmailBudget, string]>([
    ["with room", budget("sent", 9, 1000, { held: 3 }), ""],
    [
      "received, for a day",
      budget("received", 200, 200),
      `Used up until ${TODAY}. Emails wait at the mail servers they come from, which try again.`,
    ],
    [
      "received, for a month that ends today, which is no reason to refuse any",
      budget("received", 900, 900, { period: "month", may: "later" }),
      `Used up until ${TODAY}. Emails wait at the mail servers they come from, which try again.`,
    ],
    [
      "received, for a month",
      budget("received", 900, 900, MONTH),
      `Used up until ${NEXT}. Until then an email is refused, and whoever wrote it is told the date.`,
    ],
    [
      "sent, for a day",
      budget("sent", 1000, 1000),
      `Used up until ${TODAY}. What your agents write waits, and leaves then. ${NO_ANSWER}`,
    ],
    [
      "sent, for a month",
      budget("sent", 1000, 1000, MONTH),
      `Used up until ${NEXT}. Until then your agents can’t write an email, and are told the date. ${NO_ANSWER}`,
    ],
    [
      "sent, with the rest of the month kept for answers",
      budget("sent", 996, 1000, { ...MONTH, held: 4 }),
      "What is left is kept for answers, and those still go out. Whatever else your agents write waits " +
        `until there is room again. ${NO_ANSWER}`,
    ],
    [
      "sent by one agent, for a day",
      budget("sent", 100, 100, MAYA),
      `Used up until ${TODAY}. What Maya writes waits, and leaves then. ` +
        "New emails to Maya aren’t taken either, since no answer to them could go out.",
    ],
    [
      "sent by one agent, for a month",
      budget("sent", 300, 300, { ...MONTH, ...MAYA }),
      `Used up until ${NEXT}. Until then Maya can’t write an email, and is told the date. ` +
        "New emails to Maya aren’t taken either, since no answer to them could go out.",
    ],
    [
      "received, the half of new writers for a day",
      budget("received", 120, 200, { byNew: 100 }),
      `Writers no agent has answered yet have used up their 50%. Their emails wait until ${TODAY}.`,
    ],
    [
      "received, the half of new writers for a month",
      budget("received", 500, 900, { ...MONTH, byNew: 450 }),
      `Writers no agent has answered yet have used up their 50%. Their emails are refused until ${NEXT}.`,
    ],
    [
      "received, the part of outsiders for a day",
      budget("received", 160, 200, { byOutsiders: 150 }),
      `People outside the company have used up their 75%. Their emails wait until ${TODAY}.`,
    ],
    [
      "received, both parts for a day, of which the larger says it",
      budget("received", 160, 200, { byOutsiders: 150, byNew: 100 }),
      `People outside the company have used up their 75%. Their emails wait until ${TODAY}.`,
    ],
    [
      "sent by one agent, the part of outsiders for a month",
      budget("sent", 230, 300, { ...MONTH, ...MAYA, byOutsiders: 225 }),
      `People outside the company have used up their 75%. Their emails to Maya are refused until ${NEXT}.`,
    ],
    [
      "sent, by the limit of a new domain",
      budget("sent", 10, 50, { setting: "", low: "The company's limit for a day is low." }),
      "The company's limit for a day is low.",
    ],
  ])("says what a budget does to one more email: %s", async (_, one, words) => {
    // THE OTHER WAY'S BUDGET stands beside it, with room: the top reads both.
    const other = one.counts === "sent" ? budget("received", 1, 9) : budget("sent", 1, 9);
    await open({ ...OPEN, budgets: [one, other] });
    const usage = (await screen.findByText("What came and went")).closest("section")!;
    const said = [...usage.querySelectorAll("li p")].map((p) => p.textContent);
    expect(said).toEqual(words ? [words] : []);
  });

  test("draws an agent's own budget once it runs short, by the agent's name", async () => {
    await open(SPENT);
    expect(await screen.findByText("Maya, sent today")).toBeTruthy();
    cleanup();
    await open({ ...OPEN, budgets: [...OPEN.budgets!, budget("sent", 1, 100, MAYA)] });
    expect(await screen.findByText("Sent today")).toBeTruthy();
    expect(screen.queryByText("Maya, sent today")).toBeNull();
  });

  test("draws no zero where nobody can read them", async () => {
    await open({ ...OPEN, budgets: null });
    expect(await screen.findByText(/^The email budgets can’t be read/)).toBeTruthy();
    expect(screen.queryByRole("meter")).toBeNull();
    expect(screen.queryByText(/emails came/)).toBeNull();
  });
});

test("the checks say how their two models are tried, once both are chosen", async () => {
  await open(OPEN);
  const how = await screen.findByRole("link", { name: /^How to try them/ });
  expect(how.getAttribute("href")).toMatch(/\/guides\/email\/?#2-try-the-two-models$/);
  expect(how.closest("p")!.textContent).toContain("run crewlet email eval on the server");
  cleanup();
  await open(OFF, { domain: "agents.example.com", checks: { model: "big" } });
  expect(await button("Edit checks")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /^How to try them/ })).toBeNull();
});

test("a system's private address is shown on a press alone", async () => {
  engine(EMAIL_SETTINGS);
  const address = "maya+sample-private-part@agents.example.com";
  const system = { name: "Shop", from: "orders@example.com", agent: "maya" };
  await open({
    ...OPEN,
    systems: [
      { ...system, address },
      { ...system, name: "Bank" },
    ],
  });
  const show = await button("Show the address of Shop");
  expect(document.body.textContent).not.toContain(address);
  fireEvent.click(show);
  expect(document.body.textContent).toContain(address);
  // ONE THAT THE ANSWER LACKS is said, never drawn empty, and with the reason that holds.
  expect(screen.getByText(/can’t say its address now/)).toBeTruthy();
  cleanup();
  await open({ ...UNSET, stop: STOP, systems: [{ ...system, name: "Bank" }] }, {});
  expect(await screen.findByText(/^It has an address as soon as the settings have/)).toBeTruthy();
  expect(screen.queryByText(/can’t say its address now/)).toBeNull();
});

test("what the engine raises of email stands on its page, by the server it is about", async () => {
  engine(EMAIL_SETTINGS);
  mountSettings(
    <Integrations kind="email" />,
    {
      integrations: { integrations: [], traffic_known: true },
      email_status: WAITING,
      config: companyWith(EMAIL_SETTINGS),
      fleet: {
        nodes: [
          {
            id: "node-a",
            alarms: [
              {
                kind: "email_not_taken",
                since: STOP.at,
                title: "Emails to your agents don't arrive",
                person:
                  "People who write to your agents get no answer for now, because their emails don't arrive.",
              },
              { kind: "wal_large", since: STOP.at, title: "Another matter", person: "Not here." },
            ],
          },
        ],
      },
    },
    { hash: "#/company/integrations/email", org: ORG },
  );
  expect(await screen.findByText(/^Emails to your agents don't arrive/)).toBeTruthy();
  expect(screen.queryByText("Another matter")).toBeNull();
});

test("a reader without Admin is told who manages it, and nothing is asked", async () => {
  engine(EMAIL_SETTINGS);
  const { asked } = await open(OPEN, EMAIL_SETTINGS, READER_VIEWER);
  expect(await screen.findByText("Admins connect and manage apps")).toBeTruthy();
  expect(asked).not.toContain("email_status");
  expect(screen.queryByRole("button", { name: /email/i })).toBeNull();
});
