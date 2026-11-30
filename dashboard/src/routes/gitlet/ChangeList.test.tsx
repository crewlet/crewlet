/**
 * The listings of changes and reviews a screen outside Gitlet mounts: a task's
 * changes, a seat's Code tab, My work's Reviews and Home's "Code waiting on a
 * person". Each is the engine's own listing over REST with the filter the
 * screen fixes, asked with its cards and drawn as Gitlet › Changes' own row.
 *
 * The invariants worth breaking a build over: a work item's listing names no
 * state (every state of the item, which the work item lets the engine walk);
 * a review row names the change it judged and opens that change's page; the
 * Home card asks the reader's own review only of a reader bound to a seat,
 * and nothing of a reader without Gitlet; and a seat's Code tab draws the
 * usage counters for an agent and none for a person.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { Suspense } from "react";
import { PeekHost, PeekNeighbours } from "~/app/frame/PeekHost.tsx";
import { onTheRight } from "~/test/codeScreens.tsx";
import type { ReactElement } from "react";
import { afterEach, expect, test, vi } from "vitest";

import { Router } from "~/app/router.tsx";
import { SessionReading } from "~/lib/frameSession.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store, type OrgProjection } from "~/protocol/index.ts";
import { withDerived } from "~/test/org.ts";
import { settled } from "~/test/settle.ts";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { SeatCode } from "~/routes/agents/seat/Code.tsx";
import { CodeWaiting } from "~/routes/home/CodeWaiting.tsx";
import type { Seat } from "~/lib/seats.ts";
import { ChangeList, ReviewList } from "./ChangeList.tsx";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const POSITION = { stream: "CREWLET_CODE_LOG", generation: 1, seq: 12 };

const ORG = withDerived({
  name: "Acme",
  roles: [
    { name: "CTO", handle: "cto" },
    { name: "Engineer", handle: "dev" },
  ],
  units: [],
  services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
}) as unknown as OrgProjection;

function change(repo: string, number: number) {
  return {
    id: `id-${repo}-${number}`,
    repo_id: `repo-${repo}`,
    number,
    title: `Change ${number} of ${repo}`,
    state: "open",
    source_ref: "refs/heads/feature",
    target_ref: "refs/heads/main",
    head: "0123456789abcdef0123456789abcdef01234567",
    revision: 2,
    owner: "dev",
    owner_kind: "agent",
    opened_at: "2026-10-27T10:00:00Z",
    opened_position: POSITION,
    version: 1,
    position: POSITION,
    repo,
    ref: `${repo}!${number}`,
    access: "maintain",
    open_findings: 0,
    updated_at: "2026-10-28T10:00:00Z",
    work_item: { backend: "native", id: "item-1", key: "ENG-1" },
    card: { comments: 1, reviews: 0, changes_requested: 0 },
  };
}

const json = (payload: unknown, status = 200) =>
  new Response(JSON.stringify(payload), {
    status,
    headers: { "Content-Type": "application/json" },
  });

/** Answers every code question with `answer`'s reply, recording each ask. */
function stubFetch(answer: (url: URL) => unknown) {
  const asked: URL[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      const url = new URL(String(input));
      asked.push(url);
      if (url.pathname === "/auth/session") return new Promise<Response>(() => {});
      const body = answer(url);
      return Promise.resolve(body === undefined ? json({}, 404) : json(body));
    }),
  );
  return asked;
}

function mount(
  ui: ReactElement,
  viewer: unknown = ADMIN_VIEWER,
  socketAnswers: Record<string, unknown> = {},
) {
  const store = new Store();
  store.applyOrg(ORG);
  const socket = new LiveSocket(store);
  const onSocket: { what: string; params: unknown }[] = [];
  (socket as unknown as { query: (what: string, params?: unknown) => Promise<unknown> }).query = (
    what,
    params,
  ) => {
    onSocket.push({ what, params });
    if (what === "viewer") return Promise.resolve(viewer);
    if (what in socketAnswers) return Promise.resolve(socketAnswers[what]);
    return new Promise(() => {});
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <SessionReading>
        <ViewerProvider>
          <Router>{ui}</Router>
        </ViewerProvider>
      </SessionReading>
    </ClientContext.Provider>,
  );
  return { onSocket, store };
}

const codeAsks = (asked: URL[], what: string) =>
  asked.filter((u) => u.pathname === `/query/${what}`);

