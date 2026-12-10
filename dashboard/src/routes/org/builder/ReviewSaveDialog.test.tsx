/**
 * Review and save: the review states the change and its consequences, the
 * save sends exactly the checked write with its preconditions and a signed
 * summary, and every answer that is not a plain success leads somewhere that
 * cannot lose or duplicate the work.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { DRAFT_STORAGE_KEY } from "./model/persistence.ts";
import { deriveChanges } from "./model/changes.ts";
import { fromDocument, toDocument } from "./model/document.ts";
import { apply, record } from "./model/operations.ts";
import { fixtureCompany, fixtureDerived } from "./model/testkit.ts";
import { reviewParts } from "./ReviewSaveDialog.tsx";
import { changeLines } from "./viewTestkit.tsx";
import { clearSavedRevision } from "./savedRevision.ts";
import { company, Engine, json, mountBuilder, refusal, type SentRequest } from "./testkit.tsx";
import { toastHost, toastText } from "~/testing.tsx";
import { ANNOUNCE_DELAY_MS } from "./Builder.tsx";
import { settled } from "~/test/settle.ts";

// THE SAVED REVISION IS TAB-LIVED MODULE STATE, and the engine here names
// every first save `r-saved`: kept from one case to the next, a save found by
// settling, which carries no epoch, took the previous case's epoch for its own
// (`recordSavedRevision` keeps what was known of one revision).
beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  clearSavedRevision();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
  sessionStorage.clear();
  clearSavedRevision();
  location.hash = "#/";
});

const isWrite = (r: SentRequest) =>
  r.path === "/config" && (r.method === "PATCH" || r.method === "PUT") && !r.query.has("dry_run");

/**
 * Opens the builder, edits the CEO, and opens the review once the check is
 * clean. Answers the review and the mount, whose clock the check runs on.
 */
async function reviewEdit(engine: Engine) {
  return reviewEditAsking(engine, () => null);
}

/** [reviewEdit], with the socket's query channel answering through `query`. */
async function reviewEditAsking(engine: Engine, query: (what: string) => unknown) {
  const mounted = mountBuilder({ engine, query });
  await screen.findByText("Configuration OK");
  fireEvent.click(screen.getByRole("button", { name: "Edit CEO" }));
  await mounted.checkChange();
  await waitFor(() => expect(engine.checks()).toHaveLength(2));
  await screen.findByText("Configuration OK");
  fireEvent.click(screen.getByRole("button", { name: "Review and save" }));
  return { ...mounted, dialog: await screen.findByRole("dialog", { name: "Review and save" }) };
}

