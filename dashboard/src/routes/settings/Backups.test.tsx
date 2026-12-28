/**
 * Backups & retention draws what the fleet has backed up, as `backups`
 * answers it, and takes a backup through `POST /backup`.
 *
 * The invariants: the point marked newest is the ENGINE's — the one the trim
 * reads — and a point the policy does not count says so; each node's own schedule
 * says when it next takes one, why the one it owed is not there and when one was last
 * shown to restore; the history is every backup, a schedule's or a person's, and every
 * test restore, with the host that holds it, a failure drawn as one; and a backup
 * taken here goes to the directory typed, or
 * with the node's scheduled ones where none is, on the node serving the page, with
 * the engine's own outcome said in a toast whether or not the dialog is still
 * open, and a refusal about the directory said on the field.
 */

import { StrictMode } from "react";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { Backups } from "./Backups.tsx";
import { FrameReadings } from "~/app/Shell.tsx";
import { Router } from "~/app/router.tsx";
import { SessionReading } from "~/lib/frameSession.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type {
  BackupNodeRow,
  BackupPointRow,
  BackupRunRow,
  BackupsAnswer,
} from "~/contract/backups.ts";
import type { RetentionReport } from "~/protocol/index.ts";
import { healthFrame } from "~/test/health.ts";
import { withDerived } from "~/test/org.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { engineAlarms } from "~/test/retentionAlarms.ts";
import { engineJson } from "~/test/engineAnswer.ts";

const hoursAgo = (h: number) => new Date(Date.now() - h * 3_600_000).toISOString();

type Schedule = NonNullable<BackupNodeRow["schedule"]>;

/** A node's test restores, the last of which passed over five hours ago. */
const tests = (over: Partial<Schedule["test"]> = {}): Schedule["test"] => ({
  passed: hoursAgo(5.5),
  refused: null,
  in_a_row: 0,
  since: null,
  owed: "",
  needs: 0,
  free: 0,
  unproven: false,
  ...over,
});

/** A node backing itself up every six hours, its newest two hours old. */
const backingUp = (node: string, over: Partial<Schedule> = {}): BackupNodeRow => ({
  node,
  reported: true,
  schedule: {
    dir: `/var/lib/crewlet/backups/${node}`,
    interval_seconds: 21_600,
    kept: 4,
    bytes: 8 * 1024 * 1024 * 1024,
    newest: hoursAgo(2),
    next: hoursAgo(-4),
    taking: null,
    owed: "",
    since: null,
    needs: 0,
    free: 0,
    test: tests(),
    copies: null,
    ...over,
  },
});

/** A node's copies in its bucket, the last of them of the backup two hours old. */
const copies = (
  node: string,
  over: Partial<NonNullable<Schedule["copies"]>> = {},
): Schedule["copies"] => ({
  where: `s3://acme-backups/${node}/`,
  kept: 9,
  newest: hoursAgo(2),
  copying: null,
  since: null,
  failure: "",
  overdue: false,
  ...over,
});

/** The node serving the page, told not to back itself up. */
const off: BackupNodeRow = { node: "node-a", reported: true, schedule: null };

const answer = (): BackupsAnswer => ({
  policy: "engine",
  nodes: [off, backingUp("node-b")],
  points: [
    {
      owner: "node-c",
      kind: "node",
      taken_at: hoursAgo(1),
      dir: "/var/backups/c",
      verified: false,
      bytes: 3 * 1024 * 1024,
      covers: [{ stream: "CREWLET_TRACKER_LOG", generation: 2, seq: 950 }],
      counted: false,
      newest: false,
    },
    {
      owner: "node-a",
      kind: "node",
      taken_at: hoursAgo(2),
      dir: "/var/backups/crewlet-20260929-0200",
      verified: true,
      bytes: 2 * 1024 * 1024,
      covers: [
        { stream: "CREWLET_PAGES_LOG", generation: 1, seq: 450 },
        { stream: "CREWLET_TRACKER_LOG", generation: 2, seq: 900 },
      ],
      counted: true,
      newest: true,
    },
    {
      owner: "operator",
      kind: "operator",
      taken_at: hoursAgo(30),
      verified: true,
      covers: [{ stream: "CREWLET_TRACKER_LOG", generation: 2, seq: 600 }],
      counted: true,
      newest: false,
    },
  ],
  history: [
    {
      // A PRINCIPAL BOUND TO NO SEAT, under its own login (`iam.ActorFor`).
      id: "b-failed",
      at: hoursAgo(1),
      node: "node-b",
      kind: "asked",
      actor: "ops-cron",
      actor_kind: "operator",
      dir: "/full/disk",
      outcome: "failed",
      refused: false,
      summary: "ops-cron: backup to /full/disk failed",
    },
    {
      // A PERSON BOUND TO A SEAT asks AS the seat, and the credential they
      // asked through rides beside them.
      id: "b-landed",
      at: hoursAgo(2),
      node: "node-a",
      kind: "asked",
      actor: "jane",
      actor_kind: "human",
      operator_id: "session:s-1",
      dir: "/var/backups/crewlet-20260929-0200",
      outcome: "applied",
      refused: false,
      summary: "jane backed up",
    },
  ],
  more: false,
  coverage: { nodes: [{ id: "node-a", answered: true, error: "" }], complete: true },
});

const org = {
  name: "Acme",
  roles: [{ name: "Jane Founder", handle: "jane", kind: "human" }],
};

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

