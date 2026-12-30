/**
 * What an app's page says about it, derived from the engine's two answers.
 *
 * The page never invents health: an idle integration and a broken one look
 * identical in the traffic counters, so every issue it raises is a finding
 * the reconcile loop made or a fact a surface's row states about its own
 * edge, and every agent's standing is the setup listing's. These cases hold
 * the derivation (`deriveTool`) and the two parts that lay an issue out.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { Router } from "~/app/router.tsx";
import type {
  IntegrationRow,
  IntegrationTool,
  IntegrationToolState,
  ReconcileFinding,
  ReconcileStatus,
} from "~/contract/integrations.ts";
import type { SetupSeatState, SetupToolState } from "~/protocol/types.ts";
import {
  disconnectLabel,
  FindingSubjects,
  HELD_BY_A_FAULT,
  stuckDisconnecting,
} from "./catalogue.tsx";
import { CATALOG, type Entry } from "./entries.ts";
import { BUCKET_WORDS, STORIES, deriveTool, type ToolInputs } from "./model.ts";
import { IssueRow } from "./parts.tsx";

afterEach(cleanup);

/** A tool of several surfaces, in the engine's grouping: where its accounts are made, then its two products. */
const acme: Entry = {
  key: "acme",
  name: "Acme",
  description: "Customers and pages.",
  vendor: "ssh",
  surfaces: [
    { key: "acme", name: "Organization" },
    { key: "acme_crm", name: "Acme CRM" },
    { key: "acme_wiki", name: "Acme Wiki" },
  ],
};

function rowsOf(...rows: IntegrationRow[]): Map<string, IntegrationRow> {
  return new Map(rows.map((r) => [r.key, r]));
}

function rolled(
  key: string,
  state: IntegrationToolState,
  label: string,
  reason = "",
): IntegrationTool[] {
  return [{ key, surfaces: [key], state, label, reason, unused: false }];
}

function listing(key: string, over: Partial<SetupToolState> = {}): SetupToolState {
  return {
    key,
    configured: true,
    enabled: true,
    satisfied: true,
    agents_waiting: [],
    requirements: [],
    ...over,
  };
}

function inputs(over: Partial<ToolInputs>): ToolInputs {
  return {
    rows: new Map(),
    rollups: undefined,
    setup: new Map(),
    guarded: false,
    trafficKnown: true,
    seatOf: () => undefined,
    avatarOf: () => null,
    ...over,
  };
}

// EVERY APP SAYS WHAT CONNECTING IT GIVES. A card with no story opens on an
// empty "Your agents can" and an empty "Each agent", which reads as an app
// that does nothing. Mutation: drop SSH's story and this goes red.
test("every app in the catalogue says what agents do there and how each gets in", () => {
  for (const { key } of CATALOG) {
    const story = STORIES[key];
    expect(story, key).toBeDefined();
    expect(story!.does.length, key).toBeGreaterThan(0);
    expect(story!.identity, key).not.toBe("");
  }
  expect(
    deriveTool(
      CATALOG.find((e) => e.key === "ssh")!,
      inputs({}),
    ).story,
  ).toBe(STORIES.ssh);
});

// A WORKING TOOL RAISES NOTHING. Two surfaces at ready, the roll-up connected:
// a page that found something to say here would be reporting the weather.
test("a working tool raises no issue and reads as connected", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf(
        { key: "acme_crm", configured: true, inbound: 4, reconcile: { phase: "ready" } },
        { key: "acme_wiki", configured: true, inbound: 1, reconcile: { phase: "ready" } },
      ),
      rollups: rolled("acme", "connected", "Connected"),
    }),
  );
  expect(tool.issues).toEqual([]);
  expect(tool.bucket).toBe("ready");
});

