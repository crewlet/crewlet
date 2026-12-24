/**
 * One finding's page (`#/advisor/findings/{id}`): why it was raised, the
 * model's explanation where one was written for these numbers, the facts with
 * the window they were measured over, the records they cite, the fix in
 * words with its Apply, every transition it went through, and the earlier
 * episodes of the same condition.
 *
 * THE MODEL'S WORDS ARE SAID TO BE ITS OWN. The engine writes a rule
 * finding's title, why and fix; the Advisor's model writes an explanation of
 * one, and the whole of a finding its model pass found (`source: model`).
 * Drawn alike, the model's sentences read as the engine's: the explanation
 * is headed as the model's, and a model finding is marked so.
 *
 * A REPEATED STEP IS SHOWN AS EACH TURN MET IT ([Steps]), read off the turns'
 * own records: the finding counts them and keeps no word a tool printed. Where
 * most of their reviews call it a bug in Crewlet, the fix is an issue to file,
 * drafted here from those steps ([DraftIssue]). A bug the engine found in itself
 * is drafted from the engine's own record of it ([DefectReport]). An error the engine
 * keeps logging shows what each server said ([LoggedError]), and an alarm where it
 * stands ([StandingAlarm]). Each with no ready fix shows what the Advisor's model found
 * when it looked into it ([LookedInto]) and what changed just before it
 * ([ChangedBefore]); one the model put down to a bug in Crewlet is drafted as an issue
 * from its words ([DraftLooked]).
 *
 * WHERE IT STANDS IS ITS TAG: Open, Snoozed until a time (with End the
 * snooze), Applied, Checking for what the Advisor ended by itself, or how it
 * closed. A dismissed one offers Reopen, which lifts the dismissal's hold
 * (`decisions.tsx` says what follows).
 *
 * WHAT THE ADVISOR DID BY ITSELF is on the timeline as it did it, each with
 * what became of it, whether or not it ended anything.
 */

import { useCallback, useMemo, useState } from "react";
import { Button, Callout, Link, Tag, Text, Timeline, TimelineItem } from "@crewlethq/ui";
import { QueryState } from "~/components/common.tsx";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import { IssueDraft, IssueDrafts, StepIssueDraft } from "~/components/IssueDraft.tsx";
import { StepMarkRow } from "~/components/StepMarkRow.tsx";
import { usePageLabels } from "~/app/Shell.tsx";
import { href } from "~/app/router.tsx";
import { useNow } from "~/lib/clock.ts";
import { fmtAt, fmtDateCompact, fmtDateTime, plural, relTime } from "~/lib/format.ts";
import { issuesAbout, keptIssue, lookDraft } from "~/lib/issueDraft.ts";
import { stepMark } from "~/lib/phases.ts";
import { useLastHealth } from "~/lib/useLastHealth.ts";
import { marked } from "~/ui/Problems.tsx";
import { ApplyPanel } from "./ApplyPanel.tsx";
import { useFinding, useFindingSteps } from "./api.ts";
import { useAskAbout, useDecisions } from "./decisions.tsx";
import { ChangedBefore } from "./ChangedBefore.tsx";
import { DefectReport } from "./DefectReport.tsx";
import { LoggedError } from "./LoggedError.tsx";
import { LookedInto } from "./LookedInto.tsx";
import { StandingAlarm } from "./StandingAlarm.tsx";
import {
  ActionButton,
  AtlasFix,
  FindingMenu,
  RecordLinks,
  freshness,
  marks,
  statWords,
  snoozed,
  type OpenApply,
  type RowActions,
} from "./rows.tsx";
import type {
  AdvisorFindingDetail,
  AdvisorHistoryEntry,
  AdvisorSteps,
} from "~/protocol/advisorFindings.ts";
import { actResult, closeWords, severityWord, stateWord, toneOf } from "./words.ts";
import { draftsIssue, findingView, pageActions, withoutSubject } from "./view.ts";