/** Who is reading: somebody holding the grant a backup is taken under. */
const OPERATOR = { login: "ops", owner: "ops", grants: ["admin"] };

function mount(
  over: Partial<BackupsAnswer> = {},
  {
    strict = false,
    historySeconds = (30 * 86_400) as number | null,
    viewer = OPERATOR as unknown,
    retention = null as RetentionReport | null,
  } = {},
) {
  const store = new Store();
  store.applyOrg(withDerived(org) as never);
  // A NULL FLOOR IS NO HEALTH READ YET: the socket is open and no frame has
  // arrived, so how far back the log goes is not known.
  if (historySeconds !== null) {
    store.applyHealth(healthFrame({ node: "node-a", event_history_seconds: historySeconds }));
  }
  store.setConnected(true);
  const socket = new LiveSocket(store);
  const query = vi.fn((what: string) => {
    if (what === "backups") return Promise.resolve({ ...answer(), ...over });
    if (what === "viewer") return Promise.resolve(viewer);
    if (what === "retention" && retention) return Promise.resolve(retention);
    return new Promise(() => {});
  });
  (socket as unknown as { query: typeof query }).query = query;
  if (retention) {
    // THE ROW UNDER THE LOGS asks who reads, which the viewer says: the frame's own session is refused.
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => engineJson({ error: "not_found" }, 404)),
    );
  }
  const tree = (
    <ClientContext.Provider value={{ store, socket }}>
      <ToastProvider>
        <LayerHost>
          <FrameReadings>
            <Router>
              {retention ? (
                <SessionReading>
                  <Backups />
                </SessionReading>
              ) : (
                <Backups />
              )}
            </Router>
          </FrameReadings>
        </LayerHost>
      </ToastProvider>
    </ClientContext.Provider>
  );
  // StrictMode is how main.tsx mounts the app: every effect runs, is cleaned
  // up and runs again, which is what a flag only ever cleared does not survive.
  const view = render(strict ? <StrictMode>{tree}</StrictMode> : tree);
  return { view, query };
}

async function settle() {
  await afterMicrotasks();
}

/** `fetch`, answering `POST /backup` as the engine, with the given status and body. */
function backupRoute(status: number, body: unknown) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string, init?: RequestInit) => {
      calls.push(`${init?.method ?? "GET"} ${new URL(url).pathname}${new URL(url).search}`);
      return Promise.resolve(engineJson(body, status));
    }),
  );
  return calls;
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

// THE ROW MARKED NEWEST IS THE ENGINE'S. node-c's copy is newer, and was never
// verified: the screen must not promote it because it is the latest date.
test("the newest counted point is the engine's, and the others say why they are not", async () => {
  mount();
  await settle();
  const points = screen
    .getByText("Newest per node and log")
    .closest(".crewlet-card") as HTMLElement;
  const row = (text: string) =>
    within(points).getByText(text).closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row("node-a")).getByText("counted · newest")).toBeTruthy();
  expect(within(row("node-c")).getByText("not verified")).toBeTruthy();
  expect(within(row("Operator acknowledgement")).getByText("counted")).toBeTruthy();
  // AN ACKNOWLEDGEMENT HAS NO SIZE, and says so rather than printing zero.
  expect(
    within(row("Operator acknowledgement")).getByText("The engine never saw this copy"),
  ).toBeTruthy();
  // The tile names the same point.
  expect(
    screen.getByText("Oldest backup in use").closest(".crewlet-statcard")?.textContent,
  ).toMatch(/node-a/);
});

// EACH LOG'S ACKNOWLEDGEMENT IS ITS OWN ROW, AND EACH IS READ. Under `operator`
// an acknowledgement names one log and the register files it under that log,
// so two acknowledgements share an owner: both rows are drawn, both are what a
// trim reads, and the tile names the older — the log the alarm names first.
test("two logs acknowledged in turn are two rows, both read, the older on the tile", async () => {
  const ack = (stream: string, hours: number): BackupPointRow => ({
    owner: "operator",
    kind: "operator",
    taken_at: hoursAgo(hours),
    verified: true,
    covers: [{ stream, generation: 1, seq: 100 }],
    counted: true,
    newest: true,
  });
  // ONE OWNER, TWO ROWS: a row keyed by its owner alone is two rows React
  // reconciles as one, and it says so here before it draws the wrong one.
  const errors = vi.spyOn(console, "error").mockImplementation(() => {});
  mount({
    policy: "operator",
    points: [ack("CREWLET_PAGES_LOG", 2), ack("CREWLET_TRACKER_LOG", 50)],
  });
  await settle();
  expect(errors.mock.calls.map((c) => String(c[0])).filter((m) => /same key/.test(m))).toEqual([]);
  errors.mockRestore();
  const points = screen
    .getByText("Newest per node and log")
    .closest(".crewlet-card") as HTMLElement;
  expect(within(points).getAllByText("Operator acknowledgement")).toHaveLength(2);
  expect(within(points).getAllByText("counted · newest")).toHaveLength(2);
  const tile =
    screen.getByText("Oldest backup in use").closest(".crewlet-statcard")?.textContent ?? "";
  expect(tile).toMatch(/2d ago/);
  expect(tile).toMatch(/oldest of 2/);
});

const rowOf = (card: string, text: string) =>
  within(screen.getByText(card).closest(".crewlet-card") as HTMLElement)
    .getByText(text)
    .closest(".crewlet-data-grid__row") as HTMLElement;

