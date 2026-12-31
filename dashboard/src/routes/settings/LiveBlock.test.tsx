/**
 * A live block follows what is typed through the engine, and the key it needs
 * is made once when the form opens.
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { LiveBlock, mintsFirst, useMintFirst } from "./LiveBlock.tsx";
import type { SetupRequirement } from "~/contract/setup.ts";
import { eventually } from "~/test/settle.ts";
import { engineJson } from "~/test/engineAnswer.ts";

function stubFetch(handler: (path: string, body: Record<string, unknown>) => Response) {
  const spy = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), "http://engine.test").pathname;
    const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {};
    return Promise.resolve(handler(path, body));
  });
  Object.defineProperty(globalThis, "fetch", { writable: true, value: spy });
  return spy;
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const key: SetupRequirement = {
  field: "federation_key",
  label: "Federation key",
  kind: "secret",
  config_path: "integrations.cloud.settings.federation_key",
  required: true,
  present: false,
  resolved: null,
  mintable: true,
  mint_first: true,
};

test("only a mint_first key not yet held is made first", () => {
  expect(mintsFirst([key])).toEqual(["federation_key"]);
  expect(mintsFirst([{ ...key, present: true }])).toEqual([]);
  expect(mintsFirst([{ ...key, mint_first: false }])).toEqual([]);
});

function Minter({ refresh }: { refresh: () => Promise<void> }) {
  const failed = useMintFirst([{ kind: "cloud", requirements: [key] }], refresh);
  return <p>{failed ?? "ok"}</p>;
}

test("the key is made once when the form opens, then the form is refreshed", async () => {
  const spy = stubFetch(() => new Response(JSON.stringify({ revision_id: "r1" }), { status: 201 }));
  const refresh = vi.fn(() => Promise.resolve());
  const { rerender } = render(<Minter refresh={refresh} />);
  rerender(<Minter refresh={refresh} />);
  await eventually(() => expect(refresh).toHaveBeenCalledTimes(1));
  expect(spy).toHaveBeenCalledTimes(1);
  const [input, init] = spy.mock.calls[0] ?? [];
  expect(new URL(String(input), "http://engine.test").pathname).toBe(
    "/setup/integrations/cloud/inputs",
  );
  expect(JSON.parse(String(init?.body))).toMatchObject({ generate: ["federation_key"] });
});

test("the block is redrawn from what is typed, and a refusal says why instead of drawing", async () => {
  const spy = stubFetch((_path, body) => {
    const values = body.values as Record<string, string>;
    if (values.identity_project === "Acme IDs") {
      return engineJson(
        {
          error: "invalid_input",
          detail: "This is not an Acme Cloud project ID.",
          field: "identity_project",
        },
        400,
      );
    }
    return new Response(
      JSON.stringify({
        public: { text: `IDENTITY=${values.identity_project}`, language: "sh", live: true },
      }),
      { status: 200 },
    );
  });
  const view = { text: "IDENTITY=crewlet-acme-1a2b", language: "sh", live: true };
  const onRefused = vi.fn();
  const { rerender } = render(
    <LiveBlock
      kind="cloud"
      field="federation_key"
      called="setup script"
      view={view}
      typed={{ identity_project: "acme-ids" }}
    />,
  );
  expect(screen.getByText("IDENTITY=crewlet-acme-1a2b")).toBeTruthy();
  await eventually(() => expect(screen.getByText("IDENTITY=acme-ids")).toBeTruthy());
  expect(spy.mock.calls.at(-1)?.[1]?.body).toBe(
    JSON.stringify({ field: "federation_key", values: { identity_project: "acme-ids" } }),
  );
  rerender(
    <LiveBlock
      kind="cloud"
      field="federation_key"
      called="setup script"
      view={view}
      typed={{ identity_project: "Acme IDs" }}
      onRefused={onRefused}
    />,
  );
  await eventually(() =>
    expect(screen.getByText("Fix the answer above to see the setup script")).toBeTruthy(),
  );
  expect(screen.queryByText(/IDENTITY=/)).toBeNull();
  expect(onRefused).toHaveBeenLastCalledWith(
    "identity_project",
    "This is not an Acme Cloud project ID.",
  );
});

// A GATEWAY'S REFUSAL OF A REDRAW NAMES NO FIELD and says nothing of what is
// typed: its JSON's field and detail are not the engine's
// ([RestError.unanswered]), so the block says who answered and no field is told
// it was refused.
// Mutation: read the field and the detail off any answer, and the gateway's
// words land under a field.
test("a redraw a gateway refused says who answered and names no field", async () => {
  stubFetch(
    () =>
      new Response(
        JSON.stringify({
          error: "invalid_input",
          detail: "Request blocked by policy",
          field: "identity_project",
        }),
        { status: 400 },
      ),
  );
  const onRefused = vi.fn();
  render(
    <LiveBlock
      kind="cloud"
      field="federation_key"
      called="setup script"
      view={{ text: "IDENTITY=crewlet-acme-1a2b", language: "sh", live: true }}
      typed={{ identity_project: "acme-ids" }}
      onRefused={onRefused}
    />,
  );
  await eventually(() =>
    expect(screen.getByText("Something in front of the engine answered 400.")).toBeTruthy(),
  );
  expect(screen.queryByText(/blocked by policy/)).toBeNull();
  expect(onRefused).not.toHaveBeenCalled();
});

test("a module's text is listed empty and shown once its program wrote it", async () => {
  stubFetch(() =>
    engineJson(
      { public: { text: "trust acme", language: "sh", drawn_from: ["slug"], live: true } },
      200,
    ),
  );
  render(
    <LiveBlock
      kind="cloud"
      field="authority"
      called="public key"
      view={{ text: "", language: "sh", drawn_from: ["slug"], live: true }}
      typed={{ slug: "acme" }}
    />,
  );
  expect(screen.getByText("Writing the public key…")).toBeTruthy();
  await eventually(() => expect(document.body.textContent).toContain("trust acme"));
  expect(screen.queryByText("Writing the public key…")).toBeNull();
});

// WHAT A MODULE'S PROGRAM WRITES waits for the program, which a node readies once. Mutation:
// say that it cannot be written.
test("a block is asked for again until its program is ready", async () => {
  vi.useFakeTimers();
  let asked = 0;
  stubFetch(() =>
    ++asked < 2
      ? engineJson({ error: "module_not_ready" }, 503, { "Retry-After": "1" })
      : new Response(
          JSON.stringify({ public: { text: "IDENTITY=acme", language: "sh", live: true } }),
          { status: 200 },
        ),
  );
  render(
    <LiveBlock
      kind="cloud"
      field="federation_key"
      called="setup script"
      view={{ text: "", language: "sh", live: true }}
      typed={{}}
    />,
  );
  await act(() => vi.advanceTimersByTimeAsync(1_000));
  expect(asked).toBe(1);
  expect(screen.getByText("Writing the setup script…")).toBeTruthy();
  await act(() => vi.advanceTimersByTimeAsync(1_000));
  expect(asked).toBe(2);
  expect(document.body.textContent).toContain("IDENTITY=acme");
});
