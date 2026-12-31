/**
 * Company › Atlas › Sources: each integration the atlas reads for the
 * company, and how its last read went. The band's "Where it comes from" leads
 * here. Every figure is the collect duty's own standing for the source, off
 * the coordination store: when it was last read, what that read cost and left
 * out, what it was refused, and for the servers, each server's own last read.
 *
 * "Refresh now" asks for a read sooner than the next scheduled one. The
 * engine holds the floor between two reads of one source, so the button says
 * when it can be pressed again rather than letting a press be refused.
 */

import {
  Card,
  Disclosure,
  EmptyState,
  FindingList,
  Link,
  PageNote,
  SettingsTable,
  Skeleton,
  StatCard,
  StatGroup,
  StatusCard,
  StatusDot,
  Table,
  Text,
  type Finding,
} from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { LimitSetting } from "~/components/LimitSetting.tsx";
import { UnreadSetting } from "~/components/SettingEditor.tsx";
import { WriteButton } from "~/components/WriteButton.tsx";
import { INTEGRATIONS_PAGE } from "~/contract/integrations.ts";
import type {
  AtlasSourceScope,
  AtlasSourceStanding,
  AtlasSourceState,
  AtlasSourcesAnswer,
} from "~/contract/atlas.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtDuration, fmtSetting, plural, relTime } from "~/lib/format.ts";
import { useAct } from "~/lib/useAct.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { useSeatBadgeOf } from "~/lib/seats.ts";
import { ATLAS_POLL_MS } from "./filters.ts";
import { sourceName } from "./words.ts";
// THE ATLAS'S OWN SHEET, for a reader who opens this page first.
import "~/styles/atlas.css";
import { ago } from "~/lib/ago.ts";

const NO_PARAMS = {};

/** What each state of a source is called, and the tone its tag takes. */
export const SOURCE_STATES: Readonly<
  Record<AtlasSourceState, { label: string; tone: "neutral" | "success" | "warning" | "danger" }>
> = {
  never: { label: "Not read yet", tone: "neutral" },
  read: { label: "Read", tone: "success" },
  partial: { label: "Partly read", tone: "warning" },
  failed: { label: "Last read failed", tone: "danger" },
};

/** When a source was read and when it is read next, as one line under its name. */
export function readLine(source: AtlasSourceStanding, now: number): string {
  if (!source.last_attempt_at) {
    return "It is read within a minute, once its integration holds the credential the read needs.";
  }
  const read =
    source.state === "failed"
      ? source.last_complete_at
        ? `Tried ${ago(source.last_attempt_at, now)}, last read whole ${ago(source.last_complete_at, now)}`
        : `Tried ${ago(source.last_attempt_at, now)}, never read whole`
      : `Read ${ago(source.last_attempt_at, now)}`;
  const next = source.next_read_at
    ? `next read ${ago(source.next_read_at, now, { due: true })}`
    : "due now";
  return `${read}, ${next}.`;
}

/** Why "Refresh now" would change nothing, or undefined where it may be pressed. */
export function refreshBlocked(source: AtlasSourceStanding, now: number): string | undefined {
  if (source.refresh_requested_at) return "A read is already asked for";
  const at = source.refreshable_at ? Date.parse(source.refreshable_at) : 0;
  if (at > now) return `Read moments ago. It can be read again ${ago(source.refreshable_at, now)}`;
  return undefined;
}

/**
 * What a source was refused and how its last read failed, as findings. A
 * failed read says so in a sentence first, with the way to the integration
 * whose credential or settings it read with, and the engine's own words
 * (the error as it was chained, from the vendor's answer up) behind a
 * disclosure: they were the whole of what the card said, under "Failed".
 */