describe("the save", () => {
  test("sends the checked merge patch with If-Match and a signed summary, then loads the revision", async () => {
    const engine = new Engine(company());
    const { dialog } = await reviewEdit(engine);
    expect(changeLines(dialog)).toEqual(["CEO · Edited: goal"]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(engine.requests.filter(isWrite)).toHaveLength(1));
    const write = engine.requests.filter(isWrite)[0]!;
    expect(write.method).toBe("PATCH");
    expect(write.query.toString()).toBe("");
    expect(write.headers["If-Match"]).toBe('"r1"');
    expect(write.headers["Content-Type"]).toBe("application/merge-patch+json");
    const expected = company();
    expected.roles![0]!.goal = "Lead and more";
    const { _summary, ...patch } = write.body as { _summary: string };
    expect(patch).toEqual({ roles: expected.roles });
    expect(_summary).toMatch(/^Edited 1 seat \(write [0-9a-f]{32}\)$/);

    await waitFor(() => expect(toastText()).toContain("Saved. The engine is applying it."));
    // Said once: the toast's host is a live region of its own, and the
    // Builder's region repeating it had a screen reader read it twice. The
    // region writes a sentence ANNOUNCE_DELAY_MS after it is asked to, and
    // timers of one delay run in the order they were armed, so one armed now
    // fires after any the save's answer armed: by then the region has said
    // whatever it was going to.
    await act(() => new Promise((r) => setTimeout(r, ANNOUNCE_DELAY_MS)));
    // INSIDE THE BUILDER'S OWN LAYER HOST, not at the document root: a
    // fullscreen canvas renders only its own subtree, so a toast portalled
    // past it is a Save that reports nothing.
    const toaster = toastHost()!;
    expect(toaster.textContent).toContain("Saved.");
    expect(toaster.closest(".org-builder")).not.toBeNull();
    expect(document.querySelector("[data-live-region]")!.textContent).not.toContain("Saved.");
    // The stored revision is loaded, and the kept draft is gone with the work saved.
    await waitFor(() => expect(engine.checks().at(-1)!.headers["If-Match"]).toBe('"r-saved"'));
    expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  // THE WRITE ID IS THE BUILDER'S OWN MARK ON THE RECORD: it rides the stored
  // summary (above), and the form shows the sentence alone, where it printed
  // "(write" and 32 hex characters a reader can do nothing with. Mutation: print
  // the signed summary in the help.
  test("the review shows no write id", async () => {
    const { dialog } = await reviewEdit(new Engine(company()));
    expect(dialog.textContent).not.toMatch(/write [0-9a-f]{8}/);
    expect(within(dialog).getByText(/Kept with this revision/)).toBeDefined();
  });

  // THE SAVED REVISION IS READ BACK, NEVER OVER WORK. The save's own answer
  // keys the base, so the builder is editable while that read is out, and an
  // edit made then already stands on the saved revision.
  test("an edit made while the saved revision is read back is kept", async () => {
    const engine = new Engine(company());
    const { dialog, checkChange } = await reviewEdit(engine);
    let readBack: () => void = () => {};
    engine.script = (r, e) =>
      r.method === "GET" && r.path === "/config" && engine.requests.some(isWrite)
        ? new Promise<Response>((resolve) => {
            readBack = () => resolve(e.answer(r));
          })
        : null;
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(toastText()).toContain("Saved. The engine is applying it."));
    await screen.findByText("editable");
    fireEvent.click(screen.getByRole("button", { name: "Edit Designer" }));
    await checkChange();
    await waitFor(() =>
      expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toContain("Design and more"),
    );

    engine.script = () => null;
    act(() => readBack());
    // The read-back has landed, and every request it caused with it.
    await settled(() => engine.requests.length);
    // Still in the draft, kept, and checked against the saved revision.
    expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toContain("Design and more");
    await waitFor(() => {
      const last = engine.checks().at(-1)!;
      expect(last.headers["If-Match"]).toBe('"r-saved"');
      expect(JSON.stringify(last.body)).toContain("Design and more");
    });
  });

  test("a revision saved first by somebody else leads into update my draft, then back to the review", async () => {
    const engine = new Engine(company());
    const { dialog } = await reviewEdit(engine);
    const next = company();
    next.roles![1]!.goal = "Design things";
    engine.document = next;
    engine.revision = "r2";
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    const update = await screen.findByRole("dialog", { name: "Update my draft and review" });
    fireEvent.click(within(update).getByRole("button", { name: "Update my draft" }));
    const review = await screen.findByRole("dialog", { name: "Review and save" });
    expect(changeLines(review)).toEqual(["CEO · Edited: goal"]);
    await waitFor(() => expect(engine.checks().at(-1)!.headers["If-Match"]).toBe('"r2"'));
  });

  test("a refusal with problems places them on the seats they name and keeps Save disabled", async () => {
    const engine = new Engine(company());
    engine.script = (r) =>
      isWrite(r)
        ? refusal([
            {
              path: "roles[1].goal",
              segments: ["roles", 1, "goal"],
              kind: "invalid",
              message: "roles[1].goal: too long",
            },
          ])
        : null;
    const { dialog } = await reviewEdit(engine);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));

    expect(
      await within(dialog).findByText("Save refused. Fix the problems marked on the chart."),
    ).toBeDefined();
    expect(screen.getByTestId("problems Designer").textContent).toBe("1");
    expect(screen.getByText("1 configuration problem")).toBeDefined();
    expect(
      (within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled,
    ).toBe(true);
    // Refused, so nothing was stored: the kept log carries no save to settle.
    expect(JSON.parse(sessionStorage.getItem(DRAFT_STORAGE_KEY)!).write).toBeUndefined();
  });
});

