/** The logo of a module in the Hub, read once it is on screen. */

import { useState } from "react";
import { cssLength, type GlyphSize } from "@crewlethq/icons/glyphs";
import { ModuleLogo } from "~/components/AppMark.tsx";
import type { CatalogLogo, CatalogModule } from "~/contract/modules.ts";
import { useOnScreen } from "~/lib/useOnScreen.ts";
import { useRest } from "~/lib/useRest.ts";
import { pathSegment, rest } from "~/protocol/rest.ts";

/** Every logo read since the page was loaded, by the digest that says what is in it. */
const read = new Map<string, string>();

export function HubMark({
  module,
  size,
}: {
  module: Pick<CatalogModule, "name" | "logo">;
  size: GlyphSize;
}) {
  const [place, setPlace] = useState<HTMLElement | null>(null);
  const onScreen = useOnScreen(place);
  // ONCE SEEN IT IS READ TO THE END, though it was scrolled past meanwhile.
  const [seen, setSeen] = useState(false);
  if (onScreen && !seen) setSeen(true);
  const had = read.get(module.logo);
  const { data, error } = useRest(
    seen && had === undefined ? `catalog-logo:${module.logo}` : null,
    async (signal) => {
      const { digest, logo } = (await rest.get(
        `/modules/catalog/${pathSegment(module.name)}/logo`,
        signal,
      )) as CatalogLogo;
      // KEPT AS WHAT IT IS: the node that answered may have a newer list than this page.
      read.set(digest, logo);
      return logo;
    },
    { refetchOnReconnect: "unreached" },
  );
  const logo = had ?? data ?? undefined;
  if (logo !== undefined || error) return <ModuleLogo logo={logo ?? ""} size={size} />;
  const square = cssLength(size);
  return <span ref={setPlace} className="module-logo" style={{ width: square, height: square }} />;
}
