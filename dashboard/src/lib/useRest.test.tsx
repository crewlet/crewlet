/**
 * The one REST loader's contract.
 *
 * Each case is a rule one of the four hand-rolled loaders it replaced either
 * broke or kept by remembering to: an answer nobody was waiting for, a screen
 * that had gone, a refusal left beside the last answer, and a wait the engine
 * named.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, describe, expect, test, vi } from "vitest";

import { restErrorCode, useRest } from "./useRest.ts";
import { retryFailedReads } from "./failedReads.ts";
import { refusalText } from "./refusal.ts";
import { ClientContext } from "./store-hooks.ts";
import { LiveSocket, RestError, Store } from "~/protocol/index.ts";
import { EVERY_QUESTION, session } from "~/protocol/session.ts";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

/** A read whose answers the test settles by hand, one per call. */
function scripted<T>() {
  const calls: {
    signal: AbortSignal;
    resolve: (value: T) => void;
    reject: (err: unknown) => void;
  }[] = [];
  const read = vi.fn(
    (signal: AbortSignal) =>
      new Promise<T>((resolve, reject) => {
        calls.push({ signal, resolve, reject });
      }),
  );
  return { read, calls };
}

/** A refusal, with the `Retry-After` it carried in whole seconds, or none. */
const refused = (status: number, retryAfter: number | null = null) =>
  new RestError(status, { error: "refused" }, retryAfter, true);

describe("an answer belongs to the read that asked for it", () => {
  test("a superseded read's answer is dropped and its request aborted", async () => {
    const { read, calls } = scripted<string>();
    const { result, rerender } = renderHook(({ key }) => useRest(key, read), {
      initialProps: { key: "/a" },
    });
    rerender({ key: "/b" });
    expect(calls).toHaveLength(2);
    expect(calls[0]!.signal.aborted).toBe(true);

    // The newer read answers first; the older one landing after it must not
    // put `/a`'s answer on a screen showing `/b`.
    await act(async () => calls[1]!.resolve("b"));
    await act(async () => calls[0]!.resolve("a"));
    expect(result.current.data).toBe("b");
  });

  test("an unmounted screen's read is aborted and writes nothing", async () => {
    const { read, calls } = scripted<string>();
    const { result, unmount } = renderHook(() => useRest("/secrets", read));
    const before = result.current;
    unmount();
    expect(calls[0]!.signal.aborted).toBe(true);
    await act(async () => calls[0]!.resolve("late"));
    expect(result.current).toBe(before);
  });

  test("a changed key shows nothing of the old one until it answers", async () => {
    const { read, calls } = scripted<string>();
    const { result, rerender } = renderHook(({ key }) => useRest(key, read), {
      initialProps: { key: "/a" },
    });
    await act(async () => calls[0]!.resolve("a"));
    expect(result.current.data).toBe("a");

    rerender({ key: "/b" });
    expect(result.current.data).toBeNull();
    expect(result.current.loading).toBe(true);
  });

  test("a null key reads nothing and is not loading", () => {
    const { read } = scripted<string>();
    const { result } = renderHook(() => useRest(null, read));
    expect(read).not.toHaveBeenCalled();
    expect(result.current.loading).toBe(false);
    expect(result.current.data).toBeNull();
  });
});

