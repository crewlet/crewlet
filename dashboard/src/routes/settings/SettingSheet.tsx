/**
 * THE SHEET A SETTING IS CHANGED IN: a side sheet over the page that draws it, with the form's
 * fields, Cancel and Save on its foot, and what a save came to above them.
 *
 * FILLED FROM THE DOCUMENT, NOT FROM THE PAGE, which draws what this node applied: the document
 * may hold a newer revision, and a form filled from the page would write the older one back over
 * it. A save is a conflict where somebody changed the setting since, never a write over theirs.
 *
 * THE ENGINE JUDGES EVERY VALUE, in the check that each save makes first
 * (`lib/useSettingWrite.ts`): a refusal stands under the field it names, and what belongs to no
 * field of the form on the foot. THE FOOT SPEAKS UP EITHER WAY, for what the form itself finds
 * wrong too, and the focus goes to the first field that is marked: both may be out of sight.
 *
 * ONE FRAME FOR EVERY SUCH FORM. A form gives its words, its fields, what fills them and what
 * they change. Reading the document, the press that answers a warning, the question before
 * changes are lost and the place of a refusal are the sheet's, so that no form lacks what
 * another has.
 */

import { useEffect, useRef, useState, type ReactNode } from "react";
import { Button, Callout, Skeleton } from "@crewlethq/ui";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import { FIX_MARKED, FormRefused, useMarkedFields } from "~/components/FormRefused.tsx";
import { SettingWriteStatus } from "~/components/SettingWriteStatus.tsx";
import { configRefusalWords } from "~/lib/configRefusal.ts";
import type { SettingPlan, SettingWrite } from "~/lib/useSettingWrite.ts";
import { readConfig } from "~/protocol/configWrite.ts";
import { isAbort } from "~/protocol/rest.ts";
import type { CompanyDocument, ConfigProblem } from "~/protocol/types.ts";

/** What the sheet says of the setting it changes, in the page's words. */
export interface SettingWords {
  /** The title over why there is no form to fill in: "The rule could not be opened". */
  readonly unopened: string;
  /** How a conflict with somebody else's change ends: "Reload to see the rules as they are now." */
  readonly reread: string;
  /** What saving what already holds comes to: "The rule already says that." */
  readonly unchanged: string;
  /** What leaving it now would lose: "Your changes to rule 3 aren’t saved." */
  readonly unsaved: string;
}

/** What is wrong, in a sentence under each field it is about, whose control says `aria-invalid`. */
export type FieldErrors<Field extends string> = Partial<Record<Field, string>>;

/** What a form's fields read, and how they change its draft. */
export interface SettingFields<Was, Draft, Field extends string> {
  /** What the sheet was filled from. */
  readonly was: Was;
  readonly draft: Draft;
  /** A save is out, so no field takes a change. */
  readonly busy: boolean;
  readonly errorOf: (field: Field) => string | undefined;
  readonly set: (patch: Partial<Draft>) => void;
}

export interface SettingSheetProps<Was, Draft, Field extends string> {
  title: string;
  subtitle: string;
  icon: ReactNode;
  words: SettingWords;
  /** The page's one write of the settings, which the sheet's Save drives. */
  write: SettingWrite;
  /**
   * What the document holds of the setting and the draft its fields begin with, or in a sentence
   * why there is nothing to change. Asked once, when the sheet opens: a sheet for another setting
   * is another sheet (`key`).
   */
  fill: (document: CompanyDocument) => { was: Was; draft: Draft } | string;
  /** The change that a draft makes, or what the form itself finds wrong with it. */
  plan: (draft: Draft, was: Was) => SettingPlan | FieldErrors<Field>;
  /** The engine's problems with a save under their fields, and whatever belongs to none of them. */
  place: (
    problems: readonly ConfigProblem[],
    was: Was,
  ) => { fields: FieldErrors<Field>; rest?: ReactNode };
  onClose: () => void;
  /** Re-read the page, offered where a fresh read is the remedy. */
  onReload: () => void;
  children: (fields: SettingFields<Was, Draft, Field>) => ReactNode;
}

type Filled<Was, Draft> =
  | { readonly kind: "reading" }
  | {
      readonly kind: "ready";
      readonly was: Was;
      /** The draft as the document filled it, which tells whether anything was typed. */
      readonly first: Draft;
      readonly draft: Draft;
    }
  | { readonly kind: "refused"; readonly message: string; readonly reload: boolean };

