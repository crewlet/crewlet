/**
 * The add and edit wizard: what it sends the engine at each step, in what
 * order a save writes, and where the engine's answers land.
 */

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import type { McpCatalogueEntry, McpCheckAnswer, McpCheckedTool } from "~/contract/mcp.ts";
import { Router } from "~/app/router.tsx";
import { RestError, Store } from "~/protocol/index.ts";
import { TestClient } from "~/test/client.tsx";
import { afterMicrotasks } from "~/test/settle.ts";
import {
  createEntity,
  dryRunCreate,
  dryRunEntity,
  putEntity,
  readEntity,
} from "~/protocol/configWrite.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { readCatalogue, storeValue, testDraft } from "../api.ts";
import { MCP_ORG, mcpData } from "../testkit.ts";
import { ServerWizard, type Saved } from "./ServerWizard.tsx";

const LINEAR: McpCatalogueEntry = {
  id: "linear",
  name: "linear",
  title: "Linear",
  vendor: "linear",
  description: "Issues and projects.",
  transport: "http",
  url: "https://mcp.linear.app/mcp",
  command: "",
  args: [],
  headers: [
    {
      name: "Authorization",
      description: "",
      required: true,
      secret: true,
      value: "",
      format: "Bearer <API key>",
    },
  ],
  env: [],
  tool_prefix: "",
  tool_annotations: {},
  auth: ["oauth", "headers"],
  oauth_client: "cimd",
  prerequisite: "",
  docs: "",
  read_at: "2026-11-01",
  package: "",
  release: "",
  community: false,
  publisher: "",
  version: "",
  updated_at: null,
};

/** Sentry, which the company does not run yet: what the add tests pick. */
const SENTRY: McpCatalogueEntry = {
  ...LINEAR,
  id: "sentry",
  name: "sentry",
  title: "Sentry",
  vendor: "sentry",
  description: "Errors and issues.",
  url: "https://mcp.sentry.dev/mcp",
};

const PASSED: McpCheckAnswer = {
  server: "linear",
  seat: "",
  draft: true,
  at: "2026-11-01T12:00:00Z",
  by: "jane.doe",
  node: "node-a",
  ok: true,
  nodes: [
    {
      node: "node-a",
      answered: true,
      reason: "",
      ok: true,
      steps: [{ stage: "list", state: "passed", took_ms: 30, detail: "2 tools" }],
      failure: null,
      server_info: { name: "linear-mcp", version: "2.1.0", protocol: "2026-07-28" },
      tools: 2,
      refused: 0,
      took_ms: 120,
    },
  ],
  server_info: { name: "linear-mcp", version: "2.1.0", protocol: "2026-07-28" },
  tools: [],
  warnings: [],
};

/** A test the server refused: a 401 to the credential it was sent. */
const FAILED: McpCheckAnswer = {
  ...PASSED,
  ok: false,
  nodes: [
    {
      ...PASSED.nodes[0]!,
      ok: false,
      failure: { class: "credential_rejected", said: "401 Unauthorized" },
      tools: 0,
    },
  ],
};

const STORED = {
  kind: "ok" as const,
  status: 200,
  value: {
    server: "linear",
    key: "Authorization",
    seat: "",
    variable: "MCP_LINEAR_AUTHORIZATION",
    tested: true,
    check: PASSED,
    pointed: true,
    reload: { revision_id: "r3", epoch: 4 },
    values: [],
  },
};

const VALID = { kind: "valid" as const, baseRevisionId: "r1", warnings: [], derived: null };
const SAVED = { kind: "saved" as const, revisionId: "r2", epoch: 3, warnings: [], derived: null };

