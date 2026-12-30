/**
 * Raising a token ceiling where the reader is looking at it.
 *
 * TWO SHAPES OF ONE WRITE (`lib/useCeilingWrite.ts`):
 *
 *  - [CeilingEditor] (`routes/spend/CeilingEditor.tsx`) — ONE window's
 *    ceiling, edited in place on the Budgets screen: the ceiling is the
 *    figure beside the bar, and the pencil beside it turns that figure into
 *    a field. It is the screen's own, apart from the dialog a decision row
 *    opens on Home (`routes/home/board/registry.test.ts`);
 *  - [RaiseBudgetDialog] — ONE SCOPE's three windows at once, opened from
 *    where a stopped seat is reported (Home, the Inbox) with the window it is
 *    stopped in focused, because the person answering "raise it" should not
 *    have to find the seat on another screen first.
 *
 * NEVER HIDDEN. Both are drawn for every reader and disabled with the reason
 * for one who cannot change that ceiling (`useOrgWriteAccess`), which is a
 * different gate from acting in it: a ceiling is a `/config` change, written
 * by an admin — or, for a seat inside a unit the reader leads, by that lead,
 * since a ceiling is no credential and the engine admits a lead's write of
 * their own seats (`lib/leadScope.ts`). The company's own ceilings are
 * Admin's alone.
 *
 * THERE IS NO RESET, and nothing here offers one. A window's `used` IS what
 * the window spent; the room comes back when it turns over on the company
 * clock, or now by raising the ceiling — which is what these write.
 */

import { usePresentedDialog } from "./dialogPresenter.tsx";
import { useEffect, useRef, useState } from "react";
import { Button, FormField, Input, Text } from "@crewlethq/ui";
import { Modal } from "./Modal.tsx";
import { CeilingWriteStatus } from "./CeilingWriteStatus.tsx";
import { SlidersVerticalGlyph } from "@crewlethq/icons/glyphs";
import { BUDGET_WINDOWS } from "~/contract/config.ts";
import { PERIOD_WORDS, readCeiling, waitedOn, windowOf } from "~/lib/budget.ts";
import {
  ceilingText,
  periodTitle,
  targetOf,
  whoseCeiling,
  type CeilingScope,
  type Period,
} from "~/lib/ceilings.ts";
import { companyDateLabel, fmtDateTime, fmtExact } from "~/lib/format.ts";
import { dayLabelIn } from "~/lib/companyDay.ts";
import { useOrgBudget } from "~/lib/store-hooks.ts";
import { useCeilingWrite } from "~/lib/useCeilingWrite.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useOrgWriteAccess } from "~/lib/useWriteAccess.ts";
import { useWaiting } from "~/lib/waiting.ts";
import type { BudgetWindow } from "~/protocol/types.ts";
import { remedyOffer, scopeRemedy, type SeatedScope } from "~/lib/remedy.ts";

/**
 * When a window's allowance comes back, as the company's calendar says it:
 * the date for a week or a month ("Oct 1"), the time for a day, which always
 * turns over at the company's midnight.
 */
export function resetsWords(w: BudgetWindow, zone: string): string {
  const at = Date.parse(w.resets_at);
  if (!Number.isFinite(at)) return "";
  if (w.period === "day") return `resets at midnight (${zone || "UTC"})`;
  return `resets ${companyDateLabel(dayLabelIn(at, zone))}`;
}

// ---------------------------------------------------------------------------
// One scope, in a dialog
// ---------------------------------------------------------------------------

/**
 * A scope's three ceilings in one dialog, the stopped window focused.
 *
 * Each field says what the window has spent and when it turns over, because
 * that is what a raise is decided against: a day refusing at 11pm needs no
 * raise, and one refusing at 9am does.
 */
