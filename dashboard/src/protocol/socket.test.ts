/**
 * How the live socket answers the engine's two close codes, a refused
 * handshake and every other close — the half of revalidation that runs in the
 * browser.
 *
 * The engine closes an open socket when the identity estate moves under it:
 * 4401 when its session ended, 4403 when its credential names somebody who may
 * not have this surface. The repairs are opposite: a 4401 is a reconnect once
 * this tab's own requests have landed (the browser may hold a newer cookie,
 * and after a step-up it is about to) and `GET /auth/session` has said the
 * browser still holds a session, a 4403 is not repaired by anything this
 * tab can do, so the socket must STOP rather than dial the same refusal every
 * thirty seconds under a "reconnecting" banner. Anything else is the backoff.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { READER_HEADER, READER_PARAM } from "../contract/identity.ts";
import { rest } from "./rest.ts";
import { currentSessionNeed, sessionRestored, setTabReader } from "./signin.ts";
import { LiveSocket } from "./socket.ts";
import { Store } from "./store.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

/** A WebSocket the test drives: every dial is recorded, and nothing opens by itself. */
class ScriptedWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  static dials: ScriptedWebSocket[] = [];
  readyState = ScriptedWebSocket.CONNECTING;
  onopen: (() => void) | null = null;
  onmessage: ((e: MessageEvent) => void) | null = null;
  onclose: ((e: CloseEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  constructor(readonly url: string) {
    ScriptedWebSocket.dials.push(this);
  }
  send(): void {}
  close(): void {}
  open(): void {
    this.readyState = ScriptedWebSocket.OPEN;
    this.onopen?.();
  }
  closeWith(code: number, reason = ""): void {
    this.readyState = ScriptedWebSocket.CLOSED;
    this.onclose?.({ code, reason } as CloseEvent);
  }
}

let fetches: string[] = [];
let fetchInits: (RequestInit | undefined)[] = [];
let probeStatus = 426;
let probeBody: unknown = {};
/** The headers the plain-HTTP re-ask answers with — a `Retry-After`, say. */
let probeHeaders: Record<string, string> = {};
/** How long the plain-HTTP re-ask takes to answer. */
let probeDelayMs = 0;
/** What the degraded-mode snapshot read answers: by default nothing the engine wrote. */
let snapshotAnswer: () => Promise<Response> = async () => new Response("{}", { status: 503 });
/** What `GET /auth/session` answers: by default a session. */
let sessionStatus = 200;
/** The headers `GET /auth/session` answers with beside the engine's mark. */
let sessionHeaders: Record<string, string> = {};
/** Whether the engine wrote the session read's and the re-ask's answers, or a proxy did. */
let engineAnswers = true;

beforeEach(() => {
  vi.useFakeTimers();
  ScriptedWebSocket.dials = [];
  fetches = [];
  fetchInits = [];
  probeStatus = 426;
  probeBody = {};
  probeHeaders = {};
  probeDelayMs = 0;
  snapshotAnswer = async () => new Response("{}", { status: 503 });
  sessionStatus = 200;
  sessionHeaders = {};
  engineAnswers = true;
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: ScriptedWebSocket });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      fetches.push(url);
      fetchInits.push(init);
      if (url.endsWith("/auth/session")) {
        return new Response(
          JSON.stringify(
            sessionStatus === 200
              ? { person: "p-1", login: "jane.doe", grants: [], status: "signed_in" }
              : { error: sessionStatus === 503 ? "identity_unavailable" : "invalid_token" },
          ),
          {
            status: sessionStatus,
            headers: {
              "Content-Type": "application/json",
              ...(engineAnswers ? ENGINE_HEADERS : {}),
              ...sessionHeaders,
            },
          },
        );
      }
      if (url.endsWith("/ws/stream")) {
        if (probeDelayMs > 0) await new Promise((resolve) => setTimeout(resolve, probeDelayMs));
        return new Response(JSON.stringify(probeBody), {
          status: probeStatus,
          headers: { ...(engineAnswers ? ENGINE_HEADERS : {}), ...probeHeaders },
        });
      }
      return snapshotAnswer();
    }),
  );
});

afterEach(() => {
  for (const socket of running) socket.stop();
  running = [];
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  sessionRestored();
});

/** The nth dial, which the case has already caused. */
function dial(n: number): ScriptedWebSocket {
  const sock = ScriptedWebSocket.dials[n];
  if (!sock) throw new Error(`dial ${n} never happened`);
  return sock;
}

/** Every socket a case started, stopped after it: a stopped socket hears no
 * `visibilitychange` a later case dispatches. */
let running: LiveSocket[] = [];

function started(): { socket: LiveSocket; store: Store } {
  const store = new Store();
  const socket = new LiveSocket(store);
  socket.start();
  running.push(socket);
  return { socket, store };
}