vi.mock("../api.ts", async (actual) => ({
  ...(await actual<typeof import("../api.ts")>()),
  readCatalogue: vi.fn(async () => ({
    reading: "admin",
    curated: [LINEAR, SENTRY],
    community: [],
    registry: "",
    reason: "",
    left_out: 0,
  })),
  testDraft: vi.fn(async () => ({ kind: "ok", status: 200, value: PASSED })),
  testServer: vi.fn(async () => ({ kind: "ok", status: 200, value: PASSED })),
  storeValue: vi.fn(),
}));
vi.mock("~/protocol/configWrite.ts", async (actual) => ({
  ...(await actual<typeof import("~/protocol/configWrite.ts")>()),
  dryRunCreate: vi.fn(),
  dryRunEntity: vi.fn(),
  createEntity: vi.fn(),
  putEntity: vi.fn(),
  getEntity: vi.fn(async () => ({
    kind: "entity",
    entity: { name: "linear" },
    etag: '"entry-r2"',
  })),
  readEntity: vi.fn(async () => ({
    kind: "entity",
    entity: { name: "linear" },
    etag: '"entry-r2"',
  })),
}));

const onSaved = vi.fn();

function mount(
  saved: Saved | null = null,
  start: Parameters<typeof ServerWizard>[0]["start"] = null,
) {
  // THE CHART the grant picker lists, as the store holds it.
  const store = new Store();
  store.applyOrg(MCP_ORG as never);
  render(
    <TestClient store={store}>
      <ToastProvider>
        <LayerHost>
          <Router>
            <ServerWizard
              data={mcpData("admin")}
              saved={saved}
              start={start}
              onClose={() => {}}
              onSaved={onSaved}
            />
          </Router>
        </LayerHost>
      </ToastProvider>
    </TestClient>,
  );
}

/** Every stub's answer has landed, and what it drew (`test/settle.ts`). */
const settle = afterMicrotasks;

const press = async (name: string) => {
  fireEvent.click(screen.getByRole("button", { name }));
  await settle();
};

/** Sentry from the catalogue, signed in to with a header, its token typed, walked to the review. */
async function walkSentry() {
  mount();
  await settle();
  // WHAT THE COMPANY RUNS stands apart as added, never offered twice.
  expect(screen.queryByRole("radio", { name: /Linear/ })).toBeNull();
  expect(screen.getByRole("link", { name: "Open Linear" })).toBeDefined();
  fireEvent.click(screen.getByRole("radio", { name: /Sentry/ }));
  await press("Continue"); // Name
  await press("Continue"); // Connection
  await press("Continue"); // Sign-in
  fireEvent.click(screen.getByRole("radio", { name: /^Header/ }));
  fireEvent.change(screen.getByLabelText("Value for Authorization"), {
    target: { value: "  Bearer sntrys_not_real " },
  });
  await press("Continue"); // Who gets it
  await press("Continue"); // Tool approvals, which lists the tools
  await press("Continue"); // Test
  await press("Continue"); // Review
}

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(dryRunCreate).mockResolvedValue(VALID);
  vi.mocked(dryRunEntity).mockResolvedValue(VALID);
  vi.mocked(createEntity).mockResolvedValue(SAVED);
  vi.mocked(putEntity).mockResolvedValue(SAVED);
  vi.mocked(storeValue).mockResolvedValue(STORED);
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

// A CATALOGUE THAT COULD NOT BE READ says why in the engine's words, and who
// answered where the engine did not ([RestError.unanswered]). Mutation: word
// it from the body alone, as the step did, and the gateway's detail reads as
// the engine's.
test.each([
  [
    "a gateway's",
    new RestError(502, { error: "bad_gateway", detail: "upstream connect error" }),
    "Something in front of the engine answered 502.",
  ],
  [
    "the engine's",
    new RestError(503, { error: "unavailable", message: "Can't answer right now." }, null, true),
    "Can't answer right now.",
  ],
])("a catalogue %s answer refused says who refused it", async (_whose, err, said) => {
  vi.mocked(readCatalogue).mockRejectedValueOnce(err);
  mount();
  await settle();
  expect(screen.getByText("The catalogue could not be read")).toBeDefined();
  expect(screen.getByText(said)).toBeDefined();
  expect(screen.queryByText(/upstream connect error/)).toBeNull();
});

