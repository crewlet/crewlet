/**
 * Settings › File storage: what it says of the store and of the collector's
 * last passes.
 */

import { afterEach, describe, expect, test, vi } from "vitest";

import { act, cleanup, render, screen, within } from "@testing-library/react";

import {
  auditRow,
  auditSummary,
  cadenceWords,
  collectSummary,
  FileStorage,
  FileStoragePage,
} from "./FileStorage.tsx";
import { OBJECT_FINDINGS, OBJECTS_STATES } from "~/contract/fleet.ts";
import { Router } from "~/app/router.tsx";
import { backendSummary } from "~/lib/fleetFiles.ts";
import { fmtDate } from "~/lib/format.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { engineFile } from "~/test/engineFiles.ts";
import type { FleetObjects, ReportedObjects } from "~/protocol/types.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";
import { allNodes, filesIn, fleetEngine } from "./fleetSettingsFixtures.ts";
import type { Reply } from "./nodeSettingsFixtures.ts";
import { FLEET_POLL_MS } from "./useFleet.ts";
import type { FleetSettings } from "~/contract/nodeSettings.ts";

/**
 * THE CARD RENDERS THE ENGINE'S OWN ANSWERS: every block below is read from
 * the golden the Go renderer writes (`internal/api/testdata/objects_answer.json`),
 * so a fixture typed here cannot agree with the card while the engine sends
 * something else.
 */
const golden = engineFile<{ fleet: Record<string, FleetObjects> }>(
  "internal/api/testdata/objects_answer.json",
);
function block(name: string): FleetObjects {
  const b = golden.fleet[name];
  if (!b) throw new Error(`the golden has no block named ${name}`);
  return structuredClone(b);
}
function reported(name: string): ReportedObjects {
  const b = block(name);
  if (b.state !== "reported") throw new Error(`${name} is not a report`);
  return b;
}