// THE BROWSER'S OWN OFFLINE IS THE SOCKET'S: closed at once, so a write is held
// as offline rather than sent and filed as an answer nobody can vouch for; and
// back online, a dial at once. Mutation: drop the listeners and both go red.
describe("the browser going offline and back", () => {
  test("closes the socket at once, and dials again the moment it is back", async () => {
    const { store } = started();
    dial(0).open();
    expect(store.state.connected).toBe(true);
    dial(0).close = () => dial(0).closeWith(1006);
    window.dispatchEvent(new Event("offline"));
    expect(store.state.connected).toBe(false);
    const before = ScriptedWebSocket.dials.length;
    window.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(0);
    expect(ScriptedWebSocket.dials.length).toBeGreaterThan(before);
  });
});

describe("the engine's close codes", () => {
  test("4403 stops the socket and says why", async () => {
    const { store } = started();
    dial(0).open();
    dial(0).closeWith(4403, "your seat is no longer in the chart");
    await vi.advanceTimersByTimeAsync(120_000);

    expect(store.state.accessRefused).toBe("your seat is no longer in the chart");
    // No re-dial and no REST fallback: both would be refused by the same
    // decision for as long as the tab stayed open.
    expect(ScriptedWebSocket.dials).toHaveLength(1);
    expect(fetches).toHaveLength(0);
  });

  test("4401 reconnects for a session the browser still holds, and probes nothing", async () => {
    const { store } = started();
    dial(0).open();
    dial(0).closeWith(4401, "Your session ended. Sign in again.");
    await vi.advanceTimersByTimeAsync(2_000);

    expect(ScriptedWebSocket.dials.length).toBeGreaterThan(1);
    expect(store.state.accessRefused).toBeNull();
    expect(store.state.authRejected).toBe(false);
    expect(fetches.filter((u) => u.endsWith("/auth/session"))).toHaveLength(1);
    expect(fetches.filter((u) => u.endsWith("/ws/stream"))).toHaveLength(0);
  });

  // A SESSION ENDED ELSEWHERE — a password change, a sign-out everywhere, an
  // administrator — closes this tab's socket 4401, and the tab dialled again
  // blind: a refused handshake, its refusal probe and a refused degraded-mode
  // snapshot before the sign-in, three 401s in the console where one says it.
  // It asks `GET /auth/session` once and dials nothing on a 401. The CONTROL is
  // the case above, whose session answers and is dialled for. Mutation: dial
  // before asking, or on any answer, and a dial and its 401s come back.
  test("4401 whose session ended asks once and dials nothing on the way to the sign-in", async () => {
    sessionStatus = 401;
    const { store } = started();
    dial(0).open();
    dial(0).closeWith(4401, "signed out everywhere");
    await vi.advanceTimersByTimeAsync(120_000);

    expect(ScriptedWebSocket.dials).toHaveLength(1);
    expect(fetches.filter((u) => u.endsWith("/auth/session"))).toHaveLength(1);
    expect(fetches.filter((u) => !u.endsWith("/auth/session"))).toEqual([]);
    expect(store.state.authRejected).toBe(true);
    expect(currentSessionNeed()).toBe("sign_in");
  });

  // A SIGN-IN AS SOMEBODY ELSE IN ANOTHER TAB ends this tab's session (4401)
  // and moves the cookie the two tabs share, so `GET /auth/session` answers for
  // them — and the re-dial reached the company as them in a tab still holding
  // the last reader's draft and stars. The app is asked first, with the person
  // the answer names, and dials nothing where it hands the tab over. The
  // CONTROL is the same close for the tab's own reader, which dials again.
  // Mutation: dial without asking and the second dial comes back.
  test("4401 for somebody else's session asks the app and dials nothing for them", async () => {
    for (const [carriesOn, dials] of [
      [true, 2],
      [false, 1],
    ] as const) {
      ScriptedWebSocket.dials = [];
      const asked: string[] = [];
      const store = new Store();
      const socket = new LiveSocket(store, {
        takeSession: ({ person }) => {
          asked.push(person);
          return carriesOn;
        },
      });
      running.push(socket);
      socket.start();
      dial(0).open();
      dial(0).closeWith(4401, "Your session ended. Sign in again.");
      await vi.advanceTimersByTimeAsync(2_000);

      expect(asked).toEqual(["p-1"]);
      expect(ScriptedWebSocket.dials).toHaveLength(dials);
    }
  });

  // A SIGN-OUT HOLDS THE SOCKET, because the engine closes this session's
  // socket 4401 as it applies the sign-out, and that close re-dialled before
  // the sign-out's reload — a handshake refused 401 on the way out. The
  // CONTROL is the case above, unheld, which dials again; and a sign-out that
  // failed releases it, which dials. Mutation: drop the hold and the close
  // dials; drop the release and nothing does.
  test("4401 on a socket a sign-out holds dials nothing until it is released", async () => {
    const { socket } = started();
    dial(0).open();
    socket.hold();
    dial(0).closeWith(4401, "signed out");
    await vi.advanceTimersByTimeAsync(120_000);

    expect(ScriptedWebSocket.dials).toHaveLength(1);
    expect(fetches).toHaveLength(0);

    socket.release();
    expect(ScriptedWebSocket.dials).toHaveLength(2);
  });

  // A RELEASE IS NOT A RECONNECT: a sign-out that failed from the panel a
  // refused person reads leaves the refusal standing, where a reconnect would
  // clear it and draw every screen until the next dial was refused again.
  test("releasing a socket a refusal stopped keeps the refusal", async () => {
    const { socket, store } = started();
    dial(0).open();
    dial(0).closeWith(4403, "your seat is no longer in the chart");
    socket.hold();
    socket.release();
    await vi.advanceTimersByTimeAsync(120_000);

    expect(store.state.accessRefused).toBe("your seat is no longer in the chart");
    expect(ScriptedWebSocket.dials).toHaveLength(1);
  });

  // A STEP-UP REPLACES THE SESSION IT WAS MADE FROM, so the engine closes
  // every socket the old one opened — and the answer that sets the new cookie
  // may still be on its way. A dial before it lands carries the ended cookie,
  // and its refusal would send somebody who just proved who they are to the
  // sign-in form.
  test("4401 dials again once this tab's own requests have landed, not before", async () => {
    let land!: () => void;
    snapshotAnswer = () =>
      new Promise<Response>((resolve) => {
        land = () =>
          resolve(
            new Response(JSON.stringify({ status: "ok" }), {
              headers: ENGINE_HEADERS,
              status: 200,
            }),
          );
      });
    started();
    dial(0).open();
    const stepUp = rest.post("/auth/step-up", { password: "correct horse battery" });
    await vi.advanceTimersByTimeAsync(0);
    dial(0).closeWith(4401, "session replaced");
    await vi.advanceTimersByTimeAsync(5_000);
    expect(ScriptedWebSocket.dials).toHaveLength(1);

    land();
    await stepUp;
    await vi.advanceTimersByTimeAsync(0);
    expect(ScriptedWebSocket.dials).toHaveLength(2);
  });

  // 1013 IS "TRY AGAIN LATER": an ordinary reconnect on the backoff, which
  // asks nobody to sign in and withdraws nothing.
  test("1013 dials again on the backoff and asks nobody to sign in", async () => {
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    const { store } = started();
    dial(0).open();
    dial(0).closeWith(1013, "node restarting");
    await vi.advanceTimersByTimeAsync(499);
    expect(ScriptedWebSocket.dials).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(ScriptedWebSocket.dials).toHaveLength(2);
    expect(store.state.authRejected).toBe(false);
    expect(store.state.accessRefused).toBeNull();
    expect(currentSessionNeed()).toBeNull();
    // A HANDSHAKE THAT COMPLETED is not re-asked over HTTP: it was no refusal.
    expect(fetches.filter((u) => u.endsWith("/ws/stream"))).toHaveLength(0);
  });

  // A REFUSAL NAMING NO DETAIL IS SAID IN THE ENGINE'S SENTENCE FOR ITS CODE,
  // or not at all: the access-refused page and the sidebar draw the reason as
  // a person's words, and the bare code read "Seat_unavailable." there.
  // Mutation: fall back to the code, and the first row's reason is it.
  test("a 403 handshake naming no detail says the engine's sentence, never its code", async () => {
    for (const [body, said] of [
      [
        { error: "seat_unavailable", message: "Your seat was removed from the company." },
        "Your seat was removed from the company.",
      ],
      [{ error: "seat_unavailable" }, ""],
    ] as const) {
      probeStatus = 403;
      probeBody = body;
      const { store, socket } = started();
      dial(ScriptedWebSocket.dials.length - 1).closeWith(1006);
      await vi.advanceTimersByTimeAsync(0);
      expect(store.state.accessRefused, JSON.stringify(body)).toBe(said);
      socket.stop();
    }
  });

  test("a 403 handshake stops the socket once the probe says why, and a retry dials again", async () => {
    probeStatus = 403;
    probeBody = { error: "unauthorized", detail: "your seat is no longer in the chart" };
    const { socket, store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.accessRefused).toBe("your seat is no longer in the chart");
    // THE CONTROL for the enrolment case: a refusal on authority is the
    // administrator's to repair, and sends nobody to sign in.
    expect(currentSessionNeed()).toBeNull();

    const dialled = ScriptedWebSocket.dials.length;
    await vi.advanceTimersByTimeAsync(120_000);
    expect(ScriptedWebSocket.dials).toHaveLength(dialled);

    socket.reconnect();
    expect(ScriptedWebSocket.dials).toHaveLength(dialled + 1);
    dial(dialled).open();
    expect(store.state.accessRefused).toBeNull();
  });

  // A HANDSHAKE THAT NAMES NOBODY is a browser that needs to sign in, which
  // is said where the application can hear it; the socket itself draws
  // nothing.
  test("a 401 handshake asks for a sign-in", async () => {
    probeStatus = 401;
    probeBody = { error: "invalid_token" };
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.authRejected).toBe(true);
    expect(currentSessionNeed()).toBe("sign_in");
    expect(store.state.accessRefused).toBeNull();
  });

  // NOBODY SIGNED IN STOPS THE DIALLING: every dial until somebody signs in
  // is the same 401, and a signed-out tab — the sign-in page, an invitation's
  // — dialled one on its backoff for as long as it stayed open, two console
  // errors each. A sign-in here re-dials through reconnect(); one in another
  // tab is noticed by ONE dial when this tab comes back, which stops again if
  // it still finds nobody. Mutation: leave the loop running after a 401 and
  // the dials go on.
  test("a 401 handshake stops the dialling until a sign-in or the tab's return", async () => {
    probeStatus = 401;
    probeBody = { error: "invalid_token" };
    const { socket } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    const dialled = ScriptedWebSocket.dials.length;
    await vi.advanceTimersByTimeAsync(120_000);
    expect(ScriptedWebSocket.dials).toHaveLength(dialled);

    // THE TAB COMES BACK: one dial, which finds nobody and stops again.
    document.dispatchEvent(new Event("visibilitychange"));
    expect(ScriptedWebSocket.dials).toHaveLength(dialled + 1);
    dial(dialled).closeWith(1006);
    await vi.advanceTimersByTimeAsync(120_000);
    expect(ScriptedWebSocket.dials).toHaveLength(dialled + 1);

    // A SIGN-IN HERE re-dials at once.
    socket.reconnect();
    expect(ScriptedWebSocket.dials).toHaveLength(dialled + 2);
  });

  // A PROXY'S 401 IS NO SESSION THE ENGINE REFUSED (`RestError.needsSignIn`):
  // an auth proxy whose own sign-in lapsed refuses the handshake and its
  // re-ask, and the dashboard's sign-in cannot satisfy it. The loop keeps
  // dialling on its backoff, the tab's way back once the proxy lets it
  // through. Mutation: read the re-ask's 401 by its status alone and the tab
  // is sent to sign in and the dialling stops.
  test("a proxy's 401 to the re-ask asks for no sign-in and keeps dialling", async () => {
    // THE JITTER PINNED, as in every case that waits on the backoff: a draw
    // under a millisecond dials again inside the close's own tick, before the
    // count the claim starts from, and leaves no dial for the wait to find.
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    engineAnswers = false;
    probeStatus = 401;
    probeBody = { error: "invalid_token" };
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.authRejected).toBe(false);
    expect(currentSessionNeed()).toBeNull();
    const dialled = ScriptedWebSocket.dials.length;
    await vi.advanceTimersByTimeAsync(120_000);
    expect(ScriptedWebSocket.dials.length).toBeGreaterThan(dialled);
  });

  // A SESSION THAT MAY ONLY ENROL is refused the socket until it has, and
  // its repair is the person's own: the enrolment, not an administrator.
  test("a session that may only enrol stops the socket and asks for the enrolment", async () => {
    probeStatus = 403;
    probeBody = { error: "second_factor_enrolment_required" };
    const { socket, store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(currentSessionNeed()).toBe("second_factor");
    expect(store.state.accessRefused).toBeNull();

    const dialled = ScriptedWebSocket.dials.length;
    await vi.advanceTimersByTimeAsync(120_000);
    expect(ScriptedWebSocket.dials).toHaveLength(dialled);

    // The enrolment ends by re-dialling with the whole session it opened.
    socket.reconnect();
    expect(ScriptedWebSocket.dials).toHaveLength(dialled + 1);
  });

  // A PROXY'S 403 OR 409 TO THE PROBE IS NO REFUSAL OF THE ENGINE'S: its JSON
  // is not the engine's (`RestError.unanswered`), so access is not withdrawn
  // in the proxy's words, nobody is asked to enrol and the tab is handed to
  // nobody; the reconnect loop dials again, as for any proxy's failure.
  // Mutation: read the probe's refusal whoever wrote it, and the proxy's 403
  // stops the socket for good in its own words, its 409 hands the tab on.
  test("a proxy's 403 or 409 to the probe withdraws no access and hands the tab to nobody", async () => {
    // The jitter pinned, as in the proxy's 401 above.
    vi.spyOn(Math, "random").mockReturnValue(0.5);
    let moved = 0;
    const uninstall = setTabReader({ current: () => "p-0", moved: () => moved++ });
    const engine = vi.mocked(fetch).getMockImplementation()!;
    let status = 403;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (!String(input).endsWith("/ws/stream")) return engine(input, init);
      const error = status === 403 ? "second_factor_enrolment_required" : "reader_changed";
      return new Response(JSON.stringify({ error, detail: "Blocked by the gateway." }), {
        status,
      });
    });
    try {
      const { store } = started();
      dial(0).closeWith(1006);
      await vi.advanceTimersByTimeAsync(0);
      expect(store.state.accessRefused).toBeNull();
      expect(currentSessionNeed()).toBeNull();
      const dialled = ScriptedWebSocket.dials.length;
      await vi.advanceTimersByTimeAsync(120_000);
      expect(ScriptedWebSocket.dials.length, "the loop dials again").toBeGreaterThan(dialled);
      status = 409;
      dial(ScriptedWebSocket.dials.length - 1).closeWith(1006);
      await vi.advanceTimersByTimeAsync(0);
      expect(moved).toBe(0);
      expect(store.state.accessRefused).toBeNull();
    } finally {
      uninstall();
    }
  });

  // A REFUSED DIAL WHILE THE BROWSER IS SOMEBODY ELSE'S IS NOT READ AS THEIRS.
  //
  // Somebody signed in as somebody else in another tab, and their session may
  // only enrol a second factor. The handshake carries no header — a browser
  // sets none on a WebSocket — so it is refused for THEIR session, and a probe
  // that named nobody would read that refusal and route this tab, still the
  // last person's, into the new person's enrolment. The probe names the tab's
  // reader, the engine answers `reader_changed`, and the tab is handed to them
  // instead. Mutation: send the probe without `readerHeaders()` and this tab
  // is asked for an enrolment.
  test("a refused dial for somebody else's session hands the tab to them", async () => {
    let moved = 0;
    const uninstall = setTabReader({ current: () => "p-0", moved: () => moved++ });
    const engine = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (!String(input).endsWith("/ws/stream")) return engine(input, init);
      const named = new Headers(init?.headers).get(READER_HEADER);
      return named !== null && named !== "p-1"
        ? new Response(JSON.stringify({ error: "reader_changed" }), {
            status: 409,
            headers: ENGINE_HEADERS,
          })
        : new Response(JSON.stringify({ error: "second_factor_enrolment_required" }), {
            status: 403,
            headers: ENGINE_HEADERS,
          });
    });
    try {
      const { store } = started();
      dial(0).closeWith(1006);
      await vi.advanceTimersByTimeAsync(0);
      expect(moved).toBe(1);
      expect(currentSessionNeed()).toBeNull();
      expect(store.state.accessRefused).toBeNull();
    } finally {
      uninstall();
    }
  });

  // A SOCKET THAT DROPPED AND DIALS AGAIN UNDER A COOKIE THAT MOVED IS NOT
  // SERVED AS THE NEW PERSON.
  //
  // The tab is read by p-0; a sign-in in another tab moved the cookie to p-1,
  // and its close of this tab's session did not land; then the socket dropped
  // for an unrelated reason. Every dial names the tab's reader in its URL — the
  // one place a handshake can carry it — so the engine refuses this one before
  // the stream runs, the browser reports 1006, and the probe hands the tab
  // over. Mutation: dial without `readerQuery()` and the redial names nobody,
  // so the engine serves it as p-1 and this tab draws their company.
  test("a redial under a cookie somebody else's sign-in moved hands the tab over", async () => {
    let moved = 0;
    const uninstall = setTabReader({ current: () => "p-0", moved: () => moved++ });
    const engine = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (!String(input).endsWith("/ws/stream")) return engine(input, init);
      const named = new Headers(init?.headers).get(READER_HEADER);
      return named !== null && named !== "p-1"
        ? new Response(JSON.stringify({ error: "reader_changed" }), {
            status: 409,
            headers: ENGINE_HEADERS,
          })
        : new Response("{}", { status: 426 });
    });
    /** The engine's guard, deciding a handshake by the reader its URL names. */
    const handshake = (sock: ScriptedWebSocket) => {
      const named = new URL(sock.url).searchParams.get(READER_PARAM);
      if (named === null || named === "p-1") sock.open();
      else sock.closeWith(1006);
    };
    try {
      const { store } = started();
      // Opened while the cookie was still p-0's, then dropped.
      dial(0).open();
      dial(0).closeWith(1006);
      await vi.advanceTimersByTimeAsync(1_000);
      handshake(dial(1));
      await vi.advanceTimersByTimeAsync(0);
      expect(store.state.connected).toBe(false);
      expect(moved).toBe(1);
    } finally {
      uninstall();
    }
  });

  test("a refusal that lands while a dial is in flight is not undone by that dial's close", async () => {
    // The probe is asynchronous and the reconnect is not waiting for it, so
    // the refusal can arrive with the NEXT dial already out. That dial's own
    // close must not start the loop the refusal just stopped.
    probeStatus = 403;
    probeBody = { error: "seat_unavailable", detail: "ana" };
    probeDelayMs = 5_000;
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(ScriptedWebSocket.dials).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(4_000);
    expect(store.state.accessRefused).toBe("ana");

    dial(1).closeWith(1006);
    await vi.advanceTimersByTimeAsync(120_000);
    expect(ScriptedWebSocket.dials).toHaveLength(2);
  });
});