describe("what a failure leaves on screen", () => {
  // A GUARDED HALF DRAWN BESIDE THE ENGINE'S REFUSAL is the one thing a
  // refused re-read must never leave: the engine said something about the
  // read, and the last answer contradicts it.
  test("a refusal replaces the last answer", async () => {
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/secrets", read));
    await act(async () => calls[0]!.resolve("rows"));

    void act(() => void result.current.reload());
    await act(async () => calls[1]!.reject(refused(401)));
    expect(result.current.data).toBeNull();
    expect(result.current.code).toBe("unauthorized");
  });

  // A request that never reached the engine says nothing about the answer.
  test("a request that never arrived keeps the last answer beside its error", async () => {
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/secrets", read));
    await act(async () => calls[0]!.resolve("rows"));

    void act(() => void result.current.reload());
    await act(async () => calls[1]!.reject(refused(0)));
    expect(result.current.data).toBe("rows");
    expect(result.current.code).toBe("closed");
  });

  // A READ WHOSE OWN CODE THREW is a fault of the dashboard's own
  // ([RestError.fault]), which knows nothing of what came back: no answer the
  // reader could not read, no mark, and no code, since the engine's codes are
  // its own (`unreadable_body` among them). It is a read that failed, said in
  // the fault's one sentence, never in the exception's words, which are a
  // program's ("Rows is not iterable." was said as the dashboard's), and the
  // fault still reaches the console, as every uncaught error does.
  // Mutations: make it an answer the reader could not read, and it is said as
  // one cut short or not the engine's; name it with a code, or keep the
  // exception's message as its detail, and the row says so; drop the rethrow,
  // and the fault is lost.
  test("a read that throws something else is a fault, never its exception or an answer", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/secrets", read));
    const fault = new TypeError("rows is not iterable");
    await act(async () => calls[0]!.reject(fault));
    const error = result.current.error;
    expect([error?.fault, error?.unread, error?.marked, error?.code, error?.detail]).toEqual([
      true,
      false,
      false,
      "",
      "",
    ]);
    expect(refusalText(error)).toBe("This could not be done.");
    expect(result.current.code).toBe("query_failed");
    expect(() => vi.runOnlyPendingTimers()).toThrow(fault);
  });
});

describe("a retry is the engine's to schedule", () => {
  test("a refusal with Retry-After is read again, quietly, after exactly that wait", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/setup/integrations", read));
    await act(async () => calls[0]!.reject(refused(503, 4)));
    expect(result.current.code).toBe("unavailable");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_999);
    });
    expect(read).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(read).toHaveBeenCalledTimes(2);
    // QUIET: the banner stays until the answer replaces it.
    expect(result.current.loading).toBe(false);

    await act(async () => calls[1]!.resolve("listing"));
    expect(result.current.data).toBe("listing");
    expect(result.current.error).toBeNull();
  });

  // A 503 WITH NO HINT is a node no wait repairs — no keyring, no surface —
  // and re-asking it only repeats the refusal.
  test("a refusal without one is not read again on its own", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/secrets", read));
    await act(async () => calls[0]!.reject(refused(503)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600_000);
    });
    expect(read).toHaveBeenCalledTimes(1);
    // AND IT SAYS SO: unavailable, with a refusal whose zero wait tells the
    // banner that asking again will not change it.
    expect(result.current.code).toBe("unavailable");
    expect(result.current.refusal).toMatchObject({ retryAfter: 0 });
  });

  // A POLL IS NO WAY ROUND THE ENGINE'S WAIT: a tick of its own asks a node
  // that said ten seconds at four and eight, and asks one no wait repairs for
  // as long as the screen is open. It asks again once a read answers.
  // Mutations: let a tick through while the wait runs, or after a zero.
  test("a poll asks nothing while the engine's wait runs, and is held by one naming none", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/runs", read, { pollMs: 4_000 }));
    await act(async () => calls[0]!.reject(refused(503, 10)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(9_999);
    });
    expect(read).toHaveBeenCalledTimes(1);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(read).toHaveBeenCalledTimes(2);

    await act(async () => calls[1]!.reject(refused(503)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(read).toHaveBeenCalledTimes(2);

    void act(() => void result.current.reload());
    await act(async () => calls[2]!.resolve("rows"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_000);
    });
    expect(read).toHaveBeenCalledTimes(4);
  });

  // A 503 SOMETHING IN FRONT OF THE ENGINE WROTE names nobody's wait, so the
  // poll keeps its cadence through it. Mutation: hold the poll on any 503.
  test("a poll keeps its cadence through a 503 the engine did not write", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/runs", read, { pollMs: 4_000 }));
    await act(async () => calls[0]!.reject(new RestError(503, { error: "x" }, 10, false)));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_000);
    });
    expect(read).toHaveBeenCalledTimes(2);
  });

  test("a newer read cancels the older read's retry", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/secrets", read));
    await act(async () => calls[0]!.reject(refused(503, 5)));
    void act(() => void result.current.reload());
    await act(async () => calls[1]!.resolve("rows"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(read).toHaveBeenCalledTimes(2);
  });
});

