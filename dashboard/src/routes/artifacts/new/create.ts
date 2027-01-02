/**
 * What every kind's create page shares: the task it was opened for, the bound
 * on a title, and the engine writes that make a new artifact. Each kind's page
 * (`DocCreate`, `SlidesCreate`, ...) owns its whole body and draws these in its
 * own way; the writes and their words are said once, here.
 *
 * A DOC OR A DECK IS ONE WRITE: the engine publishes its own starter, held to
 * the kind's format, and the person edits it in place from there. A SHEET IS
 * TWO: the artifact, then its schema. Each is keyed, so a retry is the same
 * operation; a schema the engine refused after the sheet was made leaves the
 * sheet in place, and its page says so and offers the schema editor. Rows
 * the page typed or imported follow as keyed batches of at most a hundred,
 * and a batch the engine refuses stops the rest: the sheet opens with the
 * rows written, and says how many and why the rest were not. A batch nobody
 * could decide goes again under its key only after the wait the engine
 * named, and from then only an answer that it landed settles it: one left
 * unsettled, with no wait named or refused when sent again, stops the rest
 * too, and the sheet says which rows nobody could confirm, never that they
 * were not written. A design, a dashboard or an HTML page is an agent's to
 * publish, so its page asks an agent in a new task ([useAskAgent]).
 */

import { useCallback, useState } from "react";
import { useToast } from "@crewlethq/ui";
import { useNavigator, useParam } from "~/app/router.tsx";
import { useOpenNewTask, type OpenNewTask } from "~/app/newTask.ts";
import { ID_SHAPE, ITEM_KEY_SHAPE, artifactPath } from "~/app/routes.ts";
import { useFolderTree } from "~/lib/artifacts/folders.ts";
import { noPagesWords } from "~/lib/artifacts/words.ts";
import { useViewer } from "~/lib/viewer.ts";
import { ARTIFACT_TITLE_MAX_BYTES } from "~/contract/artifactsworkspace.ts";
import { oneLine, overWords, plural, utf8Bytes } from "~/lib/format.ts";
import { keyedWrite, useKeyedGesture, type KeyedAnswer } from "~/lib/keyedWrite.ts";
import { configureSchema, createFromStarter, createSheet, writeData } from "~/lib/artifacts/api.ts";
import { resultOf, rowID, type WriteResult } from "~/lib/artifacts/datastore.ts";
import { insertBatches, type DraftWrites } from "~/lib/artifacts/sheetDraft.ts";
import { newActOpID, type DeckPlan } from "~/protocol/index.ts";

/**
 * The task a new artifact is made for (`item=`), which lists it on that
 * task's Artifacts card; "" where the page was not opened from a task, or the
 * address names something that is not a task's key.
 */
export function useWorkItem(): string {
  const [item] = useParam("item", "");
  return ITEM_KEY_SHAPE.test(item) ? item : "";
}

/** Where a new artifact is filed, as its create page holds it. */
export interface SaveIn {
  /** The folder's id, or `""` for the top level. */
  folder: string;
  /** Its name, `""` at the top level. */
  name: string;
  /** Its path in words ("Marketing › Q4 review"), `""` at the top level. */
  path: string;
  /** The address names a folder and the tree that names it is still being read. */
  reading: boolean;
  /** File it elsewhere: a folder's id, or `""` for the top level. */
  set: (folder: string) => void;
}

/**
 * The folder a new artifact is filed in (`folder=`): the folder page New was
 * pressed on, or the one the reader chose with Save in. A folder the reader
 * cannot see or file into, once the tree says so, is the top level, so a
 * create never carries a folder the engine would refuse; while the tree is
 * still being read the address's folder stands, and the engine decides.
 */
export function useSaveIn(): SaveIn {
  const [raw, setRaw] = useParam("folder", "");
  const asked = ID_SHAPE.test(raw) ? raw : "";
  const tree = useFolderTree(asked !== "");
  const found = asked ? tree.index.get(asked) : undefined;
  const usable = found && found.role !== "viewer" ? found : undefined;
  const reading = asked !== "" && tree.data === null;
  const folder = usable ? usable.id : reading ? asked : "";
  return {
    folder,
    name: usable?.name ?? "",
    path: usable ? tree.index.label(usable.id) : "",
    reading,
    set: setRaw,
  };
}

/**
 * The id of the folder a task's brief names for an agent to file in, or
 * undefined at the top level and while the tree that confirms the folder is
 * still being read. By id alone (`artifactTaskBody` says why).
 */
