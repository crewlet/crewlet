/**
 * The read cursor's policy, against a clock.
 *
 * Every case here is about a write nobody asked for: one per message, one that
 * moves backwards, one that was lost because the tab closed, and one that
 * silently marks a room read further than the reader got.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { eventually } from "~/test/settle.ts";

import type { WriteAccess } from "~/lib/useWriteAccess.ts";
import type { ActResult } from "~/protocol/act.ts";
import { Store } from "~/protocol/index.ts";
import { GENERATION_STRIDE } from "~/contract/positions.ts";
import { noteReader } from "~/lib/reader.ts";
import {
  markRead,
  packPosition,
  ReadCursors,
  READ_FLUSH_MS,
  StillOwed,
  stillOwed,
} from "./cursor.ts";

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

const at = (generation: number, seq: number) => ({
  stream: "CREWLET_CHAT_LOG",
  generation,
  seq,
});

describe("packing a position", () => {
  test("a cursor is the packed position, generation first", () => {
    // The coordination record holds one integer per room and only ever
    // compares it, so the ordering has to survive the packing: a sequence
    // from an older generation is below every sequence in a newer one however
    // large it is.
    expect(packPosition(at(0, 7))).toBe(7);
    expect(packPosition(at(1, 0))).toBe(GENERATION_STRIDE);
    expect(packPosition(at(1, 2))).toBeGreaterThan(packPosition(at(0, 2 ** 39))!);
  });

  test("a position this browser cannot hold exactly is refused, not rounded", () => {
    // A rounded cursor can land ABOVE the message it was taken from, which
    // marks unread messages read for ever on a record that only moves
    // forward. Refusing leaves the badge up — a failure somebody can see.
    expect(packPosition(at(1 << 20, 5))).toBeNull();
    expect(packPosition(null)).toBeNull();
  });
});

describe("flushing", () => {
  test("a burst of reading is one write, carrying the furthest point", () => {
    // The whole reason this class exists: a reader passing a message every
    // few hundred milliseconds would otherwise put one fleet-wide
    // compare-and-set behind a scroll wheel.
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    for (let seq = 1; seq <= 40; seq++) cursors.see("room-1", packPosition(at(1, seq)));
    expect(flush).not.toHaveBeenCalled();

    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(1);
    expect(flush).toHaveBeenCalledWith({ "room-1": packPosition(at(1, 40)) }, {});
  });

  test("a reader who never stops is still written down, once per interval", () => {
    // THE WINDOW IS A THROTTLE, NOT A QUIET PERIOD, and the difference is the
    // whole behaviour: re-armed on every message, somebody reading steadily
    // for ten minutes would have their cursor written when they STOPPED and
    // not before — so closing the lid mid-room loses the lot, which is the
    // one thing the immediate flushes cannot cover because nothing fires.
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    // One message every half second for three intervals' worth of reading.
    for (let tick = 1; tick <= (READ_FLUSH_MS / 500) * 3; tick++) {
      cursors.see("room-1", packPosition(at(1, tick)));
      vi.advanceTimersByTime(500);
    }
    expect(flush).toHaveBeenCalledTimes(3);
    // And each write carried where the reader had actually reached.
    expect(flush).toHaveBeenLastCalledWith({ "room-1": packPosition(at(1, 90)) }, {});
  });

  test("reading back through history never moves the cursor down", () => {
    // Scrolling back is the common case, and every message passed on the way
    // is one the person has already read. A client that sent them would spend
    // a fleet-wide write to say nothing.
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 90)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    flush.mockClear();

    for (let seq = 89; seq > 0; seq--) cursors.see("room-1", packPosition(at(1, seq)));
    vi.advanceTimersByTime(READ_FLUSH_MS * 3);
    expect(flush).not.toHaveBeenCalled();
  });

  test("leaving a room writes at once rather than waiting out the interval", () => {
    // A room switch, a hidden tab and a closing page are the three moments
    // where the next flush may never happen.
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 12)));
    cursors.flushNow();
    expect(flush).toHaveBeenCalledWith({ "room-1": packPosition(at(1, 12)) }, {});

    // And the interval that was already running does not then write again.
    flush.mockClear();
    vi.advanceTimersByTime(READ_FLUSH_MS * 2);
    expect(flush).not.toHaveBeenCalled();
  });

  test("two rooms read in one interval are one write", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 3)));
    cursors.see("room-2", packPosition(at(1, 9)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(1);
    expect(flush).toHaveBeenCalledWith(
      {
        "room-1": packPosition(at(1, 3)),
        "room-2": packPosition(at(1, 9)),
      },
      {},
    );
  });

  test("a flush that failed is retried rather than lost", async () => {
    // An unreachable engine is not the reader having un-read the room.
    let fail = true;
    const flush = vi.fn(async () => {
      if (fail) throw new Error("unreachable");
      return undefined;
    });
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 5)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    await eventually(() => expect(flush).toHaveBeenCalledTimes(1));

    fail = false;
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(2);
    expect(flush).toHaveBeenLastCalledWith({ "room-1": packPosition(at(1, 5)) }, {});
  });

  // A FLUSH THE ENGINE REFUSED FOR NOW GOES AGAIN WHEN IT SAID, never on the
  // interval: a drain names thirty seconds, which the interval asked at
  // fifteen, and reading meanwhile rides the engine's wait rather than
  // flushing at the interval. Mutation: put it back on the interval and the
  // second flush lands fifteen seconds early.
  test("a flush refused for now goes again on the engine's wait, and reading rides it", async () => {
    const flush = vi.fn(async (_cursors: Record<string, number>): Promise<void> => {
      throw new StillOwed(30_000);
    });
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 5)));
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(1);
    flush.mockImplementation(async () => undefined);
    cursors.see("room-1", packPosition(at(1, 6)));
    await vi.advanceTimersByTimeAsync(30_000 - 1);
    expect(flush).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(flush).toHaveBeenCalledTimes(2);
    expect(flush).toHaveBeenLastCalledWith({ "room-1": packPosition(at(1, 6)) }, {});
  });

  // AND SOONER THAN THE INTERVAL where it said sooner: the two seconds an
  // undecided write names.
  test("a flush the engine could not decide goes again after the wait it named", async () => {
    let refuse = true;
    const flush = vi.fn(async (): Promise<void> => {
      if (refuse) throw new StillOwed(2_000);
    });
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 5)));
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    refuse = false;
    await vi.advanceTimersByTimeAsync(2_000 - 1);
    expect(flush).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(flush).toHaveBeenCalledTimes(2);
  });

  test("a room already written is not written again", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 5)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    flush.mockClear();

    cursors.see("room-1", packPosition(at(1, 5)));
    cursors.flushNow();
    expect(flush).not.toHaveBeenCalled();
  });
});

// "MARK UNREAD" IS THE READER'S OWN WORD about what they read before it, some
// of which still waits for the next flush. The record's cursors only move
// forward, so written after the press it would mark the room read again.
describe("a room marked unread", () => {
  const twelve = packPosition(at(1, 12))!;
  const five = packPosition(at(1, 5))!;

  test("is not read again by what was still waiting to be written", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    cursors.see("room-2", five);
    cursors.rewind("room-1");
    // WHAT STAYS ON SCREEN is reported again, no further than it was read.
    cursors.see("room-1", twelve);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(1);
    expect(flush).toHaveBeenCalledWith({ "room-2": five }, {});
  });

  test("is not read again by a flush that was under way and is put back", async () => {
    let fail: (err: Error) => void = () => undefined;
    const flush = vi.fn(
      (_cursors: Record<string, number>, _threads: Record<string, number>) =>
        new Promise<undefined>((_, reject) => {
          fail = reject;
        }),
    );
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    cursors.see("room-2", five);
    cursors.flushNow();
    cursors.rewind("room-1");
    fail(new Error("unreachable"));
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(2);
    expect(flush).toHaveBeenLastCalledWith({ "room-2": five }, {});
  });

  test("is read again, and its write put back, once the reader reads past what they had read", async () => {
    const thirteen = packPosition(at(1, 13))!;
    const flush = vi
      .fn<(c: Record<string, number>, t: Record<string, number>) => Promise<unknown>>()
      .mockRejectedValueOnce(new Error("unreachable"))
      .mockResolvedValue(undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    cursors.rewind("room-1");
    cursors.see("room-1", thirteen);
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([
      [{ "room-1": thirteen }, {}],
      [{ "room-1": thirteen }, {}],
    ]);
  });

  // MARKED READ AGAIN BY A PRESS, it is a place like any other. Mutation: have
  // `mark` leave the room held back.
  test("is written by Mark as read, and again where that write failed", async () => {
    const flush = vi
      .fn<(c: Record<string, number>, t: Record<string, number>) => Promise<unknown>>()
      .mockRejectedValueOnce(new Error("unreachable"))
      .mockResolvedValue(undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    cursors.rewind("room-1");
    cursors.mark("room-1", twelve);
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([
      [{ "room-1": twelve }, {}],
      [{ "room-1": twelve }, {}],
    ]);
  });

  // A PRESS THAT DID NOT LAND moved nothing, so what had been read there is
  // still to be written: held back while the press was out, never dropped.
  test("by a press that did not land is written as far as it had been read", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    const takeBack = cursors.rewind("room-1");
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
    takeBack();
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": twelve }, {}]]);
  });

  test("by a press that did not land is written where a flush under way failed as well", async () => {
    const flush = vi
      .fn<(c: Record<string, number>, t: Record<string, number>) => Promise<unknown>>()
      .mockRejectedValueOnce(new Error("unreachable"))
      .mockResolvedValue(undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    cursors.flushNow();
    const takeBack = cursors.rewind("room-1");
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(1);
    takeBack();
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([
      [{ "room-1": twelve }, {}],
      [{ "room-1": twelve }, {}],
    ]);
  });

  test("by more presses than one stays unread until none of them holds it", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    const first = cursors.rewind("room-1");
    const second = cursors.rewind("room-1");
    second();
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
    // NOR DOES A PRESS FROM BEFORE the reader read on end the hold of a later one.
    cursors.see("room-1", packPosition(at(1, 13)));
    cursors.rewind("room-1");
    first();
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
  });

  test("by a press that did not land times nothing for a stopped writer, whose screen has gone", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", twelve);
    const takeBack = cursors.rewind("room-1");
    cursors.stop();
    takeBack();
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
  });
});

// WHAT THE SEAT'S RECORD SAYS, AGAINST WHAT WAS READ HERE. A broker put back
// from an older copy of its store has lost marks, and its revisions go on
// below the ones it gave: what this tab read is still true, and is written
// again. A mark that went back by the reader's own hand never is.
describe("a record read again", () => {
  const read = (seq: number) => packPosition(at(1, seq))!;
  /** The chat log's place at each answer, past everything read here. */
  const end = read(100);

  /** The seat's record at `revision`: room-1 read as far as `seq`, all else as [reading] left it. */
  const record = (revision: number, seq: number) => ({
    handle: "ada",
    revision,
    cursors: { "room-1": read(seq), "room-2": read(20) },
    thread_cursors: { "root-1": read(9) },
  });

  /** A writer that has read two rooms and a thread, all of it written at revision 40. */
  function reading() {
    const flush = vi.fn(
      async (_cursors: Record<string, number>, _threads: Record<string, number>) => undefined,
    );
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", read(12));
    cursors.see("room-2", read(20));
    cursors.seeThread("root-1", read(9));
    cursors.flushNow();
    flush.mockClear();
    cursors.follow(record(40, 12), end);
    return { flush, cursors };
  }

  test("older than it was has lost marks: each place read beyond it is written again, by the usual flush", () => {
    const { flush, cursors } = reading();
    cursors.see("room-3", read(30));
    cursors.follow({ handle: "ada", revision: 7, cursors: { "room-1": read(12) } }, end);
    expect(flush).not.toHaveBeenCalled();
    vi.advanceTimersByTime(READ_FLUSH_MS);
    // WHAT WAS WAITING GOES WITH IT, and nothing for the room it still holds.
    expect(flush.mock.calls).toEqual([
      [{ "room-2": read(20), "room-3": read(30) }, { "root-1": read(9) }],
    ]);
  });

  // THE LOG CAN HAVE BEEN PUT BACK WITH IT, and gives its later places out a
  // second time: written, a mark past its end would have messages nobody has
  // read counted as read.
  test("offers nothing past the place in the log it was read at, what was waiting included", () => {
    const { flush, cursors } = reading();
    cursors.see("room-3", read(30));
    cursors.follow({ handle: "ada", revision: 7 }, read(15));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": read(12) }, { "root-1": read(9) }]]);
  });

  test("that is no older offers nothing, whatever it lacks: a mark went back in another tab", () => {
    const { flush, cursors } = reading();
    cursors.follow({ handle: "ada", revision: 41, cursors: { "room-1": read(3) } }, end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    cursors.flushNow();
    expect(flush).not.toHaveBeenCalled();
  });

  test("with a room marked unread in another tab drops what was waiting for that room", () => {
    const { flush, cursors } = reading();
    cursors.see("room-1", read(13));
    cursors.see("room-2", read(21));
    cursors.follow(
      { handle: "ada", revision: 41, cursors: { "room-1": read(3), "room-2": read(20) } },
      end,
    );
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-2": read(21) }, {}]]);
  });

  test("older than it was offers no room marked unread, here or in another tab, until it is read further", () => {
    const { flush, cursors } = reading();
    cursors.rewind("room-1");
    cursors.follow({ handle: "ada", revision: 42, cursors: { "room-1": read(3) } }, end);
    cursors.follow({ handle: "ada", revision: 7 }, end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
    // READ FURTHER, it is the reader's again, and lost once more it is offered.
    cursors.see("room-1", read(14));
    cursors.flushNow();
    cursors.follow({ handle: "ada", revision: 8, cursors: { "room-1": read(14) } }, end);
    flush.mockClear();
    cursors.follow({ handle: "ada", revision: 5 }, end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": read(14) }, {}]]);
  });

  test("older than it was offers a room held back by a press once that press did not land", () => {
    const { flush, cursors } = reading();
    const takeBack = cursors.rewind("room-1");
    cursors.follow(record(7, 3), end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
    takeBack();
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": read(12) }, {}]]);
  });

  // A STATE THAT CAME ALONE, a push's or a flush's own answer, is the record all
  // the same. Mutation: follow only what says how far the log goes.
  test("older than the last flush's own answer has lost what that flush wrote", () => {
    const { flush, cursors } = reading();
    cursors.see("room-1", read(13));
    cursors.flushNow();
    flush.mockClear();
    cursors.follow(record(41, 13), null);
    cursors.follow(record(40, 12), end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": read(13) }, {}]]);
  });

  // Mutation: take it as the last record there and then, and what comes with the
  // log's end is no older.
  test("older than it was offers nothing before the log's end is known, and offers it then", () => {
    const { flush, cursors } = reading();
    cursors.follow(record(7, 3), null);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
    cursors.follow(record(7, 3), end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": read(12) }, {}]]);
  });

  // THE STORE GOES ON FROM WHERE IT WENT BACK TO: a mark that moves back from
  // there is "Mark unread" again. Mutation: measure against the first record.
  test("is measured against the last one, so a room marked unread since the store went back stays so", () => {
    const { flush, cursors } = reading();
    cursors.follow(record(7, 12), end);
    cursors.follow(record(8, 3), end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
  });

  // READ AGAIN IN ANOTHER TAB, a room marked unread is a place like any other.
  // Mutation: have a record that holds all of it leave the room held back.
  test("that holds a room marked unread as read again has it offered once it is lost", () => {
    const { flush, cursors } = reading();
    cursors.rewind("room-1");
    cursors.follow(record(41, 4), end);
    cursors.follow(record(42, 12), end);
    cursors.follow(record(7, 5), end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush.mock.calls).toEqual([[{ "room-1": read(12) }, {}]]);
  });

  test("that holds what is waiting already is not written again", () => {
    const { flush, cursors } = reading();
    cursors.see("room-1", read(13));
    cursors.follow({ handle: "ada", revision: 41, cursors: { "room-1": read(13) } }, end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).not.toHaveBeenCalled();
  });

  test("offers nothing for a stopped writer, whose screen has gone", () => {
    const { flush, cursors } = reading();
    cursors.stop();
    cursors.follow({ handle: "ada", revision: 7 }, end);
    vi.advanceTimersByTime(READ_FLUSH_MS);
    cursors.flushNow();
    expect(flush).not.toHaveBeenCalled();
  });
});

// A STOP IS NOT AN END. React tears an effect down and sets it up again over
// one component's state in development, so the writer the teardown stopped is
// the one the next setup uses — and a stop that could not be undone left the
// read cursor still for the life of the screen. A forgotten person is the
// other thing: resuming them would hand their reading on.
describe("resuming a stopped writer", () => {
  test("takes what is read again, and writes what was pending", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.stop();
    cursors.see("room-1", packPosition(at(1, 20)));
    cursors.resume();
    cursors.see("room-1", packPosition(at(1, 21)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledWith({ "room-1": packPosition(at(1, 21)) }, {});
  });

  test("a failed flush put back while stopped is scheduled again on resuming", async () => {
    const flush = vi.fn(async (_cursors: Record<string, number>): Promise<void> => {
      throw new Error("unreachable");
    });
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 22)));
    cursors.stop();
    cursors.flushNow();
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS * 2);
    expect(flush).toHaveBeenCalledTimes(1);
    flush.mockImplementation(async () => undefined);
    cursors.resume();
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(2);
    expect(flush).toHaveBeenLastCalledWith({ "room-1": packPosition(at(1, 22)) }, {});
  });

  test("never brings a forgotten person back", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.forget();
    cursors.resume();
    cursors.see("room-1", packPosition(at(1, 23)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    cursors.flushNow();
    expect(flush).not.toHaveBeenCalled();
  });
});

// A WRITER IS ONE PERSON'S. The flush goes out as whoever the tab's credential
// names when it is sent, so once the credential names somebody else, what the
// last person read can only be written as the next one — on a record that only
// moves forward, marking the next person's shared rooms read for good.
describe("forgetting a person", () => {
  test("what they read is never written, whenever the next flush would come", () => {
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 30)));
    cursors.forget();
    vi.advanceTimersByTime(READ_FLUSH_MS * 2);
    // The moments that flush at once — leaving, hiding, closing — included.
    cursors.flushNow();
    expect(flush).not.toHaveBeenCalled();
  });

  test("it takes nothing more: the last person's screen is still drawn", () => {
    // Between the credential moving and the screen redrawing, the transcript
    // on screen is still the last person's, reporting what scrolls into view.
    const flush = vi.fn(async () => undefined);
    const cursors = new ReadCursors({ flush });
    cursors.forget();
    cursors.see("room-1", packPosition(at(1, 31)));
    vi.advanceTimersByTime(READ_FLUSH_MS);
    cursors.flushNow();
    expect(flush).not.toHaveBeenCalled();
  });

  test("a flush of theirs that fails is not put back for the next person", async () => {
    // Sent with their credential and lost: retried, it would go out with the
    // next one's.
    let reject: (err: Error) => void = () => undefined;
    const flush = vi.fn(
      () =>
        new Promise<undefined>((_, fail) => {
          reject = fail;
        }),
    );
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 32)));
    cursors.flushNow();
    expect(flush).toHaveBeenCalledTimes(1);
    cursors.forget();
    reject(new Error("unreachable"));
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS * 2);
    cursors.flushNow();
    expect(flush).toHaveBeenCalledTimes(1);
  });
});

