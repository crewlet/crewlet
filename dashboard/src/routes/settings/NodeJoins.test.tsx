/**
 * Adding a server on the page of the nodes: the line that is asked for and shown once, and the servers
 * that join, each let in, turned away or forgotten.
 */

import { act, cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";

import type { NodeJoin, NodeJoinStarted } from "~/contract/fleet.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { Fleet } from "./Fleet.tsx";
import { fleetOf, type Reply } from "./nodeSettingsFixtures.ts";

const AT = "2026-12-24T12:00:00Z";
const ID = "7k3m9qxv";
const CHARACTERS = "K7QF-2M9D";

/** A server called build-box that has asked, or is further by now; an `open` one is only a code. */
function join(step: string, over: Partial<NodeJoin> = {}): NodeJoin {
  const asked: Partial<NodeJoin> = {
    machine: {
      name: "build-box",
      system: "linux",
      arch: "arm64",
      cores: 8,
      memory: 32 * 2 ** 30,
      version: "0.1.0",
    },
    from: "203.0.113.7",
    asked_at: AT,
    characters: CHARACTERS,
    node: "build-box-2",
  };
  return {
    id: ID,
    step,
    by: "ada",
    by_kind: "human",
    at: AT,
    until: "2026-12-25T12:00:00Z",
    ...(step === "open" ? {} : asked),
    ...over,
  };
}

const LINE = `curl -fsS https://crewlet.example.com/join.sh | sh -s -- ${ID}-abcdefgh`;

const started = (over: Partial<NodeJoinStarted> = {}): NodeJoinStarted => ({
  join: join("open"),
  command: LINE,
  installs: "x86_64",
  address: "https://crewlet.example.com",
  code: `${ID}-abcdefgh`,
  warnings: [],
  ...over,
});

/** The engine, which answers each write with the next of `replies`, and what was written. */
function engine(...replies: Reply[]): [to: string, body: unknown][] {
  const asked: [string, unknown][] = [];
  stubEngine(({ method, path, body }) => {
    if (method === "GET") return engineAnswer({}, 404);
    const [status, answer] = replies[asked.push([`${method} ${path}`, body]) - 1]!;
    return engineAnswer(answer, status);
  });
  return asked;
}

/** Opens the page of the nodes over a fleet with these servers joining, and says how often it was read. */
async function open(...joins: NodeJoin[]) {
  const { asked } = mountSettings(
    <SessionReading>
      <Fleet />
    </SessionReading>,
    { fleet: () => fleetOf([], { joins: structuredClone(joins) }) },
    { hash: "#/settings/nodes" },
  );
  await afterMicrotasks();
  return () => asked.filter((what) => what === "fleet").length;
}

const button = (name: string, where: HTMLElement = document.body) =>
  within(where).getByRole("button", { name });

async function press(what: HTMLElement) {
  fireEvent.click(what);
  await afterMicrotasks();
}

/** The list of the servers that join, each by its words. */
const listed = () =>
  within(screen.getByRole("list", { name: "New servers" }))
    .getAllByRole("listitem")
    .map((row) => row.textContent ?? "");

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

describe("adding a server", () => {
  // THE LINE IS MADE ONCE SOMEBODY ASKS FOR IT, and shown in that answer alone, with what would keep the
  // server from joining.
  //
  // Mutations: ask for it as the dialog opens; show the code in the line's place; leave a warning out;
  // leave the list behind as it was; keep the line on the page once the dialog is closed.
  test("asks for a line, and shows it once", async () => {
    const warning = "No other machine reaches http://localhost:8000.";
    const asked = engine([201, started({ warnings: [warning] })]);
    const reads = await open();
    await press(button("Add a server"));
    const dialog = () => screen.getByRole("dialog");
    expect(dialog().textContent).toContain("as an ordinary user");
    expect(asked).toEqual([]);

    const before = reads();
    await press(button("Get the line", dialog()));
    expect(asked).toEqual([["POST /fleet/joins", {}]]);
    expect(within(dialog()).getByText(LINE)).toBeDefined();
    expect(within(dialog()).getByText(warning)).toBeDefined();
    expect(dialog().textContent).toContain(
      "You won’t see it again. One server can join with it, until",
    );
    expect(reads()).toBeGreaterThan(before);

    await press(button("Done", dialog()));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.body.textContent).not.toContain(LINE);
  });

  // WHICH MACHINE THE LINE IS FOR IS SAID WITH IT: it installs Crewlet on one kind alone, and where the
  // company's server has none to give, on none.
  //
  // Mutations: say of either what is true of the other; leave the processor out.
  test("says which machine the line is for", async () => {
    const line = `crewlet join https://crewlet.example.com ${ID}-abcdefgh`;
    engine([201, started()], [201, started({ command: line, installs: undefined })]);
    await open();
    const dialog = () => screen.getByRole("dialog");
    await press(button("Add a server"));
    await press(button("Get the line", dialog()));
    expect(dialog().textContent).toContain("It’s for Linux on x86_64, and installs Crewlet there.");
    await press(button("Done", dialog()));

    await press(button("Add a server"));
    await press(button("Get the line", dialog()));
    expect(dialog().textContent).toContain("It’s for a server that Crewlet is installed on.");
    expect(dialog().textContent).not.toContain("installs Crewlet");
  });

  // WHAT KEEPS IT FROM BEING MADE IS THE ENGINE'S TO SAY, and the dialog stays for the next try.
  //
  // Mutation: close it, or say nothing.
  test("says why there is none", async () => {
    const why = {
      error: "join_keys_in_vault",
      message: "The company's keys are in Vault.",
      hint: "write the new server's settings file by hand",
    };
    const asked = engine([409, why], [201, started()]);
    await open();
    await press(button("Add a server"));
    await press(button("Get the line"));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).getByText("The company's keys are in Vault.")).toBeDefined();
    expect(dialog.textContent).toContain("settings file by hand");
    await press(button("Get the line"));
    expect(asked).toHaveLength(2);
    expect(screen.getByText(LINE)).toBeDefined();
  });
});