// THE TEST IS THE DRAFT WITH ITS TYPED VALUES, AND THE SAVE IS ENTRY THEN
// VALUE: the entry is written with no value in it, and the value is stored
// write-only, tested, through its own route. Mutation: carry the value in
// the entry, or skip the value's test, and this is red.
test("a server added from the catalogue is tested with its value, written, then its value stored", async () => {
  await walkSentry();
  expect(readCatalogue).toHaveBeenCalledWith("", expect.anything());
  expect(testDraft).toHaveBeenCalledWith(
    expect.objectContaining({ name: "sentry", url: "https://mcp.sentry.dev/mcp" }),
    { Authorization: "Bearer sntrys_not_real" },
    "",
  );
  const tested = vi.mocked(testDraft).mock.calls[0]![0];
  expect(tested).not.toHaveProperty("headers");
  expect(screen.getByText("The engine accepts this server")).toBeDefined();
  await press("Add server");
  expect(createEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "sentry",
    {
      name: "sentry",
      transport: "http",
      description: "Errors and issues.",
      url: "https://mcp.sentry.dev/mcp",
    },
    "Added the MCP server sentry",
    expect.anything(),
  );
  expect(storeValue).toHaveBeenCalledWith("sentry", "Authorization", "Bearer sntrys_not_real", {
    test: true,
  });
  expect(onSaved).toHaveBeenCalledWith("sentry", false);
});

// A VALUE THE SERVER REFUSES leaves the entry saved and the wizard open on
// what is left, and a second Save sends only that. Mutation: write the
// entry again on the retry, and this is red.
test("a value refused at save leaves the entry saved, and the retry sends only the value", async () => {
  vi.mocked(storeValue).mockResolvedValueOnce({
    kind: "refused",
    status: 422,
    code: "value_test_failed",
    sentence: "MCP server sentry did not work with this value on node-a. Nothing was stored.",
    body: {
      check: { ...PASSED, ok: false },
      problems: [
        {
          path: "values.Authorization",
          segments: ["values", "Authorization"],
          kind: "invalid",
          message: "The server answered 401.",
        },
      ],
    },
  });
  await walkSentry();
  await press("Add server");
  expect(createEntity).toHaveBeenCalledTimes(1);
  expect(onSaved).not.toHaveBeenCalled();
  expect(screen.getByText("Saved, with a value still to store")).toBeDefined();
  await press("Add server");
  expect(createEntity).toHaveBeenCalledTimes(1);
  expect(putEntity).not.toHaveBeenCalled();
  expect(storeValue).toHaveBeenCalledTimes(2);
  expect(onSaved).toHaveBeenCalledWith("sentry", false);
});

// THE ENGINE DECIDES: its dry run's problem lands on the field it names and
// marks that step, and nothing is saved. Mutation: drop the problem's
// placement, and this is red.
test("an engine problem lands on its field and holds the save", async () => {
  vi.mocked(dryRunCreate).mockResolvedValue({
    kind: "problems",
    problems: [
      {
        path: "mcp_servers[0].url",
        segments: ["mcp_servers", 0, "url"],
        kind: "invalid",
        message: "The address is plain http to a public host: use https.",
      },
    ],
    derived: null,
    code: "",
    hint: "",
  });
  await walkSentry();
  expect(screen.getByText("The engine refused this")).toBeDefined();
  const add = screen.getByRole("button", { name: "Add server" });
  expect(add.hasAttribute("disabled") || add.getAttribute("aria-disabled") === "true").toBe(true);
  fireEvent.click(screen.getByRole("button", { name: /Connection/ }));
  await settle();
  expect(screen.getByText("The address is plain http to a public host: use https.")).toBeDefined();
  expect(createEntity).not.toHaveBeenCalled();
});

// A negative timeout is said under its field at Continue, before the engine sees it.
test("a negative call timeout stops Connection with the reason under its field", async () => {
  mount();
  await settle();
  fireEvent.click(screen.getByRole("radio", { name: /Sentry/ }));
  await press("Continue"); // Name
  await press("Continue"); // Connection
  fireEvent.change(screen.getByLabelText(/Call timeout, in seconds/), { target: { value: "-5" } });
  await press("Continue"); // held on Connection
  const field = screen.getByLabelText(/Call timeout, in seconds/);
  expect(field.getAttribute("aria-invalid")).toBe("true");
  expect(
    screen.getByText(
      "The call timeout is a number of seconds, 0 or more. Leave it empty for the default.",
    ),
  ).toBeDefined();
  expect(dryRunCreate).not.toHaveBeenCalled();
});