describe("whether a flush is still owed", () => {
  // THE FLUSH IS A PRESS LIKE ANY OTHER (`mark_chat_read`), so its outcome is
  // the act transport's, and only some of them leave the cursors to send
  // again. Owed where another try can land; let go where the same flush is
  // refused the same way for as long as the tab is open — or the timer would
  // re-send a doomed write every interval.
  const can: WriteAccess = { can: true, as: "ada", acts: ["mark_chat_read"] };
  const blocked = (block: "offline" | "loading" | "anonymous" | "not_served"): WriteAccess => ({
    can: false,
    block,
    reason: block,
  });
  const result = (kind: "applied" | "pending"): ActResult => ({
    kind,
    tool: "mark_chat_read",
    opId: "r",
    position: null,
    domain: null,
    receipt: {},
    caveats: [],
  });
  const refusal = (retryable: boolean): ActResult => ({
    kind: "refused",
    tool: "mark_chat_read",
    opId: "r",
    code: retryable ? "unavailable" : "invalid",
    sentence: "",
    detail: "",
    hint: "",
    hostRefusal: "",
    fields: [],
    grants: [],
    reason: "",
    retryable,
  });

  test("a flush that landed is not owed", () => {
    expect(stillOwed(result("applied"), can)).toBe(false);
    expect(stillOwed(result("pending"), can)).toBe(false);
  });

  test("one nobody can vouch for is owed: the merge only moves a cursor forward", () => {
    expect(stillOwed({ kind: "unknown", tool: "mark_chat_read", opId: "r", reason: "" }, can)).toBe(
      true,
    );
  });

  test("a refusal the node made is owed, and a refusal of the flush itself is not", () => {
    expect(stillOwed(refusal(true), can)).toBe(true);
    expect(stillOwed(refusal(false), can)).toBe(false);
  });

  test("a flush this browser could not send is owed only while that can clear", () => {
    // Offline, or still learning who it is: the next flush may go. A reader
    // the engine will never record a cursor for: it never will.
    expect(stillOwed(null, blocked("offline"))).toBe(true);
    expect(stillOwed(null, blocked("loading"))).toBe(true);
    expect(stillOwed(null, blocked("anonymous"))).toBe(false);
    expect(stillOwed(null, blocked("not_served"))).toBe(false);
  });
});

