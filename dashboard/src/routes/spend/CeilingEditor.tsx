/**
 * One window's token ceiling, edited in place on the Budgets screen: the
 * ceiling is the figure beside the bar, and the pencil beside it turns that
 * figure into a field. The same write's other shape, a scope's three windows
 * in one dialog, is `components/budgetWrite.tsx`' [RaiseBudgetDialog], whose
 * module doc holds what both share: who may change a ceiling, and why there
 * is no reset.
 *
 * APART FROM IT because a decision row opens that dialog on Home, and a
 * module Home fetches comes with every part the app reaches of it
 * (`routes/home/board/registry.test.ts`).
 */

import {
  createContext,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
  type FormEvent,
} from "react";
import { IconButton, Input, Popover, PresetChips, returnFocus, SettingForm } from "@crewlethq/ui";
import { PencilGlyph } from "@crewlethq/icons/glyphs";
import { PERIOD_ADJECTIVE, PERIOD_WORDS, readCeiling } from "~/lib/budget.ts";
import {
  ceilingText,
  periodTitle,
  scopeName,
  targetOf,
  whoseCeiling,
  type CeilingScope,
  type Period,
} from "~/lib/ceilings.ts";
import { fmtCount, fmtExact } from "~/lib/format.ts";
import { useCeilingWrite, type TypedCeilings } from "~/lib/useCeilingWrite.ts";
import { useOrgWriteAccess } from "~/lib/useWriteAccess.ts";
import type { BudgetWindow } from "~/protocol/types.ts";
import { REFUSED_HERE } from "~/components/SettingWriteStatus.tsx";
import { refuse, useAssistantDraft, useDraftState, writeTo } from "~/app/assistant/draft.ts";
import { CeilingWriteStatus } from "~/components/CeilingWriteStatus.tsx";

/**
 * A ceiling the assistant prepared, for the editor of its scope and window to
 * OPEN WITH: the field filled in, nothing saved. Each request carries a fresh
 * `nonce`, so the editor opens once per request however often it renders.
 */
export interface CeilingPrefill {
  /** `company`, or a seat's handle. */
  readonly scope: string;
  readonly period: Period;
  /** The ceiling as the field takes it: a number of tokens, `40M`, or empty for none. */
  readonly text: string;
  readonly nonce: number;
}

/** The screen's last prepared ceiling, read by every [CeilingEditor] under it. */
export const CeilingPrefillContext = createContext<CeilingPrefill | null>(null);

/** How a ceiling is typed, said under the field that takes one. */
const CEILING_TYPING = "Type 40M or 2.5M; empty means no limit.";

/**
 * One window's ceiling as a figure, and — for an admin — as a field.
 *
 * WHAT IT SHOWS AFTER A SAVE is the ceiling SAVED until this node has applied
 * it and the answer the screen draws carries it; the save's toast says it is
 * applying. Going back to the served figure at once drew the ceiling being
 * replaced for a beat after the save, which reads as a save that did not take.
 *
 * UNLESS THIS NODE REFUSED IT. Then the figure is the served one again — the
 * ceiling the gate goes on enforcing — marked as refused here, rather than
 * the saved ceiling marked as applying for as long as the page stayed open.
 * A save a later activation passed before this node applied it settles the
 * same way an apply does, on the answer re-read after it.
 */