// EACH NODE'S OWN SCHEDULE: when it next takes one, how often, what it holds and
// where. A schedule somebody switched off and a node that has said nothing yet are
// two different facts, and neither asks for anybody.
// Mutations: draw an unreported node as one with no schedule; read `next` as a
// time that has passed.
test("each node says when it next backs itself up and what it holds", async () => {
  mount({
    nodes: [
      off,
      backingUp("node-b"),
      { node: "node-c", reported: false, schedule: null },
      backingUp("node-d", { kept: 0, bytes: 0, newest: null, next: hoursAgo(-0.2) }),
      backingUp("node-e", { taking: hoursAgo(0), next: hoursAgo(0.01) }),
    ],
  });
  await settle();
  const said = (node: string) => rowOf("Backup schedule", node).textContent ?? "";
  expect(said("node-a")).toMatch(/Off/);
  expect(said("node-b")).toMatch(/Up to date/);
  expect(said("node-b")).toMatch(/in 4h/);
  expect(said("node-b")).toMatch(/6 hours/);
  expect(said("node-b")).toMatch(/8\.0 GiB/);
  expect(said("node-b")).toMatch(/\/var\/lib\/crewlet\/backups\/node-b/);
  expect(said("node-c")).toMatch(/Not reported yet/);
  expect(said("node-d")).toMatch(/Waiting for its first/);
  expect(said("node-e")).toMatch(/Backing up now/);
  const card = screen.getByText("Backup schedule").closest(".crewlet-card") as HTMLElement;
  expect(within(card).queryByRole("alert")).toBeNull();
});

// A BACKUP THAT WAS DUE AND IS NOT THERE says why under its node, with what to do:
// nothing else on the page says it until the newest is old enough for the alarm.
// What passes by itself is said in the row and asks for nobody.
// Mutations: leave the reason to a hover; warn of a node that is catching up.
test("a backup a node could not take says why, and what passes by itself does not warn", async () => {
  mount({
    nodes: [
      backingUp("node-a", {
        owed: "no_room",
        since: hoursAgo(3),
        needs: 5 * 1024 * 1024 * 1024,
        free: 3 * 1024 * 1024 * 1024,
      }),
      backingUp("node-b", { owed: "failed", since: hoursAgo(1) }),
      backingUp("node-c", { owed: "behind", since: hoursAgo(1) }),
      backingUp("node-d", { owed: "no_room", since: hoursAgo(1), needs: 0, free: 1024 }),
    ],
  });
  await settle();
  const card = screen.getByText("Backup schedule").closest(".crewlet-card") as HTMLElement;
  const alerts = within(card)
    .getAllByRole("alert")
    .map((a) => a.textContent ?? "");
  expect(alerts).toHaveLength(3);
  expect(alerts[0]).toMatch(
    /Due .* and not taken: it needs 5\.0 GiB and the disk has 3\.0 GiB free\. Free some, or name a larger disk as backup\.dir/,
  );
  expect(alerts[1]).toMatch(/the copy failed\. The backup history says why\./);
  expect(alerts[2]).toMatch(/the disk filled up as it was copied, with 1\.0 KiB free now/);
  expect(rowOf("Backup schedule", "node-c").textContent).toMatch(/Catching up first/);
});

// WHEN ONE WAS LAST SHOWN TO RESTORE, per node, and what is wrong where none was: the
// page is where the Advisor sends a person whose node nothing proves, so whatever the
// node calls unproven is said here. A backup being replaced and a test waiting for
// what passes by itself are told apart from what needs somebody.
// Mutations: draw a refused newest as the last pass; leave out a node the finding
// names; say a test that waits its turn needs somebody.
test("each node says when a backup was last shown to restore, and what is wrong", async () => {
  mount({
    nodes: [
      backingUp("node-a"),
      backingUp("node-b", { test: tests({ passed: null, since: hoursAgo(1), owed: "busy" }) }),
      backingUp("node-c", {
        test: tests({ refused: hoursAgo(2), in_a_row: 1, since: hoursAgo(1) }),
      }),
      backingUp("node-d", {
        test: tests({ refused: hoursAgo(2), in_a_row: 3, since: hoursAgo(9), unproven: true }),
      }),
      backingUp("node-e", {
        test: tests({
          since: hoursAgo(3),
          owed: "no_room",
          needs: 5 * 1024 * 1024 * 1024,
          free: 3 * 1024 * 1024 * 1024,
        }),
      }),
      backingUp("node-f", { test: tests({ since: hoursAgo(3), owed: "failed" }) }),
      backingUp("node-g", {
        test: tests({ passed: null, since: hoursAgo(30), owed: "behind", unproven: true }),
      }),
      backingUp("node-h", { test: tests({ passed: null }) }),
      off,
    ].map((n, i) => (n === off ? { ...n, node: `node-off-${i}` } : n)),
  });
  await settle();
  const said = (node: string) => rowOf("Backup schedule", node).textContent ?? "";
  expect(said("node-a")).toMatch(/5h ago/);
  expect(said("node-b")).toMatch(/Not yet/);
  expect(said("node-c")).toMatch(/Failed/);
  expect(said("node-d")).toMatch(/Failed/);
  expect(said("node-e")).toMatch(/No room/);
  expect(said("node-f")).toMatch(/Not run/);
  expect(said("node-g")).toMatch(/Overdue/);
  expect(said("node-h")).toMatch(/Not yet/);
  const card = screen.getByText("Backup schedule").closest(".crewlet-card") as HTMLElement;
  const alerts = within(card)
    .getAllByRole("alert")
    .map((a) => a.textContent ?? "");
  expect(alerts).toHaveLength(5);
  expect(alerts[0]).toMatch(
    /^The backup it took .* failed its test restore, so the fleet no longer counts it\. Another is taken at once and tested as soon as it is there\./,
  );
  expect(alerts[1]).toMatch(
    /^The last 3 backups failed their test restore, .* Check the disk they are on, or name another as backup\.dir/,
  );
  expect(alerts[2]).toMatch(
    /^A test restore was due .* and has not passed: it needs 5\.0 GiB and the disk has 3\.0 GiB free\. Free some, or name a larger disk as backup\.dir/,
  );
  expect(alerts[3]).toMatch(/has not passed: it could not be run\. The backup history says why\.$/);
  expect(alerts[4]).toMatch(
    /has not passed: the node is still catching up with the company's logs\.$/,
  );
});

