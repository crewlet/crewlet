/**
 * The follow-ups agents scheduled for themselves (ADR-0212): a seat's own
 * later turns, read as its trail (`seat_followups`), on the seat's Schedules
 * and, every seat's in one grid, on the company's.
 *
 * ASKED ONLY WHERE THE READER MAY READ THE SEAT'S TRAIL ([mayReadTrail]): its
 * holder, a lead in its line, or an admin. That is the set `cancel_followup`
 * admits a person in, so every row drawn carries its Cancel, held with why
 * where the engine would not make the change for this browser at all.
 *
 * A TASK IS THE AGENT'S MODEL'S WORDS: drawn as plain text in quotes, never
 * markup or a link, as a session's ask is.
 */

import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Button,
  Callout,
  Card,
  EmptyValue,
  Skeleton,
  TableEntityCell,
  TableTextCell,
  Text,
  type DataGridColumn,
} from "@crewlethq/ui";
import { CalendarGlyph } from "@crewlethq/icons/glyphs";
import { QueryState } from "~/components/common.tsx";
import { Modal } from "~/components/Modal.tsx";
import { RefusalNote, WriteButton, pressable } from "~/components/WriteButton.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { linkedSeat } from "~/app/frame/cells.tsx";
import { href } from "~/app/router.tsx";
import { conversationLabel } from "~/lib/conversationKey.ts";
import { inTime, tsKey } from "~/lib/format.ts";
import { plainText } from "~/lib/markdownText.ts";
import { useAct, type Act } from "~/lib/useAct.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { seatLookup, seatPath, type OrgIndex, type Seat } from "~/lib/seats.ts";
import type { FollowUpRow, FollowUpWorkingFor } from "~/contract/followups.ts";
import { CronReading } from "./Schedules.tsx";
import { scheduleTimeHint } from "./scheduleClock.ts";
import type { Who } from "./scheduleWords.ts";
import { mayReadTrail } from "./seat/profile.ts";

/**
 * How often a list of follow-ups is asked again while it is on screen. A
 * follow-up fires at most every half hour (`MinFollowUpInterval`) and its
 * agent adds one only in a turn, so a minute keeps Next honest at a cost of
 * one small read per seat.
 */
const FOLLOWUPS_POLL_MS = 60_000;

/** What a cancel does, said before the press. */
export const FOLLOWUP_CANCEL_WORDS =
  "It fires no more. A turn one of its fires already started runs on.";

/** One follow-up and the seat that scheduled it. */
export interface SeatFollowUp extends FollowUpRow {
  handle: string;
}

/** Whom a follow-up's turns work for, as a cell names somebody who is not a seat. */
export function workingForWords(w: FollowUpWorkingFor): string {
  switch (w.kind) {
    case "nobody":
      return "Nobody but its agent";
    case "seat":
      return w.seat ?? "";
    case "credential":
      return w.login ? `The credential ${w.login}` : "A credential";
    case "stranger":
      return "Somebody the company does not know";
  }
}

/** An instant still to come, read forward ("in 3h"), whole on its clock in the title. */
function Forward({ at, zone, now }: { at: string; zone: string; now: number }) {
  return (
    <span className="t-caption" title={scheduleTimeHint(at, zone || "UTC")}>
      {inTime(at, now)}
    </span>
  );
}

