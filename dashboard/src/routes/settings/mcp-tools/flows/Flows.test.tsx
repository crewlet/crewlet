/**
 * The flows a server's action opens: what each sends, and what each holds
 * back until the engine has said what it would meet.
 */

import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { Router } from "~/app/router.tsx";
import { TestClient } from "~/test/client.tsx";
import { afterMicrotasks } from "~/test/settle.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { readEntity } from "~/protocol/configWrite.ts";
import type { McpCheckAnswer, McpServerAnswer } from "~/contract/mcp.ts";
import {
  removeServer,
  restartServer,
  setEnabled,
  signOut,
  storeValue,
  testServer,
} from "../api.ts";
import type { McpData } from "../data.ts";
import { LINEAR_APPROVAL, LINEAR_DETAIL, LINEAR_OAUTH, mcpData, withOAuth } from "../fixtures.ts";
import { FAILURE } from "../words.ts";
import { useFlow } from "../parts.tsx";
import { Flows } from "./Flows.tsx";

/** A test that stopped at Linear's handshake: the credential was refused. */
const REFUSED: McpCheckAnswer = {
  server: "linear",
  seat: "",
  draft: false,
  at: "2026-11-01T12:00:00Z",
  by: "jane.doe",
  node: "node-a",
  ok: false,
  nodes: [
    {
      node: "node-a",
      answered: true,
      reason: "",
      ok: false,
      steps: [
        { stage: "address", state: "passed", took_ms: 1, detail: "" },
        { stage: "resolve", state: "passed", took_ms: 4, detail: "" },
        { stage: "connect", state: "passed", took_ms: 20, detail: "" },
        { stage: "tls", state: "passed", took_ms: 30, detail: "" },
        { stage: "discover", state: "failed", took_ms: 90, detail: "the server answered 401" },
        { stage: "list", state: "not_reached", took_ms: 0, detail: "" },
      ],
      failure: { class: "credential_rejected", said: "the server answered 401" },
      server_info: null,
      tools: 0,
      refused: 0,
      took_ms: 145,
    },
  ],
  server_info: null,
  tools: [],
  warnings: [],
};

/** Linear's answer with one header it is sent, its value stored. */
const WITH_VALUE: McpServerAnswer = {
  ...LINEAR_DETAIL,
  values: [
    {
      key: "Authorization",
      as: "header",
      variable: "MCP_LINEAR_AUTHORIZATION",
      set: true,
      stored_at: "2026-11-01T11:00:00Z",
      stored_by: "jane.doe",
      optional: false,
    },
  ],
};

vi.mock("../api.ts", async (actual) => ({
  ...(await actual<typeof import("../api.ts")>()),
  readServer: vi.fn(async () => WITH_VALUE),
  testServer: vi.fn(async () => ({ kind: "ok", status: 200, value: REFUSED })),
  storeValue: vi.fn(),
  signOut: vi.fn(),
  restartServer: vi.fn(async () => ({
    kind: "ok",
    status: 202,
    value: { server: "linear", seat: "", at: "2026-11-01T12:00:00Z", node: "node-a" },
  })),
  setEnabled: vi.fn(async () => ({
    kind: "saved",
    revisionId: "r2",
    epoch: 3,
    warnings: [],
    derived: null,
  })),
  removeServer: vi.fn(async (_name: string, _removal: unknown, options: { dryRun: boolean }) =>
    options.dryRun
      ? {
          outcome: { kind: "valid", baseRevisionId: "r1", warnings: [], derived: null },
          check: {
            valid: true,
            base_revision_id: "r1",
            warnings: [],
            derived: null,
            dependants: {
              mcp_env: [
                {
                  kind: "seat",
                  key: "pm",
                  name: "Product Manager",
                  segments: ["roles", 1, "mcp_env", "linear"],
                },
              ],
              sandbox: [],
              mcp_limits: [
                {
                  kind: "unit",
                  key: "eng",
                  name: "Engineering",
                  segments: ["units", 0, "mcp_limits", "linear"],
                },
              ],
              secrets: ["LINEAR_TOKEN"],
              oauth: true,
            },
          },
          written: null,
        }
      : new Promise(() => {}),
  ),
}));
// WHO MAY ANSWER a held call is the rule's own suite: an admin reads here.
vi.mock("~/lib/useWriteAccess.ts", async (actual) => ({
  ...(await actual<typeof import("~/lib/useWriteAccess.ts")>()),
  useAnswerHold: () => undefined,
}));
vi.mock("~/protocol/configWrite.ts", async (actual) => ({
  ...(await actual<typeof import("~/protocol/configWrite.ts")>()),
  getEntity: vi.fn(async () => ({
    kind: "entity",
    entity: { name: "linear" },
    etag: '"entry-r1"',
  })),
  readEntity: vi.fn(async () => ({
    kind: "entity",
    entity: { name: "linear" },
    etag: '"entry-r1"',
  })),
}));