// A FAULTED SURFACE SAYS WHAT IS WRONG AND WHICH SURFACE IT IS. The roll-up
// is the least ready surface, so a tool with two has two answers, and the
// row's own fact (a secret that did not resolve) is said whether or not the
// loop raised a finding about it. Mutation: drop `surfaceIssues` and the
// issue list is empty.
test("a surface's own fault is an issue naming the surface", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf(
        { key: "acme_crm", configured: true, reconcile: { phase: "ready" } },
        {
          key: "acme_wiki",
          configured: true,
          secret_usable: false,
          reconcile: { phase: "degraded", detail: "the webhook secret did not resolve" },
        },
      ),
      rollups: rolled("acme", "attention", "Action required"),
    }),
  );
  expect(tool.issues.map((i) => [i.surface, i.tone, i.owner, i.fix?.intent])).toEqual([
    ["Acme Wiki", "danger", "you", "continue"],
  ]);
  expect(tool.issues[0]!.problem).toMatch(/^A secret Acme Wiki needs is not set/);
  expect(tool.bucket).toBe("attention");
});

// THE ENGINE'S WORD THAT A PERSON HAS TO ACT STANDS with no reason beside it: the sidebar
// counts the app. Mutation: call it "Setting up", which asks nobody.
test("an app the engine says waits for a person says so without a reason too", () => {
  const rows = rowsOf({ key: "acme_crm", configured: true, reconcile: { phase: "degraded" } });
  const as = (state: IntegrationToolState) =>
    deriveTool(acme, inputs({ rows, rollups: rolled("acme", state, "Action needed") }));
  expect(as("attention").issues).toEqual([]);
  expect(as("attention").bucket).toBe("attention");
  expect(as("not_connected").bucket).toBe("working");
  // NOR IS ONE THAT NOBODY SIGNS IN AT YET said to work. Mutation: call it connected.
  const rollups = rolled("acme", "connected", "No agent on it").map((t) => ({
    ...t,
    unused: true,
  }));
  expect(deriveTool(acme, inputs({ rows, rollups })).bucket).toBe("unused");
});

// AND NOT TWICE: where the loop raised the finding itself, its words stand.
test("a fault the loop already raised is said once, in the loop's words", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        secret_usable: false,
        reconcile: {
          phase: "unconfigured",
          findings: [
            { kind: "credential_missing", detail: "no API key is set", phase: "unconfigured" },
          ],
        },
      }),
    }),
  );
  expect(tool.issues.map((i) => i.problem)).toEqual(["No API key is set."]);
});

// AN ADDRESS THAT MOVED AND A ROUTE TO NOBODY are faults of the edge the row
// states: the first with what to do, the second as the fact it is, since no
// setting moves whether this engine routes an app's deliveries.
test("a moved address says what to do, and a delivery that reaches nobody is said", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        endpoint_current: false,
        routes: false,
        reconcile: { phase: "ready" },
      }),
    }),
  );
  expect(tool.issues.map((i) => [i.problem, i.remedy, i.fix])).toEqual([
    [
      "Acme CRM delivers to an old address, so its deliveries are lost.",
      "Set the address at Acme CRM to the engine's, at the foot of the list.",
      undefined,
    ],
    ["Acme CRM deliveries arrive but reach no agent.", undefined, undefined],
  ]);
});

// A PASS THAT FAILED WITH NOTHING TO SHOW FOR IT is still a failed pass, and
// the next move is the loop's own retry.
test("a failed pass is reported as a failed pass, owed by Crewlet", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: { phase: "degraded", last_error: "the Acme CRM API timed out" },
      }),
    }),
  );
  expect(tool.issues.map((i) => [i.problem, i.owner])).toEqual([
    ["The last check of Acme CRM failed: the Acme CRM API timed out.", "crewlet"],
  ]);
});

// WHERE THE ENGINE KNOWS WHAT THE FAULT COMES TO, that is the problem, and the fault its
// detail. Mutation: say the fault, a request's whole line, as the problem.
test("a fault the engine has words for is said in them, word for word beside", () => {
  const last_error = 'Get "https://acme.example.com/me": dial tcp: connection refused';
  const last_problem = "Acme CRM could not be reached: the connection was refused or timed out.";
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: { phase: "activating", last_error, last_problem },
      }),
    }),
  );
  expect(tool.issues.map((i) => [i.problem, i.said, i.owner])).toEqual([
    [last_problem, last_error, "crewlet"],
  ]);
});

