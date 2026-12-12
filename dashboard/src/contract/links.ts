/**
 * How the dashboard addresses a page, as the engine's backlinks read it, and
 * how it reads back an artifact's link.
 *
 * A page's link is its ID in the dashboard's own address (`#/doclet/pages/`
 * then the id), and `doclet.Links` (`internal/doclet/links.go`) is what finds
 * that address in a body to list the page as "linked from". The screen that
 * MINTS the address (the editor's "Link a page") and the grammar that READS it
 * back are two halves of one rule, held together by
 * `internal/doclet.TestTheDashboardAddressesAPageTheWayTheBacklinksReadIt`: a
 * route moved here and not there would leave every link written afterwards
 * invisible to "linked from".
 */

/** The address of a page, before its id. */
export const PAGE_ADDRESS_PREFIX = "#/doclet/pages/";

/**
 * How an artifact's link names it (ADR-0200): `<api.external_url>` and this
 * path, then its label (`artifacts.LinkPrefix`), a label being this many
 * characters of this alphabet, the id in lowercase Crockford base32
 * (`artifacts.LabelLen`, `artifacts.LabelAlphabet`). What a message's link is
 * read back by (`lib/artifacts/link.ts`). Held by
 * `internal/api/artifactsapi.TestTheDashboardReadsAnArtifactsLinkAsTheEngineSpellsIt`.
 */
export const ARTIFACT_LINK_PREFIX = "/artifact/";
export const ARTIFACT_LABEL_LENGTH = 26;
export const ARTIFACT_LABEL_ALPHABET = "0123456789abcdefghjkmnpqrstvwxyz";