// WHETHER ANY HAS LEFT ITS NODE, per node, and what the bucket answered where none
// arrives: the page is where the Advisor sends a person whose node's copies are late.
// One on its way, one just due and a node told of no bucket need nobody here.
// Mutations: draw a node with no bucket as one that has not copied yet; leave the
// bucket's answer to a hover; keep the column where no node has a bucket.
test("each node says whether its backups reach a bucket, and what the bucket answered", async () => {
  mount({
    nodes: [
      backingUp("node-a", { copies: copies("node-a") }),
      backingUp("node-b", {
        copies: copies("node-b", { copying: hoursAgo(2), since: hoursAgo(1) }),
      }),
      backingUp("node-c", {
        copies: copies("node-c", { since: hoursAgo(3), failure: "access denied" }),
      }),
      backingUp("node-d", {
        copies: copies("node-d", { kept: 0, newest: null, since: hoursAgo(30), overdue: true }),
      }),
      backingUp("node-e"),
      backingUp("node-f", { copies: copies("node-f", { kept: 0, newest: null }) }),
    ],
  });
  await settle();
  const said = (node: string) => rowOf("Backup schedule", node).textContent ?? "";
  expect(said("node-a")).toMatch(/s3:\/\/acme-backups\/node-a\//);
  expect(said("node-b")).toMatch(/Copying now/);
  expect(said("node-c")).toMatch(/Failed/);
  expect(said("node-d")).toMatch(/Overdue/);
  expect(said("node-e")).toMatch(/No bucket/);
  expect(said("node-f")).toMatch(/Not yet/);
  const card = screen.getByText("Backup schedule").closest(".crewlet-card") as HTMLElement;
  const alerts = within(card)
    .getAllByRole("alert")
    .map((a) => a.textContent ?? "");
  expect(alerts).toHaveLength(2);
  expect(alerts[0]).toMatch(
    /^A copy to s3:\/\/acme-backups\/node-c\/ was due .* and has not arrived\. The last try said: “access denied”\. Check the bucket, and backup\.offsite in the node configuration file\.$/,
  );
  expect(alerts[1]).toMatch(
    /^A copy to s3:\/\/acme-backups\/node-d\/ was due .* and has not arrived\.$/,
  );
});

test("a company with no bucket has no column for one", async () => {
  mount({ nodes: [backingUp("node-a"), backingUp("node-b")] });
  await settle();
  const card = screen.getByText("Backup schedule").closest(".crewlet-card") as HTMLElement;
  expect(within(card).queryByText("Bucket")).toBeNull();
  expect(within(card).getAllByText("No bucket")).toHaveLength(2);
});

// EVERY BACKUP, WITH THE HOST THAT HOLDS IT, a failure drawn as one and a person
// drawn as the seat they asked as, with the credential beside.
test("the history lists each backup with its node, its person and its outcome", async () => {
  mount();
  await settle();
  const history = screen.getByText("Backup history").closest(".crewlet-card") as HTMLElement;
  const failed = within(history)
    .getByText("/full/disk")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(failed).getByText("Failed")).toBeTruthy();
  expect(within(failed).getByText("node-b")).toBeTruthy();
  expect(within(failed).getByText("ops-cron")).toBeTruthy();
  const landed = within(history)
    .getByText("/var/backups/crewlet-20260929-0200")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(landed).getByText("Written")).toBeTruthy();
  expect(within(landed).getByRole("link", { name: /Jane Founder/ })).toBeTruthy();
  // THE CREDENTIAL IN WORDS, its id behind the copy control, never the
  // engine's `session:s-1`. Mutation: draw the id as a key cell again.
  expect(within(landed).getByText("Signed-in session")).toBeTruthy();
  expect(
    within(landed).getByRole("button", { name: "Copy the signed-in session's id, s-1" }),
  ).toBeTruthy();
  expect(within(landed).queryByText("session:s-1")).toBeNull();
  expect(screen.getByText("Backup runs").closest(".crewlet-statcard")?.textContent).toMatch(
    /1 failed/,
  );
});

