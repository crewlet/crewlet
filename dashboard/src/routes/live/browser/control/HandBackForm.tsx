/**
 * What a person says as they hand a seat's browser back: whether they did what
 * they took it for, and what the agent should know. The controls' own row
 * sends it (`ControlLayer.tsx`), and Enter in the note does.
 *
 * NO ANSWER IS CHOSEN FOR THEM: the agent acts on it, and one already chosen
 * would be sent by a person who never read the question. A chosen row sends
 * nothing by itself, so a note can follow.
 *
 * THE NOTE IS COUNTED AS IT IS SENT ([noteOf]), never as it is typed, against
 * the contract's bound, which is never a `maxLength`: what is typed past it
 * stays, and the hand-back waits for it to be shortened.
 *
 * LEAVING THE SCREEN LETS GO, and the note with it, which the form says, since
 * a person may step away to look something up as they write it.
 *
 * WORDS BEING DICTATED ARE NOT YET IN THE NOTE: the kit keeps them aside until
 * Accept, and hides the composer's own send meanwhile. So the form says when a
 * dictation starts and ends ([HandBackForm]'s `onDictating`), and the row's
 * Hand back waits for it ([handBackHeld]) rather than send a note without them.
 */

import { useId, useMemo, type Ref } from "react";
import { ChoiceList, Composer, FormField } from "@crewlethq/ui";

import { BROWSER_HAND_BACK_RESULTS, BROWSER_NOTE_MAX_CHARS } from "~/contract/browser.ts";
import { useDictation } from "~/lib/dictation/source.ts";
import { Said } from "./Said.tsx";
import { noteOf, type HandBackResult } from "./store.ts";
import {
  HANDING_WORDS,
  HAND_BACK_HELD,
  LEAVING_NOTE_WORDS,
  NOTE_HELPER,
  NOTE_LABEL,
  RESULT_QUESTION,
  RESULT_WORDS,
  handBackTitle,
} from "./words.ts";

/** A hand-back as the person has it so far: no answer yet, and the note as typed. */
export interface HandBackDraft {
  result: HandBackResult | null;
  note: string;
}

const CHOICES = BROWSER_HAND_BACK_RESULTS.map((value) => ({ value, label: RESULT_WORDS[value] }));

/** Why draft cannot be sent as it stands, or undefined where it can. */
export function handBackHeld(
  { result, note }: HandBackDraft,
  dictating: boolean,
): string | undefined {
  if (dictating) return HAND_BACK_HELD.dictating;
  if (result === null) return HAND_BACK_HELD.unanswered;
  return noteOf(note).left < 0 ? HAND_BACK_HELD.long : undefined;
}

export function HandBackForm({
  ref,
  agent,
  draft,
  onChange,
  onSend,
  out,
  dictating,
  onDictating,
}: {
  ref: Ref<HTMLDivElement>;
  agent: string;
  draft: HandBackDraft;
  onChange: (draft: HandBackDraft) => void;
  onSend: () => void;
  /** The hand-back is asked and not yet answered: what it says is kept, and no longer changed. */
  out: boolean;
  /** Whether words are being dictated into the note, as `onDictating` last said. */
  dictating: boolean;
  onDictating: (active: boolean) => void;
}) {
  const title = useId();
  const source = useDictation();
  const dictation = useMemo(
    () => ({
      ...source,
      ...(out ? { unavailableReason: HANDING_WORDS } : {}),
      onActiveChange: onDictating,
    }),
    [source, out, onDictating],
  );
  return (
    <div ref={ref} role="group" aria-labelledby={title} className="browser-control-ask">
      <p id={title} className="browser-control-title">
        <Said sentence={handBackTitle(agent)} />
      </p>
      <FormField as="fieldset" label={RESULT_QUESTION}>
        <ChoiceList
          label={RESULT_QUESTION}
          options={CHOICES}
          value={draft.result}
          disabled={out}
          onChange={(value) =>
            onChange({
              ...draft,
              result: BROWSER_HAND_BACK_RESULTS.find((result) => result === value) ?? null,
            })
          }
        />
      </FormField>
      <FormField
        label={NOTE_LABEL}
        optional
        helper={NOTE_HELPER}
        limit={{
          length: BROWSER_NOTE_MAX_CHARS - noteOf(draft.note).left,
          max: BROWSER_NOTE_MAX_CHARS,
        }}
      >
        {(field) => (
          <Composer
            id={field.id}
            aria-describedby={field.describedBy}
            aria-invalid={field.invalid}
            label={NOTE_LABEL}
            rows={3}
            value={draft.note}
            readOnly={out}
            onChange={(note) => onChange({ ...draft, note })}
            onSubmit={onSend}
            canSubmit={!out && handBackHeld(draft, dictating) === undefined}
            sendLabels={{ send: "to hand back" }}
            dictation={dictation}
          />
        )}
      </FormField>
      <p className="browser-control-says">{LEAVING_NOTE_WORDS}</p>
    </div>
  );
}