function Host({ data }: { data: McpData }) {
  const flow = useFlow();
  return <Flows data={data} name="linear" flow={flow} onRemoved={() => {}} />;
}

function mountAt(hash: string, data: McpData = mcpData("admin")) {
  location.hash = hash;
  render(
    <TestClient>
      <ToastProvider>
        <LayerHost>
          <Router>
            <Host data={data} />
          </Router>
        </LayerHost>
      </ToastProvider>
    </TestClient>,
  );
}

/** Every stub's answer has landed, and what it drew (`test/settle.ts`). */
const settle = afterMicrotasks;

beforeEach(() => vi.clearAllMocks());

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

// A REMOVAL IS CHECKED BEFORE IT CAN BE MADE: the dry run lists what still
// names the server and says its sign-in goes with it, Remove waits until the
// reader clears those in the same change, and the removal states the revision
// of the entry it read and the values ticked to go with it.
test("a removal waits on its dry run, asks to clear what names the server, and states its revision", async () => {
  mountAt("#/settings/mcp-tools?flow=remove&server=linear");
  await settle();
  expect(removeServer).toHaveBeenCalledWith(
    "linear",
    { clear: true, deleteSecrets: [] },
    expect.objectContaining({ etag: '"entry-r1"', dryRun: true }),
    expect.anything(),
  );
  const clear = screen.getByRole("checkbox", { name: "Clear its settings in 2 places" });
  expect((clear as HTMLInputElement).checked).toBe(false);
  expect(clear.closest(".crewlet-checkbox")?.textContent).toContain(
    "Product Manager’s mcp_env.linear values and Engineering’s mcp_limits.linear limits.",
  );
  const secret = screen.getByRole("checkbox", { name: "Delete its secret LINEAR_TOKEN" });
  expect((secret as HTMLInputElement).checked).toBe(true);
  expect(screen.getByText("Disabling it instead keeps everything.")).toBeDefined();
  expect(screen.getByText(/its sign-in is revoked at the vendor/)).toBeDefined();
  // THE REQUIRED CHOICE HOLDS THE REMOVAL: neither the button nor Enter sends it.
  const remove = screen.getByRole("button", { name: /Remove server/ });
  expect(remove.getAttribute("aria-disabled")).toBe("true");
  fireEvent.submit(remove.closest("form")!);
  await settle();
  expect(removeServer).toHaveBeenCalledTimes(1);
  fireEvent.click(clear);
  fireEvent.click(screen.getByRole("button", { name: /Remove server/ }));
  await settle();
  expect(removeServer).toHaveBeenLastCalledWith(
    "linear",
    { clear: true, deleteSecrets: ["LINEAR_TOKEN"] },
    expect.objectContaining({ etag: '"entry-r1"', dryRun: false }),
  );
});

