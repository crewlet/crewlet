/**
 * How each widget draws, the same in view and in edit: a contributed widget
 * is its section's own component, a layout widget is the design system's own
 * primitive.
 */

import type { ReactNode } from "react";
import { Button, Card, Divider, ErrorBoundary, Link, Note, Skeleton, Text } from "@crewlethq/ui";
import { LinkGlyph } from "@crewlethq/icons/glyphs";
import { renderMarkdown } from "~/lib/markdown.ts";
import { SERVICE_NAMES, useOrgArrived, useServicesRun, type ServicesRun } from "~/lib/services.ts";
import { useViewer } from "~/lib/viewer.ts";
import { QueryState } from "~/components/common.tsx";
import {
  WidgetCard,
  WidgetList,
  WidgetNote,
  destinationOf,
  pageOpens,
  useWidgetSized,
  widgetMissing,
} from "./kit.tsx";
import { canUse, contribName, widgetDef } from "./registry.tsx";
import { isExternal, type ContribWidget, type Leaf, type LinksWidget } from "./model.ts";

export function LeafView({ widget }: { widget: Leaf }) {
  const sized = useWidgetSized();
  switch (widget.kind) {
    case "widget":
      return <Contributed widget={widget} />;
    case "note":
      return (
        <Note
          tone={widget.tone}
          align={widget.align}
          size={widget.size}
          className={sized ? "home-block-note home-block-note--sized" : "home-block-note"}
        >
          <div className="prose md">{renderMarkdown(widget.text, { headings: "text" })}</div>
        </Note>
      );
    case "heading": {
      const centred = widget.align === "center";
      return (
        <Text
          as="h3"
          variant={widget.size === "lg" ? "display" : "heading"}
          className={
            centred ? "home-block-heading home-block-heading--center" : "home-block-heading"
          }
        >
          {widget.text || "Heading"}
        </Text>
      );
    }
    case "divider":
      return (
        <Divider
          label={widget.label || undefined}
          align={widget.align}
          className="home-block-divider"
        />
      );
    case "links":
      return <LinksCard widget={widget} />;
  }
}

/**
 * The card a contributed widget is drawn in when it cannot draw itself, under
 * the widget's own name, so the reader knows which one it stands for: a
 * sentence on why it is not drawn, or the read it waited on that failed.
 *
 * EVERY SUCH CARD KEEPS THE NAME. The failed viewer read used to draw a bare
 * card holding only the failure, so with every read failing Home was eight
 * identical red boxes and nobody could tell which widget each one was.
 */
function Unavailable({ name, children }: { name: string; children: ReactNode }) {
  return (
    <Card padding="none" className="home-card">
      <Card.Header>
        <Card.Title as="h3">{name}</Card.Title>
      </Card.Header>
      {typeof children === "string" ? <WidgetNote>{children}</WidgetNote> : children}
    </Card>
  );
}

/** No service at all: what a widget is measured against to ask whether it reads one. */
const NONE_RUN: ServicesRun = { tracker: false, knowledge: false, chat: false, code: false };

/** The card a widget holds while the board waits to learn what the company runs. */
function WidgetSkeleton() {
  return (
    <Card padding="none" className="home-card">
      <Card.Body padding="md">
        <Skeleton variant="text" rows={2} label="Checking what the company runs" />
      </Card.Body>
    </Card>
  );
}

/**
 * A widget a section offers, drawn by the section's component, or the
 * sentence that says why it is not: its section no longer offers it, the
 * company does not run the service it reads (said only while Home is edited:
 * in view the board closes up over it), the reader's access no longer opens
 * its page, or it failed to draw. A failure costs that one widget, never the
 * board.
 */
function Contributed({ widget }: { widget: ContribWidget }) {
  const viewer = useViewer();
  const runs = useServicesRun();
  const arrived = useOrgArrived();
  const def = widgetDef(widget.widget);
  if (!def)
    return (
      <Unavailable name="Unavailable widget">
        No section offers this widget any more. Remove it from Home.
      </Unavailable>
    );
  const name = contribName(widget.widget, widget.params) ?? def.label;
  // A WIDGET READING ONE OF CREWLET'S SERVICES WAITS FOR THE PROJECTION on
  // a cold load: drawn on the guess, a tracker widget on a company running
  // another tracker asked its reads and was refused before the board closed over it.
  if (!arrived && widgetMissing(def, widget.params, NONE_RUN) !== undefined) {
    return <WidgetSkeleton />;
  }
  const service = widgetMissing(def, widget.params, runs);
  if (service !== undefined) {
    return (
      <Unavailable name={name}>
        {`Hidden while this company does not run ${SERVICE_NAMES[service]}. Keep it for when ${SERVICE_NAMES[service]} is turned on, or remove it.`}
      </Unavailable>
    );
  }
  // WHO THE READER IS DECIDES WHAT A WIDGET MAY ASK, so it waits for that
  // answer: on a skeleton while it is out, and on the failed read, with its Try
  // again, where it failed. It drew nothing at all, so a failed viewer read
  // left Home a greeting over an empty board.
  if (viewer.failed !== null) {
    return (
      <Unavailable name={name}>
        <Card.Body padding="md">
          <QueryState error={viewer.failed} refusal={viewer.failedRefusal} loading={false} />
        </Card.Body>
      </Unavailable>
    );
  }
  if (viewer.loading) return <WidgetSkeleton />;
  if (!canUse(def, viewer.grants)) {
    // THE PAGE WHERE THE PAGE IS CLOSED, the widget where only what it reads
    // is: Integrations opens for every reader while its widget is an Admin's.
    const dest = destinationOf(def.from);
    const closed = dest && !pageOpens(dest, viewer.grants) ? dest.label : def.label;
    return <Unavailable name={name}>{`You no longer have access to ${closed}.`}</Unavailable>;
  }
  const { Component } = def;
  return (
    <ErrorBoundary
      resetKey={JSON.stringify(widget.params)}
      fallback={(_error, reset) => (
        <Unavailable name={name}>
          <p className="home-card-note" role="alert">
            {`${def.label} could not be drawn. `}
            <Button variant="ghost" size="small" onClick={reset}>
              Try again
            </Button>
          </p>
        </Unavailable>
      )}
    >
      <Component params={widget.params} />
    </ErrorBoundary>
  );
}

function LinksCard({ widget }: { widget: LinksWidget }) {
  return (
    <WidgetCard
      title={widget.title || "Links"}
      icon={<LinkGlyph size="sm" />}
      from="home"
      open={null}
    >
      {widget.links.length === 0 ? (
        <p className="home-card-note">No links yet. Add them in Edit Home.</p>
      ) : (
        <WidgetList variant="plain" className="home-block-links-list" rows={widget.links.length}>
          {widget.links.map((l, i) => {
            const external = isExternal(l.href);
            return (
              <li key={`${l.href}-${i}`}>
                <Link href={l.href} external={external} className="home-block-link">
                  {l.label || l.href}
                </Link>
              </li>
            );
          })}
        </WidgetList>
      )}
    </WidgetCard>
  );
}
