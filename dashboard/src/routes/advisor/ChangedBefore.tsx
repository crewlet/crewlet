/**
 * What changed in the day before a finding opened (`changes`): the company's
 * configuration, what each node runs on, each node's starts, what a person told it, and the
 * settings and the encryption key that the whole fleet has one of.
 *
 * ONLY FOR A FINDING WITH NO READY FIX, since what broke something is most often what
 * moved just before it. NOTHING CHANGED IS SAID, not left out: it rules that out.
 */

import { useState } from "react";
import { Button, Link, RelativeTime, Text } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import type { ChangeRow, ChangesAnswer } from "~/contract/changes.ts";
import { useNow } from "~/lib/clock.ts";
import { fleetSettingsLink } from "~/lib/fleetSettingsLink.ts";
import { fmtDateTime } from "~/lib/format.ts";
import type { AdvisorFindingDetail } from "~/protocol/advisorFindings.ts";
import { marked } from "~/ui/Problems.tsx";
import { useChangesBefore } from "./api.ts";

/** How many are shown before a press shows the rest: a few starts and the one that matters. */
const SHOWN = 6;

export function ChangedBefore({ finding: f }: { finding: AdvisorFindingDetail }) {
  const read = useChangesBefore(f.opened_at);
  const [whole, setWhole] = useState(false);
  const changes = read.data?.changes ?? [];
  const shown = whole ? changes : changes.slice(0, SHOWN);
  return (
    <section className="col gap-2" aria-labelledby="advisor-changes">
      <Text as="h3" variant="label" id="advisor-changes">
        What changed in the day before
      </Text>
      <QueryState
        error={read.error}
        refusal={read.refusal}
        detail={read.detail}
        loading={read.loading && !read.data}
      >
        <CoverageNote coverage={[read.data?.coverage]} what="this list" />
        {shown.length > 0 ? (
          <ul className="run-ledger">
            {shown.map((c) => (
              <Changed key={c.id} change={c} />
            ))}
          </ul>
        ) : null}
        {changes.length > shown.length ? (
          <Button size="small" variant="secondary" onClick={() => setWhole(true)}>
            Show all {changes.length}
          </Button>
        ) : null}
        {read.data ? <Left answer={read.data} whole={whole} /> : null}
      </QueryState>
    </section>
  );
}

/**
 * What the list alone does not say: that the day is past what the event log keeps, that
 * nothing changed, or that there was more. An empty list some node is missing from says
 * neither, and [CoverageNote] says whose.
 */
function Left({ answer: a, whole }: { answer: ChangesAnswer; whole: boolean }) {
  const said =
    Date.parse(a.kept_from) > Date.parse(a.since)
      ? "The event log no longer reaches back over all of that day."
      : a.changes.length === 0 && a.coverage.complete
        ? "Nothing: neither the configuration, the fleet's settings, the encryption key nor what any node runs on, and no node started, restarted or drained."
        : a.more && whole
          ? "These are the newest: that day holds more than one list does."
          : "";
  if (!said) return null;
  return (
    <Text as="p" variant="caption" tone="secondary">
      {said}
    </Text>
  );
}

/**
 * One change: whose it is or where, and when, over what it was, which says who changed the fleet's
 * settings or its key.
 */
function Changed({ change: c }: { change: ChangeRow }) {
  const settings = fleetSettingsLink();
  return (
    <li className="run step-mark">
      <div className="run-head">
        {c.kind === "company" ? (
          <Link href={href(["settings", "config", "revisions", c.revision])} size="caption">
            {c.author}
          </Link>
        ) : c.kind === "fleet" ? (
          <Link href={href(settings.path, settings.query)} size="caption">
            Every node
          </Link>
        ) : c.kind === "key" ? (
          <Link href={href(["settings", "secrets"])} size="caption">
            Secrets
          </Link>
        ) : (
          <Link href={href(["settings", "nodes", c.node])} size="caption">
            <span className="mono">{c.node}</span>
          </Link>
        )}
        <span className="t-caption muted">
          <CameAt at={c.at} />
        </span>
      </div>
      <div className="t-caption">{marked(c.said)}</div>
    </li>
  );
}

/** When a change came, against the one clock: its tick re-renders this alone. */
function CameAt({ at }: { at: string }) {
  const now = useNow();
  return <RelativeTime value={at} now={now} title={fmtDateTime(at)} />;
}