// WHAT HOLDS A DISCONNECT IS SAID IN THOSE WORDS TOO, in the question as on the page, and
// without them as no more than is known: no check failed, and the engine's own line is a
// detail. Mutation: hand the question the fault.
test("a held disconnect is told in a person's words", () => {
  const last_error = "engine: acme_crm teardown: read the ledger: it is away";
  const last_problem =
    "Acme CRM's webhook is still there: Acme CRM refused the key. Enter a new one, then disconnect again.";
  for (const [reconcile, problem, asked] of [
    [{ last_error, last_problem }, last_problem, last_problem],
    [{ last_error }, "Disconnecting Acme CRM hasn’t finished yet.", HELD_BY_A_FAULT],
  ] as const) {
    const rows = rowsOf({
      key: "acme_crm",
      configured: true,
      reconcile: {
        phase: "disconnecting",
        disconnecting: true,
        teardown_held_by: "vendor",
        ...reconcile,
      },
    });
    expect(deriveTool(acme, inputs({ rows })).issues.map((i) => [i.problem, i.said])).toEqual([
      [problem, last_error],
    ]);
    expect(stuckDisconnecting(acme, rows)).toBe(asked);
  }
});

// THE DISCONNECT ASKS A PERSON TO WAIT until the app no longer shows Disconnecting, so
// the app shows it, whatever else was still open there. Mutation: call it "Setting up".
test("an app being taken away says so, unless the settings hold it", () => {
  const standsAs = (over: Partial<ReconcileStatus>) =>
    BUCKET_WORDS[
      deriveTool(
        acme,
        inputs({
          rows: rowsOf(
            { key: "acme_crm", configured: true, reconcile: { phase: "activating", ...over } },
            { key: "acme_wiki", configured: true, reconcile: { phase: "ready" } },
          ),
        }),
      ).bucket
    ].label;
  expect(standsAs({ disconnecting: true })).toBe("Disconnecting");
  expect(standsAs({ disconnecting: true, last_error: "401", teardown_held_by: "vendor" })).toBe(
    "Disconnecting",
  );
  expect(
    standsAs({ disconnecting: true, last_error: "refused", teardown_held_by: "settings" }),
  ).toBe("Needs attention");
});

// A DISCONNECT UNDER WAY ISN'T ASKED FOR AGAIN, and one that is held keeps its way out.
// Mutation: leave the button whatever the app is doing, or take it from a held one.
test("the button to disconnect goes with what the disconnect is doing", () => {
  const going = { phase: "disconnecting", disconnecting: true };
  const label = (crm: ReconcileStatus, ...others: IntegrationRow[]) =>
    disconnectLabel(acme, rowsOf({ key: "acme_crm", configured: true, reconcile: crm }, ...others));
  expect(label({ phase: "ready" })).toBe("Disconnect");
  expect(label(going)).toBe("");
  expect(label({ ...going, last_error: "401", teardown_held_by: "vendor" })).toBe(
    "Disconnect anyway",
  );
  expect(label({ ...going, last_error: "refused", teardown_held_by: "settings" })).toBe(
    "Disconnect again",
  );
  const wiki = { key: "acme_wiki", configured: true };
  expect(label(going, { ...wiki, reconcile: { phase: "ready" } })).toBe("Disconnect");
  expect(label(going, { ...wiki, reconcile: going })).toBe("");
});

// NOTHING IS BEING SET UP while an app gives no answer, on a first connection too. What a
// person owes and a disconnect come before it. Mutation: call it "Setting up".
test("an app that gives no answer can't be reached", () => {
  const standsAs = (over: Partial<ReconcileStatus>, row: Partial<IntegrationRow> = {}) =>
    BUCKET_WORDS[
      deriveTool(
        acme,
        inputs({
          rows: rowsOf({
            key: "acme_crm",
            configured: true,
            reconcile: { phase: "activating", last_error: "dial tcp", ...over },
            ...row,
          }),
        }),
      ).bucket
    ].label;
  expect(standsAs({ unreached: true })).toBe("Can't be reached");
  expect(standsAs({ unreached: false })).toBe("Setting up");
  // One that was through once is not set up again by a fault.
  expect(standsAs({ settled_at: "2026-12-29T10:00:00Z" })).toBe("Trying again");
  expect(standsAs({ unreached: true, disconnecting: true })).toBe("Disconnecting");
  expect(standsAs({ unreached: true }, { secret_usable: false })).toBe("Needs attention");
});