function findingsOf(source: AtlasSourceStanding, name: string): Finding[] {
  const out: Finding[] = [];
  if (source.state === "failed") {
    out.push({
      key: "fault",
      tone: "danger",
      message: (
        <>
          The last read of {name} did not finish, so the atlas keeps what its last whole read found.
          Its credential and what it reads are set in{" "}
          <Link href={href(["company", "integrations", source.kind])} size="inherit">
            Integrations › {name}
          </Link>
          .
          {source.last_error ? (
            <Disclosure title="What the read said" size="compact" variant="aside">
              <span className="mono">{source.last_error}</span>
            </Disclosure>
          ) : (
            " An administrator is shown why."
          )}
        </>
      ),
    });
  }
  for (const one of source.unread) {
    out.push({
      key: `unread:${one.part}`,
      tone: "warning",
      location: one.part,
      message: one.detail ?? "This part was not read. What an earlier read found there stands.",
    });
  }
  if (source.unread_overflow > 0) {
    out.push({
      key: "unread:more",
      tone: "warning",
      message: `${plural(source.unread_overflow, "more part")} not read.`,
    });
  }
  return out;
}

/** One server's standing in a word. */
function scopeStanding(scope: AtlasSourceScope) {
  const unread = scope.unread ?? 0;
  return unread === 0 ? (
    <StatusDot tone="success" wrap>
      Read
    </StatusDot>
  ) : (
    <StatusDot tone="warning" wrap>
      {plural(unread, "part")} not read
    </StatusDot>
  );
}

function SourceCard({ source, now }: { source: AtlasSourceStanding; now: number }) {
  const refresh = useAct("atlas_refresh");
  const name = source.title ?? sourceName(source.kind);
  const state = SOURCE_STATES[source.state];
  const findings = findingsOf(source, name);
  const seatBadge = useSeatBadgeOf();
  const servers = source.kind === "ssh";
  // A SOURCE NEVER READ HAS NO BODY: its card is its name, its state and its action.
  const body =
    Boolean(source.last_complete_at) ||
    Boolean(source.refresh_requested_at) ||
    findings.length > 0 ||
    source.missing > 0 ||
    source.purged > 0;
  return (
    <StatusCard
      title={name}
      subtitle={readLine(source, now)}
      subtitlePlacement="below"
      status={{ label: state.label, tone: state.tone }}
      actions={
        <WriteButton
          write={refresh}
          size="small"
          variant="secondary"
          blocked={refreshBlocked(source, now)}
          onPress={() =>
            void refresh.run({ integration: source.kind }, { done: `Asked for a read of ${name}` })
          }
        >
          Refresh now
        </WriteButton>
      }
    >
      {body && (
        <div className="atlas-source">
          {source.last_complete_at && (
            <StatGroup columns={4} flush aria-label={`${name}, its last whole read`}>
              <StatCard flush label="Entries" value={source.entries.toLocaleString()} />
              <StatCard
                flush
                label={servers ? "Commands run" : "Vendor calls"}
                value={source.calls.toLocaleString()}
              />
              <StatCard
                flush
                label="Values withheld"
                value={source.withheld.toLocaleString()}
                sub="Shaped like a credential. Counted, never shown."
              />
              <StatCard
                flush
                label="Changes recorded"
                value={source.recorded.toLocaleString()}
                sub={
                  source.retired > 0
                    ? `${plural(source.retired, "entry", "entries")} retired`
                    : undefined
                }
              />
            </StatGroup>
          )}
          {source.refresh_requested_at && (
            <Text variant="body" tone="secondary">
              {source.refresh_requested_by
                ? // WHO ASKED, BY THEIR NAME: the engine records the seat's handle.
                  `${seatBadge(source.refresh_requested_by).name} asked for a read ${ago(source.refresh_requested_at, now)}.`
                : `A read was asked for ${ago(source.refresh_requested_at, now)}.`}{" "}
              It is made within a minute.
            </Text>
          )}
          {findings.length > 0 && (
            <FindingList
              label={`What the last read of ${name} could not do`}
              toneLabels={{ danger: "Failed", warning: "Not read" }}
              density="compact"
              findings={findings}
            />
          )}
          {source.missing > 0 && (
            <Text variant="body" tone="secondary">
              {plural(source.missing, "entry was", "entries were")} not in the last read. An entry
              is retired only when a second whole read, a day later, does not list it either.
            </Text>
          )}
          {source.purged > 0 && (
            <Text variant="body" tone="secondary">
              {plural(source.purged, "entry", "entries")} an administrator purged{" "}
              {source.purged === 1 ? "was" : "were"} seen again and left out.
            </Text>
          )}
          {servers &&
            (source.scopes.length > 0 ? (
              <Table
                caption="Each server the engine reads"
                captionHidden
                headers={["Server", "Read whole", "Standing"]}
                data={source.scopes.map((scope) => [
                  <span key="id" className="mono">
                    {scope.id}
                  </span>,
                  scope.last_read_at ? relTime(scope.last_read_at, now) : "Never",
                  scopeStanding(scope),
                ])}
              />
            ) : (
              source.last_complete_at && (
                <Text variant="body" tone="secondary">
                  No server has its inventory switched on. A server is read only once it opts in,
                  under <Link href={href(["company", "integrations", "ssh"])}>its integration</Link>
                  .
                </Text>
              )
            ))}
        </div>
      )}
    </StatusCard>
  );
}

