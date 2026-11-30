/**
 * A page at an integration's vendor, as an answer offers it: the vendor's
 * mark, the page in the vendor's words, its host, and Open in new tab. Never
 * opened in place: the page is the vendor's, not this dashboard's.
 */

import { ButtonLink, Card, IconTile, RefusalCard, Text, externalUrl } from "@crewlethq/ui";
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

/** `stacked` puts Open in new tab under the title, for a column too narrow to hold both. */
export function OutsideCard({
  card,
  stacked = false,
}: {
  card: AssistantOpenOutsideCard;
  stacked?: boolean;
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
          <Text variant="caption" tone="secondary" mono>
            {card.host}
          </Text>
        }
        subtitlePlacement="below"
        actions={stacked ? undefined : open}
      >
        <Card.Title>{label}</Card.Title>
      </Card.Header>
      {stacked && <div className="outside-card-open">{open}</div>}
    </Card>
  );
}