export function briefFolder(saveIn: SaveIn): string | undefined {
  return saveIn.folder && !saveIn.reading ? saveIn.folder : undefined;
}

/**
 * Why a framed kind cannot be made usefully here, or undefined. Said when the
 * page opens: a publish spent first leaves a draft behind and only then a frame
 * that says the same thing.
 */
export function useNoPagesHold(): string | undefined {
  const viewer = useViewer();
  return viewer.artifactPages === false ? noPagesWords(viewer.admin) : undefined;
}

/**
 * What is wrong with a title, in the sentence the field says under it, or
 * undefined when the engine will take it, sent as it is on one line
 * ([oneLine]). An empty title is not wrong while it is being typed: the create
 * action says "Give it a title." instead.
 */
export function titleProblem(title: string): string | undefined {
  const text = oneLine(title);
  return utf8Bytes(text) > ARTIFACT_TITLE_MAX_BYTES
    ? `That title is ${overWords(text, ARTIFACT_TITLE_MAX_BYTES)}.`
    : undefined;
}

/** Why the create action is held for a title, or undefined when it may go. */
export function titleHold(title: string): string | undefined {
  return oneLine(title) === "" ? "Give it a title." : titleProblem(title);
}

/** What a starter create carries beyond the kind and the title. */
export interface StarterPlan {
  /** A deck's plan: the theme it is drawn in and the slides it opens with. Slides only. */
  deck?: DeckPlan;
  /** A doc's text as its writer wrote it, under the title's heading. Doc only. */
  doc?: { body: string };
}

/** A create page's writes, and what the last one answered. */
export interface CreateArtifact {
  /** Whether a write is out. */
  busy: boolean;
  /** What the engine said when it refused the last write, or null. */
  refusal: string | null;
  /**
   * Make a doc or a deck from the engine's starter and open it: a doc with
   * the text its writer wrote (`plan.doc`) begins as that text, and a deck's
   * plan (`plan.deck`) names its theme and the slides it opens with.
   */
  fromStarter: (kind: "doc" | "slides", title: string, plan?: StarterPlan) => Promise<void>;
  /** Make a sheet with these columns and rows, and open it. */
  sheet: (title: string, writes: DraftWrites) => Promise<void>;
  /** The rows written of those being written, while a sheet's rows go in; null otherwise. */
  progress: { done: number; total: number } | null;
}

/**
 * How many times a row batch is sent again under its key, each after a wait
 * the engine named: an undecided write's `Retry-After`, or a spent budget's.
 *
 * TWO, because each wait is the engine's own estimate of one batch's delay
 * (an undecided write's is `authz.RetryUndecidedSeconds`, two seconds, "the
 * scale of one batch, not of an outage"; a budget's names its bucket's
 * refill): a batch still undecided or refused after two of them faces more
 * than one batch's delay, which the person is told of rather than kept
 * waiting on, the sheet already made.
 */
const BATCH_RETRIES = 2;

/** A row batch's outcome where it did not land: the engine refused it, or decided nothing. */
type Unlanded = Exclude<WriteResult, { verdict: "applied" | "pending" }>;

/**
 * The wait before a row batch is sent again under its key, or null where it
 * is not: a spent budget's a second at least, the least the engine names (a
 * zero, or no header, sent again at once meets the same refusal), and an
 * undecided write's only where the engine named one.
 */
function batchWait(result: WriteResult): number | null {
  if (result.verdict === "rate_limited") return Math.max(result.retryAfterMs ?? 0, 1_000);
  if (result.verdict === "unknown") return result.retryAfterMs ?? null;
  return null;
}

/**
 * What the sheet's toast says of rows nobody could confirm: `unsure` in the
 * batch whose outcome is unknown, `unsent` after it, of `total`, `done` before
 * it confirmed. Never that they were not written: the batch may have landed.
 */
function unconfirmedWords(done: number, unsure: number, unsent: number, total: number) {
  const which =
    unsure === total
      ? `its ${plural(unsure, "row")}`
      : `the ${done ? "next" : "first"} ${plural(unsure, "row")}`;
  const after = unsent
    ? `, and the ${plural(unsent, "row")} after ${unsure === 1 ? "it" : "them"} ${unsent === 1 ? "was" : "were"} not sent`
    : "";
  return {
    title: done
      ? `The sheet was made with ${done} of ${plural(total, "row")} confirmed`
      : "The sheet was made, and its rows were not confirmed",
    message: `Nobody could confirm whether ${which} ${unsure === 1 ? "was" : "were"} written${after}. The sheet shows the rows it holds: add any it is missing.`,
  };
}

