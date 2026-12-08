/**
 * "Not yet" on an ask (ADR-0122): the person puts the question off until a
 * day, and its asker is handed it again then to ask with up-to-date steps.
 *
 * A DAY ON THE COMPANY'S CALENDAR, sent as `YYYY-MM-DD`, which the engine reads
 * as that day's start on the company's clock: a preset, a picked date or a
 * typed phrase all become the one day the dialog shows before it is sent.
 */

import { useState } from "react";

import {
  Button,
  CalendarGrid,
  FormField,
  IconButton,
  Input,
  Menu,
  Stack,
  Text,
  compareDays,
  shiftMonth,
  type CalendarDate,
  type MenuEntry,
} from "@crewlethq/ui";
import { CalendarGlyph, ChevronLeftGlyph, ChevronRightGlyph } from "@crewlethq/icons/glyphs";
import { Modal } from "./Modal.tsx";
import { RefusalNote, WriteButton } from "./WriteButton.tsx";
import { dayLabelIn } from "~/lib/companyDay.ts";
import { civilAt, civilKey, fmtCivilDay } from "~/lib/format.ts";
import { dateTimeFormat, type DateShape } from "~/lib/formatters.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import type { Act } from "~/lib/useAct.ts";

/** The furthest a question is put off, in days (`worklet.MaxDeferral`). */
export const LATER_MAX_DAYS = 90;

/** The reason a "not yet" carries where the person gives none (`worklet.DefaultDeferralReason`). */
export const LATER_DEFAULT_REASON = "Not ready yet";

/** The longest reason, in bytes (`worklet.MaxDeferralReason`). */
const LATER_REASON_MAX = 200;

/** What a "not yet" sends: the day to check back on, and why. */
export interface Later {
  until: string;
  reason: string;
}

const WEEKDAYS = ["sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"];

/** `key` moved `days` on the calendar. */
function addDays(key: string, days: number): string {
  return civilKey((civilAt(key) ?? 0) + days * 86_400_000);
}

/** The day of the week of a civil key, Sunday 0. */
function weekday(key: string): number {
  return new Date(civilAt(key) ?? 0).getUTCDay();
}

/**
 * The day a typed phrase names, from `today`, or "" for none it reads: a date
 * (2031-04-17), tomorrow, a weekday (the next one), next week (its Monday, where
 * the engine's weeks start), or a count of days or weeks ("in 3 days", "+3d",
 * "2 weeks").
 */
export function laterDay(phrase: string, today: string): string {
  const text = phrase.trim().toLowerCase().replace(/\s+/g, " ");
  if (/^\d{4}-\d{2}-\d{2}$/.test(text)) {
    const at = civilAt(text);
    return at !== null && civilKey(at) === text ? text : "";
  }
  if (text === "tomorrow") return addDays(today, 1);
  if (text === "next week") return addDays(today, 7 - ((weekday(today) + 6) % 7));
  const named = WEEKDAYS.findIndex((d) => d === text || d.slice(0, 3) === text);
  if (named >= 0) return addDays(today, ((named - weekday(today) + 6) % 7) + 1);
  const count = /^(?:in )?\+?(\d{1,3}) ?(d|days?|w|weeks?)$/.exec(text);
  if (count) return addDays(today, Number(count[1]) * (count[2]!.startsWith("w") ? 7 : 1));
  return "";
}

/** Why `day` cannot be sent from `today`, or undefined where it can. */
export function laterBlocked(day: string, today: string): string | undefined {
  if (!day) return "Type a date, a weekday, tomorrow, or a number of days.";
  if (day <= today) return "Pick a day after today.";
  if (day > addDays(today, LATER_MAX_DAYS)) return `Pick a day within ${LATER_MAX_DAYS} days.`;
  return undefined;
}

type Picking = { how: "day"; day: string } | { how: "calendar" } | { how: "phrase" };

/**
 * The "Not yet" menu and its dialog. `onSend` sends the answer through the
 * ask's own write, so nothing else on the ask is pressable while it is in flight.
 */
export function NotYet({
  asker,
  write,
  onSend,
}: {
  /** Who asked, by name. */
  asker: string;
  write: Act<"comment_on_work_item">;
  /** Sends the "not yet"; true once the engine has it. */
  onSend: (later: Later) => Promise<boolean>;
}) {
  const zone = useOrg()?.timezone;
  const today = dayLabelIn(Date.now(), zone);
  const [picking, setPicking] = useState<Picking | null>(null);
  const items: MenuEntry[] = [
    {
      key: "tomorrow",
      label: "Tomorrow",
      onSelect: () => setPicking({ how: "day", day: addDays(today, 1) }),
    },
    {
      key: "two",
      label: "In 2 days",
      onSelect: () => setPicking({ how: "day", day: addDays(today, 2) }),
    },
    {
      key: "week",
      label: "Next week",
      onSelect: () => setPicking({ how: "day", day: laterDay("next week", today) }),
    },
    { kind: "separator", key: "s" },
    { key: "date", label: "Pick a date…", onSelect: () => setPicking({ how: "calendar" }) },
    { key: "phrase", label: "Type when…", onSelect: () => setPicking({ how: "phrase" }) },
  ];
  return (
    <>
      <Menu
        label={`Not yet: ask ${asker} to check back later`}
        align="start"
        activeDescendant
        entrance="instant"
        header={<span className="ask-later-head">Check back…</span>}
        renderTrigger={(props) => (
          <Button
            {...props}
            size="small"
            variant="ghost"
            disabled={!write.access.can || write.busy}
          >
            Not yet
          </Button>
        )}
        items={items}
      />
      {picking && (
        <LaterDialog
          asker={asker}
          today={today}
          picking={picking}
          write={write}
          onClose={() => {
            write.dismiss();
            setPicking(null);
          }}
          onSend={async (later) => {
            if (await onSend(later)) setPicking(null);
          }}
        />
      )}
    </>
  );
}

