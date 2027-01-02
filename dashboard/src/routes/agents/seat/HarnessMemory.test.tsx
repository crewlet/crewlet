/**
 * A seat's harness memory: what a reader is shown of each file and of the
 * turn that wrote each part. Mounted as units, as the seat's other sections
 * are (`Memory.test.tsx`): the seat screen needs an org, a roster and four
 * queries before it draws one.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import {
  cutWords,
  HarnessFileRow,
  HarnessFileView,
  HarnessSets,
  MemoryWaiting,
  SetLeftOuts,
  TurnReadMarks,
} from "./HarnessMemory.tsx";
import { Router } from "~/app/router.tsx";
import type {
  HarnessFileAnswer,
  HarnessMemoryFile,
  HarnessMemoryLeftOut,
  HarnessMemoryUnmerged,
} from "~/contract/harnessMemory.ts";

// THE DELETE CONTROL STANDS IN AS WHAT IT DELETES: its own suite
// (`HarnessMemoryDelete.test.tsx`) holds the dialog and the press; these hold
// where the listing draws one.
vi.mock("./HarnessMemoryDelete.tsx", () => ({
  DeleteMemoryButton: ({
    target,
  }: {
    target: { path: string; entry?: string; skill?: boolean; unmerged?: string };
  }) => (
    <button type="button">
      {`delete ${target.skill ? "skill " : ""}${target.path}${target.entry ? ` # ${target.entry}` : ""}${target.unmerged ? ` # unmerged ${target.unmerged}` : ""}`}
    </button>
  ),
}));

afterEach(cleanup);

const NOW = Date.parse("2026-12-14T10:00:00Z");
const KEPT = "What GitHub Copilot CLI saves with its memory tool is on GitHub, not here.";
const TURN = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11";

function file(over: Partial<HarnessMemoryFile> = {}): HarnessMemoryFile {
  return {
    path: "memory/MEMORY.md",
    kind: "memory",
    format: "whole_file",
    size: 36,
    binary: false,
    written_by: "sandbox",
    written_at: "2026-12-14T09:00:00Z",
    entries: [{ key: "", turn_id: TURN, read: null }],
    ...over,
  };
}

function answer(over: Partial<HarnessFileAnswer> = {}): HarnessFileAnswer {
  return {
    handle: "ana",
    harness: "claude-code",
    parts: [
      {
        key: "",
        text: "the release window moved to Thursday",
        turn_id: TURN,
        read: {
          authors: [{ kind: "agent", seat: "bo" }],
          more_authors: 0,
          more_authors_past: false,
          outside: false,
          web: false,
        },
      },
    ],
    parts_omitted: 0,
    cut: false,
    file: file(),
    read_level: "local",
    ...over,
  };
}

// A SEAT NO HARNESS HAS WRITTEN FOR says so, rather than drawing an empty panel
// a reader takes for a failed read.
test("a seat whose harnesses kept nothing says no harness has kept memory yet", () => {
  render(
    <Router>
      <HarnessSets handle="ana" sets={[]} now={NOW} vendorKept={[]} />
    </Router>,
  );
  expect(screen.getByText("No harness has kept memory yet")).toBeTruthy();
  expect(screen.queryByText(KEPT, { exact: false })).toBeNull();
});

// A SEAT WHOSE MEMORY A VENDOR KEEPS SAYS WHERE, in the engine's words: the
// panel lists none of it, empty or beside another harness's files.
test("a seat whose memory a vendor keeps says where, empty or not", () => {
  render(
    <Router>
      <HarnessSets handle="ana" sets={[]} now={NOW} vendorKept={[KEPT]} />
    </Router>,
  );
  expect(screen.getByText(KEPT, { exact: false })).toBeTruthy();
  cleanup();
  render(
    <Router>
      <HarnessSets
        handle="ana"
        sets={[{ harness: "claude-code", files: [], left_outs: [], unmerged: [] }]}
        now={NOW}
        vendorKept={[KEPT]}
      />
    </Router>,
  );
  expect(screen.getByText(KEPT)).toBeTruthy();
});

// EACH HARNESS ITS OWN PANEL, each file named with its kind and size, and no
// text until it is opened: the listing carries none.
test("every harness lists its files by path, kind and writer, closed", () => {
  render(
    <Router>
      <HarnessSets
        handle="ana"
        sets={[
          {
            harness: "claude-code",
            files: [
              file({ path: ".claude/hooks/format.sh", kind: "config" }),
              file(),
              file({ path: "skills/deploy/SKILL.md", kind: "skill" }),
            ],
            left_outs: [],
            unmerged: [],
          },
          {
            harness: "codex",
            files: [file({ path: "AGENTS.md", kind: "instructions" })],
            left_outs: [],
            unmerged: [],
          },
        ]}
        now={NOW}
        vendorKept={[]}
      />
    </Router>,
  );
  expect(screen.getByText("claude-code")).toBeTruthy();
  expect(screen.getByText("codex")).toBeTruthy();
  expect(screen.getByText("skills/deploy/SKILL.md")).toBeTruthy();
  expect(screen.getByText("Skill")).toBeTruthy();
  expect(screen.getByText("Instructions")).toBeTruthy();
  expect(screen.getByText("Configuration")).toBeTruthy();
  expect(screen.getAllByRole("button", { expanded: false })).toHaveLength(4);
  expect(screen.queryByText(/the release window/)).toBeNull();
});

test("a file row names its writer and how many entries it holds", () => {
  render(
    <Router>
      <HarnessFileRow
        handle="ana"
        harness="claude-code"
        now={NOW}
        file={file({
          entries: [
            { key: "a.md", read: null },
            { key: "b.md", turn_id: TURN, read: null },
          ],
        })}
      />
    </Router>,
  );
  expect(screen.getByText("2 entries")).toBeTruthy();
  expect(screen.getByText(/sandbox ·/)).toBeTruthy();
});

// EACH PART NAMES THE TURN THAT WROTE IT, as a link to its session on this
// page, and its text is drawn as the file holds it: markup is text.
test("an entry links its turn's session and draws its text plain", () => {
  render(
    <Router>
      <HarnessFileView
        answer={answer({
          parts: [{ key: "notes.md", text: "**bold** <img src=x>", turn_id: TURN, read: null }],
        })}
      />
    </Router>,
  );
  const link = screen.getByRole("link", { name: TURN });
  expect(link.getAttribute("href")).toContain(`session=${TURN}`);
  expect(screen.getByText("notes.md")).toBeTruthy();
  expect(screen.getByText("**bold** <img src=x>")).toBeTruthy();
  expect(document.querySelector("img")).toBeNull();
  expect(document.querySelector("strong")).toBeNull();
});

// WHAT THE WRITING TURN READ is why a reader trusts a note or checks it: its
// authors, how many more, and the two marks.
test("a turn's read names its authors, how many more, and marks outside and web", () => {
  render(
    <TurnReadMarks
      read={{
        authors: [{ kind: "agent", seat: "bo" }, { kind: "human" }],
        more_authors: 3,
        more_authors_past: false,
        outside: true,
        web: true,
      }}
    />,
  );
  expect(screen.getByText("Read words by bo, a person, +3 more")).toBeTruthy();
  expect(screen.getByText("outside the company")).toBeTruthy();
  expect(screen.getByText("read the web")).toBeTruthy();
});

test("a turn that read nothing of anybody's carries no mark", () => {
  render(
    <TurnReadMarks
      read={{ authors: [], more_authors: 0, more_authors_past: false, outside: false, web: false }}
    />,
  );
  expect(screen.getByText("Read nobody else's words")).toBeTruthy();
  expect(screen.queryByText("outside the company")).toBeNull();
  expect(screen.queryByText("read the web")).toBeNull();
});

// A FILE PAST WHAT ONE READ SHOWS says so, with its whole size and the
// entries it leaves out: the parts on screen are not the file.
test("a cut file says so with its whole size and the entries left out", () => {
  const size = 3 << 20;
  render(
    <Router>
      <HarnessFileView answer={answer({ cut: true, parts_omitted: 3, file: file({ size }) })} />
    </Router>,
  );
  expect(screen.getByText(cutWords(36, size, 3))).toBeTruthy();
  expect(cutWords(36, size, 3)).toContain("3 more entries");
  expect(cutWords(36, size, 0)).not.toContain("entr");
});

test("a file read whole says why, and an unreadable one says why it shows nothing", () => {
  render(
    <Router>
      <HarnessFileView answer={answer({ whole: "format line_list is not one this build knows" })} />
    </Router>,
  );
  expect(screen.getByText(/Shown whole: format line_list/)).toBeTruthy();
  cleanup();
  render(
    <Router>
      <HarnessFileView answer={answer({ parts: [], unreadable: "its object is gone" })} />
    </Router>,
  );
  expect(screen.getByText("Its content could not be read.")).toBeTruthy();
  expect(screen.getByText(/its object is gone/)).toBeTruthy();
});

// A STORE HAS NO TEXT: its row says it is a database, and opening it says so
// beside the turn that wrote it, with no empty code box a reader takes for an
// empty file.
test("a store says it is a database and whose turn wrote it, with no text", () => {
  const store = file({ path: "state.sqlite", binary: true, size: 38 * 1024 * 1024 });
  const { container } = render(
    <Router>
      <HarnessFileRow handle="ana" harness="codex" file={store} now={NOW} />
      <HarnessFileView
        answer={answer({ file: store, parts: [{ key: "", text: "", turn_id: TURN, read: null }] })}
      />
    </Router>,
  );
  expect(screen.getByText("database")).toBeTruthy();
  expect(screen.getByText(/it has no text to show/)).toBeTruthy();
  expect(screen.getByRole("link", { name: TURN })).toBeTruthy();
  expect(container.querySelector("pre")).toBeNull();
});

// PAST WHERE THE COUNT STOPPED, the screen says "over" that many: the engine
// stopped telling authors apart there, so the number is a floor.
test("a count that stopped says over that many more", () => {
  render(
    <TurnReadMarks
      read={{ authors: [], more_authors: 56, more_authors_past: true, outside: false, web: false }}
    />,
  );
  expect(screen.getByText("Read words by over 56 more")).toBeTruthy();
});

/** One line of what a set's takes left out, by the newest take alone. */
function leftOut(over: Partial<HarnessMemoryLeftOut> = {}): HarnessMemoryLeftOut {
  return {
    path: "notes.md",
    why: "delivered",
    size: null,
    files: 1,
    takes: 1,
    turn_id: TURN,
    at: new Date(NOW).toISOString(),
    newest: true,
    ...over,
  };
}