describe("a save whose answer never arrives", () => {
  test("is found in the revision history and treated as saved", async () => {
    const engine = new Engine(company());
    engine.script = (r, e) => {
      if (isWrite(r)) {
        e.commit(r);
        return Promise.reject(new TypeError("network connection was lost"));
      }
      return null;
    };
    const { dialog } = await reviewEdit(engine);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(toastText()).toContain("Saved. The engine is applying it."));
    expect(engine.sent("GET", "/config/revisions/r-saved")).toHaveLength(1);
    expect(engine.requests.filter(isWrite)).toHaveLength(1);
    // Found by its parent, so what it changed is still that parent's diff.
    expect(screen.getByRole("link", { name: "View changes" }).getAttribute("href")).toBe(
      "#/settings/config?lens=diff&revision=r-saved&against=r1",
    );
  });

  test("that did not land is offered again, and nothing was stored twice", async () => {
    const engine = new Engine(company());
    let first = true;
    engine.script = (r) => {
      if (isWrite(r) && first) {
        first = false;
        return Promise.reject(new TypeError("network connection was lost"));
      }
      return null;
    };
    const { dialog } = await reviewEdit(engine);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(
      await within(dialog).findByText("The save didn’t reach the engine. Try again."),
    ).toBeDefined();
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(toastText()).toContain("Saved. The engine is applying it."));
    expect(engine.revisions.size).toBe(1);
  });

  test("a save that lands after the builder was left still clears the kept draft", async () => {
    const engine = new Engine(company());
    let answer: (response: Response) => void = () => {};
    engine.script = (r, e) => {
      if (!isWrite(r)) return null;
      const revision = e.commit(r);
      return new Promise<Response>((resolve) => {
        answer = () => resolve(json({ revision_id: revision, epoch: 2, warnings: [] }, 201));
      });
    };
    const { checkChange } = mountBuilder({ engine });
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Edit CEO" }));
    await checkChange();
    await waitFor(() => expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).not.toBeNull());
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Review and save" }));
    const dialog = await screen.findByRole("dialog", { name: "Review and save" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(engine.requests.filter(isWrite)).toHaveLength(1));

    cleanup();
    answer(new Response());
    // A kept log of a saved draft would be offered for replay onto its own revision.
    await waitFor(() => expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toBeNull());
  });

  // LEFT BEFORE THE ANSWER CAME, AND THE ANSWER NEVER CAME. The save may have
  // landed, and its kept log offered as an update onto its own revision would
  // replay every operation a second time; so the next visit settles it first.
  describe("after the builder was left", () => {
    /** Saves an edit of the CEO, leaves the builder while the save is out, and loses its answer. */
    async function loseTheAnswer(engine: Engine, { lands }: { lands: boolean }) {
      let offline = false;
      let lose: () => void = () => {};
      engine.script = (r, e) => {
        if (offline && r.method === "GET") return Promise.reject(new TypeError("offline"));
        if (!isWrite(r)) return null;
        if (lands) e.commit(r);
        return new Promise<Response>((_, reject) => {
          lose = () => {
            offline = true;
            reject(new TypeError("network connection was lost"));
          };
        });
      };
      const { dialog } = await reviewEdit(engine);
      fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
      await waitFor(() => expect(engine.requests.filter(isWrite)).toHaveLength(1));
      // Marked before it went, so a reload now would find it too.
      expect(JSON.parse(sessionStorage.getItem(DRAFT_STORAGE_KEY)!).write).toMatch(/^[0-9a-f]+$/);
      cleanup();
      const asked = engine.sent("GET").length;
      lose();
      // Settling from the unmounted builder could not reach the engine either.
      await waitFor(() => expect(engine.sent("GET").length).toBeGreaterThan(asked));
      // Every one of them refused, and what each refusal caused has run.
      await settled(() => engine.requests.length);
      expect(JSON.parse(sessionStorage.getItem(DRAFT_STORAGE_KEY)!).write).toMatch(/^[0-9a-f]+$/);
      engine.script = () => null;
    }

    test("a save that landed is found on the next visit, and its log is not offered", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: true });
      expect(engine.revision).toBe("r-saved");

      const { clock } = mountBuilder({ engine });
      expect(
        await screen.findByText("Your last save was stored and is being applied."),
      ).toBeDefined();
      const checked = engine.checks().length;
      await waitFor(() => expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toBeNull());
      expect(engine.sent("GET", "/config/revisions/r-saved").length).toBeGreaterThan(0);
      // The builder read the saved revision when it opened, so it stands on it
      // already and nothing is read or checked over again: nothing it asked
      // is still out, and no check is armed on the clock.
      await settled(() => engine.requests.length);
      expect(clock.pending).toBe(0);
      expect(engine.checks()).toHaveLength(checked);
      // Neither offered back nor replayed: nothing more was written.
      expect(screen.queryByRole("button", { name: "Keep the draft" })).toBeNull();
      expect(screen.queryByRole("dialog", { name: "Update my draft and review" })).toBeNull();
      expect(engine.requests.filter(isWrite)).toHaveLength(1);
    });

    // LEFT AND OPENED AGAIN WHILE THE SAVE IS STILL OUT. The engine may not
    // have stored it yet, so settling it from the history then would find
    // nothing, give the log back, and have it saved or updated a second time
    // once the first attempt landed. The page waits for its own save instead.
    test("a save still out when the builder opens again is waited for, never settled beside it", async () => {
      const engine = new Engine(company());
      let answerWrite: () => void = () => {};
      engine.script = (r, e) =>
        isWrite(r)
          ? new Promise<Response>((resolve) => {
              answerWrite = () => resolve(e.answer(r));
            })
          : null;
      const { dialog } = await reviewEdit(engine);
      fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
      await waitFor(() => expect(engine.requests.filter(isWrite)).toHaveLength(1));
      cleanup();

      mountBuilder({ engine });
      await screen.findByText("Configuration OK");
      await settled(() => engine.requests.length);
      // Nothing restored or offered, and nothing asked of the history yet.
      expect(screen.getByText("read only")).toBeDefined();
      expect(screen.queryByRole("button", { name: "Keep the draft" })).toBeNull();
      expect(engine.requests.some((r) => r.path.startsWith("/config/revisions/"))).toBe(false);

      // Stored only now, and answered to the page that has left.
      act(() => answerWrite());
      expect(
        await screen.findByText("Your last save was stored and is being applied."),
      ).toBeDefined();
      await waitFor(() => expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toBeNull());
      await waitFor(() => expect(screen.getByText("editable")).toBeDefined());
      expect(screen.queryByRole("dialog", { name: "Update my draft and review" })).toBeNull();
      expect(engine.requests.filter(isWrite)).toHaveLength(1);
      // Standing on the saved revision, with nothing left to carry onto it.
      await waitFor(() => expect(engine.checks().at(-1)!.headers["If-Match"]).toBe('"r-saved"'));
      expect(JSON.stringify(engine.checks().at(-1)!.body)).not.toContain("Lead and more");
    });

    // THIS VISIT NEVER HELD THE SAVED DOCUMENT. It stands on whatever it read,
    // here a colleague's revision built on the save, and settling the save
    // must not relabel that document with the save's revision: every check
    // then named a revision the document was not, and met a conflict.
    test("a save that landed under a later revision leaves the builder on the later one", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: true });
      engine.commit({
        method: "PATCH",
        path: "/config",
        query: new URLSearchParams(),
        headers: {},
        body: { mission: "Somebody else's", _summary: "A colleague's save" },
      });
      expect(engine.revision).toBe("r-saved-2");

      mountBuilder({ engine });
      // Not "being applied": every node applies the colleague's revision,
      // which carries the save. Mutation: toast every landed save as being
      // applied, and this reads so beside a strip saying r-saved-2 is active.
      expect(
        await screen.findByText(
          "Your last save was stored. Revision r-saved-2, built on it, is active now.",
        ),
      ).toBeDefined();
      expect(screen.queryByText("Your last save was stored and is being applied.")).toBeNull();
      await screen.findByText("Configuration OK");
      await settled(() => engine.requests.length);
      expect(engine.checks().map((c) => c.headers["If-Match"])).not.toContain('"r-saved"');
      expect(engine.checks().at(-1)!.headers["If-Match"]).toBe('"r-saved-2"');
      expect(screen.queryByText("The configuration changed")).toBeNull();
    });

    // Given back as any kept draft is: here restored at once, because this
    // page kept it (after a reload it would be offered to keep or discard).
    test("a save that did not land gives its log back, and nothing was stored", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: false });
      expect(engine.revision).toBe("r1");
      const before = engine.checks().length;

      const { checkChange } = mountBuilder({ engine });
      await waitFor(() =>
        expect(JSON.parse(sessionStorage.getItem(DRAFT_STORAGE_KEY)!).write).toBeUndefined(),
      );
      // The log given back is a change to the draft, checked once its
      // debounce runs out.
      await checkChange();
      await waitFor(() =>
        expect(
          engine
            .checks()
            .slice(before)
            .some((c) => JSON.stringify(c.body).includes("Lead and more")),
        ).toBe(true),
      );
      expect(engine.revisions.size).toBe(0);
      expect(engine.requests.filter(isWrite)).toHaveLength(1);
    });

    // Not landed, and somebody else saved since: the log is a kept draft of
    // an older revision, updated onto the newer one like any other, never
    // treated as this visit's own save that met a conflict.
    test("a save that did not land while the company moved on is updated as a kept draft", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: false });
      engine.commit({
        method: "PATCH",
        path: "/config",
        query: new URLSearchParams(),
        headers: {},
        body: { mission: "Somebody else's", _summary: "A colleague's save" },
      });

      const { checkChange } = mountBuilder({ engine });
      const update = await screen.findByRole("dialog", { name: "Restore the kept draft" });
      expect(within(update).getByText("Every change still applies.")).toBeDefined();
      expect(JSON.parse(sessionStorage.getItem(DRAFT_STORAGE_KEY)!).write).toBeUndefined();
      const before = engine.checks().length;
      fireEvent.click(within(update).getByRole("button", { name: "Restore the draft" }));
      await checkChange();
      // Replayed onto the colleague's revision, and checked there.
      await waitFor(() => {
        const after = engine.checks().slice(before);
        expect(after.some((c) => JSON.stringify(c.body).includes("Lead and more"))).toBe(true);
        expect(after.every((c) => c.headers["If-Match"] === '"r-saved"')).toBe(true);
      });
      expect(engine.requests.filter(isWrite)).toHaveLength(1);
      // Nothing of this visit was being saved, so nothing goes on to a review
      // or to a second update of a draft it never had on screen.
      await settled(() => engine.requests.length);
      expect(screen.queryByRole("dialog")).toBeNull();
    });

    test("while the engine still cannot say, the builder waits and edits nothing", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: true });
      engine.script = (r) =>
        r.path.startsWith("/config/revisions/") ? json({ error: "internal" }, 500) : null;

      mountBuilder({ engine });
      expect(await screen.findByText("Checking whether the last save was stored.")).toBeDefined();
      expect(screen.getByText("read only")).toBeDefined();
      // There is no draft on screen to review, only the save to settle.
      expect(screen.queryByRole("button", { name: "Open the review" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Keep the draft" })).toBeNull();

      engine.script = () => null;
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      expect(
        await screen.findByText("Your last save was stored and is being applied."),
      ).toBeDefined();
      await waitFor(() => expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toBeNull());
    });

    /** An engine refusing a read of a revision once, with a `503` naming a two-second wait. */
    function refusingARevisionOnce(): (r: SentRequest) => Response | null {
      let refused = false;
      return (r) => {
        if (refused || r.method !== "GET" || !r.path.startsWith("/config/revisions/")) return null;
        refused = true;
        return json(
          { error: "unavailable", message: "The engine cannot serve this right now." },
          503,
          { "Retry-After": "2" },
        );
      };
    }
    const revisionReads = (engine: Engine) =>
      engine.requests.filter((r) => r.method === "GET" && r.path.startsWith("/config/revisions/"))
        .length;

    // NO PRESS OF THIS VISIT ASKED FOR IT, so a read settling it that the
    // engine refused naming a wait is made again once the wait is out on the
    // builder's clock, and no sooner, the builder checking meanwhile; read
    // once, the save stayed unsettled until Check again was pressed.
    // Mutations: settle it as a press's, read again at once, or wait on the
    // browser's timer rather than the builder's clock, and this fails.
    test("a save a previous visit sent is settled once the engine's wait is out", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: true });
      engine.script = refusingARevisionOnce();
      const { advance } = mountBuilder({ engine });
      expect(await screen.findByText("Checking whether the last save was stored.")).toBeDefined();
      await settled(() => engine.requests.length);
      expect(revisionReads(engine)).toBe(1);
      advance(1_999);
      await settled(() => engine.requests.length);
      expect(revisionReads(engine)).toBe(1);
      advance(1);
      await settled(() => engine.requests.length);
      expect(revisionReads(engine)).toBe(2);
      expect(
        await screen.findByText("Your last save was stored and is being applied."),
      ).toBeDefined();
      await waitFor(() => expect(sessionStorage.getItem(DRAFT_STORAGE_KEY)).toBeNull());
    });

    // IT IS THIS VISIT'S, and the builder left during the wait reads nothing
    // more of it: the next visit settles the save its mark still names.
    // Mutation: keep the wait past the Builder's going, and this fails.
    test("a save whose settling waits out the engine is read for no more once the builder is left", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: true });
      engine.script = refusingARevisionOnce();
      const { clock } = mountBuilder({ engine });
      expect(await screen.findByText("Checking whether the last save was stored.")).toBeDefined();
      await settled(() => engine.requests.length);
      expect(revisionReads(engine)).toBe(1);
      cleanup();
      act(() => clock.advance(30_000));
      await settled(() => engine.requests.length);
      expect(revisionReads(engine)).toBe(1);
      expect(JSON.parse(sessionStorage.getItem(DRAFT_STORAGE_KEY)!).write).toMatch(/^[0-9a-f]+$/);

      mountBuilder({ engine });
      expect(
        await screen.findByText("Your last save was stored and is being applied."),
      ).toBeDefined();
      expect(revisionReads(engine)).toBe(2);
    });

    // A PRESS SETTLES IT AT ONCE, and the wait it takes over reads nothing
    // more: one save is settled by one read. Mutation: leave the settle no
    // press asked for waiting under the press's, and this fails.
    test("Check again during the engine's wait settles the save with one read", async () => {
      const engine = new Engine(company());
      await loseTheAnswer(engine, { lands: true });
      engine.script = refusingARevisionOnce();
      const { advance } = mountBuilder({ engine });
      expect(await screen.findByText("Checking whether the last save was stored.")).toBeDefined();
      await settled(() => engine.requests.length);
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      expect(
        await screen.findByText("Your last save was stored and is being applied."),
      ).toBeDefined();
      expect(revisionReads(engine)).toBe(2);
      advance(30_000);
      await settled(() => engine.requests.length);
      expect(revisionReads(engine)).toBe(2);
    });
  });

  // A LOST ANSWER SETTLED IN THIS VISIT, beneath a colleague's revision built
  // on the save since: the toast and the strip mounted for the save say the
  // same thing, that the later revision is the one active. Mutation: toast
  // the save as being applied, and the two contradict each other on screen.
  test("a lost answer found beneath a later revision says that revision is active", async () => {
    const engine = new Engine(company());
    engine.script = (r, e) => {
      if (!isWrite(r) || e.revision !== "r1") return null;
      e.commit(r);
      e.commit({
        method: "PATCH",
        path: "/config",
        query: new URLSearchParams(),
        headers: {},
        body: { mission: "Somebody else's", _summary: "A colleague's save" },
      });
      return Promise.reject(new TypeError("network connection was lost"));
    };
    const activation = { epoch: 6, revision_id: "r-saved-2", at: "", summary: "" };
    const { dialog } = await reviewEditAsking(engine, (what) =>
      what === "fleet"
        ? {
            nodes: [{ id: "a", roles: ["seats"], broker: "member", seats: 1 }],
            seats: [],
            duties: [],
            unplaceable: [],
            unmanned_roles: [],
            this_node: "a",
            target_epoch: activation.epoch,
            activation,
          }
        : null,
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(toastText()).toContain("Saved. Revision r-saved-2, built on it, is active now."),
    );
    expect(toastText()).not.toContain("The engine is applying it.");
    expect(await screen.findByText("Revision r-saved-2 has been activated since.")).toBeDefined();
    expect(engine.requests.filter(isWrite)).toHaveLength(1);
  });

  test("a second press is recognized as the same write rather than replayed as a conflict", async () => {
    const engine = new Engine(company());
    let history = false;
    engine.script = (r, e) => {
      if (isWrite(r) && e.revision === "r1") {
        e.commit(r);
        return Promise.reject(new TypeError("network connection was lost"));
      }
      if (r.path.startsWith("/config/revisions/") && !history) {
        return json({ error: "internal" }, 500);
      }
      return null;
    };
    const { dialog } = await reviewEdit(engine);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByText(/Couldn’t confirm the save\./)).toBeDefined();
    // Nothing can be edited while the outcome is unknown.
    expect(screen.getByText("read only")).toBeDefined();

    history = true;
    fireEvent.click(within(dialog).getByRole("button", { name: "Save again" }));
    await waitFor(() => expect(toastText()).toContain("Saved. The engine is applying it."));
    const writes = engine.requests.filter(isWrite);
    expect(writes).toHaveLength(2);
    // The same write id, which is how the 409 of the second press was
    // recognized as the operator's own first save.
    expect((writes[1]!.body as { _summary: string })._summary).toBe(
      (writes[0]!.body as { _summary: string })._summary,
    );
    expect(screen.queryByRole("dialog", { name: "Update my draft and review" })).toBeNull();
  });
});

