/**
 * The Delete dialog.
 *
 * What these protect: the counts and the cleared references come from the
 * operation the dialog will dispatch; the seats a removed unit holds only by
 * reference are the operator's choice; the Datadog fallback must be replaced
 * before the seat that is it can go; what stays at the vendors and in the
 * secret store is named, and never a credential; the mailbox and memory copy
 * matches what the engine does; and a mass removal is acknowledged.
 */

import { cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import type { AgentRow, CompanyDocument } from "~/protocol/index.ts";
import { DeleteDialog } from "./DeleteDialog.tsx";
import { locate } from "./model/draft.ts";
import { getPath } from "./model/json.ts";
import type { BuilderState } from "./model/reducer.ts";
import { builderReducer } from "./model/reducer.ts";
import { fixtureCompany } from "./model/testkit.ts";
import { toDocument } from "./model/document.ts";
import { changeLines, renderInBuilder, type HarnessOptions } from "./viewTestkit.tsx";
import { keyedState } from "./testState.ts";
import { DESK } from "~/routes/settings/integrations/moduleFixtures.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { pick } from "~/testing.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** An administrator, who holds a human seat of the company where it has one named for them. */
const jane = {
  login: "jane.founder",
  grants: ["admin"],
  handle: "jane",
  name: "Jane Founder",
  kind: "human",
  owner: "jane",
  acts: [],
  project: "",
} as unknown as NonNullable<HarnessOptions["viewer"]>;

function open(state: BuilderState, key: string, options: HarnessOptions = {}) {
  const onClose = vi.fn();
  const view = renderInBuilder(state, <DeleteDialog nodeKey={key} onClose={onClose} />, options);
  return { ...view, onClose };
}

const deleteButton = () => screen.getByRole("button", { name: "Delete" }) as HTMLButtonElement;
/** The fixture's Datadog fallback is SRE, so a removal that takes SRE needs one. */
const replaceFallback = (name: string) => pick(screen.getByLabelText("Datadog fallback"), name);

describe("a unit", () => {
  test("counts what goes with it, lists the references it clears, and removes it on Delete", () => {
    const view = open(keyedState(fixtureCompany()), "unit:engineering");
    expect(
      screen.getByText(/Deletes the unit Engineering with 1 unit and 3 seats inside it./),
    ).toBeDefined();
    const cleared = screen
      .getByRole("heading", { name: "References that are cleared" })
      .closest("section") as HTMLElement;
    expect(changeLines(cleared)).toContain("CEO · Manages: Removed: Engineering");
    replaceFallback("CEO");
    fireEvent.click(deleteButton());
    expect(view.state().log.ops[0]).toMatchObject({ type: "remove", target: "unit:engineering" });
    expect(locate(view.state().draft, "unit:engineering")).toBeUndefined();
    expect(view.onClose).toHaveBeenCalledTimes(1);
  });

  test("seats placed in it by a unit reference are kept at the top level unless the operator says otherwise", () => {
    const state = keyedState(fixtureCompany());
    const view = open(state, "unit:platform");
    const section = screen
      .getByRole("heading", { name: "Seats placed here by unit reference" })
      .closest("section") as HTMLElement;
    expect(within(section).getByText(/point to this team: Designer\./)).toBeDefined();
    expect(changeLines()).toContain(
      "Designer · Unit reference: Removed: PlatformStays at the top level.",
    );
    replaceFallback("CEO");
    fireEvent.click(deleteButton());
    expect(locate(view.state().draft, "seat:designer")).toBeDefined();
    expect(getPath(toDocument(view.state().draft).document, ["roles"]) !== undefined).toBe(true);
    cleanup();

    const second = open(state, "unit:platform");
    fireEvent.click(screen.getByRole("radio", { name: "Delete them too" }));
    expect(screen.getByText(/Deletes the unit Platform with 2 seats inside it./)).toBeDefined();
    replaceFallback("CEO");
    fireEvent.click(deleteButton());
    expect(locate(second.state().draft, "seat:designer")).toBeUndefined();
  });
});

test("an empty unit is said to hold nothing", () => {
  const doc = fixtureCompany();
  doc.units!.push({ name: "Legal", id: "legal" });
  open(keyedState(doc), "unit:legal");
  expect(screen.getByText(/Deletes the unit Legal, which holds nothing./)).toBeDefined();
});

describe("outside the chart", () => {
  test("the Datadog fallback must be replaced before the seat that is it can go", () => {
    const view = open(keyedState(fixtureCompany()), "seat:sre");
    expect(deleteButton().disabled).toBe(true);
    expect(screen.getByText("Choose the agent that takes untagged Datadog alerts.")).toBeDefined();
    replaceFallback("Dev");
    expect(deleteButton().disabled).toBe(false);
    fireEvent.click(deleteButton());
    expect(
      getPath(toDocument(view.state().draft).document, ["integrations", "datadog", "route_to"]),
    ).toBe("dev");
  });

  // The engine validates `route_to` only while Datadog is enabled, and reads
  // it trimmed: a switched-off block wakes nobody and requires nothing, and a
  // value written with a space still names its seat.
  test("the fallback is the engine's: only while Datadog is on, and read trimmed", () => {
    const off = fixtureCompany();
    off.integrations = { ...off.integrations, datadog: { enabled: false, route_to: "sre" } };
    const view = open(keyedState(off), "seat:sre");
    expect(screen.queryByLabelText("Datadog fallback")).toBeNull();
    expect(deleteButton().disabled).toBe(false);
    fireEvent.click(deleteButton());
    expect(view.state().log.ops[0]).toMatchObject({ type: "remove", target: "seat:sre" });
    cleanup();

    const spaced = fixtureCompany();
    spaced.integrations = { ...spaced.integrations, datadog: { enabled: true, route_to: " sre " } };
    open(keyedState(spaced), "seat:sre");
    expect(screen.getByText("Choose the agent that takes untagged Datadog alerts.")).toBeDefined();
    expect(deleteButton().disabled).toBe(true);
  });

  // The replacements follow the removal. Choosing a seat placed in the unit by
  // its reference and then deleting the placed seats too would otherwise write
  // a fallback naming a seat this removal deletes, which the engine refuses.
  test("a replacement the removal then takes is no longer chosen", () => {
    const view = open(keyedState(fixtureCompany()), "unit:platform");
    replaceFallback("Designer");
    expect(deleteButton().disabled).toBe(false);
    fireEvent.click(screen.getByRole("radio", { name: "Delete them too" }));
    expect((screen.getByLabelText("Datadog fallback") as HTMLSelectElement).value).toBe("");
    expect(deleteButton().disabled).toBe(true);
    replaceFallback("CEO");
    fireEvent.click(deleteButton());
    expect(
      getPath(toDocument(view.state().draft).document, ["integrations", "datadog", "route_to"]),
    ).toBe("ceo");
  });

  // Delete stays unavailable until a fallback is chosen, so with nothing to
  // choose the dialog has to name the way out rather than leave a button that
  // never becomes available beside a picker with nothing in it.
  test("with no agent seat left to take the fallback, the dialog says so instead of offering an empty choice", () => {
    const doc: CompanyDocument = {
      name: "X",
      integrations: { datadog: { enabled: true, route_to: "only" } },
      roles: [{ name: "Only" }, { name: "Pat", kind: "human", contact: { github_login: "pat" } }],
    };
    open(keyedState(doc), "seat:only");
    expect(screen.queryByLabelText("Datadog fallback")).toBeNull();
    expect(
      screen.getByText(
        /Only is the Datadog fallback and no other agent can take over\. Add an agent first, or disconnect Datadog\./,
      ),
    ).toBeDefined();
    expect(deleteButton().disabled).toBe(true);
  });

  test("what the engine made at the vendors and the entries the seat references are named, never a credential", () => {
    const doc = fixtureCompany();
    doc.integrations = {
      ...doc.integrations,
      atlassian: { org_id: "acme" },
      slack: { enabled: true },
      datadog: { enabled: true, route_to: "sre", provisioning: { site: "datadoghq.eu" } },
    };
    doc.units![0]!.roles![1] = {
      name: "Dev",
      integrations: {
        github: { app_slug: "acme-dev", private_key: "${DEV_GITHUB_KEY}" },
        slack: { bot_token: "${DEV_SLACK_TOKEN}" },
        gitlab: { enabled: true, access_level: 30 },
        datadog: { enabled: true, role: "r-ro" },
        jira: { enabled: true },
      },
      mcp_env: { jira: { JIRA_API_TOKEN: "__redacted__" } },
    };
    const view = open(keyedState(doc), "seat:dev");
    expect(screen.getByText(/These stay until you decommission them./)).toBeDefined();
    const entry = screen.getByText(/the GitHub App acme-dev/);
    expect(entry.textContent).toContain("its Slack app");
    expect(entry.textContent).toContain("its GitLab service account");
    expect(entry.textContent).toContain("its Datadog service account");
    expect(entry.textContent).toContain("its Atlassian account");
    expect(entry.textContent).toContain("DEV_GITHUB_KEY");
    expect(entry.textContent).toContain("DEV_SLACK_TOKEN");
    // Named as the kit's code chips, which cut with the whole name on hover.
    expect([...entry.querySelectorAll(".crewlet-resource-name")].map((c) => c.textContent)).toEqual(
      ["DEV_GITHUB_KEY", "DEV_SLACK_TOKEN"],
    );
    const html = view.container.ownerDocument.body.innerHTML;
    expect(html).not.toContain("__redacted__");
    expect(screen.getByRole("link", { name: "Open Secrets" }).getAttribute("href")).toBe(
      "#/settings/secrets",
    );
  });

  // The engine makes an account only for a seat that is on at the vendor in
  // its own `roles[].integrations` block, so a connected tool is not an
  // account for every seat, a unit's mcp_env credential enrols nobody, and
  // nothing was ever made for a seat this draft created.
  test("an account is named only where the seat is enrolled for it, and never for a new seat", () => {
    const doc = fixtureCompany();
    doc.integrations = {
      ...doc.integrations,
      atlassian: { org_id: "acme" },
      datadog: { enabled: true, route_to: "sre", provisioning: { site: "datadoghq.eu" } },
    };
    // Dev holds only the unit's tracker credential; GitLab provisioning and
    // Atlassian are connected in this company all the same.
    open(keyedState(doc), "seat:dev");
    expect(screen.queryByText(/service account|Atlassian account/)).toBeNull();
    cleanup();

    const unitDoc = fixtureCompany();
    unitDoc.units![1]!.mcp_env = { gitlab: { GITLAB_TOKEN: "${SALES_GITLAB}" } };
    open(keyedState(unitDoc), "seat:account-executive");
    expect(screen.queryByText(/its GitLab service account/)).toBeNull();
    cleanup();

    unitDoc.units![1]!.roles![0]!.integrations = { gitlab: { enabled: true, access_level: 30 } };
    open(keyedState(unitDoc), "seat:account-executive");
    expect(screen.getByText(/its GitLab service account/)).toBeDefined();
    cleanup();

    const added = builderReducer(keyedState(unitDoc), {
      type: "record",
      intent: {
        type: "addSeat",
        key: "new:closer",
        placement: { parent: "unit:sales", after: "seat:account-executive" },
        data: {
          name: "Closer",
          handle: "closer",
          integrations: { gitlab: { enabled: true, access_level: 30 } },
        },
      },
    });
    open(added, "new:closer");
    expect(screen.getByText(/Deletes the agent seat Closer./)).toBeDefined();
    expect(screen.queryByText(/These stay until you decommission them/)).toBeNull();
  });

  // AT AN INSTALLED MODULE an account a person made is theirs to delete, and one
  // its program made goes off with the seat. Mutation: ask for no list of
  // modules, and neither is told apart; drop the second sentence, and nobody
  // hears that Crewlet turns that account off.
  test("what a seat has at installed modules is named, and which of it Crewlet turns off", async () => {
    stubEngine((call) =>
      call.path === "/modules"
        ? engineAnswer(
            {
              modules: [
                {
                  ...DESK,
                  asks: {
                    ...DESK.asks,
                    secrets: [{ name: "token", label: "Token", agents: true }],
                  },
                },
                { ...DESK, name: "meter", title: "Meter", asks: { ...DESK.asks, accounts: true } },
              ],
            },
            200,
          )
        : engineAnswer({}, 404),
    );
    const doc = fixtureCompany();
    const installed = { version: "0.1.0", digest: "sha256:0" };
    const company = {
      ...doc,
      modules: { desk: installed, meter: installed },
      integrations: { ...doc.integrations, desk: { settings: {} }, meter: { settings: {} } },
    } as CompanyDocument;
    company.units![0]!.roles![1]!.integrations = {
      desk: { enabled: true },
      meter: { enabled: true },
    } as never;
    open(keyedState(company), "seat:dev", { viewer: jane });
    expect(await screen.findByText(/^Dev: its account at Acme Desk/)).toBeDefined();
    expect(
      screen.getByText(
        /^Crewlet turns off its account at Meter\. What is left there to remove is on the app's Agents tab\./,
      ),
    ).toBeDefined();
  });

  test("the mail is kept for 24 hours, and the memory for a seat with the same handle", () => {
    open(keyedState(fixtureCompany()), "seat:dev");
    expect(
      screen.getByText(
        "Its mail is kept for 24 hours. Its memory is kept for a seat with the same handle.",
      ),
    ).toBeDefined();
  });

  test("a seat added in this draft has no mailbox to retire and nothing at a vendor", () => {
    const doc: CompanyDocument = { name: "X", roles: [{ name: "Dev" }] };
    const state = builderReducer(keyedState(doc), {
      type: "record",
      intent: {
        type: "addSeat",
        key: "new:qa",
        placement: { parent: "company", after: "seat:dev" },
        data: { name: "QA" },
      },
    });
    open(state, "new:qa");
    expect(screen.queryByText(/kept for 24 hours/)).toBeNull();
    expect(screen.queryByRole("heading", { name: "Outside the chart" })).toBeNull();
    // A saved seat of the same company does carry the note.
    cleanup();
    open(state, "seat:dev");
    expect(screen.getByText(/kept for 24 hours/)).toBeDefined();
  });
});

describe("before the seats go", () => {
  test("a schedule the removal strands, and the seat working now, are said first", () => {
    const doc: CompanyDocument = {
      name: "X",
      units: [
        {
          name: "Ops",
          schedules: [{ name: "sweep", cron: "0 * * * *", task: "Sweep" }],
          roles: [
            { name: "Runner" },
            { name: "Pat", kind: "human", contact: { github_login: "pat" } },
          ],
        },
      ],
    };
    const agents: AgentRow[] = [
      { id: "1", agent_id: "1", role: "Runner", handle: "runner", activity: "working" },
    ];
    open(keyedState(doc), "seat:runner", { agents });
    expect(screen.getByText(/Schedule sweep on Ops would have nobody to run it/)).toBeDefined();
    expect(screen.getByText(/Runner is working now/)).toBeDefined();
  });

  test("every seat a unit's removal takes that is working now is named", () => {
    const agents: AgentRow[] = [
      {
        id: "1",
        agent_id: "1",
        role: "VP Engineering",
        handle: "vp-engineering",
        activity: "working",
      },
      { id: "2", agent_id: "2", role: "SRE", handle: "sre", activity: "working" },
    ];
    open(keyedState(fixtureCompany()), "unit:engineering", { agents });
    // SAID ONCE for every seat it applies to, the seats listed under it.
    const note = screen.getByText(/Working now$/).closest(".crewlet-notice-list__item")!;
    expect(note.querySelector(".crewlet-notice-list__subject")?.textContent).toBe("2 seats");
    expect(note.querySelector(".crewlet-notice-list__line")?.textContent).toBe(
      "VP Engineering, SRE",
    );
  });

  test("removing more than half the saved company's seats is acknowledged first", () => {
    const doc: CompanyDocument = {
      name: "X",
      units: [
        {
          name: "Ops",
          id: "ops",
          roles: [
            { name: "Runner", handle: "runner" },
            { name: "Second", handle: "second" },
          ],
        },
        { name: "Other", id: "other", roles: [{ name: "Keeper", handle: "keeper" }] },
      ],
    };
    const view = open(keyedState(doc), "unit:ops");
    const ack = screen.getByRole("checkbox", { name: "Delete 2 of the 3 seats the company has" });
    expect(deleteButton().disabled).toBe(true);
    fireEvent.click(ack);
    expect(deleteButton().disabled).toBe(false);
    fireEvent.click(deleteButton());
    expect(view.state().log.ops).toHaveLength(1);
  });

  // A disabled button is not a reason: without the note the operator fills
  // the dialog in and nothing on screen says the builder is what is in the way.
  test("a read-only builder deletes nothing, and says why the button is unavailable", () => {
    open(keyedState(fixtureCompany()), "seat:dev", { readOnly: true });
    expect(deleteButton().disabled).toBe(true);
    expect(screen.getByText("The org can’t be changed right now.")).toBeDefined();
  });
});

/*
 * A HUMAN SEAT IS A PERSON'S, AND THE DELETE IS A DRAFT. Deleting the reader's
 * own seat read "Deletes the human seat Jane Founder." like any other, with
 * nothing saying it is theirs, that the engine refuses to remove a seat
 * somebody holds, or that nothing happens until the draft is saved. Mutation:
 * draw the delete's sentence alone, and every expectation goes red.
 */
describe("a human seat", () => {
  const withPeople = () => {
    const doc = fixtureCompany();
    doc.roles!.push(
      { name: "Jane Founder", handle: "jane", kind: "human" },
      { name: "Riley Chen", handle: "riley", kind: "human" },
    );
    return keyedState(doc);
  };
  test("the reader's own seat is said to be theirs, and that its save is refused while they hold it", async () => {
    const calls = stubEngine(() => engineAnswer({}, 404));
    open(withPeople(), "seat:jane", { viewer: jane });
    expect(
      screen.getByText(
        /Deletes the human seat Jane Founder. Nothing changes until you review and save./,
      ),
    ).toBeDefined();
    const own = await screen.findByText("This is your own seat");
    const callout = own.closest("[role='alert'], .crewlet-callout, div") as HTMLElement;
    expect(callout.textContent).toContain(
      "saving this is refused until you move to another seat in People",
    );
    expect(within(callout).getByRole("link", { name: "Open People" }).getAttribute("href")).toBe(
      "#/settings/people",
    );
    // The reader is known by now, and no module is connected: no list is asked for.
    expect(calls).toEqual([]);
  });

  test("another person's seat says what holds it back, and an agent's says neither", async () => {
    open(withPeople(), "seat:riley", { viewer: jane });
    expect(
      await screen.findByText(
        /If somebody holds this seat or an invitation names it, saving is refused/,
      ),
    ).toBeDefined();
    expect(screen.queryByText("This is your own seat")).toBeNull();
    cleanup();
    open(withPeople(), "seat:dev", { viewer: jane });
    expect(screen.getByText(/Nothing changes until you review and save./)).toBeDefined();
    expect(screen.queryByText(/If somebody holds/)).toBeNull();
  });
});