// A KEY AMONG SEVERAL IS REPLACED WHERE IT IS HELD: a finding that names the setting of one
// offers what a refused credential does, and the form knows which field it is. Mutation:
// offer it for a refused credential alone.
test("a finding about one key offers to replace that key", () => {
  const config_path = "integrations.acme_crm.settings.read_key";
  const found = (subject: string) => ({
    kind: "grant_short",
    phase: "degraded",
    actor: "admin",
    subject,
    detail: "Acme CRM refused the read key",
  });
  const tool = deriveTool(
    acme,
    inputs({
      setup: new Map([
        [
          "acme_crm",
          listing("acme_crm", {
            requirements: [
              {
                field: "read_key",
                label: "Read key",
                kind: "secret",
                config_path,
                required: false,
                present: true,
              },
            ],
          }),
        ],
      ]),
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: "degraded",
          findings: [found(config_path), found("integrations.acme_crm")],
        },
      }),
    }),
  );
  expect(tool.issues.map((i) => [i.fix?.intent, i.keyAt])).toEqual([
    ["rotate", config_path],
    [undefined, undefined],
  ]);
});

// A FINDING THE ENGINE WILL NOT ACT ON LINKS TO THE APP BY NAME, and one the
// operator owns with no address carries no place to go.
test("a finding with an address at the app links there by the app's name", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: "awaiting_admin",
          actor: "admin",
          findings: [
            {
              kind: "approval_required",
              detail: "the app is waiting on a site admin",
              action_url: "https://acme.example.com/admin",
              phase: "awaiting_admin",
            },
            {
              kind: "approval_required",
              detail: "a scope is not granted",
              phase: "awaiting_admin",
            },
          ],
        },
      }),
    }),
  );
  expect(tool.issues.map((i) => i.external)).toEqual(["https://acme.example.com/admin", undefined]);
});

// AN ADVISORY IS SAID AND NEVER RAISED: it leaves the agent ready and the
// tool working. A kind or phase this build does not know is the opposite, a
// fault, since "cannot say" must never read as fine.
test("an advisory is a note, and a finding this build does not know un-readies its agent", () => {
  const seat: SetupSeatState = { handle: "cto", name: "CTO", requirements: [], satisfied: true };
  const at = (findings: ReconcileFinding[]) =>
    deriveTool(
      acme,
      inputs({
        rows: rowsOf({
          key: "acme_crm",
          configured: true,
          reconcile: { phase: "ready", findings },
        }),
        setup: new Map([["acme_crm", listing("acme_crm", { seats: [seat] })]]),
        seatOf: (h) =>
          h === "cto" ? { name: "CTO", kind: "agent", avatar: undefined } : undefined,
      }),
    );

  const advised = at([{ kind: "grant_wider", subject: "cto", detail: "wider", phase: "ready" }]);
  expect(advised.issues).toEqual([]);
  expect(advised.notes.map((n) => [n.kind, n.agents.map((a) => a.name)])).toEqual([
    ["grant_wider", ["CTO"]],
  ]);
  expect(advised.seats.map((s) => s.status)).toEqual(["ready"]);

  const unknown = at([
    { kind: "warp_misaligned", subject: "cto", detail: "odd", phase: "warping" },
  ]);
  expect(unknown.issues.map((i) => i.subjects)).toEqual([["cto"]]);
  expect(unknown.seats.map((s) => s.status)).not.toEqual(["ready"]);
});

// ONE AGENT, ONE LINE, however many surfaces report on it.
test("an agent is listed once however many surfaces report it", () => {
  const seat: SetupSeatState = { handle: "ana", name: "Ana", requirements: [], satisfied: true };
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf(
        { key: "acme_crm", configured: true, reconcile: { phase: "ready" } },
        { key: "acme_wiki", configured: true, reconcile: { phase: "ready" } },
      ),
      setup: new Map([
        ["acme_crm", listing("acme_crm", { seats: [seat] })],
        ["acme_wiki", listing("acme_wiki", { seats: [seat] })],
      ]),
    }),
  );
  expect(tool.seats.map((s) => s.handle)).toEqual(["ana"]);
});