const MONTH_TITLE: DateShape = Object.freeze({ month: "long", year: "numeric" });

/** A civil key as the calendar's date. */
function asDate(key: string): CalendarDate {
  const d = new Date(civilAt(key) ?? 0);
  return { year: d.getUTCFullYear(), month: d.getUTCMonth(), day: d.getUTCDate() };
}

function LaterDialog({
  asker,
  today,
  picking,
  write,
  onClose,
  onSend,
}: {
  asker: string;
  today: string;
  picking: Picking;
  write: Act<"comment_on_work_item">;
  onClose: () => void;
  onSend: (later: Later) => Promise<void>;
}) {
  const [phrase, setPhrase] = useState("");
  const [picked, setPicked] = useState(picking.how === "day" ? picking.day : "");
  const [reason, setReason] = useState("");
  const first = asDate(addDays(today, 1));
  const last = asDate(addDays(today, LATER_MAX_DAYS));
  const [focused, setFocused] = useState<CalendarDate>(picked ? asDate(picked) : first);
  const [view, setView] = useState({ year: focused.year, month: focused.month });
  const day = picking.how === "phrase" ? laterDay(phrase, today) : picked;
  const blocked =
    picking.how === "phrase" && !phrase.trim()
      ? "Type when to check back first."
      : picking.how === "calendar" && !picked
        ? "Pick a day first."
        : laterBlocked(day, today);
  const turn = (months: number) => {
    const next = shiftMonth({ ...view, day: 1 }, months);
    setView({ year: next.year, month: next.month });
  };
  const send = () => {
    if (!blocked && !write.busy) void onSend({ until: day, reason: reason.trim() });
  };
  return (
    <Modal
      open
      onClose={onClose}
      size="sm"
      icon={<CalendarGlyph size="md" />}
      title="Not yet"
      subtitle={`${asker} is handed this again on the day you pick, to ask with up-to-date steps.`}
      footer={
        <>
          <Button size="small" variant="ghost" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            size="small"
            variant="primary"
            blocked={blocked}
            showRefusal={false}
            onPress={send}
          >
            Put off
          </WriteButton>
        </>
      }
    >
      <Stack gap={3}>
        {picking.how === "phrase" && (
          <FormField label="When" htmlFor="ask-later-when">
            <Input
              id="ask-later-when"
              value={phrase}
              placeholder="Thursday, in 3 days, 2031-04-17"
              autoFocus
              onChange={(event) => setPhrase(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") send();
              }}
            />
          </FormField>
        )}
        {picking.how === "calendar" && (
          <div className="ask-later-date">
            <div className="ask-later-date-head">
              <IconButton
                label="Previous month"
                size="sm"
                variant="ghost"
                icon={<ChevronLeftGlyph size="sm" />}
                onClick={() => turn(-1)}
              />
              <span className="ask-later-date-month" aria-live="polite">
                {dateTimeFormat("en-US", "UTC", MONTH_TITLE).format(
                  new Date(Date.UTC(view.year, view.month, 1)),
                )}
              </span>
              <IconButton
                label="Next month"
                size="sm"
                variant="ghost"
                icon={<ChevronRightGlyph size="sm" />}
                onClick={() => turn(1)}
              />
            </div>
            <CalendarGrid
              label="Choose a day to check back"
              year={view.year}
              month={view.month}
              focused={focused}
              onFocusedChange={setFocused}
              onMonthChange={(year, month) => setView({ year, month })}
              selected={picked ? [asDate(picked)] : []}
              isDisabled={(date) => compareDays(date, first) < 0 || compareDays(date, last) > 0}
              onSelect={(date) => setPicked(civilKey(Date.UTC(date.year, date.month, date.day)))}
            />
          </div>
        )}
        <Text as="p" role="status" tone={day && !blocked ? "primary" : "secondary"}>
          {day && !laterBlocked(day, today) ? (
            <>
              Check back on <strong>{fmtCivilDay(day)}</strong>
            </>
          ) : picking.how === "phrase" && phrase.trim() ? (
            laterBlocked(day, today)
          ) : (
            "Pick the day to check back."
          )}
        </Text>
        <FormField label="Reason (optional)" htmlFor="ask-later-reason">
          <Input
            id="ask-later-reason"
            value={reason}
            maxLength={LATER_REASON_MAX}
            placeholder={LATER_DEFAULT_REASON}
            onChange={(event) => setReason(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter") send();
            }}
          />
        </FormField>
        <RefusalNote write={write} />
      </Stack>
    </Modal>
  );
}
