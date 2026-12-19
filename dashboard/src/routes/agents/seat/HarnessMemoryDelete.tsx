/**
 * Deleting what a seat's harness keeps: one file, one entry of it, one skill
 * with every file in it, a skill being one entry kept and deleted by its
 * directory alone, or where its harness said it kept a memory directory (`delete_seat_memory`, docs/concepts/code-sandbox.md,
 * "Deleting a seat's harness memory").
 *
 * ASKED FIRST, NEVER OPTIMISTIC: the dialog says what goes with the delete
 * (every index line pointing at a file, a file whose last entry it was, and
 * the record of a skill its harness loads, `skill_records`) and that a job
 * running now keeps what its harness already loaded until its next launch;
 * the done toast names a record file the engine left as it was, and why
 * (`records_kept`). Nothing on screen moves until the engine has the delete;
 * its refusal stays in the dialog, in the engine's words.
 */

import { useState } from "react";
import { Button } from "@crewlethq/ui";
import { TrashGlyph } from "@crewlethq/icons/glyphs";
import { Modal } from "~/components/Modal.tsx";
import { RefusalNote, WriteButton, pressable } from "~/components/WriteButton.tsx";
import { useAct } from "~/lib/useAct.ts";

/** What one delete names: a file, one entry of it where `entry` is set, a
 *  skill where `skill` is set and `path` is its directory, with the files its
 *  delete takes its record out of (`records`, the listing's `skill_records`),
 *  or where `place` is set the place the harness said it kept the memory
 *  directory `path` at. */
export interface MemoryTarget {
  handle: string;
  harness: string;
  path: string;
  entry?: string;
  skill?: boolean;
  records?: readonly string[];
  place?: string;
}

/** The delete's object, as a sentence names it. */
export function memoryTargetLabel(t: MemoryTarget): string {
  if (t.place !== undefined) return `the place ${t.place} of ${t.path}`;
  if (t.skill) return `the skill ${t.path}`;
  return t.entry ? `the entry “${t.entry}” of ${t.path}` : t.path;
}

/** What the dialog says goes, before the press. */
export function deleteMemoryWords(t: MemoryTarget): string {
  const loaded =
    "A job running now keeps what its harness already loaded until its next launch. " +
    "Nothing brings it back.";
  if (t.place !== undefined) {
    return (
      `${t.handle}'s next launch restores ${t.path} only where its launch places it, no longer ` +
      `at ${t.place}, until a run says again that its harness keeps it elsewhere. Nothing at ` +
      `${t.place} in a box is deleted, and none of the files kept for ${t.path} go.`
    );
  }
  if (t.skill) {
    const record = t.records?.length
      ? `, and its record in ${t.records.join(", ")}, unless another skill it keeps carries its name`
      : "";
    return (
      `${t.handle}'s next launch starts without this skill: its directory and every file in it ` +
      `are deleted, with every line of its other ${t.harness} files that points to one${record}. ` +
      loaded
    );
  }
  if (t.entry) {
    return (
      `${t.handle}'s next launch starts without this entry. If it is the file's last, the ` +
      `file goes too, with every line of its other ${t.harness} files that points to it. ${loaded}`
    );
  }
  return (
    `${t.handle}'s next launch starts without it, and every line of its other ${t.harness} ` +
    `files that points to it, as an index does, goes with it. ${loaded}`
  );
}

/** What a delete's answer adds to its toast: each record file that still holds
 *  the deleted skill's record (`records_kept`), and the engine's why. */
export function recordsKeptWords(receipt: unknown): string | undefined {
  const answer = receipt as { records_kept?: unknown; records_kept_why?: unknown } | null;
  const kept = answer?.records_kept;
  if (!Array.isArray(kept) || kept.length === 0) return undefined;
  const files = kept.filter((k): k is string => typeof k === "string").join(", ");
  const why = typeof answer?.records_kept_why === "string" ? ` ${answer.records_kept_why}` : "";
  return `Its record is still in ${files}.${why}`;
}

/** A file's, an entry's or a skill's delete control, drawn for every reader. */
export function DeleteMemoryButton({ target }: { target: MemoryTarget }) {
  const write = useAct("delete_seat_memory");
  const [open, setOpen] = useState(false);
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="ghost"
        leadingIcon={<TrashGlyph />}
        showRefusal={false}
        onPress={() => setOpen(true)}
        aria-label={`Delete ${memoryTargetLabel(target)}`}
      >
        {null}
      </WriteButton>
      {open && (
        <DeleteMemoryDialog
          target={target}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

function DeleteMemoryDialog({
  target,
  write,
  onClose,
}: {
  target: MemoryTarget;
  write: ReturnType<typeof useAct<"delete_seat_memory">>;
  onClose: () => void;
}) {
  const label = memoryTargetLabel(target);
  const submit = async () => {
    if (!pressable(write, undefined)) return;
    const args = { handle: target.handle, harness: target.harness, path: target.path };
    const asked =
      target.place !== undefined
        ? { ...args, place: true }
        : target.entry
          ? { ...args, entry: target.entry }
          : args;
    const result = await write.run(asked, {
      done: `Deleted ${label} from ${target.handle}'s memory`,
      landed: recordsKeptWords,
    });
    if (result && (result.kind === "applied" || result.kind === "pending")) onClose();
  };
  return (
    <Modal
      open
      size="sm"
      title={`Delete ${label}?`}
      icon={<TrashGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant="danger"
            showRefusal={false}
            onPress={() => void submit()}
          >
            Delete
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        <p>{deleteMemoryWords(target)}</p>
        <RefusalNote write={write} />
      </div>
    </Modal>
  );
}