// A TOOL'S DELIVERIES ARE ITS SURFACES' SUM, each once, and none at all where
// the node could not read its event log.
test("a tool's deliveries sum its surfaces once each, and only where counted", () => {
  const rows = rowsOf(
    { key: "acme_crm", configured: true, inbound: 4 },
    { key: "acme_wiki", configured: true, inbound: 2 },
  );
  expect(deriveTool(acme, inputs({ rows })).delivered).toBe(6);
  expect(deriveTool(acme, inputs({ rows, trafficKnown: false })).delivered).toBe(null);
});

// --- laying an issue out ----------------------------------------------------- //

const issueTool = () =>
  deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: "awaiting_admin",
          actor: "admin",
          findings: [
            {
              kind: "approval_required",
              subject: "agents without an account",
              detail: "4 agents have no account of their own",
              remedy: "Free a seat on the CRM licence for each.",
              subjects: ["sre-lead", "cs-lead", "swe", "pm"],
              phase: "awaiting_admin",
            },
          ],
        },
      }),
      setup: new Map([["acme_crm", listing("acme_crm")]]),
    }),
  );

// THE PROBLEM, WHAT IT IS ABOUT AND THE REMEDY ARE SEPARATE PARTS, never one
// paragraph: measured as one line, a problem, a name, an instruction and a
// disclosure summary ran together at one weight. A WAIT ON A PERSON OFFERS NO
// CONTROL HERE: a button offered for every such wait only opened
// the settings form.
test("an issue lays out its problem, subjects and remedy apart", () => {
  const tool = issueTool();
  const onFix = vi.fn();
  const { container } = render(<IssueRow tool={tool} issue={tool.issues[0]!} onFix={onFix} />);
  const problem = container.querySelector(".int-issue-problem")!;
  expect(problem.textContent).toBe("4 agents have no account of their own.");
  const subjects = screen.getByRole("list", { name: "what this is about, 4" });
  expect(
    within(subjects)
      .getAllByRole("listitem")
      .map((li) => li.textContent),
  ).toEqual(["sre-lead", "cs-lead", "swe", "pm"]);
  expect(screen.getByText("Free a seat on the CRM licence for each.")).toBeTruthy();
  expect(screen.getByText("Waiting on you")).toBeTruthy();
  expect(screen.queryByRole("button")).toBeNull();
});

// A KEY THE VENDOR REFUSED IS FIXED HERE, by its one control; AND HELD, with
// its reason, where the form behind it cannot open.
test("an issue a control here answers offers it, and holds it where the form cannot open", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: "unconfigured",
          actor: "operator",
          findings: [
            {
              kind: "credential_rejected",
              subject: "integrations.acme.api_key",
              detail: "Acme refused the API key",
              phase: "unconfigured",
            },
          ],
        },
      }),
      setup: new Map([
        [
          "acme_crm",
          listing("acme_crm", {
            requirements: [
              { kind: "secret", config_path: "integrations.acme.api_key" },
            ] as SetupToolState["requirements"],
          }),
        ],
      ]),
    }),
  );
  const onFix = vi.fn();
  render(<IssueRow tool={tool} issue={tool.issues[0]!} onFix={onFix} />);
  fireEvent.click(screen.getByRole("button", { name: "Replace key" }));
  expect(onFix).toHaveBeenCalledWith("rotate");
  cleanup();
  const held = { ...tool, blocked: "Reading the setup state needs Admin." };
  render(<IssueRow tool={held} issue={tool.issues[0]!} onFix={onFix} />);
  fireEvent.click(screen.getByRole("button", { name: "Replace key" }));
  expect(onFix).toHaveBeenCalledTimes(1);
  cleanup();
  render(
    <IssueRow
      tool={tool}
      issue={tool.issues[0]!}
      onFix={onFix}
      held={() => "Managed by gitops."}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Replace key" }));
  expect(onFix).toHaveBeenCalledTimes(1);
});