// A SCHEDULE'S OWN BACKUP HAS NOBODY WHO ASKED, and one that failed says why under
// its row: nobody was there to be told, where whoever asks for one is.
// Mutation: draw it as a person's, and it names nobody at all.
test("a scheduled backup says so in the history, and why it failed", async () => {
  mount({
    history: [
      {
        id: "s-failed",
        at: hoursAgo(1),
        node: "node-b",
        kind: "scheduled",
        actor: "",
        dir: "/var/lib/crewlet/backups/node-b/two",
        outcome: "failed",
        refused: false,
        summary: "Scheduled backup failed: the disk is full",
      },
      {
        id: "s-landed",
        at: hoursAgo(7),
        node: "node-b",
        kind: "scheduled",
        actor: "",
        dir: "/var/lib/crewlet/backups/node-b/one",
        outcome: "applied",
        refused: false,
        summary: "Scheduled backup to /var/lib/crewlet/backups/node-b/one (12 streams)",
      },
    ],
  });
  await settle();
  const failed = rowOf("Backup history", "/var/lib/crewlet/backups/node-b/two");
  expect(failed.textContent).toMatch(/On schedule/);
  expect(failed.textContent).toMatch(/Nobody asked for it/);
  const landed = rowOf("Backup history", "/var/lib/crewlet/backups/node-b/one");
  expect(landed.textContent).toMatch(/On schedule/);
  // ONCE, under the one that failed.
  expect(screen.getAllByText("Scheduled backup failed: the disk is full")).toHaveLength(1);
  expect(screen.queryByText(/12 streams/)).toBeNull();
});

// A TEST RESTORE IS A ROW OF ITS OWN: it names the backup it read back, says why it
// did not pass, and one that nobody could run is no word against that backup. The
// figure counts backups, so a test is in it only where one was found wanting.
// Mutations: count the tests as backups taken; draw a test that could not run as a
// backup that failed.
test("a test restore is told apart from the backup it reads", async () => {
  const run = (id: string, over: Partial<BackupRunRow>): BackupRunRow => ({
    id,
    at: hoursAgo(1),
    node: "node-b",
    kind: "test",
    actor: "",
    dir: `/var/lib/crewlet/backups/node-b/${id}`,
    outcome: "failed",
    refused: false,
    summary: "",
    ...over,
  });
  mount({
    history: [
      run("bad", { refused: true, summary: "Test restore failed: a file changed" }),
      run("unread", { summary: "Test restore could not run: no room" }),
      run("good", { outcome: "applied", summary: "Test restore passed" }),
      run("taken", { kind: "scheduled", outcome: "applied", summary: "Scheduled backup" }),
    ],
  });
  await settle();
  const of = (id: string) => rowOf("Backup history", `/var/lib/crewlet/backups/node-b/${id}`);
  expect(within(of("bad")).getByText("Test failed")).toBeTruthy();
  expect(within(of("unread")).getByText("Test not run")).toBeTruthy();
  expect(within(of("good")).getByText("Test passed")).toBeTruthy();
  expect(within(of("taken")).getByText("Written")).toBeTruthy();
  expect(of("good").textContent).toMatch(/On schedule/);
  expect(screen.getAllByText("Test restore failed: a file changed")).toHaveLength(1);
  expect(screen.getAllByText("Test restore could not run: no room")).toHaveLength(1);
  expect(screen.queryByText("Test restore passed")).toBeNull();
  const tile = screen.getByText("Backup runs").closest(".crewlet-statcard")?.textContent ?? "";
  expect(tile).toMatch(/1none failed · 1 failed its test · in/);
});

// THE COUNT SAYS THE SPAN IT COVERS. A history that filled its page stops
// short of the event window, so its failures are not thirty days' worth.
test("a history that filled its page counts failures in that page, not thirty days", async () => {
  mount({ more: true });
  await settle();
  const tile = screen.getByText("Backup runs").closest(".crewlet-statcard")?.textContent ?? "";
  expect(tile).toMatch(/2\+/);
  expect(tile).toMatch(/1 failed · in the newest 2/);
  expect(tile).not.toMatch(/30 days/);
});

// THE SPAN IS THE ENGINE'S. The history is an event-log read, floored where
// the log is, so the count and the empty state name the floor the engine
// REPORTED — a literal here would go on saying thirty days after the retention
// moved — and an engine that reported none is not given a number.
test("the history's span is the one the engine reports", async () => {
  mount({}, { historySeconds: 7 * 86_400 });
  await settle();
  expect(screen.getByText("Backup runs").closest(".crewlet-statcard")?.textContent).toMatch(
    /1 failed · in the last 7 days/,
  );
  cleanup();

  mount({ history: [] }, { historySeconds: 7 * 86_400 });
  await settle();
  expect(screen.getByText("No backup was taken in the last 7 days")).toBeTruthy();
  expect(screen.getByText("Older backups still count above.")).toBeTruthy();
  cleanup();

  mount({ history: [] }, { historySeconds: null });
  await settle();
  expect(screen.getByText("No backup was taken in the event log's window")).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/30 days/);
});

