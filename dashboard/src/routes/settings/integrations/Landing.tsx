/**
 * Company › Integrations with nothing chosen: what the company has in use.
 *
 * # Only what is active
 *
 * The store is the catalogue, every integration by category; this home and
 * the list beside it are the company's own: the connected apps (Jira and Confluence each
 * as its own product of the one Atlassian connection) and the Crewlet services
 * it runs, each a compact card in one header line with its state, its figure
 * and its one action. Services not in use and apps nobody connected are the store's: a
 * home with nothing active says so and points there. The heading's sentence and the count beside In use
 * are `home.ts`'s, which says why the one is fixed and what the other counts.
 *
 * EVERY FIGURE IS ONE THE ENGINE BACKS, or it is not drawn. An app is read by
 * its agents' accounts (x of y ready) where it gives each agent one, and
 * otherwise by its newest delivery, drawn only where this node could read its
 * event log. The activity is the webhook deliveries the event log holds and
 * each app's last reconcile pass.
 *
 * WHAT A READER IS SHOWN FOLLOWS WHAT THEY MAY READ. An Admin gets every app's
 * state, what needs a look, the activity and the address apps deliver to. A
 * reader without Admin gets the Crewlet services the company runs, which
 * every reader holds, and the note saying who manages the apps: nothing here
 * asks a question the engine keeps for Admins.
 */

import { useMemo, type ReactNode } from "react";
import {
  ButtonLink,
  CatalogTile,
  Count,
  EmptyState,
  IconTile,
  Section,
  Skeleton,
  StatusDot,
  TileGrid,
} from "@crewlethq/ui";
import { PlugGlyph } from "@crewlethq/icons/glyphs";
import { fixAddress } from "./address.ts";
import { EntryMark } from "./EntryMark.tsx";
import { href } from "~/app/router.tsx";
import { useNow } from "~/lib/clock.ts";
import { plural } from "~/lib/format.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { IntegrationRow } from "~/contract/integrations.ts";
import { deliveryEvent } from "./catalogue.tsx";
import type { Entry } from "./entries.ts";
import { SHOWN, entryOf, moduleLines, type Line } from "./categories.ts";
import {
  BUCKET_WORDS,
  toolFor,
  type BuiltInService,
  type Intent,
  type Model,
  type Tool,
} from "./model.ts";
import {
  actionName,
  EngineAddress,
  FeedRow,
  IssueRow,
  ServiceMark,
  serviceStatus,
} from "./parts.tsx";
import { homeFacts, type InUse } from "./home.ts";
import { emailInUse, emailOwes } from "./email/use.ts";
import { EMAIL, EMAIL_LINE, EMAIL_NAME, EmailMark, standingWords } from "./email/words.tsx";
import { ago } from "~/lib/ago.ts";

/** How many lines the activity shows: a glance, with each app one press away. */
const ACTIVITY_LINES = 5;

/** The size a mark is drawn at in a compact card's well. */
const MARK = 20;

/** Where one item's page is, at the form or tab `fix` names when one is named. */
function pageOf(key: string, fix?: Intent): string {
  return fix ? fixAddress(key, fix) : href(["company", "integrations", key]);
}

/** The newest instant one app's rows carry for its deliveries. */
function lastDelivery(tool: Tool, rows: Map<string, IntegrationRow>): string | null {
  let best: string | null = null;
  for (const s of tool.entry.surfaces) {
    const at = rows.get(s.key)?.last_at;
    if (typeof at === "string" && at !== "" && (best === null || at > best)) best = at;
  }
  return best;
}

/** Whether a line is in use: a service the company runs, or a connected app or product. */
export function active(
  line: Line,
  model: Model | null,
  services: readonly BuiltInService[],
): boolean {
  if (line.kind === "service") return services.some((s) => s.key === line.key && s.known && s.on);
  if (line.kind === "email") return model?.email !== undefined && emailInUse(model.email);
  // GOOGLE IS NO CARD OF ITS OWN: each Google product in use is one.
  if (line.kind === "google") return false;
  const tool = model?.byKey.get(entryOf(line)!.key);
  if (!tool) return false;
  return line.kind === "product"
    ? tool.sections.some((s) => s.tool.key === line.key && s.tool.configured)
    : tool.configured;
}

/** Whether how email stands was asked for and nobody has answered yet. */
function emailPending(model: Model | null): boolean {
  const email = model?.email;
  return email !== undefined && email.status === null && !email.unread;
}

