/** What the store's pages and dialogs are drawn from. */

import { Callout, CodeBlock, Disclosure, Section } from "@crewlethq/ui";
import type { ModuleAnswer, ModuleOffer, ModuleRewording } from "~/contract/modules.ts";
import { listed } from "~/lib/format.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import { managerOf } from "~/protocol/configAnswer.ts";
import { said } from "./Asks.tsx";
import { snippetOf } from "./modules.ts";

/** What an update says in other words, folded: it is shown and not asked about. */
export function Reworded({ words }: { words: readonly ModuleRewording[] }) {
  if (words.length === 0) return null;
  return (
    <Disclosure title="Words that changed" count={words.length} size="compact">
      <ul className="int-reworded">
        {words.map((w) => (
          <li key={w.of}>
            <p>
              <span className="t-caption">Before</span> {said(w.was)}
            </p>
            <p>
              <span className="t-caption">Now</span> {said(w.now)}
            </p>
          </li>
        ))}
      </ul>
    </Disclosure>
  );
}

/** What becomes of the answers to a module's form: those that go, and those it now needs. */
export function Answers({ offer: { module: m, stale, needed } }: { offer: ModuleOffer }) {
  const { byHandle } = useOrgIndex();
  // ONCE EACH, whichever of its connections has given it.
  const names = (answers: readonly ModuleAnswer[]) =>
    listed([
      ...new Set(
        answers.map((a) =>
          a.agent ? `${a.label} for ${byHandle.get(a.agent)?.name ?? a.agent}` : a.label,
        ),
      ),
    ]);
  return (
    <>
      {stale.length > 0 && (
        <p>
          It no longer asks for {names(stale)}.{" "}
          {stale.length === 1 ? "That answer is" : "Those answers are"} removed.
        </p>
      )}
      {needed.length > 0 && (
        <p>
          It needs {names(needed)} filled in. Until then, {m.title} doesn&apos;t work.
        </p>
      )}
    </>
  );
}

/** What to add where a tool holds the company's settings, in place of Install. */
export function Managed({
  by,
  module,
  update = false,
}: {
  by: readonly string[];
  module: { name: string; source: string; version: string; digest: string };
  update?: boolean;
}) {
  const manager = managerOf(by);
  return (
    <Section spacing="tight" title={`${update ? "Update" : "Install"} it from ${manager}`}>
      <p>This company&apos;s settings are managed by {manager}, so the module is named there.</p>
      <CodeBlock code={snippetOf(module)} language="yaml" copyPlacement="corner" />
    </Section>
  );
}

/** A package whose maker the store doesn't name: it isn't on the list, or this node has none. */
export function Unlisted({ unread }: { unread: boolean }) {
  return (
    <Callout variant="warning">
      {unread
        ? "This node can't read the store's list now, so Crewlet can't say who made it."
        : "It isn't in the store, so Crewlet can't say who made it."}{" "}
      Add it only if you know.
    </Callout>
  );
}