// Review changes, on an edit, stops at a step left short rather than asking the engine.
test("Review changes on an edit stops at a negative timeout under its field", async () => {
  const entity = { name: "linear", transport: "http", url: "https://mcp.linear.app/mcp" };
  mount(
    {
      server: mcpData("admin").server("linear")!,
      entity,
      entry: LINEAR,
      signIn: "none",
    },
    "connection",
  );
  await settle();
  fireEvent.change(screen.getByLabelText(/Call timeout, in seconds/), { target: { value: "-5" } });
  await press("Review changes");
  expect(screen.getByLabelText(/Call timeout, in seconds/).getAttribute("aria-invalid")).toBe(
    "true",
  );
  expect(dryRunEntity).not.toHaveBeenCalled();
});

// The engine's words for a person are said in place of its line for an operator.
test("an engine problem with a person's words says those, not the document path", async () => {
  vi.mocked(dryRunCreate).mockResolvedValue({
    kind: "problems",
    problems: [
      {
        path: "mcp_servers[0].request_timeout_seconds",
        segments: ["mcp_servers", 0, "request_timeout_seconds"],
        kind: "out_of_range",
        message:
          "mcp_servers[0].request_timeout_seconds: value out of range: must be 0 (the default) or positive, got -5",
        said: "The call timeout can't be negative. Give a number of seconds, or leave it empty for the default.",
      },
    ],
    derived: null,
    code: "",
    hint: "",
  });
  await walkSentry();
  expect(screen.queryByText(/mcp_servers\[0\]/)).toBeNull();
  expect(screen.getByText(/The call timeout can't be negative/)).toBeDefined();
});

// AN EDIT KEEPS ITS NAME and writes the entry back against the revision it
// lands on, with nothing it does not draw dropped. Mutation: create on an
// edit, or rebuild the entry from the draft alone, and this is red.
test("an edit writes the entry back, every field it does not draw kept", async () => {
  const entity = {
    name: "linear",
    transport: "http",
    url: "https://mcp.linear.app/mcp",
    startup_timeout_seconds: 30,
    headers: { Authorization: "${LINEAR_KEY}" },
  };
  mount(
    {
      server: mcpData("admin").server("linear")!,
      entity,
      entry: LINEAR,
      signIn: "headers",
    },
    "connection",
  );
  await settle();
  expect(screen.queryByRole("button", { name: /Source/ })).toBeNull();
  fireEvent.change(screen.getByLabelText("Tool prefix"), { target: { value: "lin_" } });
  await press("Review changes");
  expect(dryRunEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "linear",
    { ...entity, tool_prefix: "lin_" },
    '"entry-r2"',
    expect.anything(),
  );
  await press("Save changes");
  expect(putEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "linear",
    { ...entity, tool_prefix: "lin_" },
    '"entry-r2"',
    "Edited the MCP server linear",
    expect.anything(),
  );
  expect(createEntity).not.toHaveBeenCalled();
  expect(storeValue).not.toHaveBeenCalled();
});

// REVIEW'S CHECK IS THE SCREEN'S OWN READ, made as Review opens: a read of
// the entry the engine refused naming a wait is made again once it ends, and
// the check runs on what that read answered. Mutation: read the entry once,
// as a press does, and Review says the refusal and checks nothing.
test("an edit's review reads its entry again after the wait the engine named", async () => {
  const { readEntity: actual } = await vi.importActual<typeof import("~/protocol/configWrite.ts")>(
    "~/protocol/configWrite.ts",
  );
  vi.mocked(readEntity).mockImplementationOnce(actual);
  const entity = { name: "linear", transport: "http", url: "https://mcp.linear.app/mcp" };
  let refuse = true;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      if (new URL(String(input), location.href).pathname !== "/config/mcp-servers/linear") {
        return new Promise<Response>(() => {});
      }
      if (!refuse) return Promise.resolve(engineJson(entity, 200, { ETag: '"entry-r3"' }));
      refuse = false;
      return Promise.resolve(
        engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "2" }),
      );
    }),
  );
  vi.useFakeTimers();
  mount(
    {
      server: mcpData("admin").server("linear")!,
      entity,
      entry: LINEAR,
      signIn: "none",
    },
    "connection",
  );
  await settle();
  fireEvent.change(screen.getByLabelText("Tool prefix"), { target: { value: "lin_" } });
  await press("Review changes");
  expect(dryRunEntity).not.toHaveBeenCalled();
  await act(() => vi.advanceTimersByTimeAsync(2_000));
  await settle();
  expect(dryRunEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "linear",
    { ...entity, tool_prefix: "lin_" },
    '"entry-r3"',
    expect.anything(),
  );
});