// A BACKUP TAKEN HERE goes to the directory typed — offered beside this node's
// own last copy — and the engine's outcome is said once it lands.
test("taking a backup posts the directory and says what was written", async () => {
  const calls = backupRoute(200, {
    dir: "/var/backups/tonight",
    taken_at: "2026-09-30T12:00:00Z",
    finished_at: "2026-09-30T12:00:04Z",
    node_id: "node-a",
    stores: [{ bytes: 1024 }],
    streams: [{ bytes: 1024 }],
  });
  const { query } = mount();
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  const field = screen.getByLabelText(/Directory/) as HTMLInputElement;
  // THE OFFER IS A SIBLING OF THIS NODE'S LAST COPY, with a fresh leaf.
  expect(field.value).toMatch(/^\/var\/backups\/crewlet-\d{8}-\d{6}$/);
  fireEvent.change(field, { target: { value: "/var/backups/tonight" } });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  expect(calls).toEqual(["POST /backup?dir=%2Fvar%2Fbackups%2Ftonight"]);
  expect((await screen.findAllByText("Backup written on node-a")).length).toBeGreaterThan(0);
  expect(screen.getAllByText(/\/var\/backups\/tonight: 2\.0 KiB in 4s/).length).toBeGreaterThan(0);
  // AND THE HISTORY IS READ AGAIN, so the row it just made appears.
  expect(query.mock.calls.filter(([what]) => what === "backups").length).toBeGreaterThan(1);
});

// ON A NODE WITH A SCHEDULE THE DIRECTORY MAY BE LEFT OUT, and the request then
// carries none: an empty one is refused. The notice says where the node put it, and
// nothing is offered, since a directory beside a scheduled one is one the schedule
// neither counts nor removes.
// Mutations: send the empty field; keep the button held until something is typed;
// offer a directory beside the node's last copy, which is the schedule's.
test("a node with a schedule takes one with no directory named", async () => {
  const own = "/var/lib/crewlet/backups/node-a/20260930T120000.000000000Z";
  const calls = backupRoute(200, {
    dir: own,
    taken_at: "2026-09-30T12:00:00Z",
    finished_at: "2026-09-30T12:00:04Z",
    node_id: "node-a",
    stores: [{ bytes: 2048 }],
    streams: [],
  });
  mount({ nodes: [backingUp("node-a")] });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  const field = screen.getByLabelText(/Directory/) as HTMLInputElement;
  expect(field.value).toBe("");
  expect(screen.getByText(/goes with this node’s scheduled backups/)).toBeTruthy();
  // A RELATIVE ONE IS STILL REFUSED HERE, before the round trip.
  fireEvent.change(field, { target: { value: "tonight" } });
  expect((screen.getByRole("button", { name: "Take backup" }) as HTMLButtonElement).disabled).toBe(
    true,
  );
  fireEvent.change(field, { target: { value: "" } });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  expect(calls).toEqual(["POST /backup"]);
  expect(
    (await screen.findAllByText(new RegExp(`${own}: 2\\.0 KiB in 4s`))).length,
  ).toBeGreaterThan(0);
});

// WITH NO SCHEDULE SOMEBODY HAS TO SAY WHERE, as before: the engine has nowhere of
// its own to put it.
test("a node with no schedule is asked where the backup goes", async () => {
  mount({ points: [] });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  expect((screen.getByLabelText(/Directory/) as HTMLInputElement).value).toBe("");
  expect((screen.getByRole("button", { name: "Take backup" }) as HTMLButtonElement).disabled).toBe(
    true,
  );
});

// A RELATIVE PATH IS REFUSED BEFORE THE ROUND TRIP, and the engine's own
// refusal of a directory is said on the field, in its words.
test("a directory the engine cannot use is said on the field", async () => {
  const calls = backupRoute(400, {
    error: "backup_failed",
    detail: "backup: unusable destination: not empty",
  });
  mount();
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  const field = screen.getByLabelText(/Directory/) as HTMLInputElement;
  fireEvent.change(field, { target: { value: "backups/tonight" } });
  expect(screen.getByText("Use an absolute path on the engine’s host.")).toBeTruthy();
  expect((screen.getByRole("button", { name: "Take backup" }) as HTMLButtonElement).disabled).toBe(
    true,
  );

  fireEvent.change(field, { target: { value: "/var/backups/full" } });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  expect(calls).toHaveLength(1);
  expect(await screen.findByText(/unusable destination: not empty/)).toBeTruthy();
});

// A DESTINATION THE HOST CANNOT CREATE — a path through a regular file — is
// the caller's mistake: the engine answers 400 with its reason, and the reason
// is the field's, never a banner sending the reader to the engine's log.
test("a directory the host cannot create is said on the field", async () => {
  backupRoute(400, {
    error: "backup_failed",
    detail:
      "backup: unusable destination: cannot create /etc/passwd/x: mkdir /etc/passwd: not a directory",
  });
  mount();
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  fireEvent.change(screen.getByLabelText(/Directory/), { target: { value: "/etc/passwd/x" } });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  // THE FIELD SAYS IT: the message sits in the Directory field, whose paths
  // are drawn as chips — so its text is read whole rather than per node.
  const dialog = screen.getByRole("dialog");
  const field = screen.getByLabelText(/Directory/).closest(".crewlet-form-field") as HTMLElement;
  expect(field?.textContent ?? "").toMatch(/mkdir \/etc\/passwd: not a directory/);
  expect(within(dialog).queryByRole("alert")?.textContent ?? "").not.toMatch(/log/);
  expect(screen.queryByText(/api_backup_failed/)).toBeNull();
});

// A READER WITHOUT THE GRANT is told which one before pressing: the button is
// drawn, disabled with the grant a backup is taken under.
test("without Admin the button is held and names the grant", async () => {
  mount({}, { viewer: { login: "jane.doe", owner: "jane.doe", grants: [] } });
  await settle();
  const button = screen.getByRole("button", { name: "Take a backup" });
  expect(
    button.getAttribute("aria-disabled") ?? String((button as HTMLButtonElement).disabled),
  ).toMatch(/true/);
  expect(button.getAttribute("title")).toMatch(/needs Admin/);
});