// WHAT IS PUT RIGHT AT ANOTHER CONNECTION LEADS THERE: a product rests on its base, whose
// page asks for what is missing or refused, and nothing on the product's own page answers it.
// Mutation: offer the product's own Replace key, or its own page.
test.each([
  ["credential_missing", "Nobody is signed in"],
  ["credential_rejected", "Crewlet can't sign in to Acme Cloud"],
])("a %s of the connection it rests on opens that one's page", (kind, title) => {
  const product: Entry = {
    key: "acme_ads",
    name: "Acme Ads",
    description: "",
    module: {
      name: "acme_cloud",
      product: "ads",
      base: "acme_cloud",
      category: "advertising",
      logo: "",
      asks: false,
      spend: null,
    },
    surfaces: [{ key: "acme_ads", name: "Acme Ads" }],
  };
  const about = (subject: string) =>
    deriveTool(
      product,
      inputs({
        rows: rowsOf(
          { key: "acme_cloud", title: "Acme Cloud", configured: true },
          {
            key: "acme_ads",
            configured: true,
            reconcile: {
              phase: "unconfigured",
              actor: "operator",
              findings: [
                {
                  kind,
                  subject,
                  title,
                  detail: "Acme Ads does not work until somebody signs in there for the company",
                  remedy: "Give the Client ID on Acme Cloud's page first",
                  phase: "unconfigured",
                },
              ],
            },
          },
        ),
        setup: new Map([["acme_ads", listing("acme_ads")]]),
      }),
    );
  const show = (tool: ReturnType<typeof about>) =>
    render(
      <Router>
        <IssueRow
          tool={tool}
          issue={tool.issues[0]!}
          onFix={() => {}}
          go="#/company/integrations/acme_ads"
        />
      </Router>,
    );
  show(about("integrations.acme_cloud"));
  expect(screen.getByRole("link", { name: "Open Acme Cloud" }).getAttribute("href")).toBe(
    "#/company/integrations/acme_cloud",
  );
  expect(screen.queryByRole("button")).toBeNull();
  cleanup();
  show(about("integrations.acme_ads"));
  expect(screen.queryByRole("link", { name: "Open Acme Cloud" })).toBeNull();
});

// WHAT SOMEBODY SIGNED IN FOR IS NEVER REPLACED: there is nothing to paste, so what is
// missing, ended, refused, ends soon or allows too little leads to the form's own button, and
// the page's head offers no key. A key that was pasted keeps Replace key.
// Mutation: choose by the finding's kind alone.
type Row = Partial<SetupToolState["requirements"][number]>;
const CONSENT: Row = { field: "token", label: "Sign in", kind: "consent", config_path: "" };
const KEY: Row = {
  field: "key",
  label: "Key",
  kind: "secret",
  config_path: "integrations.acme_crm.settings.key",
};
const AT_FORM = { label: "Sign in", intent: "signin" };
const AGAIN = { label: "Sign in again", intent: "signin" };
const NEW_KEY = { label: "Replace key", intent: "rotate" };
const SETTINGS = { label: "Open settings", intent: "settings" };
// THE PHASE IS THE ENGINE'S for the kind (`FindingKind.Verdict`): what ends soon works today.
const phaseOf = (kind?: string) => (kind === "credential_expiring" ? "ready" : "unconfigured");
const answers = (finding: Partial<ReconcileFinding>, rows: Row[]) =>
  deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: phaseOf(finding.kind),
          actor: "operator",
          findings: [{ detail: "x", phase: phaseOf(finding.kind), ...finding } as ReconcileFinding],
        },
      }),
      rollups: rolled("acme", "attention", "Action required"),
      setup: new Map([
        [
          "acme_crm",
          listing("acme_crm", {
            requirements: rows.map((r) => ({
              hint: [],
              required: true,
              present: true,
              resolved: true,
              ...r,
            })) as SetupToolState["requirements"],
          }),
        ],
      ]),
    }),
  );
const HERE = "integrations.acme_crm";
test.each([
  ["nobody signed in", "credential_missing", `${HERE}.token`, AT_FORM],
  ["it ended or was refused", "credential_rejected", `${HERE}.token`, AGAIN],
  ["it ends soon", "credential_expiring", `${HERE}.token`, AGAIN],
  ["it allows too little", "grant_short", `${HERE}.token`, AGAIN],
])("where %s, the finding leads to the form's sign-in", (_state, kind, subject, fix) => {
  const tool = answers({ kind, subject }, [CONSENT, KEY]);
  expect(tool.issues.map((i) => i.fix)).toEqual([fix]);
  expect(tool.notes).toEqual([]);
  expect(tool.action.kind).toBe("manage");
});

