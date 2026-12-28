/**
 * Email's page as an administrator meets it: one sentence and one button for each state, a
 * refusal at its field, the stop where the settings can't be changed, and a DNS entry copied
 * whole.
 */

import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import type { EmailStatusAnswer } from "~/contract/email.ts";
import { QueryError } from "~/protocol/index.ts";
import { modelEntry } from "~/routes/settings/models/fixtures.ts";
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
  SERVER,
  SPENT,
  STOP,
  STOPPED,
  UNSET,
  WAITING,
  server,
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
  entries: [modelEntry({ key: "big" }), modelEntry({ key: "other" })],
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
      llm_fleets: { fleets: [], assignments: [] },
      ...more,
    },
    { hash: "#/company/integrations/email", viewer, org: ORG },
  );
  await screen.findByRole("heading", { name: "Email" });
  return mounted;
}

const button = (name: string | RegExp) => screen.findByRole("button", { name });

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
    const block = (await screen.findByText(sentence)).closest<HTMLElement>("[aria-live]")!;
    expect(within(block).getByRole("button").textContent).toBe(act);
  });
});

/** The dry run's refusal of a change, one problem each. */
const refusing = (...problems: [path: string, kind: string, words: string][]) =>
  engineAnswer(
    {
      error: "validation_error",
      detail: "the settings are refused",
      problems: problems.map(([path, kind, words]) => ({
        path,
        segments: null,
        kind,
        message: words,
      })),
    },
    400,
  );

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

  test("offers the company's own models and agents", async () => {
    engine(undefined);
    await open(UNSET, {});
    fireEvent.click(await button("Set up email"));
    await field("Domain");
    fireEvent.click(screen.getByRole("combobox", { name: "Postmaster" }));
    fireEvent.mouseDown(await screen.findByRole("option", { name: /Maya/ }));
    expect(screen.getByRole("combobox", { name: "Postmaster" }).textContent).toContain("Maya");
    fireEvent.click(screen.getByRole("combobox", { name: "Has to agree to a no" }));
    expect(await screen.findByRole("option", { name: /^big/ })).toBeTruthy();
    expect(screen.getByRole("option", { name: /^other/ })).toBeTruthy();
  });

  test("has what the engine refuses at its field, and nothing is saved", async () => {
    const words = "an agent of this company can't be the contact";
    const calls = engine(EMAIL_SETTINGS, (call) =>
      call.path.includes("dry_run") && JSON.stringify(call.body).includes("maya@")
        ? refusing(["email.contact", "invalid", `email.contact: ${words}`])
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
    expect(screen.getByText("Fix the fields marked above.")).toBeTruthy();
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
});

describe("turning it on", () => {
  test("writes the switch alone", async () => {
    const calls = engine(EMAIL_SETTINGS);
    await open(OFF);
    // WHAT IS MISSING STANDS BESIDE IT and keeps nobody from it.
    expect(
      await screen.findByText("Nothing of this keeps you from turning email on."),
    ).toBeTruthy();
    fireEvent.click(await button("Turn on email"));
    await waitFor(() => expect(saves(calls)).toHaveLength(1));
    expect(written(saves(calls)[0]!)).toEqual({ email: { enabled: true } });
  });

  test("says where the rule is set that keeps email off", async () => {
    engine(EMAIL_SETTINGS, (call) =>
      call.path.includes("dry_run") && JSON.stringify(call.body).includes("enabled")
        ? refusing(
            [
              "providers.sandbox.default_run_in",
              "conflict",
              "providers.sandbox.default_run_in: conflicting settings: email can't be on while agents run `direct` by default",
            ],
            [
              "providers.llm.big.run_in",
              "conflict",
              "providers.llm.big.run_in: conflicting settings: email can't be on while `big` runs `direct`",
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
      ["the company’s configuration", "#/settings/config"],
      ["Settings › Models › big", "#/settings/models/big"],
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

  test("asks once, wants a reason, and is said at once", async () => {
    const calls = engine(EMAIL_SETTINGS, stopped);
    await open(OPEN);
    const act = await button("Stop email");
    act.focus();
    fireEvent.click(act);
    const dialog = await screen.findByRole("alertdialog", { name: "Stop email on every server?" });
    expect(dialog.textContent).toContain("Nothing is lost: what waits, waits.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop email" }));
    expect(await screen.findByText("Write why, for whoever finds email stopped.")).toBeTruthy();
    type(within(dialog).getByRole("textbox", { name: "Why" }), " a trial ");
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop email" }));
    // THE ENGINE STILL ANSWERS THAT EMAIL IS ON, for some seconds: the page doesn't.
    expect(await screen.findByText(/^Email is stopped: nothing comes in/)).toBeTruthy();
    expect(calls.filter((c) => c.path === "/email/stop").map((c) => c.body)).toEqual([
      { reason: "a trial" },
    ]);
    // THE FOCUS IS BACK ON THE ONE BUTTON, which offers the way back now.
    await waitFor(() => expect(document.activeElement?.textContent).toBe("Let email go on"));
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
    engine(EMAIL_SETTINGS, stopped);
    await open(OPEN, EMAIL_SETTINGS, ENFORCED);
    fireEvent.click(await button("Stop email"));
    const dialog = await screen.findByRole("alertdialog");
    type(within(dialog).getByRole("textbox", { name: "Why" }), "a trial");
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop email" }));
    expect(await button("Let email go on")).toBeTruthy();
    expect(screen.getByText(EMAIL_SETTINGS.contact)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Edit|^Turn/ })).toBeNull();
    // WHERE THEY ARE WRITTEN is said once, over the page.
    expect(screen.getByText(/crewlet-operator/)).toBeTruthy();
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
    const failing = () => Promise.reject(new QueryError("query_failed"));
    await open(OPEN, EMAIL_SETTINGS, ADMIN_VIEWER, { integrations: failing });
    expect(await screen.findByText(/^This didn’t load/)).toBeTruthy();
    expect(await button("Stop email")).toBeTruthy();
  });

  test("waits for no settings", async () => {
    engine(EMAIL_SETTINGS, stopped);
    await open(OPEN, EMAIL_SETTINGS, ADMIN_VIEWER, { config: () => new Promise(() => {}) });
    expect(await button("Stop email")).toBeTruthy();
  });

  test("is there where how email stands can't be read", async () => {
    engine({ ...EMAIL_SETTINGS, enabled: true }, stopped);
    await open(() => Promise.reject(new QueryError("query_failed")), {
      ...EMAIL_SETTINGS,
      enabled: true,
    });
    expect(await screen.findByText("Email is on in the settings")).toBeTruthy();
    fireEvent.click(await button("Stop email"));
    const dialog = await screen.findByRole("alertdialog");
    type(within(dialog).getByRole("textbox", { name: "Why" }), "a trial");
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop email" }));
    // WHAT THE PRESS DID IS ALL THAT IS KNOWN, and the way back is offered with it.
    expect(await screen.findByText(/^Email is stopped: nothing comes in/)).toBeTruthy();
    expect(await button("Let email go on")).toBeTruthy();
  });
});

describe("what is missing", () => {
  beforeEach(() => void engine(EMAIL_SETTINGS));

  test("has the no before what nobody can tell, each in words", async () => {
    await open(WAITING);
    const rows = within((await screen.findByText("What is missing")).closest("section")!)
      .getAllByRole("listitem")
      .map((li) => li.textContent!);
    expect(rows).toHaveLength(2);
    expect(rows[0]).toMatch(/^The DNS entries.* has no entry, so nobody can.*Looked at .*No$/);
    expect(rows[1]).toMatch(/^The way out.*Can’t tell$/);
    // ONE SERVER IS NOT NAMED, since there is no other.
    expect(rows.join()).not.toContain("node-a");
    // AN EMAIL FROM OUTSIDE is asked for once these are done, never beside them.
    expect(screen.queryByText("An email from outside")).toBeNull();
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

  test("says until when a budget is used up, and what waits for it", async () => {
    await open(SPENT);
    const sent = (await screen.findByText("Sent today")).closest("li")!;
    expect(sent.textContent).toMatch(/Used up until .*What is written waits, and leaves then\./);
    expect(sent.textContent).toContain("New emails aren’t taken either");
    // AN AGENT'S OWN BUDGET is there once it runs short, by the agent's name.
    expect(screen.getByText("Maya, sent today")).toBeTruthy();
  });

  test("says that a later window has emails refused rather than wait", async () => {
    const month = { period: "month", resets_at: "2027-02-01T00:00:00Z" } as const;
    await open({ ...OPEN, budgets: [budget("received", 900, 900, month), budget("sent", 1, 9)] });
    expect(await screen.findByText(/Until then an email is refused/)).toBeTruthy();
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
  // ONE THAT THE ANSWER LACKS is said, never drawn empty.
  expect(screen.getByText(/can’t say its address now/)).toBeTruthy();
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
                title: "Your agents get no email",
                person: "No server has taken email for an hour.",
              },
              { kind: "wal_large", since: STOP.at, title: "Another matter", person: "Not here." },
            ],
          },
        ],
      },
    },
    { hash: "#/company/integrations/email", org: ORG },
  );
  expect(await screen.findByText(/^Your agents get no email/)).toBeTruthy();
  expect(screen.queryByText("Another matter")).toBeNull();
});

test("a reader without Admin is told who manages it, and nothing is asked", async () => {
  engine(EMAIL_SETTINGS);
  const { asked } = await open(OPEN, EMAIL_SETTINGS, READER_VIEWER);
  expect(await screen.findByText("Admins connect and manage apps")).toBeTruthy();
  expect(asked).not.toContain("email_status");
  expect(screen.queryByRole("button", { name: /email/i })).toBeNull();
});
