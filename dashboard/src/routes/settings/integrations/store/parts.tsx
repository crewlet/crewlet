/** What the store's pages and dialogs are drawn from. */

import { Fragment, type ReactNode } from "react";
import { Callout, CodeBlock, Disclosure, InlineCode, Section } from "@crewlethq/ui";
import {
  AtSignGlyph,
  BadgeCheckGlyph,
  BookOpenGlyph,
  CodeGlyph,
  CoinsGlyph,
  ExternalLinkGlyph,
  GitBranchGlyph,
  GitMergeGlyph,
  GlobeGlyph,
  KeyGlyph,
  ListChecksGlyph,
  LogInGlyph,
  MapGlyph,
  MessageSquareGlyph,
  MessagesSquareGlyph,
  PlugGlyph,
  ScrollTextGlyph,
  ServerGlyph,
  SquareKanbanGlyph,
  SquareTerminalGlyph,
  UsersGlyph,
  WrenchGlyph,
} from "@crewlethq/icons/glyphs";
import type { ModuleAnswer, ModuleAsks, ModuleOffer, ModuleRewording } from "~/contract/modules.ts";
import { listed } from "~/lib/format.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import { managerOf } from "~/protocol/configAnswer.ts";
import { snippetOf } from "./modules.ts";

const OWNED: Readonly<Record<string, string>> = { domain: "domains", hostname: "host names" };

function Row({
  glyph,
  title,
  within,
  children,
}: {
  glyph: ReactNode;
  title: string;
  /** Under a product's own heading. */
  within: boolean;
  children: ReactNode;
}) {
  const Title = within ? "h4" : "h3";
  return (
    <li className="int-asks-row">
      {glyph}
      <div>
        <Title className="int-asks-title">{title}</Title>
        {children}
      </div>
    </li>
  );
}

/**
 * What a module asks for, and each of its products once it is connected.
 * EVERY LINE IS SHOWN, however many: this is what a person agrees to. `also` is
 * an update, whose rows are only what is new.
 */
export function Asks({ asks, also = false }: { asks: ModuleAsks; also?: boolean }) {
  return (
    <div className="int-asks-all">
      <Rows asks={asks} also={also} />
      {asks.products.map((p) => (
        <section key={p.name} className="int-asks-product">
          <h3 className="t-label">Once you connect {p.title}</h3>
          <Rows asks={p.asks} also={also} within />
        </section>
      ))}
    </div>
  );
}

