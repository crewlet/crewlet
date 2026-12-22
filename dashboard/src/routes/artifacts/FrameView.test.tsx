/**
 * A page artifact before it has a frame: while its ticket is minted it shows
 * the frame's own placeholder, and a refused ticket is said as the frame says
 * a page that failed to start, in the one box the page will fill. Once it has
 * one, its host is told the frame's grant, and the store it holds for the page
 * keeps no write for a Retry.
 */

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import {
  RestError,
  unreadAnswer,
  type ArtifactDetail,
  type ArtifactFrame,
} from "~/protocol/index.ts";
import { mintFrame } from "~/lib/artifacts/api.ts";
import type { ArtifactDataStore } from "~/lib/artifacts/datastore.ts";
import type { KeyedRequest } from "~/lib/keyedWrite.ts";
import { FrameView } from "./FrameView.tsx";

vi.mock("~/lib/artifacts/api.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/lib/artifacts/api.ts")>()),
  mintFrame: vi.fn(),
  reportReady: vi.fn(),
}));
// NOBODY CAN CONFIRM A WRITE here, as when its answer was lost on the way back.
vi.mock("~/lib/keyedWrite.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/lib/keyedWrite.ts")>()),
  keyedWrite: async (req: KeyedRequest) => ({ kind: "unknown", key: req.key ?? "", text: "Lost." }),
}));
// The frame itself is the design system's: what matters here is what this
// view hands it, so the minted page's frame is caught rather than loaded.
const framed: { props: Record<string, unknown> | null } = { props: null };
vi.mock("@crewlethq/ui", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@crewlethq/ui")>()),
  SandboxedFrame: (props: Record<string, unknown>) => {
    framed.props = props;
    return null;
  },
}));
// Each hook answers the same object every render, as the real ones do while
// nothing moves: the host is rebuilt for a new socket, so a fresh one per
// render would rebuild it forever.
vi.mock("~/lib/store-hooks.ts", async (importOriginal) => {
  const client = { socket: {} };
  const connection = { connected: true };
  return {
    ...(await importOriginal<typeof import("~/lib/store-hooks.ts")>()),
    useClient: () => client,
    useConnection: () => connection,
  };
});
vi.mock("~/lib/viewer.ts", () => {
  const viewer = { handle: "", kind: "human", name: "" };
  return { useViewer: () => viewer };
});
vi.mock("~/lib/artifacts/people.ts", () => {
  const people = { pagePeople: [], pagePerson: () => ({}), seatName: (s: string) => s };
  return { useArtifactPeople: () => people };
});

const detail = {
  id: "0192f2c4-3333-7000-8000-000000000003",
  kind: "html",
  title: "Retro board",
  head_number: 2,
  capabilities: [],
  role: "owner",
} as unknown as ArtifactDetail;

const room = {
  state: { kind: "joined", role: "owner", session: "s-reader" },
  roster: { members: new Map(), counts: null, truncated: false },
} as never;

/** A frame the engine minted for version 2, granting what a case says. */
const MINTED: ArtifactFrame = {
  frame_url: "https://a3.artifacts.example.net/t/x/index.html#n=abc",
  origin: "https://a3.artifacts.example.net",
  version: 2,
  expires_at: "2026-10-20T12:00:00Z",
  sandbox: "allow-scripts",
  allow: "",
  mode: "per_artifact",
  nonce: "abc",
  document: "index.html",
  capabilities: [],
};

function mount(className?: string) {
  return render(
    <FrameView
      detail={detail}
      version={2}
      room={room}
      presence={{ at: () => {} }}
      bridgeStores={new Set()}
      className={className}
    />,
  );
}

beforeEach(() => {
  vi.mocked(mintFrame).mockReset();
});
afterEach(cleanup);

test("shows the frame's own placeholder, named for the page, while its ticket is minted", () => {
  vi.mocked(mintFrame).mockReturnValue(new Promise(() => {}));
  const { container } = mount("design-board-frame");
  const region = screen.getByRole("region", { name: "Retro board" });
  expect(region.getAttribute("aria-busy")).toBe("true");
  expect(region.classList.contains("artifact-frame")).toBe(true);
  expect(screen.getByRole("status").textContent).toBe("Loading Retro board");
  // The caller's box holds every state, not only the drawn page.
  expect(container.firstElementChild?.className).toBe("artifact-frame-box design-board-frame");
});

test("says a refused ticket as the frame says a failed page, and tries again", async () => {
  vi.mocked(mintFrame)
    .mockRejectedValueOnce(new RestError(500, { error: "internal", detail: "" }, null, true))
    .mockReturnValue(new Promise(() => {}));
  const { container } = mount("design-board-frame");
  expect(await screen.findByText("This page could not be opened")).toBeDefined();
  expect(
    screen.getByText("The engine could not open this page. Try again in a moment."),
  ).toBeDefined();
  expect(container.firstElementChild?.className).toBe("artifact-frame-box design-board-frame");
  expect(container.querySelector(".crewlet-sandboxed-frame__end")).not.toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  await waitFor(() => expect(mintFrame).toHaveBeenCalledTimes(2));
});