export function Landing({
  model,
  services,
  note,
}: {
  model: Model | null;
  services: BuiltInService[];
  /** What a reader without Admin is told about the apps. */
  note: ReactNode;
}) {
  const now = useNow();
  // IN THE LIST'S OWN ORDER, so a card stands where its line does.
  const lines = [
    ...SHOWN.flatMap((g) => g.lines),
    ...moduleLines(model?.tools.map((t) => t.entry) ?? []),
  ].filter((l) => active(l, model, services));
  const facts = homeFacts(
    lines.map((l): InUse =>
      l.kind === "service" || l.kind === "email"
        ? "service"
        : l.kind === "product"
          ? "product"
          : "app",
    ),
    model !== null,
  );
  return (
    <div className="int-landing">
      {model ? <Attention model={model} /> : note}
      {!facts.empty ? (
        <Section
          spacing="tight"
          title={
            <>
              In use <Count value={facts.inUse} />
            </>
          }
        >
          <TileGrid as="ul" columns={2}>
            {lines.map((line) => (
              <Card key={line.key} line={line} model={model} services={services} now={now} />
            ))}
          </TileGrid>
          {facts.hint && <p className="t-caption">{facts.hint}</p>}
        </Section>
      ) : emailPending(model) ? (
        <Skeleton variant="text" rows={3} label="Reading what is in use" />
      ) : (
        <EmptyState
          size="compact"
          icon={<PlugGlyph size={32} />}
          title="Nothing is in use yet"
          description={
            model
              ? "Add an integration to see what it does for your agents."
              : "Choose an app or a Crewlet service from the list to see what it does for your agents."
          }
        />
      )}
      {model && model.tools.some((t) => t.configured) && <Activity model={model} now={now} />}
      {model?.base && (
        <footer className="int-landing-foot">
          <EngineAddress value={model.base.value} loopback={model.base.loopback} />
        </footer>
      )}
    </div>
  );
}

/**
 * What needs a look, each with its one fix, or one line saying nothing does.
 * WHAT A PERSON OWES and nothing else: an issue the engine or the app is
 * already working through is said on the app's page.
 */
function Attention({ model }: { model: Model }) {
  const owed = model.tools.flatMap((t) =>
    t.issues.filter((i) => i.owner === "you").map((issue) => ({ tool: t, issue })),
  );
  const email = model.email ? emailOwes(model.email) : "";
  if (owed.length === 0 && !email) {
    if (!model.tools.some((t) => t.configured)) return null;
    // NOTHING WAITS ONLY ONCE EMAIL HAS SAID SO TOO.
    return emailPending(model) ? (
      <Skeleton variant="text" rows={1} label="Checking what needs a look" />
    ) : (
      <StatusDot tone="success" wrap>
        All good. Every connected app is working, and nothing is waiting on you.
      </StatusDot>
    );
  }
  return (
    <Section spacing="tight" title="Needs a look">
      <div className="int-issues">
        {owed.map(({ tool, issue }, at) => (
          <IssueRow
            key={`${tool.entry.key}:${issue.key}:${at}`}
            tool={tool}
            issue={issue}
            go={pageOf(tool.entry.key, issue.fix?.intent)}
            showTool
          />
        ))}
        {email && (
          <div className="int-issue">
            <IconTile size="md" tone="neutral" className="int-issue-mark">
              <EmailMark size="md" />
            </IconTile>
            <div className="int-issue-text">
              <span className="int-issue-problem">{email}</span>
            </div>
            <span className="int-issue-act">
              <ButtonLink size="small" variant="secondary" href={pageOf(EMAIL)}>
                Open {EMAIL_NAME}
              </ButtonLink>
            </span>
          </div>
        )}
      </div>
    </Section>
  );
}