/** What each transition is called on the timeline; one this build does not know is said by its name. */
const EVENTS: Readonly<Record<string, string>> = {
  opened: "Found",
  revised: "Its numbers or its change moved",
  applied: "A change was applied",
  ineffective: "The change did not clear it",
  snoozed: "Snoozed",
  unsnoozed: "Back from a snooze",
  useful: "Marked useful",
  closed: "Closed",
  explained: "Explained",
  looked: "Looked into by the Advisor's model",
  acted: "The Advisor did something by itself",
  // A DISMISSAL'S HOLD LIFTED: the episode stays closed, and the condition
  // comes back as a new finding if it still holds.
  released: "Dismissal lifted",
};

/**
 * What line `i` of a finding's history says: a thing the Advisor did by itself in the engine's
 * own words, and an ending of its own as one, never as a change somebody applied.
 */
function eventWords(history: readonly AdvisorHistoryEntry[], i: number): string {
  const h = history[i]!;
  if (h.act) return h.act.did;
  if (h.event === "applied" || h.event === "ineffective") {
    const ended = history.slice(0, i + 1).findLast((e) => e.event === "applied");
    if (ended?.by.kind === "engine") {
      return h.event === "applied" ? "Ended by the Advisor itself" : "It came back";
    }
  }
  const by = h.by.kind === "person" && h.by.handle ? ` by ${h.by.handle}` : "";
  return `${EVENTS[h.event] ?? h.event}${by}`;
}

/** The class whose finding rests on steps its turns' reviews marked. */
const STEP_REPEATED = "step.repeated";

/** The class of a bug the engine found in itself. */
const ENGINE_DEFECT = "engine.defect";

/** The class of an error the engine keeps logging. */
const ENGINE_ERROR = "engine.error";

/** The class of an alarm that stays. */
const ENGINE_ALARM = "engine.alarm";

export function FindingPage({ id }: { id: string }) {
  const read = useFinding(id);
  const finding = read.data;
  usePageLabels(finding ? { [id]: finding.title } : {});
  const { refetch } = read;
  const reload = useCallback(() => refetch(), [refetch]);
  return (
    <QueryState
      error={read.error}
      refusal={read.refusal}
      detail={read.detail}
      loading={read.loading && !finding}
      held={finding !== null}
    >
      {finding ? (
        <IssueDrafts>
          <Finding finding={finding} reload={reload} />
        </IssueDrafts>
      ) : null}
    </QueryState>
  );
}

/** What the draft of `id`'s issue is kept under. */
const draftOf = (id: string) => `finding/${id}`;

