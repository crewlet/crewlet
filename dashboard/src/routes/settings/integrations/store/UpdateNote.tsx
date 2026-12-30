/** On the page of an app that a module connects: that the store has a newer version of it. */

import type { ModuleRow } from "~/contract/modules.ts";
import { mayChangeConfig } from "~/lib/useWriteAccess.ts";
import { useViewer } from "~/lib/viewer.ts";
import { storeHref, updateOf, useShelf } from "./modules.ts";

export function UpdateNote({ installed }: { installed: ModuleRow | undefined }) {
  // A FILE IS NEVER THE STORE'S, so for one nobody waits on the store's list.
  const asks = mayChangeConfig(useViewer()) && !!installed?.source;
  const listed = useShelf(asks).data?.modules.find((m) => m.name === installed?.name);
  const update = updateOf(installed, listed);
  if (!asks || !installed || !update) return null;
  return (
    <p className="t-caption">
      {installed.title} {update.version} is in the store, and {installed.version} is installed.{" "}
      <a className="prose-link" href={storeHref(installed.name)}>
        See the update
      </a>
    </p>
  );
}