describe("what makes it read again", () => {
  // THE BANNER'S TRY AGAIN ASKS A FAILED REST READ TOO: `QueryState` draws it
  // for a REST read's failure as for a question's, and the set it asks held
  // only questions, so on a REST screen it asked nothing. Mutation: leave the
  // REST read out of that set, and the second read never goes out.
  test("Try again asks a failed read again, loudly, and nothing once it answered", async () => {
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/starters", read));
    await act(async () => calls[0]!.reject(refused(500)));
    expect(result.current.error).not.toBeNull();

    act(() => retryFailedReads());
    expect(read).toHaveBeenCalledTimes(2);
    expect(result.current.loading).toBe(true);

    await act(async () => calls[1]!.resolve("themes"));
    expect(result.current.data).toBe("themes");
    act(() => retryFailedReads());
    expect(read).toHaveBeenCalledTimes(2);
  });

  test("a poll re-reads quietly, keeping what is on screen", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/runs", read, { pollMs: 4_000 }));
    await act(async () => calls[0]!.resolve("one"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(4_000);
    });
    expect(read).toHaveBeenCalledTimes(2);
    expect(result.current.loading).toBe(false);
    expect(result.current.data).toBe("one");
  });

  // Mutation: ask at every tick, and an answer slower than the poll never arrives.
  test("a poll waits for the answer that is on its way, however slow", async () => {
    vi.useFakeTimers();
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/runs", read, { pollMs: 1_500 }));
    const pass = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    await pass(4_000);
    expect(read).toHaveBeenCalledTimes(1);
    expect(calls[0]!.signal.aborted).toBe(false);
    await act(async () => calls[0]!.resolve("one"));
    expect(result.current.data).toBe("one");
    await pass(1_500);
    expect(read).toHaveBeenCalledTimes(2);
    await act(async () => calls[1]!.reject(refused(500)));
    await pass(1_500);
    expect(read).toHaveBeenCalledTimes(3);
  });

  test("the tab coming back re-reads when asked to", async () => {
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/setup/integrations", read, { refetchOnFocus: true }));
    await act(async () => calls[0]!.resolve("one"));
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => "visible",
    });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(read).toHaveBeenCalledTimes(2);
  });

  // AN ANSWER TAKEN BEFORE A RECONNECT is about a company that has since
  // moved, and it is what makes `closed`'s promise ("The screen reloads when
  // it’s back") true of a REST read.
  test("a socket that came back re-reads, and the first connect does not", async () => {
    const store = new Store();
    const socket = new LiveSocket(store);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(ClientContext.Provider, { value: { store, socket } }, children);
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/secrets", read), { wrapper });
    await act(async () => calls[0]!.resolve("rows"));

    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(1);
    act(() => store.setConnected(false));
    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(2);
  });

  test("the first connect re-reads a read that never reached the engine", async () => {
    const store = new Store();
    const socket = new LiveSocket(store);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(ClientContext.Provider, { value: { store, socket } }, children);
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/secrets", read), { wrapper });
    await act(async () => calls[0]!.reject(refused(0)));

    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(2);
  });

  // A READ USED ONCE AND LET GO: a gallery preview's frame ticket, read
  // again, would reload the page already drawn in its frame.
  test("a read that asks not to is not read again when the socket comes back", async () => {
    const store = new Store();
    const socket = new LiveSocket(store);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(ClientContext.Provider, { value: { store, socket } }, children);
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/ticket", read, { refetchOnReconnect: false }), { wrapper });
    await act(async () => calls[0]!.resolve("ticket"));

    act(() => store.setConnected(true));
    act(() => store.setConnected(false));
    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(1);
  });
});