// CLOSING DOES NOT LOSE THE OUTCOME. The engine finishes a copy whether or not
// anybody waits, so the dialog may be closed mid-copy — and a failure that
// arrives after it closed must still be said, not dropped with the dialog.
test("a failure that arrives after the dialog closed is said as a notice", async () => {
  let answer: (r: Response) => void = () => {};
  vi.stubGlobal(
    "fetch",
    vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))),
  );
  mount();
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  fireEvent.change(screen.getByLabelText(/Directory/), { target: { value: "/var/backups/x" } });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  expect(screen.getByRole("button", { name: "Copying…" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Leave it copying" }));
  await settle();
  expect(screen.queryByLabelText(/Directory/)).toBeNull();

  answer(engineJson({ error: "backup_failed" }, 500));
  await settle();
  expect(
    (await screen.findAllByText("No backup was written to /var/backups/x")).length,
  ).toBeGreaterThan(0);
});

// AN ANSWER NOBODY CAN VOUCH FOR is no failure: something in front of the
// engine answered while the copy may still be running, so the notice says it
// is unconfirmed, never that no backup was written. Mutation: toast every
// refusal under "No backup was written", as the dialog did, and the title
// contradicts its own sentence.
test("an answer after the dialog closed that nobody can vouch for is said unconfirmed", async () => {
  let answer: (r: Response) => void = () => {};
  vi.stubGlobal(
    "fetch",
    vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))),
  );
  mount();
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  fireEvent.change(screen.getByLabelText(/Directory/), { target: { value: "/var/backups/x" } });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Leave it copying" }));
  await settle();

  answer(new Response("<html>504 Gateway Time-out</html>", { status: 504 }));
  await settle();
  expect(
    (await screen.findAllByText("Couldn’t confirm a backup to /var/backups/x")).length,
  ).toBeGreaterThan(0);
  expect(
    screen.getAllByText(/The copy may still finish; check the history\./).length,
  ).toBeGreaterThan(0);
  expect(screen.queryByText("No backup was written to /var/backups/x")).toBeNull();
});