// A READ-STATE WRITE'S ANSWER IS THE SEAT'S NEW STATE, and the tab that wrote
// it applies it as it would the push — but only while the tab is still its
// reader, and only a state that says whose it is.
describe("the answer to a read-state write", () => {
  afterEach(() => {
    sessionStorage.clear();
  });

  const state = { handle: "ada", revision: 7, cursors: { "room-1": 30 }, muted: ["room-1"] };

  /** A press that answers `receipt`, after `meanwhile` has run. */
  function press(receipt: unknown, meanwhile: () => void = () => undefined) {
    return {
      access: { can: true, as: "ada", acts: ["mark_chat_read"] },
      run: vi.fn(async (): Promise<ActResult> => {
        meanwhile();
        return {
          kind: "applied",
          tool: "mark_chat_read",
          opId: "r",
          position: null,
          domain: null,
          receipt,
        } as ActResult;
      }),
    } as never;
  }

  test("is this tab's read state", async () => {
    noteReader("person-ada");
    const store = new Store();
    await markRead(press({ read: state }), store, { mute: ["room-1"] }, { done: "Muted" });
    expect(store.state.chatRead).toEqual(state);
  });

  test("is not applied once the tab's reader is somebody else", async () => {
    // Sent for the last reader and answered after the tab was handed over
    // (`lib/session.ts`, which notes the next reader before it reloads):
    // applied, it would replace the next reader's state with the last one's
    // and forget the next reader's live chat along with it.
    noteReader("person-ada");
    const store = new Store();
    store.applyChatRead({ handle: "bo", revision: 3, cursors: {} });
    await markRead(
      press({ read: state }, () => {
        sessionStorage.clear();
        noteReader("person-bo");
      }),
      store,
      { mute: ["room-1"] },
      { done: "Muted" },
    );
    expect(store.state.chatRead?.handle).toBe("bo");
  });

  test("is applied to a tab that learned its reader while it was out", async () => {
    // A tab that had recorded nobody when it sent the write, and adopted the
    // session's principal before the answer came back: the write was made as
    // them, and the tab is still theirs.
    const store = new Store();
    await markRead(
      press({ read: state }, () => noteReader("person-ada")),
      store,
      { mute: ["room-1"] },
      { done: "Muted" },
    );
    expect(store.state.chatRead).toEqual(state);
  });

  test("names its person, or is nothing", async () => {
    // A state that does not say whose it is could not be ordered against the
    // one held — the revision orders one seat's states and nothing else.
    noteReader("person-ada");
    const store = new Store();
    const { handle: _unnamed, ...nameless } = state;
    await markRead(press({ read: nameless }), store, { mute: ["room-1"] }, { done: "Muted" });
    await markRead(press({ cursors: {} }), store, { mute: ["room-1"] }, { done: "Muted" });
    expect(store.state.chatRead).toBeNull();
  });
});