// A WORK ITEM'S CHANGES ARE ASKED WITH NO STATE (the engine lists every state
// of one work item, and refuses `state=all`), with their cards, as Gitlet's row.
// Mutation: send a state with the work item, ask no cards, or name the item on its own tab.
test("a work item's listing names the item and no state, asks its cards and draws Gitlet's row without the item", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? { changes: [change("web", 42)], position: POSITION, level: "session" }
      : undefined,
  );
  mount(
    <ChangeList
      params={{ work: "native:item-1" }}
      omit={["work"]}
      empty={{ title: "None", hint: "" }}
    />,
  );
  const list = await screen.findByRole("list", { name: "Changes" });
  expect(within(list).getByRole("link", { name: "Change 42 of web" })).toBeTruthy();
  expect(within(list).getByText("web!42")).toBeTruthy();
  expect(within(list).queryByRole("link", { name: "ENG-1" })).toBeNull();
  const ask = codeAsks(asked, "code_changes")[0]!;
  expect(ask.searchParams.get("work")).toBe("native:item-1");
  expect(ask.searchParams.has("state")).toBe(false);
  expect(ask.searchParams.get("cards")).toBe("true");
});

// A CHANGE THE QUEUE PUT OUT FOR CHECKS NO CHECKS FILE DEFINES is never said to have
// failed them: nothing ran. Mutation: word checks_undefined as check_failed, red.
test("a row put out of its queue for undefined checks says no checks file defines them", async () => {
  const out = {
    ...change("web", 13),
    card: {
      comments: 0,
      reviews: 0,
      changes_requested: 0,
      ejected: { reason: "checks_undefined", at: "2026-10-28T09:40:00Z", checks: ["lint", "unit"] },
    },
  };
  stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? { changes: [out], position: POSITION, level: "session" }
      : undefined,
  );
  mount(<ChangeList params={{ repo: "web" }} omit={[]} empty={{ title: "None", hint: "" }} />);
  const list = await screen.findByRole("list", { name: "Changes" });
  const tag = within(list).getByText("Taken out of the queue").closest("[title]")!;
  expect(tag.getAttribute("title")).toMatch(
    /^Taken out of main's queue .*: lint and unit defined by no checks file on main$/,
  );
});

// A REVIEW ROW NAMES THE CHANGE IT JUDGED AND OPENS ITS PAGE, the verdict in
// words. Mutation: drop the change's reference, or link the row anywhere but
// the change's page, and this fails.
test("a reviewer's reviews each name the change they judged and open its page", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_reviews"
      ? {
          reviews: [
            {
              id: "rv1",
              revision: 3,
              reviewer: "cto",
              reviewer_kind: "agent",
              verdict: "approve",
              findings: 2,
              position: POSITION,
              at: "2026-10-30T10:00:00Z",
              change: { ref: "web!42", title: "Login form", repo: "web", state: "open" },
            },
          ],
          position: POSITION,
          level: "session",
        }
      : undefined,
  );
  mount(<ReviewList reviewer="cto" empty={{ title: "None", hint: "" }} />);

  const grid = await screen.findByRole("table", { name: "Reviews" });
  expect(within(grid).getByText("web!42")).toBeTruthy();
  expect(onTheRight(grid, "Given")).toBe(true);
  expect(within(grid).getByText("Login form")).toBeTruthy();
  const hrefs = within(grid)
    .getAllByRole("link")
    .map((a) => a.getAttribute("href"));
  expect(hrefs).toContain("#/gitlet/repos/web/changes/42");
  expect(codeAsks(asked, "code_reviews")[0]!.searchParams.get("reviewer")).toBe("cto");
});

// HOME'S CARD ASKS THE READER'S OWN REVIEW ONLY OF A READER BOUND TO A SEAT,
// and what waits on any person of everybody. Mutation: ask needs=review of a
// reader bound to no seat (which the engine refuses), or stop asking
// needs=person, and this fails.
test("Home's card asks a seated reader's reviews and what waits on a person", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? url.searchParams.get("needs") === "review"
        ? { changes: [change("web", 42)], position: POSITION, level: "session" }
        : { changes: [change("api", 7)], position: POSITION, level: "session" }
      : undefined,
  );
  mount(<CodeWaiting />);

  expect(await screen.findByText("web!42")).toBeTruthy();
  expect(await screen.findByText("api!7")).toBeTruthy();
  const needs = codeAsks(asked, "code_changes").map((u) => u.searchParams.get("needs"));
  expect(needs).toContain("review");
  expect(needs).toContain("person");
  for (const u of codeAsks(asked, "code_changes")) {
    expect(u.searchParams.get("limit")).toBe("3");
    expect(u.searchParams.get("cards")).toBe("true");
    expect(u.searchParams.has("reviewer")).toBe(false);
  }
  // GITLET'S ROW, compact: the title a link, the state's glyph, the facts.
  const mine = screen.getByRole("list", { name: "Asking your review" });
  expect(within(mine).getByRole("link", { name: "Change 42 of web" })).toBeTruthy();
  expect(within(mine).getByRole("img", { name: "Open" })).toBeTruthy();
  expect(mine.querySelector(".code-change-facts")).not.toBeNull();
  expect(mine.closest(".code-list--compact")).not.toBeNull();
});

