/** What a stack costs to draw: the real `FileStack` over five Go and TSX files, its walk and
 *  blobs answered at once, plain and coloured, on a change and on a commit's diff. jsdom lays
 *  nothing out: render work. */
import { cleanup } from "@testing-library/react";
import { expect, test } from "vitest";
import { WINDOW_FROM_ROWS } from "@crewlethq/ui";
import { language, load } from "~/lib/syntax/index.ts";
import type { CodeChangeDetail, CodeDiffFile } from "~/protocol/index.ts";
import { CODE_POSITION, jsonAnswer, mountCode, stubCodeEngine } from "~/test/codeScreens.tsx";
import { settled } from "~/test/settle.ts";
import { SAMPLES } from "~/test/syntax.ts";
import { FOLD_FROM_LINES, FileStack, type StackSource } from "./FileStack.tsx";
import { ChangeLines, StackNotesContext, type StackNotesOf } from "./change/StackNotes.tsx";

const RUNS = 20;
const WARMUP = 3;
const bounded = { time: 0, iterations: RUNS, warmupTime: 0, warmupIterations: WARMUP };

const CHANGE = {
  id: "change-1",
  repo: "web",
  repo_id: "repo-web",
  number: 42,
  ref: "web!42",
  revision: 2,
  version: 5,
  head: "4f1c2a90123456789abcdef0123456789abcdef0",
  state: "open",
} as unknown as CodeChangeDetail;

const NOTES: StackNotesOf = {
  change: CHANGE,
  rev: 2,
  since: null,
  notes: { findings: [], placed: {}, comments: [], drafts: null, thread: "" },
};
const BY_CHANGE: StackSource = { kind: "change", change: CHANGE, rev: 2, since: null };
const BY_DIFF: StackSource = {
  kind: "diff",
  repo: "web",
  base: `b${"0".repeat(39)}`,
  head: CHANGE.head,
};

/** A file of `rows` lines of its language's sample, every fourth one edited, in one hunk. */
function fileOf(path: string, rows: number, at: number) {
  const sample = (/\.(go|txt)$/.test(path) ? SAMPLES.go : SAMPLES.ts).split("\n");
  const text = Array.from({ length: rows }, (_, i) => sample[i % sample.length]!);
  const patch = [`@@ -1,${rows} +1,${rows} @@`];
  let edits = 0;
  text.forEach((line, i) => {
    if (i % 4 !== 3) return void patch.push(` ${line}`);
    patch.push(`-${line}`, `+${line.replace(/\w+/, "renamed")}`);
    edits++;
  });
  const entry = {
    path,
    status: "M",
    added: edits,
    deleted: edits,
    old_oid: `o${at}`,
    new_oid: `n${at}`,
  } as CodeDiffFile;
  return { entry, patch: `${patch.join("\n")}\n`, text: `${text.join("\n")}\n`, rows };
}

/** The stack's five files, the last `last` rows long; plain ones in paths no grammar reads. */
const stackOf = (last: number, plain = false) =>
  (
    [
      ["internal/render/page.go", 130],
      ["internal/render/stream.go", 120],
      ["internal/server/routes.go", 40],
      ["web/src/product/Page.tsx", 60],
      ["web/src/product/Shell.tsx", last],
    ] as const
  ).map(([path, rows], i) => fileOf(plain ? path.replace(/\.\w+$/, ".txt") : path, rows, i));

/** The engine: the walk in one page, and each blob whole. Returns every URL it is asked. */
function answer(files: ReturnType<typeof stackOf>) {
  const blobs = new Map<string, (typeof files)[number]>(
    files.flatMap((f, i) => [[`o${i}`, f] as const, [`n${i}`, f] as const]),
  );
  const walk = () =>
    jsonAnswer({
      position: CODE_POSITION,
      level: "session",
      revision: 2,
      diff: {
        base: CHANGE.head,
        head: CHANGE.head,
        files: [],
        total: files.length,
        added: 0,
        deleted: 0,
        patches: files.map((f, file) => ({
          file,
          path: f.entry.path,
          status: "M",
          patch: f.patch,
        })),
      },
    });
  return stubCodeEngine({
    "/query/code_change": walk,
    "/query/code_diff": walk,
    "/query/code_blob": (url) => {
      const ref = url.searchParams.get("ref") ?? "";
      const f = blobs.get(ref)!;
      return jsonAnswer({
        position: CODE_POSITION,
        level: "session",
        blob: {
          oid: ref,
          size: f.text.length,
          lines: f.rows,
          start_line: 1,
          end_line: f.rows,
          text: f.text,
        },
      });
    },
  });
}

/**
 * Mount the stack, wait until the engine's reads stop moving ([settled]), and refuse a stack that
 * has not drawn its five diffs by then. The grammars its paths are coloured with are loaded first:
 * a chunk on its way moves no count, so the reads could settle before its colours land.
 */
async function draw(files: ReturnType<typeof stackOf>, coloured: boolean, source = BY_CHANGE) {
  const asked = answer(files);
  await Promise.all(
    files.flatMap((f) => {
      const lang = language(f.entry.path);
      return lang ? [load(lang)] : [];
    }),
  );
  const entries = files.map((f) => f.entry);
  const change = source.kind === "change";
  mountCode(
    change
      ? "#/gitlet/repos/web/changes/42?tab=files"
      : `#/gitlet/repos/web/commits/${CHANGE.head}`,
    <StackNotesContext.Provider value={NOTES}>
      <FileStack
        source={source}
        repo="web"
        head={CHANGE.head}
        moved={change ? "5" : ""}
        files={entries}
        indexOf={(f) => entries.indexOf(f)}
        layout="unified"
        linkOf={(f) => `#/gitlet/repos/web?file=${f.path}`}
        lines={change ? ChangeLines : undefined}
        jump={null}
        onCurrent={() => {}}
      />
    </StackNotesContext.Provider>,
  );
  await settled(() => asked.length);
  const drawn =
    document.querySelectorAll(".code-file .code-file__diff").length === 5 &&
    (!coloured || document.querySelectorAll(".code-file [class*='code-syn-']").length > 0);
  if (!drawn) throw new Error("the stack's reads settled before it drew its five files");
}

// ONE BENCH A TEST: a bench takes its count of draws however long each takes,
// and `vitest bench` gives a test 60 s (`test/source.ts`): on a loaded machine
// the three together took all of it, the threshold's 23 draws 40 s. A bench's
// warm-up draws load what a first draw does, so no draw comes before them.
test("the real stack of five files, plain", async ({ bench }) => {
  const plain = stackOf(64, true);
  await bench("plain", async () => {
    await draw(plain, false);
    cleanup();
  }).run(bounded);
});

test("the real stack of five files, coloured", async ({ bench }) => {
  const small = stackOf(64);
  await bench("coloured", async () => {
    await draw(small, true);
    cleanup();
  }).run(bounded);
});

test("the real stack of five files, coloured, with one file at the threshold", async ({
  bench,
}) => {
  // 800 LINES, A QUARTER EDITED: the window's 1,000 rows, and the fold's 400 changed lines.
  const large = stackOf(800);
  expect(800 * 1.25).toBe(WINDOW_FROM_ROWS);
  expect(800 / 2).toBe(FOLD_FROM_LINES);
  await bench("coloured, one file at the threshold", async () => {
    await draw(large, true);
    cleanup();
  }).run(bounded);
});

test("the same stack on a commit's diff, with no notes on its lines", async ({ bench }) => {
  const small = stackOf(64);
  await bench("coloured, a commit's diff", async () => {
    await draw(small, true, BY_DIFF);
    cleanup();
  }).run(bounded);
});