// THE REMOVAL'S READ IS THE DIALOG'S OWN, made as it opens: one the engine
// refused naming a wait is made again once that ends ([readEntity]), and the
// dry run runs on the entry it answered. Mutation: read the entry once, as a
// press does, and the dialog says the removal can't be checked.
test("a removal reads its entry again after the wait the engine named", async () => {
  const actual = await vi.importActual<typeof import("~/protocol/configWrite.ts")>(
    "~/protocol/configWrite.ts",
  );
  vi.mocked(readEntity).mockImplementationOnce(actual.readEntity);
  let refuse = true;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      if (new URL(String(input), location.href).pathname !== "/config/mcp-servers/linear") {
        return new Promise<Response>(() => {});
      }
      if (!refuse) {
        return Promise.resolve(engineJson({ name: "linear" }, 200, { ETag: '"entry-r2"' }));
      }
      refuse = false;
      return Promise.resolve(
        engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "2" }),
      );
    }),
  );
  vi.useFakeTimers();
  mountAt("#/settings/mcp-tools?flow=remove&server=linear");
  await settle();
  expect(removeServer).not.toHaveBeenCalled();
  await act(() => vi.advanceTimersByTimeAsync(2_000));
  await settle();
  expect(removeServer).toHaveBeenCalledWith(
    "linear",
    { clear: true, deleteSecrets: [] },
    expect.objectContaining({ etag: '"entry-r2"', dryRun: true }),
    expect.anything(),
  );
});

// FOCUS STARTS ON CANCEL, not on Disable instead, and a secret unticked is
// kept: the removal names only the values still ticked.
test("a removal opens on Cancel and deletes only the secrets left ticked", async () => {
  mountAt("#/settings/mcp-tools?flow=remove&server=linear");
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Cancel" }));
  await settle();
  fireEvent.click(screen.getByRole("checkbox", { name: "Clear its settings in 2 places" }));
  fireEvent.click(screen.getByRole("checkbox", { name: "Delete its secret LINEAR_TOKEN" }));
  fireEvent.click(screen.getByRole("button", { name: /Remove server/ }));
  await settle();
  expect(removeServer).toHaveBeenLastCalledWith(
    "linear",
    { clear: true, deleteSecrets: [] },
    expect.objectContaining({ dryRun: false }),
  );
});

// DISABLE IS ONE ENTITY WRITE that turns the server off, and nothing else.
test("disabling a server writes it off", async () => {
  mountAt("#/settings/mcp-tools?flow=disable&server=linear");
  fireEvent.click(screen.getByRole("button", { name: "Disable" }));
  await settle();
  expect(setEnabled).toHaveBeenCalledWith(
    "linear",
    false,
    "Disabled the MCP server linear",
    expect.anything(),
  );
});

// A CALL WAITING IS SAID ONCE, by the dialog's title: its row carries no card
// title saying "Waiting for your approval" again. Mutation: draw each call as
// its titled card, and this is red.
test("the waiting calls are rows under the dialog's title, not cards titled again", async () => {
  mountAt(
    "#/settings/mcp-tools?flow=approve&server=linear",
    mcpData("admin", () => {}, { approvals: [LINEAR_APPROVAL] }),
  );
  await settle();
  const dialog = screen.getByRole("dialog", { name: "A call is waiting" });
  expect(within(dialog).getByRole("button", { name: "Deny" })).toBeDefined();
  expect(within(dialog).queryByText(/waiting for your approval/i)).toBeNull();
});

// A RESTART ASKS FIRST, since it ends the sessions that work: the dialog says so, and nothing
// is asked of the engine before its button is pressed.
// Mutation: restart as the dialog opens, and this is red.
test("a restart says what it ends before it is asked for", async () => {
  mountAt("#/settings/mcp-tools?flow=restart&server=linear");
  expect(screen.getByText("Restart Linear?")).toBeDefined();
  expect(screen.getByText(/A call in flight when its session ends is refused/)).toBeDefined();
  await settle();
  expect(restartServer).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Restart" }));
  await settle();
  expect(restartServer).toHaveBeenCalledWith("linear");
});

/** A server's action as the engine refuses it, and what the dialog then says. */
const NOT_RUNNING = {
  kind: "refused" as const,
  status: 409,
  code: "not_running",
  sentence: "No node runs Linear.",
  body: {},
};
const CONFLICT = {
  kind: "conflict" as const,
  reason: "revision_advanced" as const,
  currentRevisionId: null,
};
const CHANGED =
  "The configuration changed while this was open, so nothing was stored. Close this and try again.";

