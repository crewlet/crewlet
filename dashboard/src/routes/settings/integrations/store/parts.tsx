/** What the store's pages and dialogs are drawn from. */

import type { ReactNode } from "react";
import { Callout, CodeBlock, Disclosure, InlineCode, Section } from "@crewlethq/ui";
import {
  GlobeGlyph,
  KeyGlyph,
  MessageSquareGlyph,
  PlugGlyph,
  ServerGlyph,
  WrenchGlyph,
} from "@crewlethq/icons/glyphs";
import type { ModuleAnswer, ModuleAsks, ModuleOffer, ModuleRewording } from "~/contract/modules.ts";
import { listed } from "~/lib/format.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import { managerOf } from "~/protocol/configAnswer.ts";
import { snippetOf } from "./modules.ts";

/**
 * A module's logo. ALWAYS THROUGH AN IMAGE, whose document runs no script and
 * loads nothing: the file is its author's, and put into the page it would be
 * the page's own.
 */
export function ModuleLogo({ logo, size }: { logo: string; size: number }) {
  if (!logo) return <PlugGlyph size={size} aria-hidden />;
  return (
    <img
      className="int-module-logo"
      // A `#` would end the picture and start a fragment, and encodeURI leaves it.
      src={`data:image/svg+xml,${encodeURI(logo).replaceAll("#", "%23")}`}
      width={size}
      height={size}
      alt=""
    />
  );
}

function Row({ glyph, title, children }: { glyph: ReactNode; title: string; children: ReactNode }) {
  return (
    <li className="int-asks-row">
      {glyph}
      <div>
        <h3 className="int-asks-title">{title}</h3>
        {children}
      </div>
    </li>
  );
}

/**
 * What a module asks for, a row a kind and nothing for a kind it has none of.
 * EVERY LINE IS SHOWN, however many: this is what a person agrees to. `also` is
 * an update, whose rows are only what is new.
 */
export function Asks({ asks, also = false }: { asks: ModuleAsks; also?: boolean }) {
  const title = (words: string) =>
    also ? `Also ${words.charAt(0).toLowerCase()}${words.slice(1)}` : words;
  const told = asks.events;
  return (
    <ul className="int-asks">
      {asks.hosts.length > 0 && (
        <Row glyph={<GlobeGlyph size="sm" aria-hidden />} title={title("Talks to")}>
          {asks.hosts.map((host) => (
            <p key={host}>
              <InlineCode>{host}</InlineCode>
            </p>
          ))}
        </Row>
      )}
      {asks.servers.length > 0 && (
        <Row glyph={<ServerGlyph size="sm" aria-hidden />} title={title("Connects agents to")}>
          {asks.servers.map((name) => (
            <p key={name}>
              <InlineCode close=",">{name}</InlineCode> whose tools its maker can change
            </p>
          ))}
        </Row>
      )}
      {asks.secrets.length > 0 && (
        <Row glyph={<KeyGlyph size="sm" aria-hidden />} title={title("Keeps")}>
          {asks.secrets.map((s) => (
            <p key={`${s.agents}:${s.name}`}>
              {s.label}, {s.agents ? "one for each agent" : "one for the company"}
            </p>
          ))}
        </Row>
      )}
      {asks.box.length > 0 && (
        <Row glyph={<PlugGlyph size="sm" aria-hidden />} title={title("Puts in each agent's box")}>
          {asks.box.map((name) => (
            <p key={name}>
              <InlineCode>{name}</InlineCode>
            </p>
          ))}
        </Row>
      )}
      {asks.tools.length > 0 && (
        <Row glyph={<WrenchGlyph size="sm" aria-hidden />} title={title("Lets agents")}>
          {asks.tools.map((t) => (
            <p key={t.name}>
              {t.about} {t.writes && <span className="t-caption">Makes changes.</span>}
            </p>
          ))}
        </Row>
      )}
      {told.length > 0 && (
        <Row
          glyph={<MessageSquareGlyph size="sm" aria-hidden />}
          title={title("Tells your agents")}
        >
          {told.map((e) => (
            <p key={e.wakes.join()}>{said([e.did, ...e.told])}</p>
          ))}
        </Row>
      )}
    </ul>
  );
}

const said = (words: readonly string[]) => words.map((w) => `“${w}”`).join(" ");

export function asksNothing(asks: ModuleAsks): boolean {
  return Object.values(asks).every((list) => list.length === 0);
}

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
  const names = (answers: readonly ModuleAnswer[]) =>
    listed(
      answers.map((a) =>
        a.agent ? `${a.label} for ${byHandle.get(a.agent)?.name ?? a.agent}` : a.label,
      ),
    );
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

/** A module from an address or a file: nobody put it in the store's list. */
export function Unlisted() {
  return (
    <Callout variant="warning">
      It isn&apos;t in the store, so Crewlet can&apos;t say who made it. Add it only if you know.
    </Callout>
  );
}