/** One active item, compact: its mark, name, state and figure on one line, and its action. */
function Card({
  line,
  model,
  services,
  now,
}: {
  line: Line;
  model: Model | null;
  services: BuiltInService[];
  now: number;
}) {
  if (line.kind === "service") {
    const s = services.find((x) => x.key === line.key)!;
    return (
      <CatalogTile
        as="li"
        density="compact"
        mark={<ServiceMark service={s} size={MARK} />}
        title={
          <a className="int-tile-link" href={pageOf(s.key)}>
            {s.name}
          </a>
        }
        status={serviceStatus(s)}
        description={s.sentence}
        action={
          <ButtonLink
            size="small"
            variant="secondary"
            href={pageOf(s.key)}
            aria-label={actionName("Open", s.name)}
          >
            Open
          </ButtonLink>
        }
      />
    );
  }
  if (line.kind === "email") {
    return (
      <CatalogTile
        as="li"
        density="compact"
        mark={<EmailMark size={MARK} />}
        title={
          <a className="int-tile-link" href={pageOf(line.key)}>
            {EMAIL_NAME}
          </a>
        }
        status={standingWords(model!.email!) ?? undefined}
        description={EMAIL_LINE}
        action={
          <ButtonLink
            size="small"
            variant="secondary"
            href={pageOf(line.key)}
            aria-label={actionName("Open", EMAIL_NAME)}
          >
            Open
          </ButtonLink>
        }
      />
    );
  }
  const entry = entryOf(line)!;
  const tool = model!.byKey.get(entry.key)!;
  const words = BUCKET_WORDS[tool.bucket];
  const figure = figureOf(tool, model!, now);
  const fix = tool.issues.find((i) => i.owner === "you" && i.fix)?.fix;
  const name = line.kind === "product" ? line.name : entry.name;
  return (
    <CatalogTile
      as="li"
      density="compact"
      mark={<EntryMark entry={entry} size={MARK} />}
      title={
        <a className="int-tile-link" href={pageOf(line.key)}>
          {name}
        </a>
      }
      status={words}
      description={entry.description}
      {...(figure ? { meta: figure } : {})}
      action={
        <ButtonLink
          size="small"
          variant="secondary"
          href={pageOf(line.key, fix?.intent)}
          aria-label={actionName(fix ? fix.label : "Open", name)}
        >
          {fix ? fix.label : "Open"}
        </ButtonLink>
      }
    />
  );
}

/** The figure an app is read by: its agents, or its newest delivery. */
function figureOf(tool: Tool, model: Model, now: number): string {
  if (tool.seats.length > 0) {
    const ready = tool.seats.filter((s) => s.status === "ready").length;
    return `${ready} of ${plural(tool.seats.length, "agent")} ready`;
  }
  if (!model.trafficKnown) return "";
  const last = lastDelivery(tool, model.rows);
  return last ? `Last delivery ${ago(last, now)}` : "Nothing delivered yet";
}

/** One line of the activity: a delivery, or an app's latest pass. */
interface Happening {
  key: string;
  at: string;
  entry: Entry;
  what: string;
}

/**
 * What happened across the connected apps, newest first: the deliveries the
 * event log holds and each app's latest reconcile pass, each opening its app.
 */
function Activity({ model, now }: { model: Model; now: number }) {
  const deliveries = useQuery(
    "events",
    { category: "webhook", limit: ACTIVITY_LINES },
    { pollMs: 60_000, refetchOnFocus: true },
  );
  const lines = useMemo<Happening[]>(() => {
    const out: Happening[] = [];
    for (const e of deliveries.data?.events ?? []) {
      const entry = toolFor(model, e.source)?.entry;
      if (!entry) continue;
      out.push({
        key: `delivery:${e.id}`,
        at: e.timestamp,
        entry,
        what: `sent ${deliveryEvent(e.type)}${e.summary ? `: ${e.summary}` : ""}`,
      });
    }
    for (const t of model.tools.filter((x) => x.configured)) {
      for (const s of t.entry.surfaces) {
        const r = model.rows.get(s.key)?.reconcile;
        if (!r?.last_attempt_at) continue;
        const label = r.phase_label || r.phase.replace(/_/g, " ");
        out.push({
          key: `pass:${s.key}`,
          at: r.last_attempt_at,
          entry: t.entry,
          what: `checked by Crewlet${t.entry.surfaces.length > 1 ? ` (${s.name})` : ""}: ${label.toLowerCase()}`,
        });
      }
    }
    return out.sort((a, b) => (a.at < b.at ? 1 : a.at > b.at ? -1 : 0)).slice(0, ACTIVITY_LINES);
  }, [deliveries.data, model]);

  return (
    <Section spacing="tight" title="Recent activity">
      {lines.length > 0 ? (
        <ul className="int-feed">
          {lines.map((l) => (
            <FeedRow
              key={l.key}
              mark={<EntryMark entry={l.entry} size="sm" />}
              href={pageOf(l.entry.key)}
              who={l.entry.name}
              what={l.what}
              at={l.at}
              now={now}
            />
          ))}
        </ul>
      ) : (
        <p className="t-caption">
          {deliveries.loading
            ? "Reading the activity"
            : "Nothing has arrived from a connected app yet."}
        </p>
      )}
    </Section>
  );
}