// SAID WHERE THE PRESS WAS MADE: the dialog stays, and its foot says why. Mutation: answer with a
// toast alone, and it is gone while the dialog still stands there.
test.each([
  {
    flow: "restart",
    press: "Restart",
    refuse: () => vi.mocked(restartServer).mockResolvedValueOnce(NOT_RUNNING),
    says: NOT_RUNNING.sentence,
  },
  {
    flow: "revoke",
    press: "Revoke",
    refuse: () => vi.mocked(signOut).mockResolvedValueOnce(NOT_RUNNING),
    says: NOT_RUNNING.sentence,
  },
  {
    flow: "disable",
    press: "Disable",
    refuse: () => vi.mocked(setEnabled).mockResolvedValueOnce(CONFLICT),
    says: CHANGED,
  },
  {
    flow: "remove",
    press: "Remove server",
    refuse: () =>
      vi.mocked(removeServer).mockResolvedValueOnce({
        outcome: CONFLICT,
        check: null,
        written: null,
      }),
    says: CHANGED,
  },
])("a refused $flow says why on its dialog's foot", async ({ flow, press, refuse, says }) => {
  mountAt(
    `#/settings/mcp-tools?flow=${flow}&server=linear`,
    withOAuth(mcpData("admin"), "linear", LINEAR_OAUTH),
  );
  await settle();
  refuse();
  for (const clear of screen.queryAllByRole("checkbox", { name: /^Clear its settings/ })) {
    fireEvent.click(clear);
  }
  fireEvent.click(screen.getByRole("button", { name: press }));
  await settle();
  expect(document.querySelector(".modal-outcome")!.textContent).toBe(says);
});

// A TEST RUNS ONCE, ON OPEN, and says where it stopped in the words of the
// class the engine decided, with the stage list beside it. Mutation: key the
// test on the caller's callback, or word the failure on the page, and this
// is red.
test("a test runs once on open and names the class the engine decided", async () => {
  mountAt("#/settings/mcp-tools?flow=test&server=linear");
  await settle();
  await settle();
  expect(testServer).toHaveBeenCalledTimes(1);
  expect(testServer).toHaveBeenCalledWith("linear", "");
  expect(screen.getByText(FAILURE.credential_rejected.title)).toBeDefined();
  expect(screen.getByRole("list", { name: "Stages on node-a" })).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Test again" }));
  await settle();
  expect(testServer).toHaveBeenCalledTimes(2);
});

/** A value stored, as the values route answers it. */
const STORED = {
  kind: "ok" as const,
  status: 200,
  value: {
    server: "linear",
    key: "Authorization",
    seat: "",
    variable: "MCP_LINEAR_AUTHORIZATION",
    tested: true,
    check: null,
    pointed: false,
    reload: { revision_id: "r3", epoch: 4 },
    values: WITH_VALUE.values,
  },
};