// WHAT A SET'S TAKES LEFT OUT heads its panel, the newest take's files by why
// in words (a newer build's reason as it came) with the turn whose take it was
// and when it was recorded, how many takes left it out, and what only earlier
// ones did under it as past, at a press where there are many. A setting left out of
// a file is named with it.
//
// Mutations, each red: draw one line for a file two reasons left out, or two settings
// of one; say no count; draw the past inside the warning; say it was applied, which a
// dropped one never is; name the file alone for a setting of it.
test("a set's left-out files head its panel, the newest take's as a warning", () => {
  const OLDER = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c22";
  const past = (path: string) =>
    leftOut({ path, why: "unapplied", newest: false, turn_id: OLDER, at: "2026-12-13T10:00:00Z" });
  render(
    <Router>
      <SetLeftOuts
        lines={[
          leftOut({ path: "skills/deploy/SKILL.md" }),
          leftOut({ path: "notes.md", why: "some_newer_reason" }),
          leftOut({ path: "notes.md", why: "removal_held" }),
          leftOut({ path: "state.sqlite", why: "store_refused", size: 38 * 1024 * 1024, takes: 9 }),
          leftOut({ path: "settings.json", entry: "model", why: "overrules_launch" }),
          leftOut({ path: "settings.json", entry: "env.HOME", why: "overrules_launch" }),
          leftOut({ path: "", why: "", files: 2 }),
          ...["a.md", "b.md", "c.md", "d.md", "e.md"].map(past),
        ]}
        now={NOW}
      />
    </Router>,
  );
  expect(screen.getByText("Left out of its memory")).toBeTruthy();
  expect(screen.getByText(/the launch's, the box's setup's or its harness's own/)).toBeTruthy();
  for (const setting of ["model", "env.HOME"]) {
    expect(screen.getByText(setting).parentElement?.textContent).toMatch(
      `${setting} in settings.json: it would decide how the seat's runs are started`,
    );
  }
  expect(screen.getAllByText("notes.md")).toHaveLength(2);
  expect(screen.getByText(/some_newer_reason/)).toBeTruthy();
  expect(screen.getByText(/38 MiB, a database that could not be rebuilt/)).toBeTruthy();
  expect(screen.getByText("recorded just now, 9 times in all")).toBeTruthy();
  expect(screen.getByText("2 files, not named")).toBeTruthy();
  expect(screen.getAllByRole("link", { name: TURN })[0]?.getAttribute("href")).toContain(
    `session=${TURN}`,
  );
  expect(screen.getByText("Left out by earlier runs")).toBeTruthy();
  expect(screen.getAllByRole("link", { name: OLDER })).toHaveLength(3);
  fireEvent.click(screen.getByRole("button", { name: "Show 2 more" }));
  expect(screen.getAllByRole("link", { name: OLDER })).toHaveLength(5);
});