describe("file storage", () => {
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });
  const now = Date.parse("2026-09-01T12:05:00Z");

  function renderCard(objects?: FleetObjects) {
    // IN A ROUTER, because the node that ran the passes links to its page.
    return render(
      <Router>
        <FileStorage objects={objects} now={now} />
      </Router>,
    );
  }

  /** The whole page over what the fleet is told, with the collector's report. */
  async function mountPage(says: FleetSettings | Reply | (() => FleetSettings | Reply)) {
    fleetEngine(typeof says === "function" ? says : () => says);
    mountSettings(
      <SessionReading>
        <FileStoragePage />
      </SessionReading>,
      { fleet: { objects: block("reported") } },
    );
    await afterMicrotasks();
    expect(screen.getByText("Collector passes")).toBeTruthy();
  }

  test("every state the golden carries is one the contract names", () => {
    for (const b of Object.values(golden.fleet)) {
      expect(OBJECTS_STATES).toContain(b.state);
    }
    // And every state is exercised, so a new one fails here until the card
    // draws it.
    expect(new Set(Object.values(golden.fleet).map((b) => b.state))).toEqual(
      new Set(OBJECTS_STATES),
    );
  });

  // THE CADENCE IS THE ENGINE'S INTERVAL in words, held to the collector's
  // constants by internal/api.TestTheDashboardStatesTheCollectorsCadence.
  test("each pass's cadence is said from the engine's interval", () => {
    expect(cadenceWords(3_600)).toBe("hourly");
    expect(cadenceWords(86_400)).toBe("daily");
    expect(cadenceWords(6 * 3_600)).toBe("every 6 hours");
    renderCard(block("reported"));
    expect(screen.getByText("hourly")).toBeTruthy();
    expect(screen.getByText("daily")).toBeTruthy();
  });

  test("a report names the node that ran it, and both passes", () => {
    renderCard(block("reported"));
    expect(screen.getByText("data-a")).toBeTruthy();
    expect(
      screen.getByText(
        /^Removed 12 objects no file uses, of 1,840 stored \(.*\); abandoned 1 unfinished upload$/,
      ),
    ).toBeTruthy();
    expect(screen.getByText("1,828 named, none missing")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    // NO REFUSAL BESIDE THE COLLECTION.
    expect(screen.queryAllByRole("status").filter((s) => s.textContent)).toEqual([]);
  });

  test("files that cannot be read are an alert naming each file and what was found of it", () => {
    const r = reported("missing");
    renderCard(r);
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("3 files can’t be read");
    const files = r.audit?.found?.missing_files ?? [];
    expect(files.length).toBe(3);
    for (const m of files) {
      expect(alert.textContent).toContain(m.named_by);
      expect(alert.textContent).toContain(`${m.finding} · ${m.object}`);
    }
    // ONE OF EACH FINDING, so each is drawn by what it is called.
    expect(new Set(files.map((m) => m.finding))).toEqual(new Set(OBJECT_FINDINGS));
    expect(screen.getByText("1,828 named, 1 missing, 1 damaged, 1 unanswered")).toBeTruthy();
  });

  test("an audit that failed keeps what the last whole one found, and says it failed", () => {
    renderCard(block("failed"));
    expect(screen.getByRole("alert").textContent).toContain("3 files can’t be read");
    expect(
      screen.getByText(
        /^1,828 named, 1 missing, 1 damaged, 1 unanswered \(a later audit stopped: .*did not answer\)$/,
      ),
    ).toBeTruthy();
  });

  test("a collection that stopped judging says what it deleted first, and why it stopped", () => {
    renderCard(block("skipped"));
    expect(
      screen.getByText(/^Removed 500 objects no file uses, then stopped: a record this node/),
    ).toBeTruthy();
    expect(screen.queryByText(/deleted nothing/)).toBeNull();
    // A REFUSED SWEEP is said beside the collection, with what the identity lacks.
    const refused = screen
      .getAllByRole("status")
      .find((s) => s.textContent?.includes("Unfinished uploads couldn’t be cleared"));
    expect(refused?.textContent).toContain("s3:ListBucketMultipartUploads");
    // No audit has ended: the row says so rather than drawing a zero.
    expect(screen.getByText("Not run yet")).toBeTruthy();
  });

  // NOBODY READS "NOTHING TO REMOVE" where something is kept back: the page says for whose sake, and what
  // ends it, which is a person's to do only while both companies are there.
  test("what is kept for another company in the same place is said, and until when", () => {
    const beside = reported("held");
    renderCard(beside);
    expect(screen.getByText(/^Kept 12 objects no file uses, of 1,840 stored/)).toBeTruthy();
    const said = () => screen.getAllByRole("status").map((s) => s.textContent ?? "");
    expect(said().some((s) => s.includes("Another company uses the same storage"))).toBe(true);
    cleanup();
    const held = beside.collect?.held;
    if (!held) throw new Error("the golden's report is held by nobody");
    held.beside = false;
    renderCard(beside);
    const until = `No files are deleted until ${fmtDate(held.until)}`;
    const left = `Another company used this storage until ${fmtDate(held.left)}`;
    expect(said().some((s) => s.includes(until) && s.includes(left))).toBe(true);
    expect(said().some((s) => s.includes("uses the same storage"))).toBe(false);
  });

  test("uploads the fleet's own bucket kept are said without what an S3 identity lacks", () => {
    const own = reported("missing");
    if (!own.collect) throw new Error("the golden's report has no collection");
    own.collect.sweep_error = "kept 1 whose objects are still named";
    renderCard(own);
    const said = screen
      .getAllByRole("status")
      .find((s) => s.textContent?.includes("kept 1 whose objects are still named"));
    expect(said).toBeTruthy();
    expect(said?.textContent).not.toContain("s3:");
  });

  test("a record the store would not give up is not a fleet with no collection", () => {
    renderCard(block("unavailable"));
    expect(screen.getByRole("alert").textContent).toBe(
      "Couldn’t read the collector’s last report. Files are unaffected.",
    );
    cleanup();
    renderCard(block("not_yet"));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByText("No collection yet")).toBeTruthy();
  });

  // TWO CARDS, EACH NAMED BY ITS SUBJECT, and neither by the page's own
  // title: "File storage" over a page called File storage said it twice.
  test("where the files are and the passes are two cards named by their subjects", async () => {
    const files = filesIn({ in: "s3:https://s3.example.com/files/acme/" });
    await mountPage(allNodes({ "store.objects.backend": { value: "s3" } }, { files }));
    expect(screen.getByText("Where files are kept")).toBeTruthy();
    expect(screen.queryByText("File storage")).toBeNull();
    // THE STORE IS A SETTING of all nodes, drawn as on the page of those (its
    // key is the table's to keep); the node that ran the passes heads their card.
    const store = screen.getByRole("table", { name: "Where files are kept" });
    const row = within(store).getByRole("row", { name: /Store/ });
    expect(
      within(row).getByRole("button", { name: "Copy the setting's key, store.objects.backend" }),
    ).toBeTruthy();
    const cells = within(row).getAllByRole("cell");
    expect(cells.map((c) => c.textContent).slice(0, 2)).toEqual([
      "S3 bucket https://s3.example.com/files/acme/",
      "Set for all nodes",
    ]);
    const passes = screen.getByText("Collector passes").closest(".crewlet-card") as HTMLElement;
    expect(within(passes).getByText("Last run by", { exact: false })).toBeTruthy();
    expect(within(passes).getByRole("link", { name: "data-a" })).toBeTruthy();
  });

  // Mutation: draw nothing of it.
  test("what is set can't be read, says why, and leaves the passes where they are", async () => {
    const message = "The store that keeps what the whole fleet has set can't be read now.";
    await mountPage([503, { error: "unavailable", message }]);
    expect(screen.queryByRole("table", { name: "Where files are kept" })).toBeNull();
    const card = screen.getByText("Where files are kept").closest(".crewlet-card") as HTMLElement;
    expect(within(card).getByRole("status").textContent).toContain(message);
  });

  // IT CAN'T BE CHANGED FROM A READ THAT IS OVER, and nothing else on this page says so.
  // Mutation: hand the row no reason.
  test("what was read last stays, held, with the reason in its row", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    let says: FleetSettings | Reply = allNodes();
    await mountPage(() => says);
    const pencil = () => screen.getByRole("button", { name: /^Change Store/ });
    expect(pencil().getAttribute("aria-disabled")).not.toBe("true");
    says = [503, { error: "unavailable", message: "Not now." }];
    await act(() => vi.advanceTimersByTimeAsync(FLEET_POLL_MS));
    await afterMicrotasks();
    expect(pencil().getAttribute("aria-disabled")).toBe("true");
    const row = screen.getByRole("row", { name: /^Store/ });
    expect(within(row).getAllByText(/can’t be read just now/).length).toBeGreaterThan(0);
  });

  // A BUCKET OF S3'S HAS NO SIZE HERE: what the setting is about is the fleet's own.
  // Mutation: lead to it whatever holds the files.
  test("the room for files leads to its setting where the fleet's own bucket holds them", async () => {
    for (const [store, to] of [
      ["nats", ["#/settings/nodes?view=settings&at=store.objects.nats_max_bytes"]],
      ["s3:https://s3.example.com/files/acme/", []],
    ] as const) {
      await mountPage(allNodes({}, { files: filesIn({ in: store }) }));
      const links = screen.queryAllByRole("link", { name: /^Room for files/ });
      expect(
        links.map((link) => link.getAttribute("href")),
        store,
      ).toEqual(to);
      cleanup();
    }
  });

  // NO RECORD IS NOT AN EMPTY STORE: the page says the node keeps none,
  // rather than drawing nothing under its own heading.
  test("a node that reads no record says it keeps none", () => {
    const { container } = renderCard(undefined);
    expect(container.textContent).toContain("No record of the company's files");
  });

  test("an incomplete audit's count is a floor, and a failed pass says what stopped it", () => {
    expect(
      auditSummary({
        at: "",
        completed: false,
        referenced: 10,
        missing: 2,
        damaged: 0,
        unanswered: 0,
      }),
    ).toBe("10 named so far, at least 2 missing");
    expect(
      auditRow({
        at: "2026-09-01T12:00:00Z",
        completed: false,
        referenced: 0,
        missing: 0,
        damaged: 0,
        unanswered: 0,
        error: "the bucket did not answer",
      }),
    ).toBe("Stopped: the bucket did not answer");
    expect(
      collectSummary({
        at: "",
        completed: false,
        listed: 0,
        aged: 0,
        deleted: 0,
        referenced: 0,
        kept: 0,
        abandoned: 0,
        error: "the bucket did not answer",
      }),
    ).toBe("Stopped: the bucket did not answer");
    expect(backendSummary("gcs:x")).toBe("gcs:x");
  });

  // A PASS THAT REMOVED NOTHING SAYS SO, rather than counting zero twice in a
  // clause ("Deleted 0 objects that no file names, of 0 stored").
  test("a pass that removed nothing says so in a sentence of its own", () => {
    const pass = {
      at: "",
      completed: true,
      aged: 0,
      deleted: 0,
      referenced: 0,
      kept: 0,
      abandoned: 0,
    };
    expect(collectSummary({ ...pass, listed: 0 })).toBe(
      "Nothing is stored yet, so there was nothing to remove",
    );
    expect(collectSummary({ ...pass, listed: 1 })).toBe("Nothing to remove among 1 stored object");
    expect(collectSummary({ ...pass, listed: 1840 })).toBe(
      "Nothing to remove among 1,840 stored objects",
    );
  });
});