// A KEY ABOUT TO END is a person's to replace before it does, said once: the page's own words
// for a tool that needs one offered "Finish setup" for it, and its note stood below.
// Mutation: leave credential_expiring to the notes.
test.each([
  ["a pasted key", `${HERE}.settings.key`, NEW_KEY],
  ["the connection's", HERE, NEW_KEY],
  ["an agent's own", "sre", undefined],
])("%s that ends soon is one issue, with what answers it", (_what, subject, fix) => {
  const ends = { detail: "it ends on 4 January", remedy: "make another" };
  const tool = answers({ kind: "credential_expiring", subject, ...ends }, [KEY]);
  expect(tool.issues).toHaveLength(1);
  expect(tool.issues[0]).toMatchObject({
    problem: "It ends on 4 January.",
    remedy: "Make another.",
    tone: "warning",
  });
  expect(tool.issues[0]!.fix).toEqual(fix);
  expect(tool.notes).toEqual([]);
});

// "FINISH SETUP" IS FOR A SETUP THAT IS NOT: where the engine says that a person has to act
// and no finding says for what, one with every answer in it has nothing to finish.
// Mutation: offer it whenever the roll-up needs a person.
test.each([
  [false, { label: "Finish setup", intent: "continue" }],
  [true, undefined],
])("with no finding to go by and satisfied %s, the way on is the setup's", (satisfied, fix) => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({ key: "acme_crm", configured: true, reconcile: { phase: "ready" } }),
      rollups: rolled("acme", "attention", "Expiring", "a credential ends soon"),
      setup: new Map([["acme_crm", listing("acme_crm", { satisfied })]]),
    }),
  );
  expect(tool.issues.map((i) => i.problem)).toEqual(["A credential ends soon."]);
  expect(tool.issues[0]!.fix).toEqual(fix);
});

// WHAT COMES BEFORE IT IS SAID BESIDE THE BUTTON, so the finding has the one way there.
test("a sign-in that waits for something leads to the form's row all the same", () => {
  const waits: Row = { ...CONSENT, before: "Save the client ID first" };
  const tool = answers({ kind: "credential_missing", subject: `${HERE}.token` }, [waits]);
  expect(tool.issues[0]?.fix).toEqual(AT_FORM);
});

// ONE THAT NAMES THE CONNECTION AS A WHOLE is about what it can't do without, as the form has it.
test.each([
  ["a pasted key by its setting", `${HERE}.settings.key`, [CONSENT, KEY], NEW_KEY, "rotate"],
  ["a connection with a key", HERE, [KEY], NEW_KEY, "rotate"],
  ["one with a sign-in alone", HERE, [CONSENT], AGAIN, "manage"],
  ["one whose key is beside the point", HERE, [{ ...KEY, required: false }], SETTINGS, "manage"],
  ["one whose key Crewlet made", HERE, [{ ...KEY, mintable: true }], SETTINGS, "manage"],
  ["one whose sign-in is", HERE, [{ ...CONSENT, required: false }], SETTINGS, "manage"],
  ["an agent's own key", "sre", [KEY], undefined, "manage"],
  ["the connection it rests on", "integrations.acme_cloud", [KEY], undefined, "manage"],
  ["a form that was not read", HERE, [], undefined, "manage"],
])("a refusal of %s offers what answers it", (_what, subject, rows, fix, action) => {
  const tool = answers({ kind: "credential_rejected", subject }, rows);
  expect(tool.issues[0]?.fix).toEqual(fix);
  expect(tool.action.kind).toBe(action);
});

// AND WHERE THE ENGINE'S WORDS ARE CUT the page's own say nothing of a key either.
test("a sign-in without the engine's words is not called a key", () => {
  const [issue] = answers({ kind: "credential_rejected", subject: `${HERE}.token`, detail: "" }, [
    CONSENT,
  ]).issues;
  expect(issue!.problem).toBe("The company's sign-in was refused.");
  expect(issue!.remedy).toBeUndefined();
});