function Finding({ finding: f, reload }: { finding: AdvisorFindingDetail; reload: () => void }) {
  const now = useNow();
  const askAbout = useAskAbout();
  const decisions = useDecisions(reload);
  const [applying, setApplying] = useState<OpenApply | null>(null);
  const [reviewing, setReviewing] = useState(false);
  // ASKED AGAIN WHEN THE TURNS IT NAMES CHANGE, as an hour's run may.
  const turns = f.evidence.records.map((r) => r.id).join(" ");
  const steps = useFindingSteps(f.id, turns, f.class === STEP_REPEATED);
  // AN ISSUE ONCE OFFERED STAYS WHILE THIS PAGE IS OPEN, as the last check that
  // offered it left the finding, and one somebody wrote in comes back with it: a
  // later check may find most reviews blaming something else.
  const drafting = draftsIssue(f);
  const [offered, setOffered] = useState(() => (keptIssue(draftOf(f.id)) ? f : null));
  if (drafting && offered !== f) setOffered(f);
  const view = findingView(f);
  const press = pageActions(view).primary;
  const actions: RowActions = {
    apply: (_, option) => setApplying({ id: f.id, option }),
    review: () => setReviewing(true),
    ask: askAbout,
    snooze: decisions.snooze,
    wake: decisions.wake,
    dismiss: decisions.dismiss,
  };
  const asleep = snoozed(f, now);
  // A DISMISSAL ALREADY LIFTED is not offered again: its last move is the lift.
  const lifted = f.history.at(-1)?.event === "released";
  return (
    <article className="col gap-4" aria-label={f.title}>
      <header className="col gap-2">
        <div className="advisor-finding__tags">
          <Tag size="sm" variant={toneOf(f.severity)}>
            {severityWord(f.severity)}
          </Tag>
          <Tag
            size="sm"
            variant={f.state === "open" || f.state === "applied" ? "neutral" : "success"}
          >
            {asleep ? `Snoozed until ${fmtAt(f.snoozed_until, now)}` : stateWord(f)}
          </Tag>
          {f.source === "model" ? (
            <Tag size="sm" variant="neutral">
              Found by the Advisor's model
            </Tag>
          ) : null}
          {f.subject.name ? (
            <Text as="span" variant="caption" tone="secondary">
              {f.subject.name}
            </Text>
          ) : null}
        </div>
        <Text as="h2" variant="heading">
          {marked(f.title)}
        </Text>
        {/* EVERY NUMBER ONCE, on one line under the headline: the facts it
            rests on and what became of it. */}
        <Text as="p" className="advisor-finding__stats">
          {[
            ...f.stats.map((s) => statWords({ ...s, label: withoutSubject(s.label, f) })),
            ...marks(f, now),
          ].join(" · ")}
        </Text>
        {f.close_reason ? (
          <Callout variant="neutral">
            {closeWords(f.close_reason, f.alone)}
            {f.closed_at ? `, ${fmtDateTime(f.closed_at)}.` : "."}
            {f.state === "dismissed" && lifted
              ? " Its dismissal was lifted: it comes back on the list at the Advisor's next check, if it still holds."
              : ""}
          </Callout>
        ) : null}
      </header>

      <section className="col gap-1" aria-label="Why">
        <Text as="p">{marked(f.why)}</Text>
      </section>

      {f.explanation ? (
        <section className="col gap-1" aria-labelledby="advisor-explanation">
          <Text as="h3" variant="label" id="advisor-explanation">
            The Advisor's model explains
          </Text>
          <Text as="p">{marked(f.explanation)}</Text>
        </section>
      ) : null}

      <LookedInto finding={f} />

      {f.class === STEP_REPEATED ? <Steps read={steps} /> : null}
      {f.class === ENGINE_ERROR ? <LoggedError finding={f} /> : null}
      {f.class === ENGINE_ALARM ? <StandingAlarm finding={f} /> : null}
      {f.fix.kind === "ask_crewlet" ? <ChangedBefore finding={f} /> : null}

      {/* WHEN AND OVER WHAT: the window it was measured over, when it was
          found and checked, and the records it cites, in one quiet line. A
          step's turns are named with the steps. */}
      <Text as="p" variant="caption" tone="secondary">
        Measured {fmtDateCompact(f.evidence.window.from, now)} to{" "}
        {fmtDateCompact(f.evidence.window.to, now)} · {freshness(f, now)}
      </Text>
      {f.class === STEP_REPEATED ? null : <RecordLinks records={f.evidence.records} />}

      <section className="col gap-2" aria-labelledby="advisor-fix">
        <Text as="h3" variant="label" id="advisor-fix">
          The fix
        </Text>
        {/* THE FIX'S WORDS AND ITS PRESSES ON ONE LINE: a fix with no press
            of its own left its menu alone on a line under the sentence. */}
        <div className="advisor-fix-line">
          <Text as="p">{marked(f.fix.sentence)}</Text>
          <span className="advisor-row-actions">
            {press ? <ActionButton f={f} action={press} actions={actions} /> : null}
            {asleep ? (
              <Button size="small" variant="secondary" onClick={() => decisions.wake(f)}>
                End the snooze
              </Button>
            ) : null}
            <FindingMenu f={f} actions={actions} now={now} />
            {f.state === "dismissed" && !lifted ? (
              <Button size="small" variant="secondary" onClick={() => decisions.reopen(f)}>
                Reopen
              </Button>
            ) : null}
          </span>
        </div>
        {/* APPLY CONFIRMS IN PLACE, under the fix it was pressed on. */}
        {applying ? (
          <section className="advisor-apply-place" aria-label="Apply">
            <ApplyPanel
              key={applying.option}
              finding={f}
              option={applying.option}
              onClose={() => setApplying(null)}
              onSettled={reload}
            />
          </section>
        ) : null}
      </section>

      {f.class === ENGINE_DEFECT ? <DefectReport finding={f} about={draftOf(f.id)} /> : null}
      {offered && f.class !== ENGINE_DEFECT ? (
        fromSteps(offered) ? (
          <DraftIssue finding={offered} steps={steps.data} />
        ) : (
          <DraftLooked finding={offered} />
        )
      ) : null}

      {f.history.length > 0 ? (
        <section className="col gap-2" aria-labelledby="advisor-history">
          <Text as="h3" variant="label" id="advisor-history">
            What happened to it
          </Text>
          <Timeline density="compact">
            {f.history.map((h, i) => (
              <TimelineItem key={`${h.at}-${i}`} label={false}>
                <Text as="p">{eventWords(f.history, i)}</Text>
                <Text as="p" variant="caption" tone="secondary">
                  {fmtDateTime(h.at)}
                  {h.act ? ` · by the Advisor itself · ${actResult(h.act)}` : ""}
                  {h.moved.length > 0
                    ? ` · ${h.moved.map((m) => `${m.label}: ${m.was ?? "none"} to ${m.now ?? "none"}`).join(", ")}`
                    : ""}
                </Text>
              </TimelineItem>
            ))}
          </Timeline>
        </section>
      ) : null}

      {f.episodes.length > 0 ? (
        <section className="col gap-1" aria-labelledby="advisor-episodes">
          <Text as="h3" variant="label" id="advisor-episodes">
            Seen before
          </Text>
          <ul className="advisor-history">
            {f.episodes.map((e) => (
              <li key={e.id} className="advisor-history__row">
                <Link href={href(["advisor", "findings", e.id])}>
                  {fmtDateTime(e.opened_at)} to {fmtDateTime(e.closed_at)}
                </Link>
                <Text as="span" variant="caption" tone="secondary">
                  {closeWords(e.close_reason, e.alone)}
                </Text>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <AtlasFix
        finding={reviewing ? f : null}
        onClose={() => {
          setReviewing(false);
          reload();
        }}
      />
    </article>
  );
}

/** Whether a finding's draft is made of its turns' steps, rather than of what a look found. */
const fromSteps = (f: AdvisorFindingDetail) =>
  f.class === STEP_REPEATED && f.look?.outcome !== "bug";

/** The steps an answer holds, the newest first, each with its mark as every list reads one. */
function markedSteps(answer: AdvisorSteps | null) {
  return (answer?.steps ?? []).flatMap((s) => {
    const mark = stepMark(s);
    return mark ? [{ ...s, mark }] : [];
  });
}

/**
 * A repeated step as each turn the finding names met it, the newest first, under
 * whose opinion the cause is. A turn that has left the event log shows none.
 */
function Steps({ read }: { read: ReturnType<typeof useFindingSteps> }) {
  const now = useNow();
  const steps = markedSteps(read.data);
  const gone = (read.data?.turns ?? 0) - steps.length;
  return (
    <section className="col gap-2" aria-labelledby="advisor-steps">
      <Text as="h3" variant="label" id="advisor-steps">
        The steps
      </Text>
      <Text as="p" variant="caption" tone="secondary">
        One from each of its newest turns. Whose fault each was is the opinion of the turn's
        reviewer.
      </Text>
      <QueryState
        error={read.error}
        refusal={read.refusal}
        detail={read.detail}
        loading={read.loading && !read.data}
      >
        <CoverageNote coverage={[read.data?.coverage]} what="this list" />
        {steps.length > 0 ? (
          <ul className="run-ledger">
            {steps.map((s) => (
              <StepMarkRow key={s.turn_id} mark={s.mark}>
                <Link href={href(["live", "turns", s.turn_id])} size="caption">
                  {s.name}, {relTime(s.at, now)}
                </Link>
              </StepMarkRow>
            ))}
          </ul>
        ) : null}
        {gone > 0 && read.data?.coverage.complete ? (
          <Text as="p" variant="caption" tone="secondary">
            {plural(gone, "turn")} it names {gone === 1 ? "has" : "have"} left the event log.
          </Text>
        ) : null}
      </QueryState>
    </section>
  );
}

/**
 * The issue drafted for a step most of its reviews call a bug in Crewlet, from
 * the newest one a review said so of, with the finding's own counts. ONCE IT HAS
 * A STEP IT KEEPS ONE: a later answer may hold none, and the draft would go with
 * what somebody wrote in it.
 */
function DraftIssue({
  finding: f,
  steps: answer,
}: {
  finding: AdvisorFindingDetail;
  steps: AdvisorSteps | null;
}) {
  const newest = useMemo(() => {
    const steps = markedSteps(answer);
    return (steps.find((s) => s.mark.cause === "crewlet") ?? steps[0])?.mark ?? null;
  }, [answer]);
  const [about, setAbout] = useState(newest);
  if (newest && newest !== about) setAbout(newest);
  // WHY THERE IS NONE IS SAID ONLY WHERE IT IS KNOWN: steps not read yet, or not
  // read whole, are the list's own to say.
  if (!about && !answer?.coverage.complete) return null;
  const fact = (key: string) => f.evidence.facts.find((x) => x.key === key)?.value ?? 0;
  const counted = {
    turns: fact("turns"),
    agents: fact("seats"),
    crewlet: fact("bug_turns"),
  };
  return (
    <section className="col gap-2" aria-labelledby="advisor-draft">
      <Text as="h3" variant="label" id="advisor-draft">
        The draft issue
      </Text>
      {about ? (
        <StepIssueDraft about={draftOf(f.id)} mark={about} counted={counted} />
      ) : (
        <Text as="p" variant="caption" tone="secondary">
          Its steps have left the event log, so there is nothing to draft an issue from.
        </Text>
      )}
    </section>
  );
}

/**
 * The issue drafted for a finding the Advisor's model put down to a bug in Crewlet, from
 * its numbers and the model's words. Of what the finding names, an error's name alone goes
 * in: it is the engine's own, where every other is one of the company's.
 */
function DraftLooked({ finding: f }: { finding: AdvisorFindingDetail }) {
  const version = useLastHealth()?.version ?? "";
  const named = f.class === ENGINE_ERROR ? f.item : "";
  const draft = lookDraft(
    {
      title: f.title,
      named,
      counted: f.evidence.facts.map((x) => statWords({ ...x, was: null, better: null })),
      cause: f.look?.cause ?? "",
    },
    { version },
  );
  return (
    <section className="col gap-2" aria-labelledby="advisor-draft">
      <Text as="h3" variant="label" id="advisor-draft">
        The draft issue
      </Text>
      <Text as="p" variant="caption" tone="secondary">
        Written from this finding's numbers and the model's words.
        {named ? (
          <>
            {" "}
            <Link href={issuesAbout(named)} external size="caption" className="prose-link">
              See whether somebody has reported it
            </Link>{" "}
            first.
          </>
        ) : null}
      </Text>
      <IssueDraft about={draftOf(f.id)} topic={f.title} draft={draft} />
    </section>
  );
}