test("a refusal asking again cannot change offers no Try again", async () => {
  vi.mocked(mintFrame).mockRejectedValue(
    new RestError(503, { error: "artifact_origin_unset", detail: "" }, null, true),
  );
  mount();
  expect(await screen.findByText(/not set up to show pages yet/)).toBeDefined();
  expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
});

// AN ENGINE WITHOUT THE PAGE'S RUNTIME says so itself: the page could say nothing.
test("an engine without the page's runtime is told in its own words", async () => {
  const detail = "this engine was built without the page runtime; an operator installs a release";
  vi.mocked(mintFrame).mockRejectedValue(
    new RestError(409, { error: "artifact_runtime_missing", detail }, null, true),
  );
  mount();
  expect(await screen.findByText(detail)).toBeDefined();
  expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
});

// A TICKET SOMETHING IN FRONT OF THE ENGINE REFUSED says who answered
// ([RestError.unanswered]), never that the engine could not open the page, nor
// the gateway's own words. Mutation: word it from the body alone, as the
// frame did, and the gateway's 502 reads as the engine failing.
test("a ticket a gateway refused says who answered", async () => {
  vi.mocked(mintFrame).mockRejectedValue(
    new RestError(502, { error: "bad_gateway", detail: "upstream connect error" }),
  );
  mount();
  expect(await screen.findByText("Something in front of the engine answered 502.")).toBeDefined();
  expect(screen.queryByText(/could not open this page|upstream connect error/)).toBeNull();
});

// AND ASKING AGAIN MAY OPEN THE PAGE: a gateway's answer says nothing of the
// page, whatever code its body names or its status, so Try again is offered
// beside it, as it is not beside the engine's settled refusal of the same
// code. Mutation: read the settled code or the 4xx without the mark, and the
// gateway's answer offers no Try again.
test("a ticket a gateway refused, naming a settled code or a 4xx, may be asked again", async () => {
  for (const [what, err, offered] of [
    [
      "a gateway's 404 naming a settled code",
      new RestError(404, { error: "artifact_not_framed" }),
      true,
    ],
    [
      "an auth proxy's 401",
      unreadAnswer(
        401,
        "a 401 came back without the engine's JSON, so something in front of it answered",
      ),
      true,
    ],
    [
      "the engine's settled refusal",
      new RestError(404, { error: "artifact_not_framed" }, null, true),
      false,
    ],
  ] as const) {
    vi.mocked(mintFrame).mockRejectedValue(err);
    mount();
    expect(await screen.findByText("This page could not be opened"), what).toBeDefined();
    expect(screen.queryByRole("button", { name: "Try again" }) !== null, what).toBe(offered);
    cleanup();
  }
});

test("an engine nobody heard from is said in the reader's words, not the transport's", async () => {
  vi.mocked(mintFrame).mockRejectedValue(
    new RestError(0, { detail: "the engine did not answer within 30 seconds" }),
  );
  mount();
  expect(
    await screen.findByText(
      "The engine could not be reached. Check your connection, then try again.",
    ),
  ).toBeDefined();
  expect(screen.queryByText(/did not answer within/)).toBeNull();
});

// THE HANDSHAKE TELLS THE PAGE ITS FRAME'S GRANT, which the origin told its
// runtime as it loaded: never a list this tab worked out from the version or
// the head it had read, which may not be loaded yet or may not name the
// version, so a page that asks before the handshake and one that asks after
// are told the same.
test("the page's host tells it the frame's grant, not the head's declaration", async () => {
  framed.props = null;
  vi.mocked(mintFrame).mockResolvedValue({ ...MINTED, capabilities: ["assets", "identity"] });
  mount();
  await waitFor(() => expect(framed.props).not.toBeNull());
  const sent: Record<string, unknown>[] = [];
  const port = {
    postMessage: (m: Record<string, unknown>) => sent.push(m),
  } as unknown as MessagePort;
  (framed.props!["onReady"] as (port: MessagePort) => void)(port);
  expect(sent[0]).toMatchObject({ type: "bridge.init", capabilities: ["assets", "identity"] });
});

// A PAGE IS OFFERED NO RETRY (its host mints a key for every call), so the
// store its frame holds keeps no write for one.
test("the page's store keeps no write for a Retry the page is never offered", async () => {
  vi.mocked(mintFrame).mockResolvedValue({ ...MINTED, capabilities: ["db"] });
  const stores = new Set<ArtifactDataStore>();
  render(
    <FrameView
      detail={detail}
      version={2}
      room={room}
      presence={{ at: () => {} }}
      bridgeStores={stores}
    />,
  );
  await waitFor(() => expect(stores.size).toBe(1));
  const [store] = [...stores];
  const ops = [{ op: "merge", collection: "rows", doc: "r1", fields: { name: "New" } } as const];
  expect(await store!.write([...ops])).toMatchObject({ verdict: "unknown" });
  expect(store!.unsettledCount).toBe(0);
});