// A READ THAT ASKS AGAIN ONLY WHAT NEVER ARRIVED: a code search, whose answer
// names what it was read at and whose every ask is a scatter to the Gitlet
// nodes, is not repeated on a reconnect — but one the dropped connection cut
// off is the reader's search, never asked, and the socket's return asks it.
describe("a read that re-reads only what never reached the engine", () => {
  const mounted = () => {
    const store = new Store();
    const socket = new LiveSocket(store);
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(ClientContext.Provider, { value: { store, socket } }, children);
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/search", read, { refetchOnReconnect: "unreached" }), { wrapper });
    return { store, read, calls };
  };

  test("an answered read is not read again when the socket comes back", async () => {
    const { store, read, calls } = mounted();
    await act(async () => calls[0]!.resolve("hits"));
    act(() => store.setConnected(true));
    act(() => store.setConnected(false));
    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(1);
  });

  test("a read that never arrived is read again when the socket comes back", async () => {
    const { store, read, calls } = mounted();
    act(() => store.setConnected(true));
    await act(async () => calls[0]!.reject(refused(0)));
    act(() => store.setConnected(false));
    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(2);
  });

  test("a refused read is not read again when the socket comes back", async () => {
    const { store, read, calls } = mounted();
    act(() => store.setConnected(true));
    await act(async () => calls[0]!.reject(refused(500)));
    act(() => store.setConnected(false));
    act(() => store.setConnected(true));
    expect(read).toHaveBeenCalledTimes(1);
  });
});

describe("the code a refusal renders as", () => {
  test.each([
    [401, null, "unauthorized"],
    [403, null, "unauthorized"],
    [0, null, "closed"],
    [400, null, "bad_params"],
    [404, null, "not_found"],
    [503, 2, "unavailable"],
    // A 503 THE ENGINE WROTE IS UNAVAILABLE whether or not it named a wait;
    // naming none says waiting will not change it, which the refusal carries.
    [503, null, "unavailable"],
    [500, null, "query_failed"],
  ] as const)("status %i with Retry-After %j is %s", (status, hint, code) => {
    expect(restErrorCode(refused(status, hint))).toBe(code);
  });

  test("no error is no code", () => {
    expect(restErrorCode(null)).toBeNull();
  });

  // AN ANSWER THE ENGINE DID NOT WRITE IS A READ THAT FAILED, whatever its
  // status: a gateway's 400 is no request the engine refused, its 404 no
  // object it lacks, its 401 no session it refused, its 403 no access the
  // reader lacks. Mutation: map by status before asking whose answer it is,
  // and a gateway's 400 draws "The engine refused this request.", its 401 the
  // sign-in banner.
  test.each([
    [400, "query_failed"],
    [401, "query_failed"],
    [403, "query_failed"],
    [404, "query_failed"],
    [503, "query_failed"],
  ] as const)("a gateway's %i is %s", (status, code) => {
    expect(restErrorCode(new RestError(status, { error: "refused" }, 3))).toBe(code);
  });
});

// A CHANGE THE ASSISTANT APPLIED re-reads every REST answer on screen, quietly,
// whichever route made it: the page behind the drawer drew what it held before
// the change until it was reloaded. A write that names its own domain moves
// only the questions that read it, and a REST read is none of them.
//
// Mutation: drop the listener and the first case never reads again.
describe("a write whose reach nobody can name", () => {
  test("re-reads a REST answer quietly, keeping what is on screen", async () => {
    const { read, calls } = scripted<string>();
    const { result } = renderHook(() => useRest("/brand", read));
    await act(async () => calls[0]!.resolve("before"));
    act(() => {
      session.written(null, null, [EVERY_QUESTION]);
    });
    expect(calls).toHaveLength(2);
    expect(result.current.loading).toBe(false);
    expect(result.current.data).toBe("before");
    await act(async () => calls[1]!.resolve("after"));
    expect(result.current.data).toBe("after");
  });

  test("a write that names its domain leaves a REST read alone", async () => {
    const { read, calls } = scripted<string>();
    renderHook(() => useRest("/brand", read));
    await act(async () => calls[0]!.resolve("before"));
    act(() => {
      session.written("tracker", null, ["work_items"]);
    });
    expect(calls).toHaveLength(1);
  });
});