// THE READER'S OWN HALF FOLLOWS THE PUSH FOR THEIR RECORD: a review asked of
// them writes them a code notice, so the frame for their seat asks that half
// again, and a frame for another seat asks nothing. What waits on any person
// is no notice to the reader, and stays on its poll. No timer runs here, so a
// poll cannot stand in for the push.
// Mutation: drop the half's `refetchOnInboxOf`, and the frame asks nothing.
test("Home's card asks the reader's own reviews again on the push for their record", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  try {
    const asked = stubFetch((url) =>
      url.pathname === "/query/code_changes"
        ? { changes: [], position: POSITION, level: "session" }
        : undefined,
    );
    const { store } = mount(<CodeWaiting />);
    const listed = (needs: string) =>
      codeAsks(asked, "code_changes").filter((u) => u.searchParams.get("needs") === needs).length;
    const lists = () => listed("review") + listed("person");
    await settled(lists);
    expect([listed("review"), listed("person")]).toEqual([1, 1]);
    act(() => store.applyInboxChanged({ handle: "bob" }));
    await settled(lists);
    expect([listed("review"), listed("person")], "a frame for another seat").toEqual([1, 1]);
    act(() => store.applyInboxChanged({ handle: "jane", reason: "review_requested" }));
    await settled(lists);
    expect([listed("review"), listed("person")], "a frame for theirs").toEqual([2, 1]);
  } finally {
    vi.useRealTimers();
  }
});

// THE CARD PUBLISHES ONE PEEK ORDER: ] from the asked half's last row lands on the waiting
// half's first. Mutation: let each half publish its own, and ] stops at the half's end.
test("Home's card publishes one peek order across its halves", async () => {
  stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? url.searchParams.get("needs") === "review"
        ? { changes: [change("web", 42)], position: POSITION, level: "session" }
        : { changes: [change("api", 7)], position: POSITION, level: "session" }
      : undefined,
  );
  location.hash = "#/?peek=change:web!42";
  await act(async () => {
    mount(
      <PeekNeighbours>
        <CodeWaiting />
        <Suspense fallback={null}>
          <PeekHost />
        </Suspense>
      </PeekNeighbours>,
    );
  });
  const first = await screen.findByRole("link", { name: "Change 42 of web" });
  await screen.findByRole("link", { name: "Change 7 of api" });
  act(() => first.focus());
  await act(async () => {
    fireEvent.keyDown(document.activeElement!, { key: "]" });
  });
  await waitFor(() => expect(decodeURIComponent(location.hash)).toContain("peek=change:api!7"));
});

test("Home's card asks a reader bound to no seat no review of its own, and says why", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? { changes: [change("api", 7)], position: POSITION, level: "session" }
      : undefined,
  );
  mount(<CodeWaiting />, {
    ...ADMIN_VIEWER,
    login: "token:ci",
    owner: "token:ci",
    handle: "",
    kind: "",
  });

  expect(await screen.findByText("api!7")).toBeTruthy();
  expect(screen.getByText(/A review is asked of a seat/)).toBeTruthy();
  const needs = codeAsks(asked, "code_changes").map((u) => u.searchParams.get("needs"));
  expect(needs).not.toContain("review");
});

// HOME'S CARD IS GITLET'S (ADR-0110): a reader without the app is asked
// neither listing — the engine refuses both — and the card says what would
// open it, in the words every lock uses, in place of both halves. Mutation:
// ask the listings whatever the reader holds, and a `code_changes` goes out;
// drop the note, and the card draws its halves over nothing asked.
test("Home's card asks a reader without Gitlet nothing, and says what would open it", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? { changes: [change("web", 42)], position: POSITION, level: "session" }
      : undefined,
  );
  mount(<CodeWaiting />, { ...ADMIN_VIEWER, grants: ["worklet", "doclet", "chatlet"] });

  expect(
    await screen.findByText(
      "Seeing Gitlet's changes needs Gitlet access. An admin can give it to you.",
    ),
  ).toBeTruthy();
  await settled(() => asked.length);
  expect(codeAsks(asked, "code_changes")).toEqual([]);
  expect(screen.queryByRole("region", { name: "Asking your review" })).toBeNull();
  expect(screen.queryByRole("region", { name: "Waiting on a person" })).toBeNull();
  expect(screen.queryByText("web!42")).toBeNull();
});