// THE WARNING GOES WITH A TAKE THAT LEFT NOTHING OUT: what earlier ones did stays
// readable, as past.
//
// Mutation: warn of a line no newest take left out.
test("what only earlier takes left out is listed and warns of nothing", () => {
  render(
    <Router>
      <SetLeftOuts lines={[leftOut({ newest: false })]} now={NOW} />
    </Router>,
  );
  expect(screen.queryByText("Left out of its memory")).toBeNull();
  expect(screen.getByText("Left out by earlier runs")).toBeTruthy();
  expect(screen.getByText("notes.md")).toBeTruthy();
});

// MEMORY THAT WAITS IS SAID WITH ITS RUNS AND ITS AGE, what cannot be read apart,
// and a store that did not say as not known; where nothing waits, nothing is.
//
// Mutations, each red: say nothing of the unread; draw null as none; draw none
// as a warning.
test("what waits of a seat's memory is said, and not known is not none", () => {
  const since = new Date(NOW - 2 * 60 * 60 * 1000).toISOString();
  render(<MemoryWaiting waiting={{ runs: 3, since, unread: 1 }} now={NOW} />);
  expect(screen.getByText(/What 3 runs saved waits/).textContent).toContain("taken 2 hours ago");
  expect(screen.getByText(/1 waiting record cannot be read/)).toBeTruthy();
  cleanup();
  render(<MemoryWaiting waiting={null} now={NOW} />);
  expect(screen.getByText(/waits to be applied is not known/)).toBeTruthy();
  cleanup();
  const { container } = render(
    <MemoryWaiting waiting={{ runs: 0, since: null, unread: 0 }} now={NOW} />,
  );
  expect(container.textContent).toBe("");
});