/** A grid's columns for follow-ups: the company's leads with the seat. */
export function followUpColumns({
  now,
  who,
  withSeat,
  write,
}: {
  now: number;
  who: Who;
  withSeat: boolean;
  write: Act<"cancel_followup">;
}): DataGridColumn<SeatFollowUp>[] {
  const columns: DataGridColumn<SeatFollowUp>[] = [
    {
      key: "task",
      header: "Task",
      floor: "12rem",
      sortValue: (r) => r.task,
      cell: (r) => {
        const said = plainText(r.task);
        return (
          <TableTextCell>
            <span title={said}>“{said}”</span>
          </TableTextCell>
        );
      },
    },
    {
      // FORWARD, as a schedule's Next is: `TableDateCell` spells a future
      // instant as an elapsed one.
      key: "next",
      header: "Next",
      align: "right",
      shrink: true,
      sortValue: (r) => tsKey(r.next_fire),
      cell: (r) => <Forward at={r.next_fire} zone={r.timezone ?? ""} now={now} />,
    },
    {
      key: "recurs",
      header: "Recurs",
      shrink: true,
      drop: 2,
      sortValue: (r) => r.cron ?? "",
      cell: (r) =>
        r.cron ? (
          <CronReading cron={r.cron} timezone={r.timezone || "UTC"} now={now} />
        ) : (
          <TableTextCell>Once</TableTextCell>
        ),
    },
    {
      // A ONE-SHOT'S UNTIL IS ITS OWN INSTANT, which Next already says.
      key: "until",
      header: "Until",
      align: "right",
      shrink: true,
      drop: 3,
      sortValue: (r) => tsKey(r.until),
      cell: (r) =>
        r.cron ? (
          <Forward at={r.until} zone={r.timezone ?? ""} now={now} />
        ) : (
          <EmptyValue label="A one-shot fires once, at Next" />
        ),
    },
    {
      // THE TURN THAT SCHEDULED IT, and the conversation each fire continues:
      // that turn's, or the follow-up's own where it was on none.
      key: "from",
      header: "Scheduled in",
      shrink: true,
      drop: 4,
      sortValue: (r) => tsKey(r.scheduled_at),
      cell: (r) => (
        <span className="col">
          <a className="t-link" href={href(["live", "turns", r.turn_id])}>
            {r.conversation_key
              ? conversationLabel(r.conversation_key)
              : "A turn on no conversation"}
          </a>
          {!r.conversation_key && (
            <Text variant="caption" tone="secondary">
              Its fires keep a conversation of their own
            </Text>
          )}
        </span>
      ),
    },
    {
      key: "for",
      header: "Works for",
      shrink: true,
      drop: 1,
      sortValue: (r) =>
        r.working_for.kind === "seat" && r.working_for.seat
          ? who(r.working_for.seat).name
          : workingForWords(r.working_for),
      cell: (r) =>
        r.working_for.kind === "seat" && r.working_for.seat ? (
          <TableEntityCell
            {...linkedSeat({ handle: r.working_for.seat, ...who(r.working_for.seat) })}
          />
        ) : (
          <TableTextCell>{workingForWords(r.working_for)}</TableTextCell>
        ),
    },
    {
      key: "cancel",
      header: "",
      action: true,
      shrink: true,
      cell: (r) => <CancelFollowUp row={r} write={write} />,
    },
  ];
  if (!withSeat) return columns;
  return [
    {
      key: "seat",
      header: "Seat",
      shrink: true,
      sortValue: (r) => who(r.handle).name,
      cell: (r) => <TableEntityCell {...linkedSeat({ handle: r.handle, ...who(r.handle) })} />,
    },
    ...columns,
  ];
}

/** A follow-up's Cancel: asks first, saying what it does, then sends the seat and the id. */
export function CancelFollowUp({
  row,
  write,
}: {
  row: SeatFollowUp;
  write: Act<"cancel_followup">;
}) {
  const [open, setOpen] = useState(false);
  const close = () => {
    write.dismiss();
    setOpen(false);
  };
  const submit = async () => {
    if (!pressable(write)) return;
    const result = await write.run(
      { handle: row.handle, followup_id: row.id },
      { done: "Cancelled the follow-up" },
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) close();
  };
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="ghost"
        showRefusal={false}
        onPress={() => setOpen(true)}
        aria-label={`Cancel the follow-up “${plainText(row.task)}”`}
      >
        Cancel
      </WriteButton>
      {open && (
        <Modal
          open
          size="sm"
          title="Cancel this follow-up?"
          icon={<CalendarGlyph />}
          onClose={close}
          onSubmit={() => void submit()}
          footer={
            <>
              <Button variant="secondary" onClick={close} disabled={write.busy}>
                Keep it
              </Button>
              <WriteButton
                write={write}
                variant="danger"
                showRefusal={false}
                onPress={() => void submit()}
              >
                Cancel it
              </WriteButton>
            </>
          }
        >
          <div className="col gap-3">
            <p>“{plainText(row.task)}”</p>
            <p>{FOLLOWUP_CANCEL_WORDS}</p>
            <RefusalNote write={write} />
          </div>
        </Modal>
      )}
    </>
  );
}

/** One seat's pending follow-ups, as its trail answers them. */
function useSeatFollowUps(handle: string, enabled: boolean) {
  const asked = useQuery("seat_followups", { handle }, { enabled, pollMs: FOLLOWUPS_POLL_MS });
  const rows = useMemo<SeatFollowUp[]>(
    () => (asked.data?.followups ?? []).map((f) => ({ ...f, handle })),
    [asked.data, handle],
  );
  return { asked, rows };
}

/**
 * A seat's follow-ups, on its Schedules, where `trail` says the reader may
 * read them; nothing at all, and nothing asked, where it does not.
 */