export function RaiseBudgetDialog({
  scope,
  focus,
  onClose,
}: {
  scope: CeilingScope;
  /** The window to put the cursor in: the one the scope is stopped in. */
  focus?: Period;
  onClose: () => void;
}) {
  const waiting = useWaiting();
  const access = useOrgWriteAccess(targetOf(scope));
  const budgets = useQuery("budgets", undefined);
  const write = useCeilingWrite(scope);
  const zone = budgets.data?.timezone ?? "";
  const windows =
    scope.kind === "company"
      ? budgets.data?.org?.windows
      : scope.kind === "assistant"
        ? budgets.data?.assistant?.windows
        : scope.kind === "email_checks"
          ? budgets.data?.email_checks?.windows
          : budgets.data?.seats?.find((s) => s.handle === scope.handle)?.windows;

  // PREFILLED ONCE, from the first answer: a poll landing while somebody types
  // would otherwise put the old ceiling back under their cursor.
  const [typed, setTyped] = useState<Partial<Record<Period, string>> | null>(null);
  if (typed === null && windows) {
    setTyped(
      Object.fromEntries(
        BUDGET_WINDOWS.map(({ period }) => [
          period,
          ceilingText(windowOf(windows, period)?.limit, period),
        ]),
      ),
    );
  }
  const values = typed ?? {};
  // THE CURSOR GOES TO THE STOPPED WINDOW once there is something in it: the
  // fields are disabled until the budgets answer prefills them, and a field
  // cannot take focus while it is disabled, so `autoFocus` alone left the
  // cursor on the dialog's close control.
  const focused = useRef<HTMLInputElement>(null);
  const ready = typed !== null;
  useEffect(() => {
    if (ready) focused.current?.focus();
  }, [ready]);
  const errors = Object.fromEntries(
    BUDGET_WINDOWS.map(({ period }) => {
      const read = readCeiling(period, values[period] ?? "");
      return [period, read.ok ? undefined : read.error];
    }),
  ) as Partial<Record<Period, string>>;
  const invalid = Object.values(errors).some(Boolean);
  const changed = BUDGET_WINDOWS.some(({ period }) => {
    const read = readCeiling(period, values[period] ?? "");
    return read.ok && read.value !== (windowOf(windows, period)?.limit ?? null);
  });

  // A SAVE ENDS THE DIALOG; the write's own toast confirms it.
  const saved = write.state.kind === "saved";
  const closed = useRef(false);
  useEffect(() => {
    // ONCE: the parent's `onClose` is a new function on every render.
    if (!saved || closed.current) return;
    closed.current = true;
    onClose();
  }, [saved, onClose]);

  const blocked = !access.can
    ? access.reason
    : !windows
      ? "Waiting for the budgets to load."
      : invalid
        ? "Correct the ceiling first."
        : !changed
          ? "Change a ceiling first."
          : write.busy
            ? waiting.reason
            : undefined;

  const warned = write.state.kind === "warned";
  const save = () => {
    if (warned) write.confirm();
    else if (!blocked) write.submit(values);
  };
  const title = `Raise ${whoseCeiling(scope)} budget`;

  return (
    <Modal
      open
      size="sm"
      title={title}
      icon={<SlidersVerticalGlyph />}
      onClose={onClose}
      onSubmit={save}
      dismissable={!write.busy}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <Button
            variant="primary"
            onClick={save}
            loading={write.busy}
            disabledReason={warned ? undefined : blocked}
            title={warned ? undefined : blocked}
          >
            {warned ? "Save anyway" : "Save"}
          </Button>
        </>
      }
      outcome={
        <CeilingWriteStatus
          write={write}
          onReload={() => {
            budgets.refetch();
            setTyped(null);
            write.reset();
          }}
        />
      }
    >
      <div className="col gap-3">
        <p className="t-caption">Leave a field empty for no limit.</p>
        {BUDGET_WINDOWS.map(({ period }) => {
          const w = windowOf(windows, period);
          const fieldId = `raise-${period}`;
          return (
            <FormField
              key={period}
              htmlFor={fieldId}
              label={`${periodTitle(period)} ceiling`}
              optional
              error={errors[period]}
              helper={
                w
                  ? `${fmtExact(w.used)} tokens spent ${PERIOD_WORDS[period]} · ${resetsWords(w, zone)}${
                      // A STAMP ONLY ON A WINDOW STILL REFUSING. Under a
                      // ceiling raised since, the stamp stays until the next
                      // admitted charge clears it, and "last refused" would
                      // contradict the window's own state.
                      w.state === "refusing" && w.refused_at
                        ? ` · last refused ${fmtDateTime(w.refused_at)}`
                        : ""
                    }`
                  : undefined
              }
            >
              <Input
                id={fieldId}
                value={values[period] ?? ""}
                placeholder="No ceiling"
                autoComplete="off"
                spellCheck={false}
                ref={period === (focus ?? "month") ? focused : undefined}
                disabled={!typed || write.busy}
                error={Boolean(errors[period])}
                onChange={(event) => {
                  setTyped({ ...values, [period]: event.target.value });
                  if (!write.busy) write.reset();
                }}
              />
            </FormField>
          );
        })}
      </div>
    </Modal>
  );
}

/**
 * "Raise budget" for a seat the engine stopped, opening the dialog on the
 * scope that is actually refusing it.
 *
 * WHOSE CEILING STOPPED IT decides what the button raises. A seat is refused
 * by its own ceiling or by the company's, and raising the seat's while the
 * company's is the one refusing changes nothing the gate reads — so the seat's
 * own refusing window wins, then the company's, and a seat whose windows name
 * neither (a report that has not caught up) opens on its own.
 */
export function RaiseBudgetButton({
  handle,
  name,
  window: own,
  variant = "secondary",
}: {
  handle: string;
  name: string;
  /** The seat's own window the gate is refusing in, where it names one. */
  window: BudgetWindow | undefined;
  /** Filled where raising is the row's first way out (a decision row), outlined elsewhere. */
  variant?: "primary" | "secondary";
}) {
  const org = useOrgBudget();
  // DRAWN WHERE THE SCREEN PRESENTS IT, outside a table's layer host (`dialogPresenter.tsx`).
  const [dialog, show] = usePresentedDialog();
  const company = own ? undefined : waitedOn(org?.org.windows, "refusing");
  const scope: SeatedScope = company ? { kind: "company" } : { kind: "seat", handle, name };
  const access = useOrgWriteAccess(targetOf(scope));
  const focus = (own ?? company)?.period;
  // WHO MAY RAISE IT, by the rule every remedy is offered by: a reader the
  // gate refuses for who they are is told who can, never handed a button that
  // is locked for them. A reader held for a moment (offline, a hold) keeps
  // the button, disabled with the reason, since the moment passes.
  const offer = remedyOffer(scopeRemedy(scope), access);
  if (offer.kind === "pending") return null;
  if (offer.kind === "who") {
    return (
      <Text variant="caption" tone="secondary">
        {offer.sentence}
      </Text>
    );
  }
  return (
    <>
      <Button
        size="small"
        variant={variant}
        disabledReason={access.can ? undefined : access.reason}
        title={access.can ? undefined : access.reason}
        onClick={() =>
          show(<RaiseBudgetDialog scope={scope} focus={focus} onClose={() => show(null)} />)
        }
      >
        Raise budget
      </Button>
      {dialog}
    </>
  );
}
