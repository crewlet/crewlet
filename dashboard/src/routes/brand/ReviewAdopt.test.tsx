/**
 * A version offered for adoption, read before it is shown: what the page says
 * when it could not be read.
 */

import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { afterEach, expect, test, vi } from "vitest";

import { ReviewAdopt } from "./ReviewAdopt.tsx";
import { parseBrandDocument } from "~/lib/brand/brand.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { keepTimerFaults } from "~/test/timerFaults.ts";

// THE VERSION'S READING, the real one unless a case makes it throw.
vi.mock("~/lib/brand/brand.ts", async (importOriginal) => {
  const real = await importOriginal<typeof import("~/lib/brand/brand.ts")>();
  return { ...real, parseBrandDocument: vi.fn(real.parseBrandDocument) };
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** The dialog over version 3 of a kit, with a socket that never answers. */
function mountReview() {
  const store = new Store();
  const socket = new LiveSocket(store);
  socket.query = (() => new Promise(() => {})) as unknown as typeof socket.query;
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <LayerHost>
        <ToastProvider>
          <ReviewAdopt
            kit="01KIT"
            version={3}
            adoption={null}
            onClose={() => {}}
            onAdopted={() => {}}
          />
        </ToastProvider>
      </LayerHost>
    </ClientContext.Provider>,
  );
}

// A VERSION THAT COULD NOT BE READ IS SAID BY WHO ANSWERED: a gateway's words
// are not the engine's, so the dialog says who answered, never the gateway's
// detail (`refusalText`).
// Mutation: say the read's `message`, and the gateway's detail is drawn.
test("a version a gateway would not hand over is said by who answered", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ error: "unavailable", detail: "Upstream overloaded" }), {
          status: 503,
          headers: { "Content-Type": "application/json" },
        }),
    ),
  );
  mountReview();
  expect(await screen.findByText("Something in front of the engine answered 503.")).toBeTruthy();
  expect(screen.queryByText(/Upstream overloaded/)).toBeNull();
});

// A VERSION HOLDING NO BRAND THIS PAGE READS is said in the page's own
// sentence, thrown as an answer it could not use, and never as a fault.
// Mutation: throw it as a plain Error, and it is said as a fault's sentence.
test("a version holding no brand says so in the page's own sentence", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response("{}", { status: 200, headers: ENGINE_HEADERS })),
  );
  mountReview();
  await waitFor(() =>
    expect(document.querySelector(".brand-refusal")?.textContent).toBe(
      "Version 3 holds no brand this page can read.",
    ),
  );
});

// A READING THAT THREW ON WHAT IT WAS HANDED is a fault of the page's own,
// said as one: never in the exception's words, which are a program's ("Rows
// is not iterable." was drawn as the dashboard's), and never as what came
// back, here a whole answer under the engine's mark, which nothing here knows
// was cut short or not its own. The fault still reaches the console, as every
// uncaught error does. Mutations: say the exception's message, or an answer
// the reader could not read (`useRest`'s `asRestError`), and it is drawn
// here; drop the rethrow, and the fault is lost.
test("a version whose reading threw is said as a fault, never its exception or its answer", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response('{"v":1}', { status: 200, headers: ENGINE_HEADERS })),
  );
  const fault = new TypeError("rows is not iterable");
  vi.mocked(parseBrandDocument).mockImplementationOnce(() => {
    throw fault;
  });
  const timers = keepTimerFaults();
  try {
    mountReview();
    await waitFor(() =>
      expect(document.querySelector(".brand-refusal")?.textContent).toBe("This could not be done."),
    );
    await waitFor(() => expect(timers.thrown).toEqual([fault]));
  } finally {
    timers.restore();
  }
});