export function SeatFollowUps({
  seat,
  index,
  trail,
  now,
}: {
  seat: Seat;
  index: OrgIndex;
  trail: boolean;
  now: number;
}) {
  const who = useMemo(() => seatLookup(index), [index]);
  const { asked, rows } = useSeatFollowUps(seat.handle, trail);
  const write = useAct("cancel_followup");
  if (!trail) return null;
  return (
    <Card padding="none">
      <Card.Header
        icon={<CalendarGlyph size="sm" />}
        count={asked.data ? rows.length : undefined}
        subtitle="Later turns it scheduled for itself"
      >
        <Card.Title as="h3">Follow-ups</Card.Title>
      </Card.Header>
      {asked.loading && !asked.data && (
        <Skeleton variant="text" rows={2} label="Loading this seat's follow-ups" />
      )}
      <QueryState
        error={asked.error}
        refusal={asked.refusal}
        loading={asked.loading && !asked.data}
        empty={
          asked.data && rows.length === 0
            ? {
                title: "No follow-ups pending",
                hint: "Its agent schedules one with schedule_followup, to come back to work later.",
              }
            : undefined
        }
      >
        <DataGrid
          name="prof-followups"
          rows={rows}
          rowKey={(r) => r.id}
          defaultSort="next"
          columns={followUpColumns({ now, who, withSeat: false, write })}
        />
      </QueryState>
    </Card>
  );
}

/** What one seat's read answered, for the company's grid. */
interface SeatAnswer {
  rows: SeatFollowUp[];
  failed: boolean;
}

/** Asks one seat's follow-ups and hands each answer up; draws nothing itself. */
function SeatFollowUpsReader({
  handle,
  onAnswer,
}: {
  handle: string;
  onAnswer: (handle: string, answer: SeatAnswer) => void;
}) {
  const { asked, rows } = useSeatFollowUps(handle, true);
  const failed = Boolean(asked.error || asked.refusal);
  const answered = Boolean(asked.data) || failed;
  useEffect(() => {
    if (answered) onAnswer(handle, { rows, failed });
  }, [answered, failed, handle, rows, onAnswer]);
  return null;
}

/**
 * Every agent's follow-ups the reader may read, in one grid by seat, on the
 * company's Schedules. A seat's list is its trail, so only the seats the
 * reader holds, leads or administers are asked; the others are not named.
 */
export function CompanyFollowUps({ index, who, now }: { index: OrgIndex; who: Who; now: number }) {
  const viewer = useViewer();
  const write = useAct("cancel_followup");
  const seats = useMemo(
    () =>
      viewer.loading
        ? []
        : index.seats.filter((s) => s.kind === "agent" && mayReadTrail(viewer, index, s.handle)),
    [index, viewer],
  );
  const [answers, setAnswers] = useState<ReadonlyMap<string, SeatAnswer>>(new Map());
  const onAnswer = useCallback(
    (handle: string, answer: SeatAnswer) => setAnswers((held) => new Map(held).set(handle, answer)),
    [],
  );
  if (seats.length === 0) return null;
  const read = seats.flatMap((s) => {
    const answer = answers.get(s.handle);
    return answer ? [{ seat: s, answer }] : [];
  });
  const rows = read.flatMap(({ answer }) => answer.rows);
  const failed = read.filter(({ answer }) => answer.failed).map(({ seat }) => seat.name);
  const waiting = read.length < seats.length;
  return (
    <Card padding="none">
      {seats.map((s) => (
        <SeatFollowUpsReader key={s.handle} handle={s.handle} onAnswer={onAnswer} />
      ))}
      <Card.Header
        icon={<CalendarGlyph size="sm" />}
        count={waiting ? undefined : rows.length}
        subtitle="Later turns agents scheduled for themselves"
      >
        <Card.Title>Follow-ups</Card.Title>
      </Card.Header>
      {failed.length > 0 && (
        <Callout variant="warning" title="Some seats' follow-ups could not be read">
          {failed.join(", ")}
        </Callout>
      )}
      {waiting && rows.length === 0 ? (
        <Skeleton variant="text" rows={2} label="Loading the agents' follow-ups" />
      ) : (
        <DataGrid
          name="followups"
          rows={rows}
          rowKey={(r) => `${r.handle}/${r.id}`}
          defaultSort="next"
          empty={{
            title: "No follow-ups pending",
            hint: "An agent schedules one with schedule_followup, to come back to work later.",
          }}
          columns={followUpColumns({ now, who, withSeat: true, write })}
        />
      )}
    </Card>
  );
}

/** Where a follow-up's fire is read: its seat's Schedules, which lists it. */
export function followUpPlace(handle: string): { path: string[]; query: Record<string, string> } {
  return { path: seatPath({ handle, name: handle }), query: { tab: "schedules" } };
}