// AN EDIT THE ENGINE FINDS ALREADY SO is the entry holding. The engine
// answers an entity's PUT that leaves the document as it stands `200
// changed: false`, storing nothing; the wizard read every answer but a stored
// revision as a refusal and held the save on a blank one. Mutation: read only
// `saved` as written and the save stops at the review.
test("an edit the engine finds already so is saved, not refused", async () => {
  vi.mocked(putEntity).mockResolvedValue({
    kind: "unchanged",
    revisionId: "r1",
    warnings: [],
    derived: null,
  });
  mount(
    {
      server: mcpData("admin").server("linear")!,
      entity: { name: "linear", transport: "http", url: "https://mcp.linear.app/mcp" },
      entry: LINEAR,
      signIn: "none",
    },
    "connection",
  );
  await settle();
  fireEvent.change(screen.getByLabelText("Tool prefix"), { target: { value: "lin_" } });
  await press("Review changes");
  await press("Save changes");
  expect(putEntity).toHaveBeenCalledTimes(1);
  expect(onSaved).toHaveBeenCalled();
});

// AN OAUTH SERVER'S EDIT draws its sign-in as its entry says it (the method
// and the client), and writes the oauth block and its other headers back as
// they are. Mutation: start an OAuth server's edit on another method, or
// rebuild the block from defaults, and this is red.
test("an edit of a server signed in to with OAuth draws its sign-in and writes it back", async () => {
  const entity = {
    name: "linear",
    transport: "http",
    url: "https://mcp.linear.app/mcp",
    oauth: { client: "dcr", scopes: ["read"] },
    headers: { "X-Team": "${LINEAR_TEAM}" },
  };
  mount(
    {
      server: mcpData("admin").server("linear")!,
      entity,
      entry: LINEAR,
      signIn: "oauth",
    },
    "signin",
  );
  await settle();
  const checked = (name: RegExp) =>
    (screen.getByRole("radio", { name }) as HTMLInputElement).checked;
  expect(checked(/^OAuth/)).toBe(true);
  expect(checked(/^Register automatically/)).toBe(true);
  expect(screen.getByDisplayValue("read")).toBeDefined();
  await press("Review changes");
  expect(dryRunEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "linear",
    entity,
    '"entry-r2"',
    expect.anything(),
  );
  expect(storeValue).not.toHaveBeenCalled();
});

/** A tool a test listed, at the level the engine starts it at. */
const listedTool = (raw: string, over: Partial<McpCheckedTool> = {}): McpCheckedTool => ({
  name: raw,
  raw,
  title: "",
  description: "",
  annotations: {
    read_only: "unknown",
    destructive: "unknown",
    idempotent: "unknown",
    open_world: "unknown",
  },
  risk: "destructive",
  risk_declared: false,
  external: true,
  starting_level: "approve",
  refused: "",
  ...over,
});