// UNDER STRICTMODE, AS THE APP IS MOUNTED, the dialog still knows it is open:
// its effects run, are cleaned up and run again, and a "still open" flag only
// ever cleared would stay cleared — the dialog never closing on success, its
// button stuck on "Copying…", and a refusal toasted instead of said on the
// field.
test("under StrictMode a taken backup closes the dialog", async () => {
  backupRoute(200, {
    dir: "/var/backups/tonight",
    taken_at: "2026-09-30T12:00:00Z",
    finished_at: "2026-09-30T12:00:04Z",
    node_id: "node-a",
    stores: [{ bytes: 1024 }],
    streams: [],
  });
  mount({}, { strict: true });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  fireEvent.change(screen.getByLabelText(/Directory/), {
    target: { value: "/var/backups/tonight" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  expect(screen.queryByLabelText(/Directory/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Copying…" })).toBeNull();
});

test("under StrictMode a refused directory is said on the field", async () => {
  backupRoute(400, {
    error: "backup_failed",
    detail: "backup: unusable destination: not empty",
  });
  mount({}, { strict: true });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Take a backup" }));
  fireEvent.change(screen.getByLabelText(/Directory/), {
    target: { value: "/var/backups/full" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Take backup" }));
  await settle();
  const field = screen.getByLabelText(/Directory/).closest(".crewlet-form-field") as HTMLElement;
  expect(field?.textContent ?? "").toMatch(/unusable destination: not empty/);
  expect(screen.getByRole("button", { name: "Take backup" })).toBeTruthy();
  expect(screen.queryByText("No backup was written to /var/backups/full")).toBeNull();
});

// A COMMAND IS CODE. With nothing backed up the points table says how to take
// one, and the CLI half of that sentence is something to type, set as code the
// way the rest of Settings sets a command.
test("with nothing backed up, the command that takes one is code", async () => {
  mount({ points: [] });
  await settle();
  expect(screen.getByText("Nothing has been backed up")).toBeTruthy();
  expect(screen.getByText("crewlet backup").tagName).toBe("CODE");
});

// NOTHING BACKED UP IS SAID ONCE, BY THE FIGURE. The two lists each drew an
// empty state of their own as well, three ways of saying it beside the alarm
// that already does; with nothing at all to list they are not drawn.
test("with nothing at all backed up, the figure says so and the lists are not drawn", async () => {
  mount({ points: [], history: [] });
  await settle();
  expect(screen.getByText("none yet")).toBeTruthy();
  expect(screen.queryByText("Nothing has been backed up")).toBeNull();
  expect(screen.queryByText("Backup history")).toBeNull();
});

// A HISTORY A NODE COULD NOT READ IS NOT AN EMPTY ONE: the lists are drawn so
// the note naming the missing node is.
test("an empty history some node could not answer still draws its lists", async () => {
  mount({
    points: [],
    history: [],
    coverage: {
      nodes: [
        { id: "node-a", answered: true, error: "" },
        { id: "node-b", answered: false, error: "no answer within the read budget" },
      ],
      complete: false,
    },
  });
  await settle();
  expect(screen.getByText("Backup history")).toBeTruthy();
  const note = screen.getByText("This history is missing 1 node").closest(".coverage-note");
  expect(note?.textContent).toMatch(/node-b/);
});

/** THE ENGINE'S OWN RENDERING of a fleet with no backup yet: one alarm, every log
 *  named beside its one sentence. */
const report = {
  v: 1,
  node_id: "node-a",
  at: hoursAgo(0),
  domains: [],
  nodes: [],
  register_readable: true,
  presence_readable: true,
  snapshots: [],
  replica: { store_bytes: 0, projected_join_seconds: 0, rejoin_window_seconds: 0 },
  alarms: engineAlarms("never_backed_up"),
} as unknown as RetentionReport;

// WHAT IS WRONG LEADS THE PAGE: the alarms come before the record of backups
// and the panels, and the backup alarm offers the backup it asks for.
test("the alarms lead the page, and the backup they ask for is the page bar's one", async () => {
  mount({}, { retention: { ...report, backup_owner: "platform-oncall" } });
  await settle();
  const alarms = document.getElementById("retention-alarms") as HTMLElement;
  const record = screen.getByText("Oldest backup in use");
  expect(alarms.compareDocumentPosition(record) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  // THE OWNER IS A ROW OF THE POLICY, named once, where somebody is.
  expect(screen.getByText("platform-oncall")).toBeTruthy();
  // ONE TAKE A BACKUP ON THE SCREEN: the bar's, never a second beside the alarm.
  expect(within(alarms).queryByRole("button", { name: "Take a backup" })).toBeNull();
  // THE ALARM POINTS AT IT, and its command-line remedy is folded under it:
  // read whole, the alarm was a manual for the terminal beside the button that
  // does the same thing. Mutation: print the engine's remedy as before and the
  // command is on the page and no disclosure holds it.
  expect(
    within(alarms).getByText("Take one with Take a backup, at the top of this page."),
  ).toBeTruthy();
  const cli = within(alarms).getByRole("button", { name: "From the command line" });
  expect(cli.getAttribute("aria-expanded")).toBe("false");
  const take = screen.getAllByRole("button", { name: "Take a backup" });
  expect(take).toHaveLength(1);
  fireEvent.click(take[0]!);
  expect(await screen.findByRole("dialog")).toBeTruthy();
});

// NOBODY NAMED IS NO ROW: nodes that back themselves up need no one to, and where
// somebody does owe the backups the alarm asks who.
test("the policy names an owner only where there is one", async () => {
  mount({}, { retention: { ...report, backup_owner: "" } });
  await settle();
  expect(screen.getByText("Backups that count")).toBeTruthy();
  expect(screen.queryByText("Backup owner")).toBeNull();
});

// HOW MUCH A LOG MAY HOLD is set for all nodes, in another place: offered with the logs, to whoever
// reads them.
// Mutation: offer it where the logs aren't drawn, or not at all.
test("how large the logs may get is one press away from them", async () => {
  mount({}, { retention: report });
  await settle();
  const sizes = { name: /^Log sizes/ };
  expect(screen.getByRole("link", sizes).getAttribute("href")).toBe(
    "#/settings/nodes?view=settings",
  );
  cleanup();
  mount();
  await settle();
  expect(screen.queryByRole("link", sizes)).toBeNull();
});

// "OPEN ALARMS" LANDS ON THE ALARMS. The engine panel's way to them is
// `at=alarms`, and their list sits below the backups and the banners, so the
// screen brings it into view once the report has drawn it, and only then.
describe("arriving for the alarms", () => {
  let scrolled: Element[] = [];
  beforeEach(() => {
    scrolled = [];
    Object.defineProperty(Element.prototype, "scrollIntoView", {
      configurable: true,
      writable: true,
      value(this: Element) {
        scrolled.push(this);
      },
    });
    // The list is below the fold, as it is under a page of backups.
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement,
    ) {
      const top = this.id === "retention-alarms" ? 2_000 : 0;
      return { top, bottom: top + 40, left: 0, right: 0, width: 0, height: 40 } as DOMRect;
    });
  });
  afterEach(() => {
    vi.restoreAllMocks();
    delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView;
  });

  /**
   * The alarm's headline: the measurement every log was taken alike on, as a
   * sentence, after the logs it names.
   */
  const headline =
    /: No verified backup has been recorded, and the policy asks for one every 24h\.$/;

  test("the alarm list is brought into view", async () => {
    location.hash = "#/settings/backups?at=alarms";
    mount({}, { retention: report });
    await settle();
    expect(scrolled.map((el) => el.id)).toEqual(["retention-alarms"]);
    // Its rows say the kind in words and what was measured as a sentence,
    // with no dash between them.
    expect(screen.getByText("No recent backup")).toBeTruthy();
    expect(screen.getByText(headline).textContent).not.toMatch(/\u2014/);
    // EVERY LOG IS NAMED, each a way to its own page.
    const alarms = document.getElementById("retention-alarms") as HTMLElement;
    for (const domain of (report.alarms[0]?.domains ?? []).flatMap((d) => d.domains)) {
      expect(within(alarms).getByRole("link", { name: domain })).toBeTruthy();
    }
  });

  test("a reader who came for the page is left at its top", async () => {
    location.hash = "#/settings/backups";
    mount({}, { retention: report });
    await settle();
    expect(screen.getByText(headline)).toBeTruthy();
    expect(scrolled).toEqual([]);
  });
});