// NOT KNOWN IS NOT NONE: an older data node sends no list, and the panel says so,
// where a set whose takes left nothing out says nothing.
test("left-outs an older data node does not send are said not to be known", () => {
  const sets = (left_outs: [] | null) => (
    <Router>
      <HarnessSets
        handle="ana"
        sets={[{ harness: "claude-code", files: [file()], left_outs, unmerged: left_outs }]}
        now={NOW}
        vendorKept={[]}
      />
    </Router>
  );
  render(sets(null));
  expect(screen.getByText(/What its runs left out is not known/)).toBeTruthy();
  cleanup();
  render(sets([]));
  expect(screen.queryByText(/left out/i)).toBeNull();
});

// A TEXT NO RUN HAS MERGED IS LISTED ABOVE THE FILE IT IS OF, with a delete of its own
// beside the file's, and a set that keeps none says nothing of it.
test("a text not merged yet is listed with its own delete, and none is not", () => {
  const sets = (unmerged: HarnessMemoryUnmerged[]) => (
    <Router>
      <HarnessSets
        handle="ana"
        sets={[{ harness: "claude-code", files: [file()], left_outs: [], unmerged }]}
        now={NOW}
        vendorKept={[]}
      />
    </Router>
  );
  render(
    sets([
      {
        path: "memory/MEMORY.md",
        kind: "memory",
        digest: "d1",
        size: 2048,
        turn_id: TURN,
        read: null,
        at: "2026-12-14T09:00:00Z",
      },
    ]),
  );
  expect(screen.getByText("Not merged yet")).toBeTruthy();
  const row = screen.getByRole("button", { name: /memory\/MEMORY\.md.*left out/ });
  expect(row.getAttribute("aria-expanded")).toBe("false");
  expect(screen.getAllByText(/^delete /).map((b) => b.textContent)).toEqual([
    "delete memory/MEMORY.md # unmerged d1",
    "delete memory/MEMORY.md",
  ]);
  cleanup();
  render(sets([]));
  expect(screen.queryByText("Not merged yet")).toBeNull();
});

