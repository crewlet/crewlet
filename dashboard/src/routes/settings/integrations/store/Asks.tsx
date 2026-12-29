/**
 * What a module asks for: a line for each kind of thing, which opens to all
 * there is of it.
 *
 * A PERSON AGREES TO THIS, so the lines together are short enough to be read, and
 * nothing is left out: what a line doesn't say stands under it.
 */

import { Fragment, type ReactNode } from "react";
import { Disclosure, InlineCode } from "@crewlethq/ui";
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
import type { ModuleAsks, ModuleJob, ModuleTool } from "~/contract/modules.ts";
import { listed, plural } from "~/lib/format.ts";

/** How many names a line gives before it only counts the rest. */
const NAMED = 4;

const OWNED: Readonly<Record<string, string>> = { domain: "domains", hostname: "host names" };

/** Quotes each of somebody's sentences. */
export const said = (words: readonly string[]) => words.map((w) => `“${w}”`).join(" ");

const kinds = (n: number) => plural(n, "kind of event", "kinds of event");

export function asksNothing(asks: ModuleAsks): boolean {
  return Object.values(asks).every((asked) => (Array.isArray(asked) ? asked.length === 0 : !asked));
}

/** A host, or the address somebody types, which has no name yet: the form's own word for it. */
function Host({ name }: { name: string }) {
  const typed = /^<([^<>]+)>$/.exec(name)?.[1];
  return typed ? `the address you give as ${typed}` : <InlineCode>{name}</InlineCode>;
}

const host = (name: string) => <Host name={name} />;
const code = (name: string) => <InlineCode>{name}</InlineCode>;

/** The first of some names, in a sentence. */
function Some({ of, draw }: { of: readonly string[]; draw: (name: string) => ReactNode }) {
  const parts = of.slice(0, NAMED).map(draw);
  if (of.length > NAMED) parts.push(`${(of.length - NAMED).toLocaleString()} more`);
  return parts.map((part, i) => (
    <Fragment key={i}>
      {i > 0 && (i < parts.length - 1 ? ", " : parts.length < 3 ? " and " : ", and ")}
      {part}
    </Fragment>
  ));
}

/** Every one of them, one below the other. */
function All({ of, draw }: { of: readonly string[]; draw: (name: string) => ReactNode }) {
  return (
    <ul className="int-asks-all">
      {of.map((name) => (
        <li key={name}>{draw(name)}</li>
      ))}
    </ul>
  );
}

/**
 * The author's words that agents read, which a person opens by themselves: they
 * are written for a model, and say nothing of what the module may do.
 */
function ForAgents({ children }: { children: ReactNode }) {
  return (
    <Disclosure title="What agents are told" size="compact" flush headingLevel="none">
      {children}
    </Disclosure>
  );
}

function Tool({ tool: t }: { tool: ModuleTool }) {
  const limits = [
    t.writes && "Makes changes.",
    t.asks === "each" && "An administrator allows each call.",
    t.asks === "some" && "Its program says which calls an administrator allows first.",
    t.from && `Only from the access ${t.from} up.`,
  ].filter(Boolean);
  return (
    <>
      <InlineCode>{t.name}</InlineCode>
      {limits.length > 0 && <span className="t-caption"> {limits.join(" ")}</span>}
    </>
  );
}

/** Tools or checks: their names, and what agents read of them. */
function Named<T extends { name: string; about: string }>({
  of,
  draw,
}: {
  of: readonly T[];
  draw: (one: T) => ReactNode;
}) {
  return (
    <>
      <ul className="int-asks-names">
        {of.map((one) => (
          <li key={one.name}>{draw(one)}</li>
        ))}
      </ul>
      <ForAgents>
        <ul className="int-asks-names">
          {of.map((one) => (
            <li key={one.name}>
              <InlineCode>{one.name}</InlineCode> {one.about}
            </li>
          ))}
        </ul>
      </ForAgents>
    </>
  );
}

interface Line {
  key: string;
  glyph: ReactNode;
  /** What it says when it is closed, with `names` after it. */
  says: string;
  names?: ReactNode;
  opened: ReactNode;
}

/** What the engine takes its word on, and what the company may then use it as. */
const JOBS: Readonly<
  Record<Exclude<ModuleJob, "code_files">, { glyph: ReactNode; says: string; opened: string }>