// HOME'S CARD LISTS THE CHANGES A LISTING KEEPS, NOT THE ROWS ONE PAGE READ:
// the engine drops a read row it may not show this reader, so a first page
// can keep none and carry `next` while the change waiting on them is on the
// second. Mutation: read the first page alone, and the card says "No change
// is asking your review." over a change that is.
test("Home's card follows next past a page that kept nothing to the change behind it", async () => {
  const asked = stubFetch((url) => {
    if (url.pathname !== "/query/code_changes") return undefined;
    if (url.searchParams.get("cursor") === "more") {
      return { changes: [change("web", 42)], position: POSITION, level: "session" };
    }
    return { next: "more", position: POSITION, level: "session" };
  });
  mount(<CodeWaiting />);

  const mine = await screen.findByRole("region", { name: "Asking your review" });
  expect(await within(mine).findByText("web!42")).toBeTruthy();
  expect(within(mine).queryByText("No change is asking your review.")).toBeNull();
  const followed = codeAsks(asked, "code_changes").filter(
    (u) => u.searchParams.get("cursor") === "more",
  );
  expect(followed.map((u) => u.searchParams.get("needs")).sort()).toEqual(["person", "review"]);
});

// "NONE" IS SAID ONLY OF A LISTING THAT ENDED: a half whose reading stops at
// its bound with `next` still set found none among what it read, and says so
// with the way to the rest, never that nothing waits. Mutation: say a half's
// "none" whatever its `next`, and this fails.
test("Home's card says none only of a listing that ended, and points past its bound", async () => {
  stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? url.searchParams.get("needs") === "review"
        ? { next: "more", position: POSITION, level: "session" }
        : { position: POSITION, level: "session" }
      : undefined,
  );
  mount(<CodeWaiting />);

  const mine = await screen.findByRole("region", { name: "Asking your review" });
  expect(await within(mine).findByText(/None among the newest changes read/)).toBeTruthy();
  expect(within(mine).queryByText("No change is asking your review.")).toBeNull();
  const rest = within(mine).getByRole("link", { name: "See the rest in Gitlet" });
  expect(rest.getAttribute("href")).toContain("needs=review");
  const person = screen.getByRole("region", { name: "Waiting on a person" });
  expect(await within(person).findByText("No change waits on a person.")).toBeTruthy();
});

// NOTHING WAITING IS SAID ONCE, in one treatment: with both listings ended
// and nothing kept, the card draws one empty state where the two halves were,
// never a caption under the first half beside a full empty state under the
// second. Mutation: give the claim back to the second half alone, and the
// first half's caption draws beside it.
test("Home's card says nothing waits once when both listings ended with nothing", async () => {
  stubFetch((url) =>
    url.pathname === "/query/code_changes" ? { position: POSITION, level: "session" } : undefined,
  );
  mount(<CodeWaiting />);

  expect(await screen.findByText("Nothing waits on a person")).toBeTruthy();
  expect(screen.queryByText("No change is asking your review.")).toBeNull();
  expect(screen.queryByText("No change waits on a person.")).toBeNull();
  expect(screen.queryByRole("region", { name: "Asking your review" })).toBeNull();
  expect(screen.queryByRole("region", { name: "Waiting on a person" })).toBeNull();
});

// ONE HALF WITH ROWS, the other found none: that half says so on its own line,
// as the first half always did, never as a card-sized empty state.
test("Home's card says a half's none on one line when the other half has rows", async () => {
  stubFetch((url) =>
    url.pathname === "/query/code_changes"
      ? url.searchParams.get("needs") === "review"
        ? { changes: [change("web", 42)], position: POSITION, level: "session" }
        : { position: POSITION, level: "session" }
      : undefined,
  );
  mount(<CodeWaiting />);

  expect(await screen.findByText("web!42")).toBeTruthy();
  const person = screen.getByRole("region", { name: "Waiting on a person" });
  expect(await within(person).findByText("No change waits on a person.")).toBeTruthy();
  expect(screen.queryByText("Nothing waits on a person")).toBeNull();
});

