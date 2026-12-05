/**
 * What is on a seat's plate — an agent's or a person's.
 *
 * TWO HALVES, AND THEY ARE NOT THE SAME READ. The list is `work_items
 * {assignee}`, which every Worklet holder gets (the tab is drawn only for
 * one, `Seat.tsx`), and it is the floor. The blocks under it are
 * `work_my_work`, which the engine answers to the record's owner, to whoever
 * leads them and to an admin, so they are asked for those readers
 * ([mayReadRecord]). One tab, because the question a
 * reader has is "what is this seat doing", and the answer is simply fuller
 * when they are entitled to more of it.
 *
 * WORKLET'S OWN ROW AND THE PERSON'S OWN BLOCKS, imported rather than
 * redrawn: `components/work.tsx` states the rule — one renderer, screens pick
 * the density — and a per-seat list that drew its own columns is exactly how
 * the board came to know a task could be blocked while the personal page did
 * not.
 */

import { Card, Skeleton } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { AskList } from "~/components/DecisionRow.tsx";
import { QueryState } from "~/components/common.tsx";
import { Coverage, type RowChrome } from "~/components/work.tsx";
import { ChecklistClaims, RowList, TaskBlock } from "~/components/workGrid.tsx";
import { HoldWrites } from "~/lib/useWriteAccess.ts";
import { useQuery, type QueryResult } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { isOwnSeat, type OrgIndex, type Seat } from "~/lib/seats.ts";
import { mayReadRecord } from "./profile.ts";
import type { WorkItemsAnswer } from "~/protocol/index.ts";
import { itemPath } from "~/lib/work.ts";

export function Work({
  seat,
  index,
  work,
  chrome,
  now,
}: {
  seat: Seat;
  index: OrgIndex;
  work: QueryResult<WorkItemsAnswer>;
  chrome: RowChrome;
  now: number;
}) {
  const handle = seat.handle;
  const viewer = useViewer();
  // THE SEVEN CLAIMS, and only where the reader may have them — the rule the
  // person record follows: its owner, whoever leads them, and an admin, the
  // admin path of the owner-or-lead rule.
  const mayRead = mayReadRecord(viewer, index, handle);
  // ON THE READER'S OWN SEAT THE TAB SPEAKS TO THEM, as the Overview does.
  const self = isOwnSeat(viewer, handle);
  // ON THE PUSH FOR THEIR RECORD, as the Overview reads it (`Overview.tsx`).
  const mine = useQuery(
    "work_my_work",
    { handle },
    { enabled: mayRead && handle !== "", pollMs: 30_000, refetchOnInboxOf: handle },
  );
  const rows = work.data?.items ?? [];
  return (
    <div className="col gap-4">
      <Coverage answer={work.data} />
      {work.loading && !work.data && (
        <Skeleton variant="text" rows={4} rowHeight={44} label="Loading this seat's work" />
      )}
      <QueryState
        error={work.error}
        refusal={work.refusal}
        loading={work.loading}
        empty={
          work.data && rows.length === 0
            ? {
                title: `Nothing open is assigned to ${self ? "you" : "them"}`,
                hint: "Closed work isn’t counted.",
              }
            : undefined
        }
      >
        <Card padding="none">
          <Card.Header
            // THE ENGINE'S COUNT, which is the set's — the list is its first
            // page, and a card counting its own rows would say fifty of a
            // seat holding two hundred.
            count={
              work.data ? `${work.data.total_hint}${work.data.total_capped ? "+" : ""}` : undefined
            }
            actions={
              <a className="t-link" href={href(["worklet", "tasks"], { assignee: handle })}>
                Open in Worklet
              </a>
            }
          >
            <Card.Title as="h3">Assigned and open</Card.Title>
          </Card.Header>
          <RowList
            name="assigned"
            label="Assigned and open"
            rows={rows}
            chrome={chrome}
            hrefOf={(row) => href(itemPath(row))}
          />
        </Card>
      </QueryState>

      {/* THE SCOPED HALF, and its absence is a sentence rather than a gap: a
          reader without the credential is not missing a feature, they are
          reading somebody else's queue. */}
      {mayRead ? (
        <>
          {/* THE QUESTIONS PUT TO THIS SEAT, as the row Home and My work draw
              — answerable only by the seat they are put to, which the engine
              enforces: on anybody else's page the answers are HELD with that
              sentence, rather than offered and refused. */}
          {(mine.data?.asked_of_me.length ?? 0) > 0 && (
            <Card padding="none">
              <Card.Header count={mine.data?.totals.asked_of_me.total}>
                <Card.Title as="h3">Waiting on {self ? "your" : "their"} answer</Card.Title>
              </Card.Header>
              <HoldWrites reason={self ? null : `Only ${seat.name} can answer.`}>
                <AskList
                  rows={mine.data?.asked_of_me ?? []}
                  decider={{ handle, name: self ? undefined : seat.name }}
                  now={now}
                />
              </HoldWrites>
            </Card>
          )}
          {/* EACH BLOCK COUNTS ITS WHOLE CLAIM, the engine's total: a
              block is a page of at most twenty rows, and its own length
              would say twenty of a queue of forty. */}
          <TaskBlock
            name="first"
            title={self ? "What you mean to do first" : "What they mean to do first"}
            hint={self ? "Your own order, as you set it." : "Their own order, as they set it."}
            total={mine.data?.totals.priorities}
            rows={mine.data?.priorities ?? []}
            chrome={chrome}
            hrefOf={(row) => href(itemPath(row))}
          />
          <TaskBlock
            name="collaborating"
            title="Collaborating"
            hint={
              self
                ? "Tasks you are named on without owning."
                : "Tasks they are named on without owning."
            }
            total={mine.data?.totals.collaborating}
            rows={mine.data?.collaborating ?? []}
            chrome={chrome}
            hrefOf={(row) => href(itemPath(row))}
          />
          {(mine.data?.checklist_items.length ?? 0) > 0 && (
            <Card padding="none">
              <Card.Header count={mine.data?.totals.checklist_items.total}>
                <Card.Title as="h3">Checklist items</Card.Title>
              </Card.Header>
              <ChecklistClaims
                name="checklist"
                rows={mine.data?.checklist_items ?? []}
                hrefOf={(address) => href(["worklet", address])}
              />
            </Card>
          )}
        </>
      ) : (
        <p className="t-caption">Their queue is theirs: their lead and an admin read it too.</p>
      )}
    </div>
  );
}