describe("a server that joins", () => {
  // WHO ASKS IS SAID WITH WHAT THEIR OWN SCREEN SHOWS, since anybody can call a machine what they like.
  // Whoever somebody has to decide on comes first, and one that was turned away is no news.
  //
  // Mutations: list them as the engine does; list one that was turned away; leave out the characters or
  // where it asked from; draw the list with nobody in it.
  test("is listed with what tells it from another", async () => {
    await open(
      join("open", { id: "aaaaaaaa" }),
      join("refused", { id: "bbbbbbbb" }),
      join("asked"),
    );
    const [asks, waits, ...more] = listed();
    expect(more).toEqual([]);
    expect(asks).toMatch(/^build-boxLinux arm64, 8 cores, 32 GiB, Crewlet 0.1.0/);
    expect(asks).toContain(`from 203.0.113.7. Its own screen shows ${CHARACTERS}.`);
    expect(waits).toContain("No server has asked with its line yet");
    expect(waits).toContain("Made by ada.");
    cleanup();
    await open(join("refused"));
    expect(screen.queryByText("New servers")).toBeNull();
  });

  // IT IS LET IN BY ITS CHARACTERS, under a name that the fleet doesn't have yet: the proposed one stands
  // until somebody writes another.
  //
  // Mutations: leave the characters out of the dialog; send the proposed name whatever is written; let it
  // in with none.
  test("is let in under the name that somebody gives it", async () => {
    const asked = engine([200, join("approved", { node: "builder" })]);
    const reads = await open(join("asked"));
    await press(button("Let it in"));
    const dialog = screen.getByRole("dialog", { name: "Let build-box in?" });
    expect(within(dialog).getByText(CHARACTERS)).toBeDefined();
    const name = within(dialog).getByRole<HTMLInputElement>("textbox");
    expect(name.value).toBe("build-box-2");

    fireEvent.change(name, { target: { value: "  " } });
    expect(button("Let it in", dialog).getAttribute("aria-disabled")).toBe("true");
    fireEvent.change(name, { target: { value: " builder " } });
    const before = reads();
    await press(button("Let it in", dialog));
    expect(asked).toEqual([[`POST /fleet/joins/${ID}/approve`, { node: "builder" }]]);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(toastText()).toContain("builder is let in");
    expect(reads()).toBeGreaterThan(before);
  });

  // ANOTHER NODE MAY HAVE THE NAME, which only the engine knows: what was written stays, to be changed.
  //
  // Mutation: close the dialog, or say nothing.
  test("that can't have its name says so", async () => {
    engine([409, { error: "join_node_taken", message: "Another node has that name." }]);
    await open(join("asked"));
    await press(button("Let it in"));
    const dialog = screen.getByRole("dialog");
    await press(button("Let it in", dialog));
    expect(within(dialog).getByText("Another node has that name.")).toBeDefined();
    expect(within(dialog).getByRole<HTMLInputElement>("textbox").value).toBe("build-box-2");
  });

  // ENDING IT COMES TO SOMETHING ELSE BY HOW FAR IT IS, and nothing takes the company's keys back from a
  // server that has them: that is said before, and where it got them only meanwhile, after.
  //
  // Mutations: call each by the same words; forget one with its settings and say nothing of the keys; say
  // of one that had them by then that it was turned away.
  test("is turned away, forgotten, or its line withdrawn", async () => {
    for (const [step, verb, then, done] of [
      ["open", "Withdraw", "open", "The line is withdrawn"],
      ["asked", "Turn away", "asked", "build-box is turned away"],
      ["approved", "Turn away", "approved", "build-box-2 is turned away"],
      ["given", "Forget", "given", "build-box-2 is forgotten"],
      ["approved", "Turn away", "given", "build-box-2 had its settings already"],
    ] as const) {
      const asked = engine([200, join(then)]);
      const reads = await open(join(step));
      await press(button(verb));
      const dialog = screen.getByRole(step === "open" ? "dialog" : "alertdialog");
      expect(dialog.textContent?.includes("The company’s keys are in them")).toBe(step === "given");
      const before = reads();
      await press(button(verb, dialog));
      expect(asked).toEqual([[`DELETE /fleet/joins/${ID}`, undefined]]);
      expect(toastText()).toContain(done);
      expect(toastText().includes("change the company’s keys")).toBe(step !== then);
      expect(reads()).toBeGreaterThan(before);
      cleanup();
    }
  });

  // WHOEVER HAS JUST RUN THE LINE LOOKS FOR THEIR SERVER HERE, and it asks every few seconds. One that waits
  // for somebody may do so until the next morning.
  //
  // Mutations: read a fleet that waits for a server as seldom as one at rest; go on at that pace for one
  // that waits for somebody, or has its settings.
  test("is looked for every two seconds while it is about to ask", async () => {
    vi.useFakeTimers();
    const readsIn = async (step: string, ms: number) => {
      const reads = await open(join(step));
      const before = reads();
      for (let at = 0; at < ms; at += 1_000) {
        act(() => void vi.advanceTimersByTime(1_000));
        await afterMicrotasks();
      }
      const many = reads() - before;
      cleanup();
      return many;
    };
    expect(await readsIn("open", 14_000)).toBe(7);
    expect(await readsIn("approved", 14_000)).toBe(7);
    expect(await readsIn("asked", 14_000)).toBe(0);
    expect(await readsIn("given", 14_000)).toBe(0);
  });
});