// A DELETE ON EVERY FILE, AND ON EVERY KEYED ENTRY OF ONE OPENED: a part with no
// key is the whole file, deleted by the file's own control.
test("every file row and every keyed entry carries its own delete", () => {
  render(
    <Router>
      <HarnessFileRow handle="ana" harness="claude-code" now={NOW} file={file()} />
      <HarnessFileView
        answer={answer({
          file: file({ path: "memory/MEMORY.md" }),
          parts: [
            { key: "", text: "# Memory", read: null },
            { key: "notes.md", text: "- [notes](notes.md)", read: null },
          ],
        })}
      />
    </Router>,
  );
  expect(screen.getByText("delete memory/MEMORY.md")).toBeTruthy();
  expect(screen.getByText("delete memory/MEMORY.md # notes.md")).toBeTruthy();
  expect(screen.getAllByText(/^delete /)).toHaveLength(2);
});

// A SKILL IS ONE ENTRY: its files are listed under its directory, whose one
// delete takes the directory; a file of it, or a keyed entry of one, offers
// none, since the engine refuses deleting part of a skill. A file of no skill
// keeps its own.
test("a skill lists its files under one delete of its directory, and they offer none", () => {
  const inSkill = { skill: "skills/deploy", kind: "skill" as const };
  render(
    <Router>
      <HarnessSets
        handle="ana"
        sets={[
          {
            harness: "claude-code",
            files: [
              file(),
              file({ path: "skills/deploy/SKILL.md", ...inSkill }),
              file({ path: "skills/deploy/run.sh", ...inSkill }),
            ],
            left_outs: [],
            unmerged: [],
          },
        ]}
        now={NOW}
        vendorKept={[]}
      />
      <HarnessFileView
        skill="skills/deploy"
        answer={answer({
          file: file({ path: "skills/deploy/SKILL.md", kind: "skill" }),
          parts: [{ key: "steps", text: "make deploy", read: null }],
        })}
      />
    </Router>,
  );
  const skill = screen.getByRole("group", { name: "The skill skills/deploy" });
  expect(within(skill).getByText("skills/deploy/SKILL.md")).toBeTruthy();
  expect(within(skill).getByText("skills/deploy/run.sh")).toBeTruthy();
  expect(within(skill).getByText("2 files")).toBeTruthy();
  expect(screen.getByText("steps")).toBeTruthy();
  expect(screen.getAllByText(/^delete /).map((b) => b.textContent)).toEqual([
    "delete memory/MEMORY.md",
    "delete skill skills/deploy",
  ]);
});