/** A cadence in words: "hour", "2 hours", "5 minutes", and otherwise the duration as figures. */
export function span(seconds: number): string {
  if (seconds > 0 && seconds % 3600 === 0) {
    return seconds === 3600 ? "hour" : `${seconds / 3600} hours`;
  }
  if (seconds > 0 && seconds % 60 === 0) {
    return seconds === 60 ? "minute" : `${seconds / 60} minutes`;
  }
  return fmtDuration(seconds * 1000);
}

/** How soon Refresh now may read a source again: the engine's floor, never a setting. */
function floorWords(answer: AtlasSourcesAnswer): string {
  return `Refresh now reads one sooner, at most once every ${span(answer.refresh_floor_seconds)}.`;
}

/**
 * The read interval as the engine's own row (`limits`, group `atlas`), with
 * the field that changes it, for a reader the `limits` question answers; for
 * anyone else the same row, its pencil held ([UnreadSetting]).
 */
function Cadence({ answer }: { answer: AtlasSourcesAnswer }) {
  const viewer = useViewer();
  const limits = useQuery("limits", undefined, { enabled: viewer.admin });
  const row = limits.data?.limits.find((r) => r.key === "atlas.refresh_interval_seconds");
  return (
    <Card padding="none">
      <SettingsTable aria-label="How often the sources are read">
        {row ? (
          <LimitSetting
            cap={row}
            label="Each source is read every"
            area="Atlas"
            reread="Reload to see the atlas settings as they are now."
            onApplied={limits.refetch}
          />
        ) : (
          <UnreadSetting
            label="Each source is read every"
            settingKey="atlas.refresh_interval_seconds"
          >
            {fmtSetting(answer.refresh_interval_seconds)}
          </UnreadSetting>
        )}
      </SettingsTable>
      <Card.Footer variant="meta">{floorWords(answer)}</Card.Footer>
    </Card>
  );
}

export function SourcesPage() {
  const now = useNow();
  const sources = useQuery("atlas_sources", NO_PARAMS, { pollMs: ATLAS_POLL_MS });
  const answer = sources.data;
  return (
    <div className="atlas-screen">
      <PageNote>
        The integrations the atlas reads for the company, and how each one’s last read went. A read
        takes in the whole vendor and records only what changed. Everything else on the map comes
        from the settings, the engine’s own records, people and agents.
      </PageNote>
      {!answer && sources.loading ? (
        <Skeleton variant="text" rows={6} label="Reading the sources" />
      ) : (
        <QueryState
          error={sources.error}
          refusal={sources.refusal}
          detail={sources.detail}
          loading={sources.loading}
        >
          {answer &&
            (answer.sources.length === 0 ? (
              <EmptyState
                title="No source is connected"
                description={`The atlas reads a vendor whole once its integration is connected, and a server once it opts in. Connect one under ${INTEGRATIONS_PAGE}.`}
              />
            ) : (
              <>
                <Cadence answer={answer} />
                <div className="atlas-sources">
                  {answer.sources.map((source) => (
                    <SourceCard key={source.kind} source={source} now={now} />
                  ))}
                </div>
              </>
            ))}
        </QueryState>
      )}
    </div>
  );
}
