/**
 * Deleting what a seat's harness keeps: one file, one entry of it, or one skill
 * with every file in it, a skill being one entry kept and deleted by its
 * directory alone (`delete_seat_memory`, docs/concepts/code-sandbox.md,
 * "Deleting a seat's harness memory").
 *
 * ASKED FIRST, NEVER OPTIMISTIC: the dialog says what goes with the delete
 * (every index line pointing at a file, a file whose last entry it was, and a
 * skill's curation record) and that a job running now keeps what its harness
 * already loaded until its next launch; the done toast names a record file the
 * engine could not take the skill's record out of (`records_kept`). Nothing on screen moves until the engine has the delete; its
 * refusal stays in the dialog, in the engine's words.
 */

import { useState } from "react";
import { Button } from "@crewlethq/ui";
import { TrashGlyph } from "@crewlethq/icons/glyphs";
import { Modal } from "~/components/Modal.tsx";
import { RefusalNote, WriteButton, pressable } from "~/components/WriteButton.tsx";
import { useAct } from "~/lib/useAct.ts";

/** What one delete names: a file, one entry of it where `entry` is set, or a
 *  skill where `skill` is set and `path` is its directory. */
export interface MemoryTarget {
  handle: string;
  harness: string;
  path: string;
  entry?: string;
  skill?: boolean;
}

/** The delete's object, as a sentence names it. */
export function memoryTargetLabel(t: MemoryTarget): string {
  if (t.skill) return `the skill ${t.path}`;
  return t.entry ? `the entry “${t.entry}” of ${t.path}` : t.path;
}

/** What the dialog says goes, before the press. */
export function deleteMemoryWords(t: MemoryTarget): string {
  const loaded =
    "A job running now keeps what its harness already loaded until its next launch. " +
    "Nothing brings it back.";
  if (t.skill) {
    return (
      `${t.handle}'s next launch starts without this skill: its directory and every file in it ` +
      `are deleted, with every line of its other ${t.harness} files that points to one, and its ` +
      `curation record where the harness keeps one by the skill's name (Hermes Agent's), unless ` +
      `another skill it keeps carries that name. ${loaded}`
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

/** What a delete's answer adds to its toast: each record file that still holds a
 *  deleted skill's record, which the engine could not take out of it (`records_kept`). */
export function recordsKeptWords(receipt: unknown): string | undefined {
  const kept = (receipt as { records_kept?: unknown } | null)?.records_kept;
  if (!Array.isArray(kept) || kept.length === 0) return undefined;
  const files = kept.filter((k): k is string => typeof k === "string").join(", ");
  return `Its curation record is still in ${files}: the engine could not read it to take it out.`;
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
    const result = await write.run(target.entry ? { ...args, entry: target.entry } : args, {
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
