/** The mark of an app, wherever one stands: its vendor's own, or the logo of the module that connects it. */

import { VendorMark } from "@crewlethq/icons";
import { cssLength, PlugGlyph, type GlyphSize } from "@crewlethq/icons/glyphs";
import type { LinkedApp } from "~/lib/codeHosts.ts";

/**
 * A module's logo, a plug where it has none. ALWAYS THROUGH AN IMAGE, whose
 * document runs no script and loads nothing: the file is its author's, and put
 * into the page it would be the page's own. Decoration, unless a `title` says
 * whose it is where no name stands beside it.
 */
export function ModuleLogo({
  logo,
  size,
  title,
}: {
  logo: string;
  size: GlyphSize;
  title?: string;
}) {
  if (!logo) return <PlugGlyph size={size} aria-hidden />;
  const square = cssLength(size);
  return (
    <img
      className="module-logo"
      // A `#` would end the picture and start a fragment, and encodeURI leaves it.
      src={`data:image/svg+xml,${encodeURI(logo).replaceAll("#", "%23")}`}
      style={{ width: square, height: square }}
      alt={title ?? ""}
      title={title}
    />
  );
}

/**
 * The mark of the app something belongs to (`lib/codeHosts.ts`). Without a
 * size it fills the place it stands in, as the square before a reference in a
 * sentence (`InlineRef`). Decoration: the app's name is said beside it.
 */
export function AppMark({ app, size = "100%" }: { app: LinkedApp; size?: GlyphSize }) {
  return app.vendor === null ? (
    <ModuleLogo logo={app.logo} size={size} />
  ) : (
    <VendorMark vendor={app.vendor} size={size} data-vendor={app.vendor} />
  );
}
