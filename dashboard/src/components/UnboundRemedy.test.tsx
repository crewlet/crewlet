/**
 * The remedy an account bound to no seat is offered: the command that binds
 * it, with where each of its arguments comes from.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { UnboundRemedy } from "./UnboundRemedy.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { Store } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

// AN UNBOUND ACCOUNT'S REMEDY SAYS WHAT GOES IN ITS COMMAND: `bind` takes a
// person id, which no screen holds, so its arguments are drawn as placeholders
// and the command that lists the id searches by the reader's own login. Each
// command is one chip that is never broken across lines. Mutation: print the
// usage line's bare `ID SEAT` again, or let a chip wrap, and this goes red.
async function remedyFor(login: string) {
  const viewer = {
    login,
    owner: login,
    handle: "",
    name: "",
    kind: "",
    grants: ["worklet"],
    acts: [],
    project: "",
    config_writer: false,
    config_managed_by: [],
    chat_vendor: null,
    tracker_vendor: null,
    knowledge_vendor: null,
  };
  const store = new Store();
  store.setConnected(true);
  const socket = { query: vi.fn(async (what: string) => (what === "viewer" ? viewer : {})) };
  render(
    <ClientContext.Provider value={{ store, socket } as never}>
      <ViewerProvider>
        <p data-testid="remedy">
          <UnboundRemedy to="read and write here" />
        </p>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  return screen.getByTestId("remedy");
}

test("the unbound remedy says where each argument of its command comes from", async () => {
  const remedy = await remedyFor("svc:example-ci");
  const chips = [...remedy.querySelectorAll("code")];
  expect(chips.map((chip) => chip.textContent)).toEqual([
    "crewlet iam bind <id> <seat>",
    "crewlet iam people -q svc:example-ci",
    "crewlet iam seats -unheld",
  ]);
  for (const chip of chips) {
    expect(chip.classList.contains("crewlet-inline-code--whole")).toBe(true);
  }
  expect(remedy.textContent).toMatch(/^To read and write here, bind this account to an open seat/);
  expect(remedy.textContent).not.toMatch(/ID SEAT/);
});

// A TOKEN THE NODE'S CONFIG DECLARES CANNOT BE BOUND: it is no directory record,
// so looking its id up finds nothing. Mutation: draw the bind remedy for it and
// this goes red.
test("the unbound remedy for a config token says it holds no seat, and how to get one", async () => {
  const remedy = await remedyFor("token:ops");
  expect(remedy.textContent).toMatch(
    /^A token from the node’s config can’t hold a seat\. To read and write here, sign in as yourself, or use a service account/,
  );
  expect(remedy.textContent).not.toMatch(/iam people/);
});
