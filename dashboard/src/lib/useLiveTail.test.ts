// @vitest-environment node

/**
 * What a live view holds, answer by answer — the fold the hook runs, over
 * values. What the hook adds (asking, the chained poll, a new view per job)
 * is the screens' tests'.
 */

import { describe, expect, test } from "vitest";
import { LIVE_OUTPUT_MAX_BYTES } from "~/contract/executor.ts";
import type { ExecutorOutput, ExecutorTailAnswer } from "~/protocol/index.ts";
import { EMPTY_VIEW, cursorParams, foldTail, trimFront, type LiveView } from "./useLiveTail.ts";
import { utf8Bytes } from "./format.ts";

function answered(output: ExecutorOutput): ExecutorTailAnswer {
  return { outcome: "tail", turn_id: "t", launch_id: "L", output };
}

/** An answer: a reset carrying `text` from `start`, or a delta after it. */
function cursored(
  text: string,
  start: number,
  reset: boolean,
  epoch = "transcript@0",
): ExecutorTailAnswer {
  return answered({
    text,
    source: "transcript",
    cut: false,
    as_of: "2026-10-06T09:00:00Z",
    finished: false,
    behind: 0,
    reset,
    epoch,
    start,
    end: start + utf8Bytes(text),
    digest: `d${start + utf8Bytes(text)}`,
  });
}