// WHO GETS IT AND EACH TOOL'S LEVEL are written on the entry: the approvals
// step is handed every tool the draft's test listed (the test sent without
// the draft's levels), each at the engine's starting level, and only a level
// changed from it is written. Mutation: send the levels with the test, or
// write every tool's starting level, and this is red.
test("a server is added with the agents chosen for it and the levels set on its tools", async () => {
  vi.mocked(testDraft).mockResolvedValue({
    kind: "ok",
    status: 200,
    value: {
      ...PASSED,
      tools: [
        listedTool("find_issue", {
          risk: "read_only",
          risk_declared: true,
          starting_level: "allow",
        }),
        listedTool("drop_issue"),
      ],
    },
  });
  mount();
  await settle();
  fireEvent.click(screen.getByRole("radio", { name: /Sentry/ }));
  await press("Continue"); // Name
  await press("Continue"); // Connection
  await press("Continue"); // Sign-in
  fireEvent.click(screen.getByRole("radio", { name: /^Header/ }));
  fireEvent.change(screen.getByLabelText("Value for Authorization"), {
    target: { value: "Bearer sntrys_not_real" },
  });
  await press("Continue"); // Who gets it
  fireEvent.click(screen.getByRole("radio", { name: /Chosen teams and agents/ }));
  fireEvent.click(screen.getByRole("checkbox", { name: "Product Manager" }));
  await press("Continue"); // Tool approvals: the test lists the tools
  expect(testDraft).toHaveBeenCalledTimes(1);
  expect(vi.mocked(testDraft).mock.calls[0]![0]).not.toHaveProperty("tools");
  expect(screen.getByRole("combobox", { name: "Level for find_issue" }).textContent).toContain(
    "Always allow",
  );
  fireEvent.click(screen.getByRole("combobox", { name: "Level for drop_issue" }));
  fireEvent.mouseDown(screen.getByRole("option", { name: "Blocked" }));
  await settle();
  // A level set back to where the engine starts the tool is no level of its own.
  fireEvent.click(screen.getByRole("combobox", { name: "Level for find_issue" }));
  fireEvent.mouseDown(screen.getByRole("option", { name: "Needs approval" }));
  await settle();
  fireEvent.click(screen.getByRole("combobox", { name: "Level for find_issue" }));
  fireEvent.mouseDown(screen.getByRole("option", { name: "Always allow" }));
  await settle();
  await press("Continue"); // Test
  // A test asked again, with a level set, is still sent without the levels.
  await press("Test again");
  expect(testDraft).toHaveBeenCalledTimes(2);
  expect(vi.mocked(testDraft).mock.calls[1]![0]).not.toHaveProperty("tools");
  await press("Continue"); // Review
  expect(screen.getByText("1 agent")).toBeDefined();
  expect(screen.getByText("1 always allow and 1 blocked")).toBeDefined();
  await press("Add server");
  expect(createEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "sentry",
    expect.objectContaining({
      access: { seats: ["pm"] },
      tools: { levels: { drop_issue: "blocked" } },
    }),
    "Added the MCP server sentry",
    expect.anything(),
  );
});

// A NEW SERVER A PERSON SIGNS IN TO is tested as a draft, which is never sent
// the company's sign-in, so the step says so; it is saved with its oauth
// block alone and the page goes on to its sign-in. Mutation: store a value
// for it, or leave the sign-in for later, and this is red.
test("a new server a person signs in to says its test stops at the sign-in, and signs in next", async () => {
  mount();
  await settle();
  fireEvent.click(screen.getByRole("radio", { name: /Sentry/ }));
  await press("Continue"); // Name
  await press("Continue"); // Connection
  await press("Continue"); // Sign-in: Sentry lists OAuth first
  expect((screen.getByRole("radio", { name: /^OAuth/ }) as HTMLInputElement).checked).toBe(true);
  await press("Continue"); // Who gets it
  await press("Continue"); // Tool approvals, which lists the tools
  await press("Continue"); // Test
  expect(screen.getByText("Tested before anyone signs in")).toBeDefined();
  expect(testDraft).toHaveBeenCalledWith(
    expect.objectContaining({ name: "sentry", oauth: { client: "cimd" } }),
    {},
    "",
  );
  await press("Continue"); // Review
  await press("Add server");
  expect(createEntity).toHaveBeenCalledWith(
    "mcp-servers",
    "sentry",
    expect.objectContaining({ oauth: { client: "cimd" } }),
    "Added the MCP server sentry",
    expect.anything(),
  );
  expect(storeValue).not.toHaveBeenCalled();
  expect(onSaved).toHaveBeenCalledWith("sentry", true);
});