// A VALUE IS WRITE-ONLY AND TESTED FIRST: a refused one says why on its
// field, with what the test found, and stores nothing; a value the server
// takes closes the dialog. Mutation: send the value untested, or drop the
// refusal, and this is red.
test("a replaced value is tested before it is stored, and a refused one says why on its field", async () => {
  vi.mocked(storeValue)
    .mockResolvedValueOnce({
      kind: "refused",
      status: 422,
      code: "value_test_failed",
      sentence: "MCP server linear did not work with this value on node-a. Nothing was stored.",
      body: { check: REFUSED, stage: "discover", class: "credential_rejected", node: "node-a" },
    })
    .mockResolvedValueOnce(STORED);
  mountAt("#/settings/mcp-tools?flow=value&server=linear&key=Authorization");
  await settle();
  expect(screen.getByRole("heading", { name: "Replace Authorization" })).toBeDefined();
  const field = screen.getByLabelText("New value") as HTMLInputElement;
  expect(field.type).toBe("password");
  // A SECRET TO STORE, so no saved login is offered into it (uilet's Input).
  expect(field.getAttribute("autocomplete")).toBe("new-password");
  expect(field.hasAttribute("data-1p-ignore")).toBe(true);
  fireEvent.change(field, { target: { value: "Bearer lin_not_real" } });
  fireEvent.click(screen.getByRole("button", { name: "Test and save" }));
  await settle();
  expect(storeValue).toHaveBeenCalledWith("linear", "Authorization", "Bearer lin_not_real", {
    test: true,
  });
  expect(screen.getByText(/did not work with this value/)).toBeDefined();
  expect(screen.getByText("What the test found")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Test and save" }));
  await settle();
  expect(storeValue).toHaveBeenCalledTimes(2);
  expect(screen.queryByRole("heading", { name: "Replace Authorization" })).toBeNull();
});

// A GATEWAY'S 503 IS NO TEST NOBODY ANSWERED: whether the value was stored is
// not known (D23), so it is said unconfirmed, with who answered and that the
// same value sent again settles it, never "Nothing was stored" nor a Save
// untested. Mutation: read the 503 whoever wrote it, and the gateway's says
// nothing was stored.
test("a value a gateway answered 503 for is said unconfirmed, never not stored", async () => {
  vi.mocked(storeValue).mockResolvedValueOnce({
    kind: "refused",
    status: 503,
    code: "",
    sentence: "Something in front of the engine answered 503.",
    body: {},
  });
  mountAt("#/settings/mcp-tools?flow=value&server=linear&key=Authorization");
  await settle();
  fireEvent.change(screen.getByLabelText("New value"), {
    target: { value: "Bearer lin_not_real" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Test and save" }));
  await settle();
  expect(screen.getByText("Couldn’t confirm the value was stored")).toBeDefined();
  expect(
    screen.getByText(
      "Something in front of the engine answered 503. Save it again to be sure: the same value is stored.",
    ),
  ).toBeDefined();
  expect(screen.queryByText(/Nothing was stored/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Save untested" })).toBeNull();
});

// A VALUE SEALED WHOSE REVISION IS NOT ACTIVE says why in the engine's words,
// or the dashboard's for its code where it named none: never the bare code.
// Mutation: fall back to the code, and the toast reads "...: unavailable".
test("a value sealed but not active says why in words, never its bare code", async () => {
  vi.mocked(storeValue).mockResolvedValueOnce({
    ...STORED,
    value: { ...STORED.value, reload: { error: "unavailable" } },
  } as unknown as typeof STORED);
  mountAt("#/settings/mcp-tools?flow=value&server=linear&key=Authorization");
  await settle();
  fireEvent.change(screen.getByLabelText("New value"), {
    target: { value: "Bearer lin_not_real" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Test and save" }));
  await settle();
  expect(
    screen.getAllByText(
      /the revision that reads it is not active yet: The engine refused this \(unavailable\)\./,
    ).length,
  ).toBeGreaterThan(0);
  expect(screen.queryByText(/not active yet: unavailable/)).toBeNull();
});

// A VALUE NO NODE COULD TEST is stored untested only when the person says so.
test("a value no node answered for is stored untested only on request", async () => {
  vi.mocked(storeValue)
    .mockResolvedValueOnce({
      kind: "refused",
      status: 503,
      code: "unavailable",
      sentence: "No node running MCP server linear answered the test.",
      body: {},
    })
    .mockResolvedValueOnce(STORED);
  mountAt("#/settings/mcp-tools?flow=value&server=linear&key=Authorization");
  await settle();
  fireEvent.change(screen.getByLabelText("New value"), {
    target: { value: "Bearer lin_not_real" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Test and save" }));
  await settle();
  expect(screen.getByText("No node answered the test")).toBeDefined();
  fireEvent.click(screen.getByRole("button", { name: "Save untested" }));
  await settle();
  expect(storeValue).toHaveBeenLastCalledWith("linear", "Authorization", "Bearer lin_not_real", {
    test: false,
  });
});