export function CeilingEditor({
  scope,
  period,
  window: w,
  spent,
  zone,
  onApplied,
}: {
  scope: CeilingScope;
  period: Period;
  /** The window as the budgets answer states it; `limit` absent is no ceiling. */
  window: BudgetWindow | undefined;
  /**
   * What the window has spent, where the figure is drawn on the ceiling's
   * own line (a seat's cell): the two are then one phrase in one unit, "2M of
   * 40M tokens" or "0 tokens · No ceiling", rather than a bare "0" beside "No
   * ceiling". Left out where the spend is drawn on a line of its own (a tile).
   */
  spent?: number | undefined;
  /** The company clock, for when the window resets. */
  zone: string;
  /**
   * Re-read what the screen draws: once this node applies the saved ceiling,
   * or a later activation passes it (`useCeilingWrite`), and on the Reload a
   * conflict, or a request that may have landed, offers.
   */
  onApplied: () => void;
}) {
  const access = useOrgWriteAccess(targetOf(scope));
  const write = useCeilingWrite(scope, { onApplied });
  const [editing, setEditing] = useState(false);
  const [text, setText] = useDraftState("");
  const [error, setError] = useState<string | undefined>();
  // The value the last save wrote, so the figure says it while it applies.
  const [expected, setExpected] = useState<number | null | undefined>(undefined);
  const pencil = useRef<HTMLButtonElement>(null);
  const id = useId();

  // A CEILING THE ASSISTANT PREPARED FOR THIS EDITOR opens it with the value
  // in the field, as the pencil opens it with the current one: the warning,
  // the save and its step-up stay the person's.
  const prefill = useContext(CeilingPrefillContext);
  const scopeId = scope.kind === "seat" ? scope.handle : scope.kind;
  const prefilled = useRef(0);
  const { reset: resetWrite } = write;
  useEffect(() => {
    if (!prefill || prefill.nonce === prefilled.current) return;
    if (prefill.scope !== scopeId || prefill.period !== period) return;
    prefilled.current = prefill.nonce;
    resetWrite();
    setText(prefill.text);
    setError(undefined);
    setEditing(true);
  }, [prefill, scopeId, period, resetWrite]);

  const whose = whoseCeiling(scope);
  const adjective = PERIOD_ADJECTIVE[period];
  const limit = w?.limit;

  const saved = write.state.kind === "saved" ? write.state : null;
  // SETTLED once the answer re-read after the apply has arrived: the applying
  // mark goes, and the figure is the answer's own again. The served ceiling
  // matching the one saved settles it too; and an answer that arrived after
  // the apply and says otherwise (a colleague's newer ceiling) is the truth,
  // so it settles on that rather than drawing the saved value for ever. A
  // save a later activation passed was never this node's to apply: the
  // served figure is the truth at once, and the re-read brings it up to date.
  const seenAtApply = useRef<BudgetWindow | undefined | null>(null);
  const { reset } = write;
  const standing = saved?.standing;
  useEffect(() => {
    if (standing === "passed") {
      seenAtApply.current = null;
      reset();
      setExpected(undefined);
      return;
    }
    if (standing !== "applied") {
      seenAtApply.current = null;
      return;
    }
    if (seenAtApply.current === null) seenAtApply.current = w;
    if ((limit ?? null) === expected || w !== seenAtApply.current) {
      seenAtApply.current = null;
      reset();
      setExpected(undefined);
    }
  }, [standing, w, limit, expected, reset]);

  // A SAVE CLOSES THE FIELD: the figure beside the bar says the new ceiling
  // and that it is applying, which is the answer the person was waiting for.
  useEffect(() => {
    if (!editing || !saved) return;
    setEditing(false);
    returnFocus(pencil.current);
  }, [editing, saved]);

  function open() {
    write.reset();
    setText(ceilingText(limit, period));
    setError(undefined);
    setEditing(true);
  }

  function close() {
    write.reset();
    setEditing(false);
    // FOCUS GOES BACK TO WHAT OPENED IT, or a keyboard reader lands at the
    // top of the page after every edit. Handed back rather than focused, so a
    // pencil a pointer opened is not ringed for leaving the field.
    queueMicrotask(() => returnFocus(pencil.current));
  }

  function type(next: string) {
    setText(next);
    setError(undefined);
    if (write.state.kind !== "idle" && !write.busy) write.reset();
  }

  function submit(event?: FormEvent) {
    event?.preventDefault();
    if (write.busy) return;
    // ENTER ON A WARNING IS THE SECOND PRESS the warning asked for, exactly
    // as the button under it is.
    if (write.state.kind === "warned") {
      write.confirm();
      return;
    }
    const read = readCeiling(period, text);
    if (!read.ok) {
      setError(read.error);
      return;
    }
    setError(undefined);
    setExpected(read.value);
    write.submit({ [period]: text } as TypedCeilings);
  }

  // THE SAVED CEILING while this node applies it, and the one it enforces
  // once it has refused it, or a later activation has passed it.
  const drawsSaved = saved && (saved.standing === "applying" || saved.standing === "applied");
  const shown = drawsSaved && expected !== undefined ? expected : (limit ?? null);
  const who = scopeName(scope);

  // WHAT IS OPEN, for the assistant, while the field is: the ceiling as
  // typed, set as typing sets it and refused in the field's own words; the
  // save, its warning and its step-up stay the person's.
  useAssistantDraft<string>(
    editing
      ? {
          kind: "client",
          id: scopeId,
          step: period,
          scope: `${who}, ${adjective} token ceiling (not saved)`,
          help:
            "One window's token ceiling is open for editing. You can propose a value; " +
            "saving it is the person's, and the engine may ask them to confirm it.",
          value: text,
          fields: [
            {
              path: "ceiling",
              label: `${who} · ${periodTitle(period)} token ceiling`,
              hint: CEILING_TYPING,
              read: (t) => t,
              write: (_, next) => {
                if (typeof next !== "string") return refuse("A ceiling is one value.");
                const read = readCeiling(period, next);
                return read.ok ? next : refuse(read.error);
              },
            },
          ],
          // AS TYPING SETS IT: the last refusal and the finished write cleared.
          write: writeTo(setText, {
            also: () => {
              setError(undefined);
              if (write.state.kind !== "idle" && !write.busy) write.reset();
            },
          }),
          blocked: () => (write.busy ? "The ceiling is being saved." : null),
        }
      : null,
  );
  const fieldId = `${id}-ceiling`;
  return (
    <span className="ceiling">
      {spent === undefined ? (
        <span className={shown === null ? "ceiling-value muted" : "ceiling-value"}>
          {shown === null ? "No ceiling" : `of ${fmtCount(shown)}`}
        </span>
      ) : (
        <span className="ceiling-value" title={`${fmtExact(spent)} tokens`}>
          <span className="ceiling-spent">{fmtCount(spent)}</span>
          {shown === null ? (
            <>
              {" tokens · "}
              <span className="muted">No ceiling</span>
            </>
          ) : (
            ` of ${fmtCount(shown)} tokens`
          )}
        </span>
      )}
      {saved?.standing === "refused" && (
        <span className="ceiling-refused t-caption" role="status">
          {REFUSED_HERE}
        </span>
      )}
      {/* A PANEL ANCHORED TO THE PENCIL, not a field in the cell: a check's
          warning is a paragraph of the engine's own words, and a table column
          is a quarter of a page wide — the panel is where it can be read. */}
      <Popover
        label={`${who} · ${adjective} token ceiling`}
        align="start"
        height="layer"
        open={editing}
        onOpenChange={(next) => (next ? open() : close())}
        trigger={(isOpen, toggle) => (
          <IconButton
            ref={pencil}
            size="sm"
            variant="ghost"
            icon={<PencilGlyph />}
            label={`Change ${whose} ${adjective} token ceiling`}
            aria-expanded={isOpen}
            disabledReason={access.can ? undefined : access.reason}
            title={access.can ? undefined : access.reason}
            onClick={toggle}
          />
        )}
      >
        <SettingForm
          subject={who}
          label={`${periodTitle(period)} token ceiling`}
          htmlFor={fieldId}
          hint={w ? `${fmtCount(w.used)} spent ${PERIOD_WORDS[period]}` : undefined}
          error={error}
          status={
            <CeilingWriteStatus
              write={write}
              onReload={() => {
                onApplied();
                write.reset();
                setText(ceilingText(limit, period));
              }}
            />
          }
          saving={write.busy}
          saveLabel={write.state.kind === "warned" ? "Save anyway" : undefined}
          onSave={submit}
          onCancel={close}
        >
          {(field) => (
            <div className="col gap-2">
              <Input
                id={fieldId}
                aria-describedby={field.describedBy}
                value={text}
                autoFocus
                placeholder="No ceiling"
                trailing="tokens"
                autoComplete="off"
                spellCheck={false}
                error={Boolean(error)}
                disabled={write.busy}
                onChange={(event) => type(event.target.value)}
              />
              {/* THE ONE COMMON VALUE: no ceiling, which an emptied field also is. */}
              <PresetChips
                label="Common values"
                options={[{ value: "", label: "No ceiling" }]}
                value={text.trim()}
                disabled={write.busy}
                onPick={type}
              />
            </div>
          )}
        </SettingForm>
      </Popover>
    </span>
  );
}