describe("a thread's own place", () => {
  test("rides the same write as the rooms, advance-only, keyed by its root", async () => {
    const flush = vi.fn(
      async (_cursors: Record<string, number>, _threads: Record<string, number>) => undefined,
    );
    const cursors = new ReadCursors({ flush });
    cursors.see("room-1", packPosition(at(1, 4)));
    cursors.seeThread("root-1", packPosition(at(1, 9)));
    // Reading back up a thread is no reading at all.
    cursors.seeThread("root-1", packPosition(at(1, 7)));
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(1);
    expect(flush).toHaveBeenCalledWith(
      { "room-1": packPosition(at(1, 4)) },
      { "root-1": packPosition(at(1, 9)) },
    );
  });

  test("a thread's place a failed flush carried is written with the next one", async () => {
    const flush = vi
      .fn<(c: Record<string, number>, t: Record<string, number>) => Promise<unknown>>()
      .mockRejectedValueOnce(new Error("unreachable"))
      .mockResolvedValue(undefined);
    const cursors = new ReadCursors({ flush });
    cursors.seeThread("root-1", packPosition(at(1, 9)));
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    expect(flush).toHaveBeenCalledTimes(2);
    expect(flush.mock.calls[1]![1]).toEqual({ "root-1": packPosition(at(1, 9)) });
  });
});