const seat = (handle: string) => ({ handle, name: handle }) as unknown as Seat;

const ACTIVITY = {
  seats: [
    {
      handle: "dev",
      changes_opened: 4,
      reviews_given: 9,
      findings_received: 2,
    },
  ],
};

// A SEAT'S CODE TAB lists its open changes on the owner's own index, and the reviews it gave, and for
// an AGENT the three counters its usage days carry; a person's openings and
// reviews count on no seat's day, so a human seat's tab asks none. Mutation:
// ask the owner's changes in no state (refused) or by their last move (a scan of the
// company's), draw the counters for a person, or read them from anything but `seat_activity`.
test("an agent seat's Code tab lists its open changes as Gitlet's rows, its reviews and its code counters", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_changes" && url.searchParams.has("owner")
      ? { changes: [change("web", 42)], position: POSITION, level: "session" }
      : url.pathname.startsWith("/query/code_")
        ? { position: POSITION, level: "session" }
        : undefined,
  );
  const { onSocket } = mount(<SeatCode seat={seat("dev")} human={false} />, ADMIN_VIEWER, {
    seat_activity: ACTIVITY,
  });

  expect(await screen.findByText("web!42")).toBeTruthy();
  await waitFor(() => expect(screen.getAllByText("9").length).toBeGreaterThan(0));
  expect(screen.getAllByText("4").length).toBeGreaterThan(0);
  expect(screen.getByText("Findings received")).toBeTruthy();
  const owned = codeAsks(asked, "code_changes")[0]!;
  expect(owned.searchParams.get("owner")).toBe("dev");
  expect(owned.searchParams.get("state")).toBe("open");
  expect(owned.searchParams.has("sort")).toBe(false);
  expect(owned.searchParams.get("cards")).toBe("true");
  expect(screen.getByRole("list", { name: "Changes" })).toBeTruthy();
  expect(codeAsks(asked, "code_reviews")[0]!.searchParams.get("reviewer")).toBe("dev");
  expect(onSocket.some((q) => q.what === "seat_activity")).toBe(true);
});

// THE REVIEWS ASKED OF A SEAT ARE ITS CODE WORK TOO: the live changes whose ask
// of it stands, Gitlet's rows, and the way to Changes waiting on it. Mutation:
// drop the list, or ask it without needs=review, and this fails.
test("a seat's Code tab lists the changes asking its review", async () => {
  const asked = stubFetch((url) =>
    url.pathname === "/query/code_changes" && url.searchParams.get("needs") === "review"
      ? { changes: [change("web", 7)], position: POSITION, level: "session" }
      : url.pathname.startsWith("/query/code_")
        ? { position: POSITION, level: "session" }
        : undefined,
  );
  mount(<SeatCode seat={seat("dev")} human={false} />, ADMIN_VIEWER, { seat_activity: ACTIVITY });

  const list = await screen.findByRole("list", { name: "Reviews asked" });
  expect(within(list).getByRole("link", { name: "Change 7 of web" })).toBeTruthy();
  const ask = codeAsks(asked, "code_changes").find((u) => u.searchParams.has("needs"))!;
  expect(ask.searchParams.get("reviewer")).toBe("dev");
  expect(ask.searchParams.has("state")).toBe(false);
  const card = screen.getByRole("heading", { name: "Reviews asked" }).closest(".crewlet-card");
  expect(
    within(card as HTMLElement)
      .getByRole("link", { name: "Open in Gitlet" })
      .getAttribute("href"),
  ).toBe("#/gitlet?needs=review&reviewer=dev");
  expect(screen.getByText("No open change")).toBeTruthy();
});