// HOW THE ENGINE REGISTERS IS THE VENDOR'S TO SAY: an authorization server
// that reads no published identity and registers nobody takes the company's
// own client alone, which the step starts on and recommends. Mutation: offer
// a registration the vendor's metadata rules out, and this is red.
test("a vendor that registers nobody is signed in to as the company's own client", async () => {
  vi.mocked(readCatalogue).mockResolvedValueOnce({
    reading: "admin",
    curated: [LINEAR, { ...SENTRY, oauth_client: "own" }],
    community: [],
    registry: "",
    reason: "",
    left_out: 0,
  });
  mount();
  await settle();
  fireEvent.click(screen.getByRole("radio", { name: /Sentry/ }));
  await press("Continue"); // Name
  await press("Continue"); // Connection
  await press("Continue"); // Sign-in
  const client = (name: RegExp) => screen.getByRole("radio", { name }) as HTMLInputElement;
  expect(client(/^Your own client/).checked).toBe(true);
  expect(client(/^Published identity/).disabled).toBe(true);
  expect(client(/^Register automatically/).disabled).toBe(true);
  expect(screen.getByText("Sentry does not read a published identity.")).toBeDefined();
  expect(screen.getByText("https://crewlet.example.com/webhooks/mcp-oauth")).toBeDefined();
});

// A SERVICE IDENTITY'S SECRET IS A VALUE: tested with the draft by signing in
// with it, never written into the entry (the engine points the entry where it
// stores it), then stored write-only and tested. Mutation: write the secret
// into the entry, or skip its test, and this is red.
test("a service identity is tested with its secret, written without it, then its secret stored", async () => {
  mount();
  await settle();
  fireEvent.click(screen.getByRole("radio", { name: /Sentry/ }));
  await press("Continue"); // Name
  await press("Continue"); // Connection
  await press("Continue"); // Sign-in
  fireEvent.click(screen.getByRole("radio", { name: /^Client credentials/ }));
  await press("Continue"); // held: the client's id and secret are missing
  expect(
    screen.getByText("Give the id the client was registered under at the vendor."),
  ).toBeDefined();
  fireEvent.change(screen.getByLabelText("Client ID"), { target: { value: "crewlet-agents" } });
  fireEvent.change(screen.getByLabelText("Client secret"), {
    target: { value: "svc-secret-not-real" },
  });
  await press("Continue"); // Who gets it
  // A service identity is the company's, like any OAuth sign-in.
  expect((screen.getByRole("radio", { name: /^Per agent/ }) as HTMLInputElement).disabled).toBe(
    true,
  );
  await press("Continue"); // Tool approvals, which tests the draft for its tools
  await press("Continue"); // Test
  const draft = { grant: "client_credentials", client_id: "crewlet-agents" };
  expect(testDraft).toHaveBeenCalledWith(
    expect.objectContaining({ oauth: draft }),
    { "oauth.client_secret": "svc-secret-not-real" },
    "",
  );
  await press("Continue"); // Review
  await press("Add server");
  const written = vi.mocked(createEntity).mock.calls[0]![2];
  expect(written.oauth).toEqual(draft);
  expect(JSON.stringify(written)).not.toContain("svc-secret-not-real");
  expect(storeValue).toHaveBeenCalledWith("sentry", "oauth.client_secret", "svc-secret-not-real", {
    test: true,
  });
  expect(onSaved).toHaveBeenCalledWith("sentry", false);
});

test("a save past a failed test asks first, naming the failure", async () => {
  vi.mocked(testDraft).mockResolvedValue({ kind: "ok", status: 200, value: FAILED });
  await walkSentry();
  await press("Add server");
  expect(screen.getByText("Add with a failed test?")).toBeDefined();
  expect(
    screen.getByText(/The last test failed: Credential rejected or expired\. No agent/),
  ).toBeDefined();
  expect(createEntity).not.toHaveBeenCalled();
  await press("Keep editing");
  expect(createEntity).not.toHaveBeenCalled();
  await press("Add server");
  await press("Add anyway");
  expect(createEntity).toHaveBeenCalledTimes(1);
  expect(onSaved).toHaveBeenCalledWith("sentry", false);
});