/** What one of them asks for, a row a kind and nothing for a kind it has none of. */
function Rows({
  asks,
  also,
  within = false,
}: {
  asks: ModuleAsks;
  also: boolean;
  within?: boolean;
}) {
  const title = (words: string) =>
    also ? `Also ${words.charAt(0).toLowerCase()}${words.slice(1)}` : words;
  const told = asks.events;
  const files = asks.jobs.includes("code_files");
  return (
    <ul className="int-asks">
      {asks.hosts.length > 0 && (
        <Row within={within} glyph={<GlobeGlyph size="sm" aria-hidden />} title={title("Talks to")}>
          {asks.hosts.map((host) => (
            <p key={host}>
              <InlineCode>{host}</InlineCode>
            </p>
          ))}
        </Row>
      )}
      {asks.links.length > 0 && (
        <Row
          within={within}
          glyph={<ExternalLinkGlyph size="sm" aria-hidden />}
          title={title("Links you to pages at")}
        >
          {asks.links.map((host) => (
            <p key={host}>
              <InlineCode>{host}</InlineCode>
            </p>
          ))}
          <p>Ask Crewlet may work on these sites in your browser, once you start it.</p>
        </Row>
      )}
      {asks.program && (
        <Row
          within={within}
          glyph={<CodeGlyph size="sm" aria-hidden />}
          title={title("Runs a program of its own")}
        >
          <p>
            On your machines, where it sees no files and none of your secrets. It reaches nothing
            but the hosts this integration talks to.
          </p>
        </Row>
      )}
      {asks.accounts && (
        <Row
          within={within}
          glyph={<UsersGlyph size="sm" aria-hidden />}
          title={title("Makes accounts for your agents")}
        >
          <p>
            One for each agent you turn on. It changes what an account may do as you choose here,
            and turns it off or deletes it with the agent.
          </p>
          {asks.permissions.length > 0 && (
            <p>You choose for each: {asks.permissions.map((p) => p.label).join(", ")}.</p>
          )}
        </Row>
      )}
      {asks.ends && (
        <Row
          within={within}
          glyph={<KeyGlyph size="sm" aria-hidden />}
          title={title("Ends what an agent signs in with")}
        >
          <p>
            When you turn the agent off or paste another, it stops working everywhere. Give each
            agent one of its own.
          </p>
        </Row>
      )}
      {asks.runs.length > 0 && (
        <Row
          within={within}
          glyph={<SquareTerminalGlyph size="sm" aria-hidden />}
          title={title("Gives you something to run there")}
        >
          {asks.runs.map((r) => (
            <p key={r.name}>{r.label}</p>
          ))}
          <p>It runs with your own rights there. You see all of it first.</p>
        </Row>
      )}
      {asks.trips.length > 0 && (
        <Row
          within={within}
          glyph={<BadgeCheckGlyph size="sm" aria-hidden />}
          title={title("Sends you there to approve")}
        >
          {asks.trips.map((t) => (
            <p key={t.name}>{t.label}</p>
          ))}
        </Row>
      )}
      {asks.jobs.includes("chat") && (
        <Row
          within={within}
          glyph={<MessagesSquareGlyph size="sm" aria-hidden />}
          title={title("Becomes your company's chat")}
        >
          <p>
            Your people and your agents talk with each other there, in place of Crewlet&apos;s own
            chat, and it can show there that an agent works.
          </p>
        </Row>
      )}
      {asks.jobs.includes("chat_thread") && (
        <Row
          within={within}
          glyph={<ScrollTextGlyph size="sm" aria-hidden />}
          title={title("Reads threads for your agents")}
        >
          <p>
            An agent is shown what was said before in a thread it answers in. It takes the
            program&apos;s word for what that was, and who said it.
          </p>
        </Row>
      )}
      {asks.jobs.includes("code_host") && (
        <Row
          within={within}
          glyph={<GitMergeGlyph size="sm" aria-hidden />}
          title={title("Answers for your company's code")}
        >
          <p>
            Crewlet reads your repositories, changes and checks through it, as your agents. What it
            says decides whether a merge or a deployment they ask for can go ahead, and the merge is
            made through it.
          </p>
        </Row>
      )}
      {asks.jobs.includes("tracker") && (
        <Row
          within={within}
          glyph={<SquareKanbanGlyph size="sm" aria-hidden />}
          title={title("Can keep your company's work")}
        >
          <p>
            You choose it as your work tracker, in place of Worklet. Until you do, your agents have
            its tools and nothing else changes.
          </p>
        </Row>
      )}
      {asks.jobs.includes("knowledge") && (
        <Row
          within={within}
          glyph={<BookOpenGlyph size="sm" aria-hidden />}
          title={title("Can hold your company's pages")}
        >
          <p>
            You choose it as your knowledge base, in place of Doclet. Your agents then search it
            through its program, and can get tool skills from a space there. Until you do, they have
            its tools and nothing else changes.
          </p>
        </Row>
      )}
      {asks.servers.length > 0 && (
        <Row
          within={within}
          glyph={<ServerGlyph size="sm" aria-hidden />}
          title={title("Connects agents to")}
        >
          {asks.servers.map((name) => (
            <p key={name}>
              <InlineCode close=",">{name}</InlineCode> whose tools its maker can change
            </p>
          ))}
        </Row>
      )}
      {asks.secrets.length > 0 && (
        <Row within={within} glyph={<KeyGlyph size="sm" aria-hidden />} title={title("Keeps")}>
          {asks.secrets.map((s) => (
            <p key={`${s.agents}:${s.name}`}>
              {s.label}, {s.agents ? "one for each agent" : "one for the company"}
            </p>
          ))}
        </Row>
      )}
      {asks.sign_in && (
        <Row
          within={within}
          glyph={<LogInGlyph size="sm" aria-hidden />}
          title={title("Has one of you sign in for the company")}
        >
          <p>{asks.sign_in.label}</p>
          {asks.sign_in.scopes.length > 0 && (
            <p>
              It allows{" "}
              {asks.sign_in.scopes.map((scope, i) => (
                <Fragment key={scope}>
                  {i > 0 && ", "}
                  <InlineCode>{scope}</InlineCode>
                </Fragment>
              ))}
            </p>
          )}
          <p>What is done there with it is done as that person.</p>
        </Row>
      )}
      {asks.people && (
        <Row
          within={within}
          glyph={<AtSignGlyph size="sm" aria-hidden />}
          title={title("Asks each of your people for")}
        >
          <p>{asks.people.label}</p>
          {asks.people.mention && (
            <p>
              Your agents name them there as <InlineCode>{asks.people.mention}</InlineCode>
            </p>
          )}
        </Row>
      )}
      {asks.box.length > 0 && (
        <Row
          within={within}
          glyph={<PlugGlyph size="sm" aria-hidden />}
          title={title("Puts in each agent's box")}
        >
          {asks.box.map((name) => (
            <p key={name}>
              <InlineCode>{name}</InlineCode>
            </p>
          ))}
        </Row>
      )}
      {asks.git.length > 0 && (
        <Row
          within={within}
          glyph={<GitBranchGlyph size="sm" aria-hidden />}
          title={title("Signs each agent's git in to")}
        >
          {asks.git.map((host) => (
            <p key={host}>
              <InlineCode>{host}</InlineCode>
            </p>
          ))}
          <p>In the agent's box, with its own credential.</p>
        </Row>
      )}
      {asks.tools.length > 0 && (
        <Row
          within={within}
          glyph={<WrenchGlyph size="sm" aria-hidden />}
          title={title("Lets agents")}
        >
          {asks.tools.map((t) => (
            <p key={t.name}>
              {t.about} {t.writes && <span className="t-caption">Makes changes.</span>}{" "}
              {t.asks && (
                <span className="t-caption">
                  {t.asks === "each"
                    ? "An administrator allows each call."
                    : "Its program says which calls an administrator allows first."}
                </span>
              )}{" "}
              {t.from && <span className="t-caption">Only from the access {t.from} up.</span>}
            </p>
          ))}
        </Row>
      )}
      {asks.spend && (
        <Row
          within={within}
          glyph={<CoinsGlyph size="sm" aria-hidden />}
          title={title("Lets agents ask to spend money")}
        >
          <p>
            An administrator allows each call that does, within the two caps you set for each
            account: for one change, and for a day. An account without them spends nothing.
          </p>
          {asks.spend.note && <p>{asks.spend.note}</p>}
        </Row>
      )}
      {asks.checks.length > 0 && (
        <Row
          within={within}
          glyph={<ListChecksGlyph size="sm" aria-hidden />}
          title={title("Lets plans and watches check")}
        >
          {asks.checks.map((c) => (
            <p key={c.name}>{c.about}</p>
          ))}
        </Row>
      )}
      {(asks.atlas.length + asks.owns.length > 0 || files) && (
        <Row
          within={within}
          glyph={<MapGlyph size="sm" aria-hidden />}
          title={title("Adds to your atlas")}
        >
          {asks.atlas.map((part) => (
            <p key={part.name}>
              {part.label}, as <InlineCode>{part.as}</InlineCode>
            </p>
          ))}
          {files && <p>What your repositories' deploy and dependency files say</p>}
          {asks.owns.length > 0 && (
            <p>
              It says which {listed(asks.owns.map((kind) => OWNED[kind] ?? kind))} are yours. A
              check can open their public addresses.
            </p>
          )}
        </Row>
      )}
      {told.length > 0 && (
        <Row
          within={within}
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
  return Object.values(asks).every((asked) => (Array.isArray(asked) ? asked.length === 0 : !asked));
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

/** A module from an address or a file: nobody put it in the store's list. */
export function Unlisted() {
  return (
    <Callout variant="warning">
      It isn&apos;t in the store, so Crewlet can&apos;t say who made it. Add it only if you know.
    </Callout>
  );
}