describe("a live view", () => {
  // IT ACCUMULATES. A reset carries what there is; every later answer carries
  // what was written since, appended, and the cursor moves to its end.
  //
  // Mutation: replace on every answer, and the second line is all it holds.
  test("holds what it was sent, and asks from where it holds through", () => {
    let view: LiveView = EMPTY_VIEW;
    expect(cursorParams(view)).toEqual({});
    view = foldTail(view, cursored("one\n", 0, true));
    view = foldTail(view, cursored("two\n", 4, false));
    expect(view.text).toBe("one\ntwo\n");
    expect(cursorParams(view)).toEqual({ epoch: "transcript@0", after: 8, digest: "d8" });
    expect(view.dropped).toBe(0);
  });

  // A DELTA FROM ZERO FOLLOWS A VIEW HOLDING THROUGH ZERO — the answers a run
  // that has settled nothing yet is sent, read off the wire as the engine
  // writes them (`sandbox.TestACursorAnswerAlwaysStatesItsOffsets` holds the
  // engine to `start` and `end` being there at 0). An offset left out at 0
  // compared as absent, and the first output a run wrote was thrown away and
  // asked for again a poll later.
  test("follows a reading from offset zero", () => {
    const wire = (output: string): ExecutorTailAnswer =>
      JSON.parse(
        `{"outcome":"tail","turn_id":"t","launch_id":"L","node":"n2","output":${output}}`,
      ) as ExecutorTailAnswer;
    let view = foldTail(
      EMPTY_VIEW,
      wire(
        `{"text":"","source":"none","cut":false,"as_of":"2026-10-06T09:00:00Z","finished":false,` +
          `"epoch":"stderr@0","start":0,"end":0,` +
          `"digest":"e3b0c44298fc1c149afbf4c8996fb924","reset":true}`,
      ),
    );
    expect(cursorParams(view)).toEqual({
      epoch: "stderr@0",
      after: 0,
      digest: "e3b0c44298fc1c149afbf4c8996fb924",
    });
    view = foldTail(
      view,
      wire(
        `{"text":"cloning\\n","source":"stderr","cut":false,"as_of":"2026-10-06T09:00:03Z",` +
          `"finished":false,"epoch":"stderr@0","start":0,"end":8,"digest":"d8"}`,
      ),
    );
    expect(view.text).toBe("cloning\n");
    expect(cursorParams(view)).toEqual({ epoch: "stderr@0", after: 8, digest: "d8" });
  });

  // A RESET REPLACES what the view held, and says where it begins.
  test("replaces what it held on a reset", () => {
    let view = foldTail(EMPTY_VIEW, cursored("old\n", 0, true));
    view = foldTail(view, cursored("new\n", 500, true, "transcript@9"));
    expect(view.text).toBe("new\n");
    expect(view.dropped).toBe(500);
    expect(view.epoch).toBe("transcript@9");
  });

  // A DELTA THAT DOES NOT FOLLOW IS NOT SPLICED: the view keeps what it shows
  // and asks for a reset next, rather than showing a fragment as though it
  // continued the text above it.
  test("never splices a delta that does not follow what it holds", () => {
    let view = foldTail(EMPTY_VIEW, cursored("one\n", 0, true));
    view = foldTail(view, cursored("elsewhere\n", 40, false));
    expect(view.text).toBe("one\n");
    expect(cursorParams(view)).toEqual({});
  });

  // IT HOLDS AT MOST WHAT THE RECORD WILL, dropping its FRONT on a line and
  // counting what it dropped.
  test("drops its front on a line once it is past the record's bound, and counts it", () => {
    const line = "x".repeat(99) + "\n";
    let view = foldTail(EMPTY_VIEW, cursored("start\n", 0, true));
    let at = 6;
    for (let i = 0; i < LIVE_OUTPUT_MAX_BYTES / line.length + 10; i++) {
      view = foldTail(view, cursored(line, at, false));
      at += line.length;
    }
    expect(utf8Bytes(view.text)).toBeLessThanOrEqual(LIVE_OUTPUT_MAX_BYTES);
    expect(view.text.startsWith("x")).toBe(true);
    expect(view.text.includes("start")).toBe(false);
    expect(view.dropped + utf8Bytes(view.text)).toBe(at);
    expect(view.end).toBe(at);
  });

  // IT CARRIES HOW FAR THE HOST'S READING HAS TO GO, each answer's own, none
  // once an answer says none.
  //
  // Mutation: keep the first answer's `behind`, and the caught-up view still
  // says it is behind.
  test("carries how far its reading has to go, and none once caught up", () => {
    const behind = cursored("one\n", 0, true);
    let view = foldTail(EMPTY_VIEW, { ...behind, output: { ...behind.output!, behind: 4096 } });
    expect(view.behind).toBe(4096);
    view = foldTail(view, cursored("two\n", 4, false));
    expect(view.behind).toBe(0);
  });

  // A RESET FROM A READING STILL CATCHING UP DOES NOT REPLACE WHAT IS HELD: a
  // host that let its reading go reads the stream again from its start, and
  // the view keeps its text, its account and its cursor, so the host answers
  // a delta once its reading passes them; a reset that has caught up, or one
  // as far on the same reading, applies.
  //
  // Mutation: apply every reset, and the view jumps back to the stream's start
  // and shows the error stream in place of the transcript.
  test("keeps what it holds through a reset from a reading catching up", () => {
    const held = foldTail(EMPTY_VIEW, cursored("one\ntwo\n", 0, true));
    const behind = (
      answer: ExecutorTailAnswer,
      by: number,
      source: ExecutorOutput["source"] = "transcript",
    ) => ({
      ...answer,
      output: { ...answer.output!, behind: by, source },
    });
    let view = foldTail(held, behind(cursored("start\n", 0, true, "stderr@0"), 4096, "stderr"));
    expect(view.text).toBe("one\ntwo\n");
    expect(view.source).toBe("transcript");
    expect(view.behind).toBe(4096);
    expect(cursorParams(view)).toEqual(cursorParams(held));
    view = foldTail(view, behind(cursored("one\n", 0, true), 2048));
    expect(view.text).toBe("one\ntwo\n");
    view = foldTail(view, cursored("three\n", 8, false));
    expect(view.text).toBe("one\ntwo\nthree\n");
    expect(view.behind).toBe(0);

    const asFar = foldTail(held, behind(cursored("one\ntwo\nfour\n", 0, true), 512));
    expect(asFar.text).toBe("one\ntwo\nfour\n");
    const caughtUp = foldTail(held, cursored("other\n", 0, true, "transcript@1"));
    expect(caughtUp.text).toBe("other\n");
    expect(foldTail(EMPTY_VIEW, behind(cursored("start\n", 0, true), 4096)).text).toBe("start\n");
  });

  // ONLY `not_running` ENDS THE ASKING, and what the view holds stays.
  test("stops on a job that is not running, and on nothing else", () => {
    const held = foldTail(EMPTY_VIEW, cursored("output\n", 0, true));
    for (const outcome of ["launching", "box_paused", "box_gone", "host_silent"] as const) {
      const view = foldTail(held, { outcome, turn_id: "t", launch_id: "L" });
      expect(view.final, outcome).toBe(false);
      expect(view.text, outcome).toBe("output\n");
    }
    const stopped = foldTail(held, {
      outcome: "not_running",
      turn_id: "t",
      launch_id: "L",
      status: "resumed",
    });
    expect(stopped.final).toBe(true);
    expect(stopped.text).toBe("output\n");
  });
});

describe("trimming a view's front", () => {
  test("cuts on a line and counts bytes, not characters", () => {
    const text = "ああ\n" + "b".repeat(10) + "\n";
    const got = trimFront(text, 12);
    expect(got.text).toBe("b".repeat(10) + "\n");
    expect(got.dropped).toBe(utf8Bytes("ああ\n"));
  });

  test("keeps a single line's own end, on a character, marked", () => {
    const got = trimFront("é".repeat(20), 10);
    expect(got.text.startsWith("…")).toBe(true);
    expect(utf8Bytes(got.text.slice(1))).toBeLessThanOrEqual(10);
    expect(got.dropped + utf8Bytes(got.text.slice(1))).toBe(40);
  });
});