// REVIEW CHANGES ASKS TOO, once: the save that follows the person's word
// does not ask again about the same test.
test("Review changes past a failed test asks first, and the save asks no more", async () => {
  vi.mocked(testDraft).mockResolvedValue({ kind: "ok", status: 200, value: FAILED });
  const entity = { name: "linear", transport: "http", url: "https://mcp.linear.app/mcp" };
  mount(
    {
      server: mcpData("admin").server("linear")!,
      entity,
      entry: LINEAR,
      signIn: "none",
    },
    "connection",
  );
  await settle();
  fireEvent.change(screen.getByLabelText("Tool prefix"), { target: { value: "lin_" } });
  await press("Continue"); // Sign-in
  await press("Continue"); // Who gets it
  await press("Continue"); // Tool approvals, which runs the test
  expect(testDraft).toHaveBeenCalled();
  await press("Review changes");
  expect(screen.getByText("Review with a failed test?")).toBeDefined();
  await press("Review anyway");
  await press("Save changes");
  expect(screen.queryByText("Save with a failed test?")).toBeNull();
  expect(putEntity).toHaveBeenCalledTimes(1);
});

// AN APP WITH AN INTEGRATION HAS NO CARD, so a search leads to it in the store: by what the
// store says of the app or of one of its products.
//
// Mutation: read no product's name, and `jira` finds nothing.
test("a search of the catalogue finds its servers and the store's integrations", async () => {
  const listed = (
    name: string,
    title: string,
    category: string,
    summary: string,
    products: string[],
  ) => ({
    name,
    title,
    summary,
    category,
    publisher: "crewlet",
    logo: "",
    readme: "",
    licence: "",
    newest: { asks: { products: products.map((p) => ({ name: p, title: p, summary: "" })) } },
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      engineJson(
        {
          off: false,
          problem: "",
          read_at: null,
          modules: [
            listed("acme_forge", "Acme Forge", "code", "Code and pull requests", []),
            listed("acme_suite", "Acme Suite", "work", "Work and pages", ["Jira"]),
          ],
        },
        200,
      ),
    ),
  );
  mount();
  await settle();
  const search = async (words: string) => {
    fireEvent.change(screen.getByLabelText("Search the catalogue"), { target: { value: words } });
    await settle();
  };
  const inTheStore = () =>
    screen
      .queryAllByRole("link", { name: /in the store$/ })
      .map((a) => `${a.getAttribute("aria-label")} ${a.getAttribute("href")}`);

  expect(screen.getByRole("radio", { name: /Sentry/ })).toBeDefined();
  expect(inTheStore()).toEqual([]);

  await search("acme forge");
  expect(screen.queryByRole("radio", { name: /Sentry/ })).toBeNull();
  expect(screen.getByText("Acme Forge has an integration")).toBeDefined();
  expect(screen.getByText("Code and pull requests")).toBeDefined();
  expect(inTheStore()).toEqual([
    "Open Acme Forge in the store #/company/integrations/store/acme_forge",
  ]);

  await search("pull requests");
  expect(inTheStore()).toEqual([
    "Open Acme Forge in the store #/company/integrations/store/acme_forge",
  ]);

  await search("jira");
  expect(inTheStore()).toEqual([
    "Open Acme Suite in the store #/company/integrations/store/acme_suite",
  ]);

  expect(screen.getByText("With Jira. Work and pages")).toBeDefined();

  await search("sentry");
  expect(screen.getByRole("radio", { name: /Sentry/ })).toBeDefined();
  expect(inTheStore()).toEqual([]);

  // As the store finds: from the start of a word, for a server as for an integration.
  await search("entry");
  expect(screen.queryByRole("radio", { name: /Sentry/ })).toBeNull();
  await search("orge");
  expect(inTheStore()).toEqual([]);

  await search("nobody has this");
  expect(screen.getByText(/^Nothing in the catalogue or the store matches/)).toBeDefined();
});