// A HANDSHAKE THE ENGINE COULD NOT DECIDE YET SAYS WHEN TO DIAL AGAIN. A node
// that cannot read its identity estate answers the handshake `503` with a
// `Retry-After`, and the loop went on doubling its own wait whatever that
// said: a dial at one second on the first refusal, before the node had said
// it could answer, and sixteen or thirty seconds a few refusals in, where it
// had said two. Only the engine's own `503` says so, and a zero is no wait at
// all for THIS node — which is the backoff's case, since the next dial may
// reach another.
describe("a handshake the engine could not decide yet", () => {
  const dials = () => ScriptedWebSocket.dials.length;
  const engineBusy = (retryAfter?: number) => {
    probeStatus = 503;
    probeBody = {
      error: "identity_unavailable",
      message: "This node cannot read its identity estate right now.",
    };
    probeHeaders = retryAfter === undefined ? {} : { "Retry-After": String(retryAfter) };
  };

  test("is dialled again when its Retry-After says, not at the backoff's second", async () => {
    engineBusy(12);
    started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(11_999);
    expect(dials()).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(dials()).toBe(2);
  });

  // SOONER THAN THE BACKOFF HAS GROWN TO, as well as later than it started:
  // every refused dial is answered by the hint, never by a wait that doubles.
  test("keeps the hint's cadence however many dials it refuses", async () => {
    engineBusy(2);
    started();
    for (let n = 0; n < 6; n++) {
      dial(n).closeWith(1006);
      await vi.advanceTimersByTimeAsync(0);
      await vi.advanceTimersByTimeAsync(1_999);
      expect(dials()).toBe(n + 1);
      await vi.advanceTimersByTimeAsync(1);
      expect(dials()).toBe(n + 2);
    }
  });

  // THE CONTROLS: a `503` the engine wrote with no `Retry-After`, and one
  // something in front of it wrote, keep the backoff — first dial at a second.
  test.each([
    ["a zero", () => engineBusy()],
    [
      "a proxy's 503",
      () => {
        probeStatus = 503;
        probeBody = {};
        probeHeaders = { "Retry-After": "12" };
      },
    ],
  ])("after %s keeps the backoff", async (_, answer) => {
    answer();
    started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(dials()).toBe(2);
  });
});

