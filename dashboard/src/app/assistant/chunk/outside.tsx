/**
 * A page at an integration's vendor, as an answer offers it: the vendor's
 * mark, the page in the vendor's words, its host and path, and Open in new
 * tab. A page composed from a root and a path is marked apart from a declared
 * shortcut. Never opened in place: the page is the vendor's.
 */

import { Fragment } from "react";
import { ButtonLink, Card, IconTile, RefusalCard, Tag, Text, externalUrl } from "@crewlethq/ui";
import { VendorMark } from "@crewlethq/icons";
import { ExternalLinkGlyph, GlobeGlyph } from "@crewlethq/icons/glyphs";
import type { AssistantOpenOutsideCard } from "~/contract/assistant.ts";
import { INTEGRATION_VENDORS } from "~/lib/integrationVendors.ts";

/** The vendor's mark, or a globe for an integration this build has none for. */
function mark(integration: string) {
  const vendor = Object.hasOwn(INTEGRATION_VENDORS, integration)
    ? INTEGRATION_VENDORS[integration as keyof typeof INTEGRATION_VENDORS]
    : undefined;
  return vendor ? <VendorMark vendor={vendor} size="md" /> : <GlobeGlyph size="md" />;
}

/** An address that breaks after a `/`, each segment kept whole unless it alone is wider than the line. */
function breakable(address: string) {
  return address.split("/").map((part, i) => (
    <Fragment key={i}>
      {i > 0 && (
        <>
          /<wbr />
        </>
      )}
      <span className="outside-card-segment">{part}</span>
    </Fragment>
  ));
}

/**
 * Open in new tab sits under the address, so a long label wraps in full
 * rather than clipping. `link` false draws the page without it: a plan step
 * Crewlet works in the desktop browser offers that browser instead.
 */
export function OutsideCard({
  card,
  link = true,
}: {
  card: AssistantOpenOutsideCard;
  link?: boolean;
}) {
  const label = card.label.join(" › ");
  // THE ENGINE'S ADDRESS, CHECKED AGAIN: https, no user name, at the host shown.
  const url = externalUrl(card.url);
  if (url === null || url.protocol !== "https:" || url.host !== card.host) {
    return (
      <RefusalCard title={label} heading="You cannot open this from here.">
        The address is not the vendor's own.
      </RefusalCard>
    );
  }
  const open = (
    <ButtonLink
      size="small"
      variant="secondary"
      href={url.href}
      target="_blank"
      rel="noopener noreferrer"
      trailingIcon={<ExternalLinkGlyph size="sm" />}
    >
      Open in new tab
    </ButtonLink>
  );
  return (
    <Card as="article" variant="subtle" padding="tight" aria-label={label}>
      <Card.Header
        icon={
          <IconTile tone="neutral" size="md">
            {mark(card.integration)}
          </IconTile>
        }
        subtitle={
          <span className="outside-card-where">
            {!card.declared && (
              <Tag size="xs" appearance="quiet">
                Page at {card.host}
              </Tag>
            )}
            {/* THE HOST AND PATH, never the query: a declared query is the engine's, not a place. */}
            <Text variant="caption" tone="secondary" mono className="outside-card-address">
              {breakable(url.host + url.pathname.replace(/\/$/, ""))}
            </Text>
          </span>
        }
        subtitlePlacement="below"
      >
        <Card.Title>{label}</Card.Title>
      </Card.Header>
      {link ? <div className="outside-card-open">{open}</div> : null}
    </Card>
  );
}