> = {
  chat: {
    glyph: <MessagesSquareGlyph size="sm" aria-hidden />,
    says: "Can be your company's chat",
    opened:
      "You choose it as your company's chat, in place of Chatlet. Until you do, an agent named in a message there answers there, and nothing else changes.",
  },
  chat_thread: {
    glyph: <ScrollTextGlyph size="sm" aria-hidden />,
    says: "Reads threads for your agents",
    opened:
      "An agent is shown what was said before in a thread it answers in. It takes the program's word for what that was, and who said it.",
  },
  code_host: {
    glyph: <GitMergeGlyph size="sm" aria-hidden />,
    says: "Can be where your company's code lives",
    opened:
      "Once you connect it, Crewlet reads your repositories, changes and checks through it, as your agents. What it says decides whether a merge or a deployment they ask for can go ahead, and the merge is made through it.",
  },
  tracker: {
    glyph: <SquareKanbanGlyph size="sm" aria-hidden />,
    says: "Can keep your company's work",
    opened:
      "You choose it as your work tracker, in place of Worklet. Until you do, your agents have its tools and nothing else changes.",
  },
  knowledge: {
    glyph: <BookOpenGlyph size="sm" aria-hidden />,
    says: "Can hold your company's pages",
    opened:
      "You choose it as your knowledge base, in place of Doclet. Your agents then search it through its program, and can get tool skills from a space there. Until you do, they have its tools and nothing else changes.",
  },
};

function toolsLine(tools: readonly ModuleTool[]): string {
  const writing = tools.filter((t) => t.writes).length;
  const all = `Gives agents ${plural(tools.length, "tool")}`;
  if (writing === 0) return `${all} that only read`;
  if (writing === tools.length) return `${all} that ${writing === 1 ? "makes" : "make"} changes`;
  return `${all}, ${writing} of which ${writing === 1 ? "makes" : "make"} changes`;
}

function secretsLine(secrets: ModuleAsks["secrets"]): string {
  const own = secrets.filter((s) => s.agents).length;
  const shared = secrets.length - own;
  const whose = [];
  if (shared > 0) whose.push(`${plural(shared, "secret")} of your company`);
  if (own > 0) whose.push(`${shared > 0 ? own : plural(own, "secret")} of each agent`);
  return `Keeps ${whose.join(" and ")}`;
}

/**
 * The lines of what `asks` holds, nothing for a kind it has none of. WHAT IT REACHES,
 * KEEPS AND DOES comes first, and what somebody does to set it up after that.
 */