// A SERVER WHOSE ENGINE IS DOWN SAYS WHY to a dial it refuses, and the tab with it
// for as long as the server does. Mutations: read it from a proxy's answer too, or
// keep it when the next dial is refused for something else.
describe("a server whose engine is down", () => {
  const failed = { tries: 3, since: "2026-11-02T10:00:00Z", next_try: "2026-11-02T10:05:00Z" };
  const cannotRun = () => {
    probeStatus = 503;
    probeBody = { error: "engine_failed", message: "This node's engine can't run.", failed };
    probeHeaders = { "Retry-After": "12" };
  };

  test("is said until the server answers something else, and dialled when it says", async () => {
    cannotRun();
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.engineDown).toEqual({ failed });
    await vi.advanceTimersByTimeAsync(11_999);
    expect(ScriptedWebSocket.dials).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    // The next engine is starting, which isn't a failure.
    probeBody = { error: "starting", message: "This node is still starting." };
    dial(1).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.engineDown).toBeNull();
  });

  test("is not what a proxy in front of it says", async () => {
    cannotRun();
    engineAnswers = false;
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.engineDown).toBeNull();
  });

  // ONE THAT SOMEBODY STOPPED, and one that failed, each by its own code. Mutation: read
  // either under the other's.
  test("is a server that somebody stopped where it says so", async () => {
    cannotRun();
    const stopped = { since: "2026-11-02T09:00:00Z" };
    probeBody = {
      error: "engine_stopped",
      message: "Somebody stopped this node.",
      stopped,
      failed,
    };
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.engineDown).toEqual({ stopped });
  });

  // A NEWER ENGINE MAY SAY IT ANOTHER WAY: nothing is made up of what isn't there.
  test.each([
    { error: "engine_failed", failed: { tries: "3", since: "2026-11-02T10:00:00Z" } },
    { error: "engine_failed", stopped: { since: "2026-11-02T09:00:00Z" } },
    { error: "engine_stopped", stopped: { since: 9 } },
    { error: "engine_stopped" },
  ])("says nothing of what it can't read: %j", async (body) => {
    cannotRun();
    probeBody = body;
    const { store } = started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(store.state.engineDown).toBeNull();
  });
});