/**
 * Make a new artifact and open it, for the task the page was opened for
 * ([useWorkItem]). The page that calls it draws `busy` on its action and
 * `refusal` where the reader is looking.
 */
export function useCreateArtifact(): CreateArtifact {
  const nav = useNavigator();
  const toast = useToast();
  const gesture = useKeyedGesture();
  const workItem = useWorkItem();
  const { folder } = useSaveIn();
  const { run } = gesture;

  /** The new artifact's id from a done answer, or "" for anything else. */
  const made = (answer: KeyedAnswer | null): string =>
    answer?.kind === "done" && typeof answer.body.artifact === "string" ? answer.body.artifact : "";

  const fromStarter = useCallback(
    async (kind: "doc" | "slides", title: string, plan: StarterPlan = {}) => {
      const name = title.trim();
      const id = made(
        await run(
          createFromStarter({
            kind,
            title: name,
            ...(workItem ? { workItem } : {}),
            ...(folder ? { folder } : {}),
            ...plan,
          }),
        ),
      );
      if (!id) return;
      toast.ok(plan.doc ? `Created “${name}”` : `Started “${name}”`);
      nav.to(artifactPath(id));
    },
    [run, workItem, folder, toast, nav],
  );

  const [progress, setProgress] = useState<{ done: number; total: number } | null>(null);

  const sheet = useCallback(
    async (title: string, writes: DraftWrites) => {
      const name = title.trim();
      const id = made(
        await run(
          createSheet({
            title: name,
            ...(workItem ? { workItem } : {}),
            ...(folder ? { folder } : {}),
          }),
        ),
      );
      if (!id) return;
      const schema = await keyedWrite({
        ...configureSchema(id, writes.collections),
        key: newActOpID(),
      });
      if (schema.kind !== "done") {
        toast.show({
          variant: "warning",
          title: "The sheet was made, and its columns were not set",
          message: schema.text,
        });
        nav.to(artifactPath(id), { tab: "data", data: "schema" });
        return;
      }
      const total = writes.rows.length;
      const client = `create-${rowID()}`;
      let done = 0;
      let stopped: { result: Unlanded; unsure: boolean; rows: number } | null = null;
      if (total > 0) setProgress({ done, total });
      for (const batch of insertBatches(writes.collection, writes.rows, rowID)) {
        const key = newActOpID();
        const send = async () =>
          resultOf(
            await keyedWrite({ ...writeData(id, batch, client, { via: "dashboard" }), key }),
          );
        let result = await send();
        // ONCE AN ANSWER WAS UNKNOWN, ONLY A LANDED ONE SETTLES THE BATCH: the
        // engine can refuse the key sent again before it looks the key up (it
        // checks access and takes the write budget first), so that refusal
        // says nothing of whether an earlier sending landed.
        let unsure = result.verdict === "unknown";
        for (let retry = 0; retry < BATCH_RETRIES; retry++) {
          const wait = batchWait(result);
          if (wait === null) break;
          await new Promise((settle) => setTimeout(settle, wait));
          result = await send();
          unsure ||= result.verdict === "unknown";
        }
        if (result.verdict !== "applied" && result.verdict !== "pending") {
          stopped = { result, unsure, rows: batch.length };
          break;
        }
        done += batch.length;
        setProgress({ done, total });
      }
      setProgress(null);
      if (stopped === null) toast.ok(`Started “${name}”`);
      else if (stopped.unsure) {
        const unsent = total - done - stopped.rows;
        toast.show({ variant: "warning", ...unconfirmedWords(done, stopped.rows, unsent, total) });
      } else {
        toast.show({
          variant: "warning",
          title:
            done === 0
              ? "The sheet was made, and its rows were not written"
              : `The sheet was made with ${done} of ${plural(total, "row")}`,
          message: stopped.result.reason,
        });
      }
      nav.to(artifactPath(id));
    },
    [run, workItem, folder, toast, nav],
  );

  return {
    busy: gesture.busy,
    refusal: gesture.answer && gesture.answer.kind !== "done" ? gesture.answer.text : null,
    fromStarter,
    sheet,
    progress,
  };
}

/**
 * Ask an agent for an artifact a person does not type here (a design, a
 * dashboard, an HTML page): the New task sheet, where the reader says what
 * they need and whom to ask.
 */
export function useAskAgent(): OpenNewTask {
  return useOpenNewTask();
}
