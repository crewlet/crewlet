/** The logo of a module in the store, read once it is on screen. */

import { useState } from "react";
import { cssLength, type GlyphSize } from "@crewlethq/icons/glyphs";
import { ModuleLogo } from "~/components/AppMark.tsx";
import type { StoreLogo, StoreModule } from "~/contract/modules.ts";
import { useOnScreen } from "~/lib/useOnScreen.ts";
import { useRest } from "~/lib/useRest.ts";
import { rest } from "~/protocol/rest.ts";

/** Every logo read since the page was loaded, by the digest that says what is in it. */
const read = new Map<string, string>();

export function StoreMark({
  module,
  size,
}: {
  module: Pick<StoreModule, "name" | "logo">;
  size: GlyphSize;
}) {
  const [place, setPlace] = useState<HTMLElement | null>(null);
  const onScreen = useOnScreen(place);
  // ONCE SEEN IT IS READ TO THE END, though it was scrolled past meanwhile.
  const [seen, setSeen] = useState(false);
  if (onScreen && !seen) setSeen(true);
  const had = read.get(module.logo);
  const { data, error } = useRest(
    seen && had === undefined ? `store-logo:${module.logo}` : null,
    async (signal) => {
      const path = `/modules/store/${encodeURIComponent(module.name)}/logo`;
      const { logo } = (await rest.get(path, signal)) as StoreLogo;
      read.set(module.logo, logo);
      return logo;
    },
    { refetchOnReconnect: "unreached" },
  );
  const logo = had ?? data ?? undefined;
  if (logo !== undefined || error) return <ModuleLogo logo={logo ?? ""} size={size} />;
  const square = cssLength(size);
  return <span ref={setPlace} className="module-logo" style={{ width: square, height: square }} />;
}