// THE COOKIE IS THE CREDENTIAL, on the dial and on the probe alike. A
// handshake URL is written into every proxy's access log, which is why the
// engine reads no credential there; a client that put one there anyway would
// be leaking it to a log for nothing.
describe("what a dial presents", () => {
  test("the handshake URL carries no credential, and the probe no header of its own", async () => {
    probeStatus = 401;
    started();
    expect(dial(0).url).toBe(`ws://${location.host}/ws/stream`);
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    const probe = fetchInits[fetches.findIndex((url) => url.endsWith("/ws/stream"))];
    expect(probe?.credentials).toBe("same-origin");
    expect(new Headers(probe?.headers).has("Authorization")).toBe(false);
  });

  // THE READER IS THE ONE THING THE URL CARRIES, because a browser sets no
  // header on a WebSocket: the principal id the tab recorded, which is no
  // secret, under the parameter the engine's guard reads on an upgrade.
  test("a tab that knows its reader names them in the handshake URL, and nothing else", () => {
    const uninstall = setTabReader({
      current: () => "018f3a9c-0000-7000-8000-0000000000aa",
      moved: () => {},
    });
    try {
      started();
      const url = new URL(dial(0).url);
      expect(url.pathname).toBe("/ws/stream");
      expect([...url.searchParams]).toEqual([
        [READER_PARAM, "018f3a9c-0000-7000-8000-0000000000aa"],
      ]);
    } finally {
      uninstall();
    }
  });
});