// AN AGENT'S OWN WAIT IS ITS ROW'S: the engine marks it `seat`, so the issue
// says so for the app's page to leave it there, and it offers no control of
// its own, whatever the vendor.
test("an agent's own wait is marked as its row's, with no control of its own", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: "awaiting_admin",
          actor: "admin",
          findings: [
            {
              kind: "approval_required",
              subject: "sre",
              detail: "Give SRE's account a seat on the CRM licence",
              action_url: "https://admin.example.com/acme",
              phase: "awaiting_admin",
              seat: true,
            },
          ],
        },
      }),
      setup: new Map([["acme_crm", listing("acme_crm")]]),
    }),
  );
  expect(tool.issues).toHaveLength(1);
  expect(tool.issues[0]!.seat).toBe(true);
  expect(tool.issues[0]!.fix).toBeUndefined();
  expect(tool.bucket).toBe("attention");
});

// A ROW IN A LIST ACROSS APPS SENDS THE READER TO THE APP rather than fixing
// it in a page that is not the app's.
test("an issue listed across apps names its app and links to its page", () => {
  const tool = issueTool();
  render(
    <Router>
      <IssueRow tool={tool} issue={tool.issues[0]!} showTool go="#/company/integrations/acme" />
    </Router>,
  );
  // THE APP ONCE, under the sentence and never in it: a lead of "Acme: "
  // ahead of a finding that named it read "Acme: Acme: ...".
  expect(document.querySelector(".int-issue-meta")?.textContent?.trim()).toBe(
    "Waiting on you·Acme",
  );
  expect(document.querySelector(".int-issue-problem")?.textContent).toBe(
    "4 agents have no account of their own.",
  );
  expect(document.querySelector(".int-issue-mark")).not.toBeNull();
  expect(screen.getByRole("link", { name: "Open Acme" }).getAttribute("href")).toBe(
    "#/company/integrations/acme",
  );
  expect(screen.queryByRole("button")).toBeNull();
});

// THE AGENTS BY THE CHART'S NAMES, each linking to its page, and what the
// chart does not have as the subject the engine named.
test("an issue names its agents as the chart does, and keeps the rest as said", () => {
  const tool = deriveTool(
    acme,
    inputs({
      rows: rowsOf({
        key: "acme_crm",
        configured: true,
        reconcile: {
          phase: "awaiting_admin",
          actor: "admin",
          findings: [
            {
              kind: "approval_required",
              subjects: ["sre", "acme/infra"],
              detail: "Give SRE's account a seat on the CRM licence",
              action_url: "https://admin.example.com/acme",
              phase: "awaiting_admin",
            },
          ],
        },
      }),
      seatOf: (h) =>
        h === "sre"
          ? { name: "Site Reliability Engineer", kind: "agent", avatar: undefined }
          : undefined,
    }),
  );
  const issue = tool.issues[0]!;
  expect(issue.agents).toEqual([
    { handle: "sre", name: "Site Reliability Engineer", kind: "agent" },
  ]);
  render(
    <Router>
      <IssueRow tool={tool} issue={issue} showTool go="#/company/integrations/acme" />
    </Router>,
  );
  const agents = screen.getByRole("group", { name: "agents, 1" });
  expect(within(agents).getByRole("link").getAttribute("href")).toBe("#/company/org/seats/sre");
  expect(agents.textContent).toContain("Site Reliability Engineer");
  const rest = screen.getByRole("list", { name: "what this is about, 1" });
  expect(rest.textContent).toBe("acme/infra");
  // THE BUTTON SAYS THE FIX, at the vendor where only the vendor takes it.
  expect(screen.getByRole("link", { name: /Fix on Acme/ }).getAttribute("href")).toBe(
    "https://admin.example.com/acme",
  );
});

// A LONG LIST EXPANDS IN PLACE: the rest are folded for width rather than
// secrecy, and the long case is a list somebody is working through.
test("a long subject list folds to a count that expands", () => {
  const many = Array.from({ length: 12 }, (_, i) => `agent-${i}@agents.test.invalid`);
  render(<FindingSubjects subjects={many} />);
  const last = "agent-11@agents.test.invalid";
  expect(screen.queryByText(last)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: /\+6 more/ }));
  expect(screen.getByText(last)).toBeTruthy();
});

// AND ONE SUBJECT IS SHOWN, never a count of one behind a click.
test("one subject is shown, not hidden behind a count", () => {
  render(<FindingSubjects subjects={["sre-lead"]} />);
  expect(screen.getByText("sre-lead")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /more/ })).toBeNull();
});