export function SettingSheet<Was, Draft extends object, Field extends string>({
  title,
  subtitle,
  icon,
  words,
  write,
  fill,
  plan,
  place,
  onClose,
  onReload,
  children,
}: SettingSheetProps<Was, Draft, Field>) {
  const [filled, setFilled] = useState<Filled<Was, Draft>>({ kind: "reading" });
  /** What the form itself found wrong at the last press. */
  const [errors, setErrors] = useState<FieldErrors<Field> | null>(null);
  /** What waits for the question whether what was typed may be lost. */
  const [losing, setLosing] = useState<(() => void) | null>(null);
  const opened = useRef({ fill, words });
  const { id, goToMarked } = useMarkedFields();

  useEffect(() => {
    const controller = new AbortController();
    const { fill, words } = opened.current;
    void (async () => {
      try {
        const read = await readConfig(controller.signal);
        if (read.kind !== "document") {
          setFilled({ kind: "refused", ...configRefusalWords(read, words.reread, "read") });
          return;
        }
        const from = fill(read.document);
        setFilled(
          typeof from === "string"
            ? { kind: "refused", message: from, reload: true }
            : { kind: "ready", was: from.was, first: from.draft, draft: from.draft },
        );
      } catch (err) {
        if (isAbort(err)) return;
        setFilled({
          kind: "refused",
          message: `The settings could not be read: ${err instanceof Error ? err.message : String(err)}.`,
          reload: true,
        });
      }
    })();
    return () => controller.abort();
  }, []);

  const ready = filled.kind === "ready" ? filled : null;
  const dirty = ready !== null && JSON.stringify(ready.draft) !== JSON.stringify(ready.first);
  const set = (patch: Partial<Draft>) => {
    setFilled((now) =>
      now.kind === "ready" ? { ...now, draft: { ...now.draft, ...patch } } : now,
    );
    setErrors(null);
    if (write.state.kind !== "idle" && !write.busy) write.reset();
  };

  function save() {
    if (write.busy || ready === null) return;
    // ENTER ON A WARNING IS THE SECOND PRESS the warning asked for.
    if (write.state.kind === "warned") {
      write.confirm();
      return;
    }
    const planned = plan(ready.draft, ready.was);
    if (typeof planned === "function") write.submit(planned);
    else setErrors(planned);
  }

  function leave() {
    write.reset();
    onClose();
  }

  // THE FIELDS STAY FILLED FROM WHAT WAS, so no save made here gets past a conflict: a reload
  // leaves for the page, which draws the setting as it is now.
  function reload() {
    onReload();
    leave();
  }

  function unlessTyped(act: () => void) {
    if (dirty) setLosing(() => act);
    else act();
  }
  // WHERE THE ANSWER TO THE SAVE WAS LOST, nobody can say that the changes aren't saved.
  const unconfirmed = write.state.kind === "refused" && write.state.unconfirmed;

  // THE ENGINE'S REFUSAL, each problem under the field it names.
  const placed =
    write.state.kind === "refused" && write.state.problems && ready
      ? place(write.state.problems, ready.was)
      : null;
  const marks = errors ?? placed?.fields;
  const marked = marks !== undefined && Object.values(marks).some(Boolean);
  useEffect(() => {
    if (marked) goToMarked();
  }, [errors, write.state]);
  return (
    <>
      <Modal
        id={id}
        open
        variant="sheet"
        size="md"
        title={title}
        subtitle={subtitle}
        icon={icon}
        onClose={() => unlessTyped(leave)}
        onSubmit={save}
        dismissable={!write.busy}
        stackBody
        footer={
          <>
            <Button
              type="button"
              variant="ghost"
              onClick={() => unlessTyped(leave)}
              disabled={write.busy}
            >
              Cancel
            </Button>
            <Button type="submit" variant="primary" loading={write.busy} disabled={ready === null}>
              {write.state.kind === "warned" ? "Save anyway" : "Save"}
            </Button>
          </>
        }
        outcome={
          errors ? (
            <FormRefused />
          ) : (
            <SettingWriteStatus
              write={write}
              unchanged={words.unchanged}
              onReload={() => unlessTyped(reload)}
              refused={placed ? (placed.rest ?? FIX_MARKED) : undefined}
            />
          )
        }
      >
        {filled.kind === "reading" && <Skeleton variant="text" rows={6} label="Loading" />}
        {filled.kind === "refused" && (
          <Callout
            variant="danger"
            title={words.unopened}
            action={
              filled.reload && (
                <Button size="small" variant="secondary" onClick={reload}>
                  Reload
                </Button>
              )
            }
          >
            {filled.message}
          </Callout>
        )}
        {ready &&
          children({
            was: ready.was,
            draft: ready.draft,
            busy: write.busy,
            errorOf: (field) => marks?.[field],
            set,
          })}
      </Modal>
      <ConfirmModal
        open={losing !== null}
        destructive
        title={unconfirmed ? "Close this form?" : "Discard your changes?"}
        message={
          unconfirmed
            ? "The engine didn’t say whether your changes were saved. If they weren’t, closing loses them."
            : words.unsaved
        }
        cancelLabel="Keep editing"
        confirmLabel={unconfirmed ? "Close it" : "Discard changes"}
        onClose={() => setLosing(null)}
        onConfirm={() => {
          setLosing(null);
          losing?.();
        }}
      />
    </>
  );
}