// A TAB THAT HAS RECORDED NOBODY LEARNS WHO BEFORE IT DIALS. The frame dials
// once its session read has recorded the reader — and when that read failed
// too, and the socket redials on its own; a dial naming nobody is served as
// whoever holds the cookie, so a sign-in in another tab before the tab's next
// session read was adopted as its reader by a tab drawing the company it was
// served for the last one. The session is read first and taken, and the dial
// names whoever it recorded; a read that says nothing dials nothing.
describe("a tab that has recorded nobody", () => {
  /** A tab reader that records what the app takes, as `lib/reader.ts` does. */
  function unrecorded(): {
    socket: LiveSocket;
    recorded: () => string | null;
    uninstall: () => void;
  } {
    let recorded: string | null = null;
    const uninstall = setTabReader({ current: () => recorded, moved: () => {} });
    const socket = new LiveSocket(new Store(), {
      takeSession: ({ person }) => {
        recorded ??= person;
        return true;
      },
    });
    running.push(socket);
    return { socket, recorded: () => recorded, uninstall };
  }

  // Mutation: dial before the read and the first dial names nobody, before
  // any session read went out.
  test("reads who it is signed in as, records them, and dials naming them", async () => {
    const tab = unrecorded();
    try {
      tab.socket.start();
      expect(ScriptedWebSocket.dials).toHaveLength(0);
      await vi.advanceTimersByTimeAsync(0);
      expect(fetches).toEqual([expect.stringMatching(/\/auth\/session$/)]);
      expect(tab.recorded()).toBe("p-1");
      expect(ScriptedWebSocket.dials).toHaveLength(1);
      expect(new URL(dial(0).url).searchParams.get(READER_PARAM)).toBe("p-1");
    } finally {
      tab.uninstall();
    }
  });

  // A READ THAT SAYS NOTHING DIALS NOTHING, and is asked again on the
  // backoff — a dial would be served as whoever holds the cookie. A `401`
  // is nobody: the sign-in need, and no dial. Mutation: dial on a failed
  // read and the first row's dials are not zero.
  test("dials nothing on a read that failed, until a read answers", async () => {
    const tab = unrecorded();
    try {
      sessionStatus = 503;
      tab.socket.start();
      await vi.advanceTimersByTimeAsync(10_000);
      expect(ScriptedWebSocket.dials).toHaveLength(0);
      expect(fetches.filter((u) => u.endsWith("/auth/session")).length).toBeGreaterThan(1);
      sessionStatus = 200;
      await vi.advanceTimersByTimeAsync(60_000);
      expect(ScriptedWebSocket.dials).toHaveLength(1);
      expect(new URL(dial(0).url).searchParams.get(READER_PARAM)).toBe("p-1");
    } finally {
      tab.uninstall();
    }
  });

  // A READ THE ENGINE REFUSED NAMING A WAIT is asked again when it said, in
  // place of the backoff's next step, as a refused dial is: on the backoff it
  // was asked again inside the wait, into the same refusal. Mutation: ask
  // again on the backoff whatever the engine named, and this fails.
  test("asks again when the engine said, on a read it refused naming a wait", async () => {
    const tab = unrecorded();
    try {
      sessionStatus = 503;
      sessionHeaders = { "Retry-After": "5" };
      tab.socket.start();
      await vi.advanceTimersByTimeAsync(4_999);
      expect(fetches.filter((u) => u.endsWith("/auth/session"))).toHaveLength(1);
      sessionStatus = 200;
      await vi.advanceTimersByTimeAsync(1);
      expect(fetches.filter((u) => u.endsWith("/auth/session"))).toHaveLength(2);
      expect(ScriptedWebSocket.dials).toHaveLength(1);
      expect(new URL(dial(0).url).searchParams.get(READER_PARAM)).toBe("p-1");
    } finally {
      tab.uninstall();
    }
  });

  test("a read answered 401 dials nothing and asks for the sign-in", async () => {
    const tab = unrecorded();
    try {
      sessionStatus = 401;
      tab.socket.start();
      await vi.advanceTimersByTimeAsync(120_000);
      expect(ScriptedWebSocket.dials).toHaveLength(0);
      expect(fetches.filter((u) => u.endsWith("/auth/session"))).toHaveLength(1);
      expect(currentSessionNeed()).toBe("sign_in");
    } finally {
      tab.uninstall();
    }
  });

  // A PROXY'S 401 TO THE READ SAYS NOTHING ABOUT WHO THIS IS, as any other
  // failure: no sign-in, no dial, and the read asked again on the backoff.
  // Mutation: read the 401 by its status alone and the tab is sent to sign in
  // and never reads again.
  test("a read a proxy answered 401 dials nothing and asks again", async () => {
    const tab = unrecorded();
    try {
      engineAnswers = false;
      sessionStatus = 401;
      tab.socket.start();
      await vi.advanceTimersByTimeAsync(120_000);
      expect(ScriptedWebSocket.dials).toHaveLength(0);
      expect(fetches.filter((u) => u.endsWith("/auth/session")).length).toBeGreaterThan(1);
      expect(currentSessionNeed()).toBeNull();
    } finally {
      tab.uninstall();
    }
  });
});