function linesOf(asks: ModuleAsks, title: string): Line[] {
  const lines: Line[] = [];
  const line = (
    key: string,
    glyph: ReactNode,
    says: string,
    opened: ReactNode,
    names?: ReactNode,
  ) => lines.push({ key, glyph, says, opened, names });

  if (asks.hosts.length > 0) {
    line(
      "hosts",
      <GlobeGlyph size="sm" aria-hidden />,
      "Talks to",
      <>
        <All of={asks.hosts} draw={host} />
        <p>It sends requests nowhere else.</p>
      </>,
      <Some of={asks.hosts} draw={host} />,
    );
  }
  if (asks.secrets.length > 0) {
    line(
      "secrets",
      <KeyGlyph size="sm" aria-hidden />,
      secretsLine(asks.secrets),
      asks.secrets.map((s) => (
        <p key={`${s.agents}:${s.name}`}>
          {s.label}, {s.agents ? "one for each agent" : "one for the company"}
        </p>
      )),
    );
  }
  if (asks.program) {
    line(
      "program",
      <CodeGlyph size="sm" aria-hidden />,
      "Runs a program that sees no files and none of your secrets",
      <p>It runs on your machines, and reaches nothing but the hosts this integration talks to.</p>,
    );
  }
  if (asks.tools.length > 0) {
    line(
      "tools",
      <WrenchGlyph size="sm" aria-hidden />,
      toolsLine(asks.tools),
      <Named of={asks.tools} draw={(t) => <Tool tool={t} />} />,
    );
  }
  if (asks.servers.length > 0) {
    line(
      "servers",
      <ServerGlyph size="sm" aria-hidden />,
      `Connects agents to the tool ${asks.servers.length === 1 ? "server" : "servers"}`,
      <>
        <All of={asks.servers} draw={code} />
        <p>The tools there are their maker&apos;s, who can change them.</p>
      </>,
      <Some of={asks.servers} draw={code} />,
    );
  }
  if (asks.spend) {
    line(
      "spend",
      <CoinsGlyph size="sm" aria-hidden />,
      "Lets agents ask to spend money",
      <>
        <p>
          An administrator allows each call that does, within the two caps you set for each account:
          for one change, and for a day. An account without them spends nothing.
        </p>
        {asks.spend.note && <p>{asks.spend.note}</p>}
      </>,
    );
  }
  if (asks.events.length > 0) {
    line(
      "events",
      <MessageSquareGlyph size="sm" aria-hidden />,
      `Wakes agents for ${kinds(asks.events.length)}`,
      <>
        {asks.events.map((e) => (
          <p key={e.wakes.join()}>{e.did}</p>
        ))}
        <ForAgents>
          {asks.events.map((e) => (
            <p key={e.wakes.join()}>{said([e.did, ...e.told])}</p>
          ))}
        </ForAgents>
      </>,
    );
  }
  for (const job of asks.jobs) {
    if (job === "code_files") continue; // The atlas's line has it.
    const { glyph, says, opened } = JOBS[job];
    line(job, glyph, says, <p>{opened}</p>);
  }
  if (asks.accounts) {
    line(
      "accounts",
      <UsersGlyph size="sm" aria-hidden />,
      "Makes accounts for your agents",
      <>
        <p>
          One for each agent you turn on. It changes what an account may do as you choose here, and
          turns it off or deletes it with the agent.
        </p>
        {asks.permissions.length > 0 && <p>{chosen(asks)}</p>}
      </>,
    );
  } else if (asks.permissions.length > 0) {
    // AN UPDATE THAT ADDS ONE, to accounts it made before.
    line(
      "permissions",
      <UsersGlyph size="sm" aria-hidden />,
      `Can give agents ${plural(asks.permissions.length, "permission")} at ${title}`,
      <p>{chosen(asks)}</p>,
    );
  }
  if (asks.ends) {
    line(
      "ends",
      <KeyGlyph size="sm" aria-hidden />,
      "Ends what an agent signs in with",
      <p>
        When you turn the agent off or paste another, it stops working everywhere. Give each agent
        one of its own.
      </p>,
    );
  }
  if (asks.box.length > 0) {
    line(
      "box",
      <PlugGlyph size="sm" aria-hidden />,
      "Puts in each agent's box",
      <All of={asks.box} draw={code} />,
      <Some of={asks.box} draw={code} />,
    );
  }
  if (asks.git.length > 0) {
    line(
      "git",
      <GitBranchGlyph size="sm" aria-hidden />,
      "Signs each agent's git in to",
      <>
        <All of={asks.git} draw={host} />
        <p>In the agent&apos;s box, with its own credential.</p>
      </>,
      <Some of={asks.git} draw={host} />,
    );
  }
  if (asks.atlas.length + asks.owns.length > 0 || asks.jobs.includes("code_files")) {
    line(
      "atlas",
      <MapGlyph size="sm" aria-hidden />,
      asks.atlas.length > 0
        ? `Adds ${plural(asks.atlas.length, "kind of entry", "kinds of entry")} to your atlas`
        : "Adds to your atlas",
      <>
        {asks.atlas.map((part) => (
          <p key={part.name}>
            {part.label}, as <InlineCode>{part.as}</InlineCode>
          </p>
        ))}
        {asks.jobs.includes("code_files") && (
          <p>What your repositories&apos; deploy and dependency files say</p>
        )}
        {asks.owns.length > 0 && (
          <p>
            It says which {listed(asks.owns.map((kind) => OWNED[kind] ?? kind))} are yours. A check
            can open their public addresses.
          </p>
        )}
      </>,
    );
  }
  if (asks.checks.length > 0) {
    line(
      "checks",
      <ListChecksGlyph size="sm" aria-hidden />,
      `Lets plans and watches check ${plural(asks.checks.length, "thing")}`,
      <Named of={asks.checks} draw={(c) => <InlineCode>{c.name}</InlineCode>} />,
    );
  }
  if (asks.links.length > 0) {
    line(
      "links",
      <ExternalLinkGlyph size="sm" aria-hidden />,
      "Links you to pages at",
      <>
        <All of={asks.links} draw={host} />
        <p>Ask Crewlet may work on these sites in your browser, once you start it.</p>
      </>,
      <Some of={asks.links} draw={host} />,
    );
  }
  if (asks.sign_in) {
    line(
      "sign_in",
      <LogInGlyph size="sm" aria-hidden />,
      "Has one of you sign in for the company",
      <>
        <p>{asks.sign_in.label}</p>
        {asks.sign_in.scopes.length > 0 && (
          <>
            <p>It allows:</p>
            <All of={asks.sign_in.scopes} draw={code} />
          </>
        )}
        <p>What is done there with it is done as that person.</p>
      </>,
    );
  }
  if (asks.trips.length > 0) {
    line(
      "trips",
      <BadgeCheckGlyph size="sm" aria-hidden />,
      `Sends you to ${title} to approve each agent`,
      asks.trips.map((t) => <p key={t.name}>{t.label}</p>),
    );
  }
  if (asks.runs.length > 0) {
    line(
      "runs",
      <SquareTerminalGlyph size="sm" aria-hidden />,
      `Gives you something to run at ${title}`,
      <>
        {asks.runs.map((r) => (
          <p key={r.name}>{r.label}</p>
        ))}
        <p>It runs with your own rights there. You see all of it first.</p>
      </>,
    );
  }
  if (asks.people) {
    line(
      "people",
      <AtSignGlyph size="sm" aria-hidden />,
      `Asks each of your people for their ${asks.people.label}`,
      asks.people.mention ? (
        <p>
          Your agents name them there as{" "}
          <InlineCode>{asks.people.mention.replace("{id}", "…")}</InlineCode>
        </p>
      ) : (
        <p>It tells your agents who is who there.</p>
      ),
    );
  }
  return lines;
}