describe("the review", () => {
  test("a company rename cannot be saved until its consequence is acknowledged", async () => {
    const engine = new Engine(company());
    const { checkChange } = mountBuilder({ engine });
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Rename the company" }));
    await checkChange();
    await waitFor(() => expect(engine.checks()).toHaveLength(2));
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Review and save" }));
    const dialog = await screen.findByRole("dialog", { name: "Review and save" });
    expect(changeLines(dialog)).toContain("Company · Name: Changed from Acme to Acme Labs");
    // And for many: every agent seat onboards again under the new id.
    expect(
      within(dialog).getByText(
        "3 seats onboard again because the company is renamed: CEO, Designer, Dev.",
      ),
    ).toBeDefined();
    const save = within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    // The consequence as the engine keys it: the agent id moves, the handle
    // (and with it the mailbox) does not.
    const ack = within(dialog).getByRole("checkbox", {
      name: "I understand what renaming the company does",
    });
    expect(ack.closest(".crewlet-consequence-list")!.textContent).toContain(
      "Every agent onboards again and loses its diary. Handles, mailboxes and episodes stay.",
    );
    fireEvent.click(ack);
    expect(save.disabled).toBe(false);
  });

  // COUNTED SENTENCES READ FOR ONE as well as for many: "1 seat onboard
  // again" is the kind of copy an operator reads as a draft nobody proofread.
  test("a consequence about a single seat agrees with its count", async () => {
    const engine = new Engine(company());
    const { checkChange } = mountBuilder({ engine });
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Rename Engineering" }));
    await checkChange();
    await waitFor(() => expect(engine.checks()).toHaveLength(2));
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Review and save" }));
    const dialog = await screen.findByRole("dialog", { name: "Review and save" });
    expect(
      within(dialog).getByText(
        "1 seat onboards again because a unit it belongs to is renamed: Dev.",
      ),
    ).toBeDefined();
  });

  // A REPLACED SEAT'S MASKED CREDENTIALS are gone once the save lands, and the
  // review is the last place that says so.
  test("a replacement names the credentials it does not carry over", () => {
    const doc = fixtureCompany();
    doc.units![0]!.roles![1]!.mcp_env = { git: { TOKEN: "__redacted__" } };
    const base = fromDocument(doc);
    const recorded = record(base, {
      type: "replaceSeat",
      target: "seat:dev",
      key: "new:d",
      handle: "developer",
    });
    if (!recorded.ok) throw new Error(recorded.message);
    const applied = apply(base, recorded.op);
    const changes = deriveChanges({
      base: { draft: base, derived: fixtureDerived(doc) },
      next: {
        draft: applied.draft,
        derived: fixtureDerived(toDocument(applied.draft).document),
      },
      ops: [recorded.op],
      reports: [applied.report],
    });
    expect(reviewParts(changes).follows.map((f) => f.text)).toContain(
      "Dev starts without @dev's credentials mcp_env.git.TOKEN: the dashboard never holds their values, so they do not carry over.",
    );
  });

  // EVERY VALUE THAT MOVES IS A ROW on its subject, said once, whether the
  // draft set it or the engine derives it; what has no before and after is a fact.
  test("changes are grouped by subject, derived values included", () => {
    const seat = (key: string, name: string) => ({ key, kind: "seat" as const, name });
    const dev = seat("seat:dev", "Dev");
    const vp = seat("seat:vp", "VP Engineering");
    const platform = { key: "unit:platform", kind: "unit" as const, name: "Platform" };
    const parts = reviewParts({
      derivedKnown: true,
      added: [seat("new:a", "Analyst")],
      removed: [],
      renamed: [],
      moved: [{ ref: dev, from: platform, to: { key: "company", kind: "company", name: "Acme" } }],
      edited: [],
      companyRename: null,
      onboarding: [{ cause: "move", seats: [dev] }],
      unitRenames: [],
      reportsTo: [{ ref: dev, before: vp, after: null, orderOnly: false }],
      leads: [
        { ref: platform, before: vp, beforeInherited: true, after: null, afterInherited: false },
      ],
      channels: [],
      routing: [],
      credentialServers: [{ ref: dev, gained: [], lost: ["tracker"] }],
      uncarriedCredentials: [],
      clearedReferences: [],
      datadogFallback: { before: "dev", after: "sre" },
      gitlabAccessLevels: [{ handle: "dev", before: "developer", after: null }],
      massRemoval: null,
      acknowledgements: ["credential_servers"],
      summary: "",
    });
    const rows = parts.changes.flatMap((g) =>
      g.rows.map((r) => `${g.subject} · ${r.label} · ${r.kind}`),
    );
    expect(rows).toEqual([
      "Analyst · Seat · added",
      "Dev · Unit · changed",
      "Dev · Reports to · changed",
      "Dev · Tool credentials · removed",
      "Platform · Lead · changed",
      "Company · Datadog fallback · changed",
      "@dev · GitLab access level · removed",
    ]);
    expect(parts.follows.map((f) => f.text)).toEqual([
      "1 seat onboards again because it moves to another unit: Dev.",
    ]);
  });

  test("an empty audit summary cannot be saved", async () => {
    const engine = new Engine(company());
    const { dialog } = await reviewEdit(engine);
    fireEvent.change(within(dialog).getByLabelText("Audit summary"), { target: { value: "  " } });
    expect(
      (within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled,
    ).toBe(true);
  });
});

// A SEAT WITH NO CONTACT IDENTITY IS THE ENGINE'S TO WARN ABOUT, and only
// where it costs something: on a company talking on Mattermost or Slack the
// check warns at the seat's `contact`, and the review lists that with every
// other warning. The review used to name every such seat itself, on every
// company, as one "no agent can mention" — which the engine's own chat makes
// false, since an agent there mentions a person by their seat. Mutation:
// draw the old notice again and the first half goes red; drop the warnings
// section and the second does.
describe("a human seat with no contact identity", () => {
  const withPerson = () => {
    const doc = company();
    doc.roles!.push({ name: "Founder", handle: "founder", kind: "human", goal: "Run it" });
    return doc;
  };

  test("is not called unreachable by the review on its own", async () => {
    const engine = new Engine(withPerson());
    const { dialog } = await reviewEdit(engine);
    expect(dialog.textContent).not.toMatch(/contact identity|can mention/);
  });

  test("is listed in the engine's own words where the check warns about it", async () => {
    const engine = new Engine(withPerson());
    const advisory =
      'the human seat "founder" has no account on Slack, so nothing addressed to it there reaches anybody.';
    engine.script = (r, e) =>
      r.query.get("dry_run") !== "true" ? null : withAdvisory(e.answer(r));
    const withAdvisory = async (answered: Response) => {
      const checked = (await answered.json()) as Record<string, unknown>;
      return json({
        ...checked,
        warnings: [
          {
            kind: "advisory",
            ref: "",
            path: "roles[2].contact",
            segments: ["roles", 2, "contact"],
            seat: "founder",
            unit: "",
            from: "",
            to: "",
            message: advisory,
          },
        ],
      });
    };
    const { checkChange } = mountBuilder({ engine });
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Edit CEO" }));
    await checkChange();
    await waitFor(() => expect(engine.checks()).toHaveLength(2));
    await screen.findByText("Configuration OK");
    fireEvent.click(screen.getByRole("button", { name: "Review and save" }));
    const dialog = await screen.findByRole("dialog", { name: "Review and save" });
    const warnings = within(dialog).getByRole("group", { name: "Warnings" });
    // IN THE ENGINE'S WORDS, its first word raised.
    expect(warnings.textContent).toContain(advisory.charAt(0).toUpperCase() + advisory.slice(1));
  });
});