// THE DEGRADED-MODE POLL WAITS WHAT THE ENGINE SAID, as every other re-ask
// does. It read the snapshot every five seconds whatever came back, so a node
// that answered "come back in twelve" was asked twice first, and one whose
// identity estate refused every guarded read until an operator acted — a 503
// the engine wrote with no Retry-After — was asked for as long as the socket
// stayed down. Anything the engine did not write is the ordinary tick.
describe("the degraded-mode poll", () => {
  const snapshotReads = () => fetches.filter((url) => url.endsWith("/stream/snapshot")).length;
  const refusal = (headers: Record<string, string>) => async () =>
    new Response(JSON.stringify({ error: "identity_unavailable" }), {
      status: 503,
      headers: { ...ENGINE_HEADERS, ...headers },
    });

  /** A socket that opened and then dropped, which starts the poll. */
  async function dropped(): Promise<LiveSocket> {
    const { socket } = started();
    dial(0).open();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    return socket;
  }

  test("a 503 the engine wrote is asked again when its Retry-After says", async () => {
    snapshotAnswer = refusal({ "Retry-After": "12" });
    await dropped();
    expect(snapshotReads()).toBe(1);
    await vi.advanceTimersByTimeAsync(11_999);
    expect(snapshotReads()).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(snapshotReads()).toBe(2);
  });

  test("a 503 the engine wrote with no Retry-After is not asked again on a timer", async () => {
    snapshotAnswer = refusal({});
    await dropped();
    await vi.advanceTimersByTimeAsync(120_000);
    expect(snapshotReads()).toBe(1);
  });

  // NOBODY SIGNED IN IS NOT ASKED AGAIN ON A TIMER: every later read is the
  // same 401, and a signed-out tab polled one every five seconds. Mutation:
  // read a 401 as the ordinary tick and the snapshot is read again.
  test("a 401 is not asked again on a timer", async () => {
    snapshotAnswer = async () =>
      new Response(JSON.stringify({ error: "invalid_token" }), {
        headers: ENGINE_HEADERS,
        status: 401,
      });
    await dropped();
    await vi.advanceTimersByTimeAsync(120_000);
    expect(snapshotReads()).toBe(1);
  });

  test("a read nothing at the engine answered is the ordinary tick", async () => {
    snapshotAnswer = () => Promise.reject(new TypeError("Failed to fetch"));
    await dropped();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(snapshotReads()).toBe(2);
  });

  // A READ IN FLIGHT WHEN ITS RUN ENDS SCHEDULES NOTHING. `stop()` ends the
  // run with the socket closed, so "is the socket back" cannot be what says
  // so: a read that landed after it started a new chain for the life of the
  // tab, with nothing to render into.
  test("a read that lands after the client stopped schedules no more", async () => {
    snapshotAnswer = () =>
      new Promise((resolve) =>
        setTimeout(() => resolve(new Response("{}", { status: 503 })), 1_000),
      );
    const socket = await dropped();
    socket.stop();
    await vi.advanceTimersByTimeAsync(120_000);
    expect(snapshotReads()).toBe(1);
  });

  test("a snapshot read keeps the tick, and the poll ends when the socket is back", async () => {
    snapshotAnswer = async () =>
      new Response(JSON.stringify({ agents: [], events: [] }), {
        headers: ENGINE_HEADERS,
        status: 200,
      });
    await dropped();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(snapshotReads()).toBe(2);
    const reconnected = ScriptedWebSocket.dials.at(-1)!;
    reconnected.open();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(snapshotReads()).toBe(2);
  });
});

// FULL JITTER: a node that closes every socket at once brings every tab back
// spread over the whole of the backoff's window, never in lockstep at its top.
describe("the backoff", () => {
  const dials = () => ScriptedWebSocket.dials.length;

  test("draws a dial at zero when the draw is zero", async () => {
    vi.spyOn(Math, "random").mockReturnValue(0);
    started();
    dial(0).closeWith(1006);
    await vi.advanceTimersByTimeAsync(0);
    expect(dials()).toBe(2);
  });

  // AT THE TOP OF THE DRAW, each wait is just short of a ceiling that doubles
  // from a second and stops at thirty.
  test("waits no longer than a ceiling that doubles to thirty seconds", async () => {
    vi.spyOn(Math, "random").mockReturnValue(0.999);
    started();
    const ceilings = [1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000];
    for (const [n, ceiling] of ceilings.entries()) {
      dial(n).closeWith(1006);
      await vi.advanceTimersByTimeAsync(Math.floor(ceiling * 0.999) - 1);
      expect(dials()).toBe(n + 1);
      await vi.advanceTimersByTimeAsync(1);
      expect(dials()).toBe(n + 2);
    }
  });
});