const chosen = (asks: ModuleAsks) =>
  `You choose for each: ${asks.permissions.map((p) => p.label).join(", ")}.`;

/** What a product adds, in a few words beside its name. */
function brief(asks: ModuleAsks): string {
  const has = (job: ModuleJob, words: string) => (asks.jobs.includes(job) ? [words] : []);
  return listed([
    ...has("chat", "your company's chat"),
    ...has("code_host", "your company's code"),
    ...has("tracker", "your company's work"),
    ...has("knowledge", "your company's pages"),
    ...(asks.tools.length > 0 ? [plural(asks.tools.length, "tool")] : []),
    ...(asks.events.length > 0 ? [kinds(asks.events.length)] : []),
    ...(asks.spend ? ["spending"] : []),
    ...(asks.accounts ? ["accounts for agents"] : []),
    ...(asks.secrets.length > 0 ? [plural(asks.secrets.length, "secret")] : []),
    ...(asks.hosts.length > 0 ? [plural(asks.hosts.length, "more host")] : []),
  ]);
}

/**
 * What a module asks for, and each of its products once it is connected. `also` is an
 * update, whose lines are only what is new.
 */
export function Asks({
  asks,
  title,
  also = false,
  within = false,
}: {
  asks: ModuleAsks;
  /** What people call the app. */
  title: string;
  also?: boolean;
  /** Under a product's own line. */
  within?: boolean;
}) {
  const level = within ? 4 : 3;
  const sentence = (words: string) =>
    also ? `Also ${words.charAt(0).toLowerCase()}${words.slice(1)}` : words;
  return (
    <ul className="int-asks">
      {linesOf(asks, title).map(({ key, glyph, says, names, opened }) => (
        <li key={key}>
          <Disclosure
            headingLevel={level}
            title={
              <span className="int-asks-line">
                {glyph}
                <span>
                  {sentence(says)}
                  {names && <> {names}</>}
                </span>
              </span>
            }
          >
            {opened}
          </Disclosure>
        </li>
      ))}
      {asks.products.map((p) => {
        const more = brief(p.asks);
        return (
          <li key={`product:${p.name}`}>
            <Disclosure
              headingLevel={level}
              title={
                <span className="int-asks-line">
                  <PlugGlyph size="sm" aria-hidden />
                  <span>
                    Once you connect {p.title}
                    {more && <span className="int-asks-brief">: {more}</span>}
                  </span>
                </span>
              }
            >
              {asksNothing(p.asks) ? (
                <p>It asks for nothing more.</p>
              ) : (
                <Asks asks={p.asks} title={p.title} also={also} within />
              )}
            </Disclosure>
          </li>
        );
      })}
    </ul>
  );
}