// A SEAT'S OPEN CHANGES AND THE REVIEWS ASKED OF IT FOLLOW THE PUSH FOR ITS
// RECORD: a change of theirs merging or turning, and a review asked of them,
// each write them a code notice, so the frame for the seat asks both again; a
// frame for another seat asks nothing, and the reviews it gave move only by its
// own writes. No timer runs here, so a poll cannot stand in for the push.
// Mutation: drop either list's `refetchOnInboxOf`, and the frame asks it
// nothing.
test("a seat's Code tab asks its open changes and the reviews asked of it again on the push for its record", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  try {
    const asked = stubFetch((url) =>
      url.pathname.startsWith("/query/code_")
        ? { position: POSITION, level: "session" }
        : undefined,
    );
    const { store } = mount(<SeatCode seat={seat("jane")} human />);
    const owned = () =>
      codeAsks(asked, "code_changes").filter((u) => u.searchParams.has("owner")).length;
    const reviews = () =>
      codeAsks(asked, "code_changes").filter((u) => u.searchParams.has("reviewer")).length;
    const given = () => codeAsks(asked, "code_reviews").length;
    await settled(owned, reviews, given);
    expect([owned(), reviews(), given()]).toEqual([1, 1, 1]);
    act(() => store.applyInboxChanged({ handle: "bob" }));
    await settled(owned, reviews, given);
    expect([owned(), reviews(), given()], "a frame for another seat").toEqual([1, 1, 1]);
    act(() => store.applyInboxChanged({ handle: "jane", reason: "merged" }));
    await settled(owned, reviews, given);
    expect([owned(), reviews(), given()], "a frame for this one").toEqual([2, 2, 1]);
  } finally {
    vi.useRealTimers();
  }
});

// A SEAT'S LISTING IS FILLED PAST A PAGE THAT KEPT NOTHING before it says none.
// Mutation: read the first page alone, and "No open change" stands over a change it never read.
test("a seat's Code tab follows next past a page that kept nothing to its change", async () => {
  const asked = stubFetch((url) => {
    if (url.pathname === "/query/code_reviews") return { position: POSITION, level: "session" };
    if (url.pathname !== "/query/code_changes") return undefined;
    return url.searchParams.get("cursor") === "more"
      ? { changes: [change("web", 42)], position: POSITION, level: "session" }
      : { next: "more", position: POSITION, level: "session" };
  });
  mount(<SeatCode seat={seat("dev")} human />);
  const list = await screen.findByRole("list", { name: "Changes" });
  expect(within(list).getByRole("link", { name: "Change 42 of web" })).toBeTruthy();
  expect(screen.queryByText("No open change")).toBeNull();
  expect(codeAsks(asked, "code_changes").some((u) => u.searchParams.get("cursor") === "more")).toBe(
    true,
  );
});

test("a person's Code tab lists their changes and reviews and draws no counters", async () => {
  stubFetch((url) =>
    url.pathname.startsWith("/query/code_") ? { position: POSITION, level: "session" } : undefined,
  );
  const { onSocket } = mount(<SeatCode seat={seat("jane")} human />, ADMIN_VIEWER, {
    seat_activity: ACTIVITY,
  });

  expect(await screen.findByText("No open change")).toBeTruthy();
  expect(screen.getByRole("heading", { name: "Reviews given" })).toBeTruthy();
  expect(screen.queryByText("Findings received")).toBeNull();
  expect(onSocket.some((q) => q.what === "seat_activity")).toBe(false);
});

// A CHANGE'S STATE READS AS GITLET'S GLYPH WHEREVER ITS ROW IS LISTED, in the
// state's ink, and its branches are chips. Mutation: draw Home's rows another way, and this fails.
test("a change's state reads as Gitlet's glyph wherever its row is listed", async () => {
  const rows = (states: string[]) => states.map((state, i) => ({ ...change("web", i + 1), state }));
  const glyphs = async (states: string[]) => {
    for (const state of states) {
      const glyph = await waitFor(() => {
        const found = document.querySelector<HTMLElement>(
          `.code-state-glyph[data-state="${state}"]`,
        );
        expect(found, state).not.toBeNull();
        return found!;
      });
      expect(glyph.querySelector("svg"), state).not.toBeNull();
    }
  };
  const listed = ["open", "draft", "merged"];
  const answer = (states: string[]) => (url: URL) =>
    url.pathname === "/query/code_changes"
      ? { changes: rows(states), position: POSITION, level: "session" }
      : url.pathname === "/query/code_reviews"
        ? { position: POSITION, level: "session" }
        : undefined;

  stubFetch(answer(listed));
  mount(<ChangeList params={{ work: "native:item-1" }} empty={{ title: "None", hint: "" }} />);
  await glyphs(listed);
  expect(document.querySelectorAll(".code-change-branches .code-branch-chip")).toHaveLength(
    listed.length * 2,
  );
  cleanup();

  stubFetch(answer(listed));
  mount(<SeatCode seat={seat("dev")} human={false} />, ADMIN_VIEWER, { seat_activity: ACTIVITY });
  await glyphs(listed);
  cleanup();

  stubFetch(answer(["open", "draft"]));
  mount(<CodeWaiting />);
  await glyphs(["open", "draft"]);
});
