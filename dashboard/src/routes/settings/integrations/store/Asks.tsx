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
  CopyGlyph,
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
import { ASK_LINES } from "~/contract/moduleAsks.ts";
import type { ModuleAsks, ModuleJob, ModuleTool } from "~/contract/modules.ts";
import { listed, plural } from "~/lib/format.ts";

/** How many names a line gives before it only counts the rest. */
const NAMED = 4;

const OWNED: Readonly<Record<string, string>> = { domain: "domains", hostname: "host names" };

/** Quotes each of somebody's sentences. */
export const said = (words: readonly string[]) => words.map((w) => `“${w}”`).join(" ");

const kinds = (n: number) => plural(n, "kind of event", "kinds of event");

/** The secrets each agent has one of. */
const ownSecrets = (asks: ModuleAsks) => asks.secrets.filter((s) => s.agents);

/** What an agent signs in with, by its own label where there is one of it, as it stands inside a sentence. */
function tokenOf(asks: ModuleAsks): string {
  const own = ownSecrets(asks);
  if (own.length !== 1) return "token";
  const { label } = own[0]!;
  return /^.\p{Ll}/u.test(label) ? label.charAt(0).toLowerCase() + label.slice(1) : label;
}

/** One of the sentences the command asks in too, of the app at hand. */
const saying = (key: keyof typeof ASK_LINES, asks: ModuleAsks, app: string) =>
  ASK_LINES[key].replaceAll("{app}", app).replaceAll("{token}", tokenOf(asks));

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
  /** What it says after the names. */
  after?: string;
  opened: ReactNode;
}

/** What the engine takes its word on, and what the company may then use it as. */
const JOBS: Readonly<
  Record<Exclude<ModuleJob, "code_files">, { glyph: ReactNode; opened: string }>
> = {
  chat: {
    glyph: <MessagesSquareGlyph size="sm" aria-hidden />,
    opened:
      "You choose it as your company's chat, in place of Chatlet. Until you do, an agent named in a message there answers there, and nothing else changes.",
  },
  chat_thread: {
    glyph: <ScrollTextGlyph size="sm" aria-hidden />,
    opened:
      "An agent is shown what was said before in a thread it answers in. It takes the program's word for what that was, and who said it.",
  },
  code_host: {
    glyph: <GitMergeGlyph size="sm" aria-hidden />,
    opened:
      "Once you connect it, Crewlet reads your repositories, changes and checks through it, as your agents. What it says decides whether a merge or a deployment they ask for can go ahead, and the merge is made through it.",
  },
  tracker: {
    glyph: <SquareKanbanGlyph size="sm" aria-hidden />,
    opened:
      "You choose it as your work tracker, in place of Worklet. Until you do, your agents have its tools and nothing else changes.",
  },
  knowledge: {
    glyph: <BookOpenGlyph size="sm" aria-hidden />,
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

function secretsLine(asks: ModuleAsks): string {
  const own = ownSecrets(asks).length;
  const shared = asks.secrets.length - own;
  const whose = [];
  if (shared > 0) whose.push(`${plural(shared, "secret")} of your company`);
  if (own > 0) whose.push(`${shared > 0 ? own : plural(own, "secret")} of each agent`);
  const spare = asks.secrets.filter((s) => s.optional).length;
  const without = spare < asks.secrets.length ? `${spare} of them` : spare === 1 ? "it" : "them";
  return `Signs in with ${whose.join(" and ")}, which Crewlet keeps${spare > 0 ? `, and can do without ${without}` : ""}`;
}

/**
 * The lines of what `asks` holds, nothing for a kind it has none of. WHAT IT REACHES,
 * KEEPS AND DOES comes first, and what somebody does to set it up after that. `elsewhere`
 * is where it sends requests too that `asks` leaves out.
 */
function linesOf(asks: ModuleAsks, title: string, elsewhere: readonly string[]): Line[] {
  const lines: Line[] = [];
  const says = (key: keyof typeof ASK_LINES) => saying(key, asks, title);
  const line = (
    key: string,
    glyph: ReactNode,
    words: string,
    opened: ReactNode,
    names?: ReactNode,
    after?: string,
  ) => lines.push({ key, glyph, says: words, opened, names, after });

  if (asks.hosts.length > 0) {
    line(
      "hosts",
      <GlobeGlyph size="sm" aria-hidden />,
      says("hosts"),
      <>
        <All of={asks.hosts} draw={host} />
        <p>
          {elsewhere.length > 0
            ? `It sends requests to these and ${elsewhere.join(" and ")}, and nowhere else.`
            : "It sends requests nowhere else."}
        </p>
      </>,
      <Some of={asks.hosts} draw={host} />,
    );
  }
  if (asks.secrets.length > 0) {
    line(
      "secrets",
      <KeyGlyph size="sm" aria-hidden />,
      secretsLine(asks),
      asks.secrets.map((s) => (
        <p key={`${s.agents}:${s.name}`}>
          {s.label}, {s.agents ? "one for each agent" : "one for the company"}
          {s.optional && ". You can leave it out."}
        </p>
      )),
    );
  }
  if (asks.program) {
    line(
      "program",
      <CodeGlyph size="sm" aria-hidden />,
      says("program"),
      <p>
        It reaches nothing but the addresses this integration sends requests to. Crewlet sends each
        request for it, and signs in there itself.
      </p>,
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
      `Gives agents the tool ${asks.servers.length === 1 ? "set" : "sets"}`,
      <>
        {/* WHAT THE LINE NAMES ITSELF isn't said again. */}
        {asks.servers.length > NAMED && <All of={asks.servers} draw={code} />}
        <p>
          The tools there are their maker&apos;s, who can change them. With them an agent can make
          changes at {title}, as far as what it signs in with allows.
        </p>
      </>,
      <Some of={asks.servers} draw={code} />,
      ", which can make changes",
    );
  }
  if (asks.spend) {
    line(
      "spend",
      <CoinsGlyph size="sm" aria-hidden />,
      says("spend"),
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
      asks.events.length === 1
        ? `Wakes agents when 1 kind of event happens at ${title}`
        : `Wakes agents when one of ${kinds(asks.events.length)} happens at ${title}`,
      <>
        <p>The agent it wakes reads one of these:</p>
        {asks.events.map((e) => (
          <p key={e.wakes.join()}>{said([e.did])}</p>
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
    const { glyph, opened } = JOBS[job];
    line(job, glyph, says(job), <p>{opened}</p>);
  }
  if (asks.accounts) {
    line(
      "accounts",
      <UsersGlyph size="sm" aria-hidden />,
      says(asks.accounts_chosen ? "accounts_chosen" : "accounts"),
      <>
        {asks.accounts_chosen && <p>The others work there with your company&apos;s account.</p>}
        <p>
          It turns the account off or deletes it with the agent. Where you choose what the agent may
          do there, it changes the account too.
        </p>
        {asks.permissions.length > 0 && <p>{chosen(asks)}</p>}
      </>,
    );
  } else if (asks.accounts_chosen) {
    // AN UPDATE THAT MOVES THEM, from the accounts it made for every agent before.
    line(
      "as_company",
      <UsersGlyph size="sm" aria-hidden />,
      says("as_company"),
      <p>
        An agent whose account you never chose moves to it from its own, which is turned off and
        kept.
      </p>,
    );
  }
  if (!asks.accounts && asks.permissions.length > 0) {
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
      says("ends"),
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
      says("box"),
      <>
        <p>These are set where the agent runs its commands:</p>
        <All of={asks.box} draw={code} />
      </>,
    );
  }
  if (asks.git.length > 0) {
    line(
      "git",
      <GitBranchGlyph size="sm" aria-hidden />,
      says("git"),
      <>
        <All of={asks.git} draw={host} />
        <p>Where the agent runs its commands, as itself.</p>
      </>,
      <Some of={asks.git} draw={host} />,
    );
  }
  if (asks.atlas.length + asks.owns.length > 0 || asks.jobs.includes("code_files")) {
    line(
      "atlas",
      <MapGlyph size="sm" aria-hidden />,
      says("atlas"),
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
      `Lets Crewlet look up ${plural(asks.checks.length, "thing")} at ${title} without an agent`,
      <>
        <p>
          For a step of a plan Ask Crewlet makes, or for an agent that waits for something there. It
          only reads.
        </p>
        <Named of={asks.checks} draw={(c) => <InlineCode>{c.name}</InlineCode>} />
      </>,
    );
  }
  if (asks.links.length > 0) {
    line(
      "links",
      <ExternalLinkGlyph size="sm" aria-hidden />,
      says("links"),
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
      says(asks.sign_in.optional ? "sign_in_optional" : "sign_in"),
      <>
        <p>{asks.sign_in.label}</p>
        {asks.sign_in.scopes.length > 0 && (
          <>
            <p>It allows:</p>
            <All of={asks.sign_in.scopes} draw={code} />
          </>
        )}
        {asks.sign_in.optional && <p>Nobody has to. It does some of its work without.</p>}
        <p>What is done there with it is done as that person.</p>
      </>,
    );
  }
  if (asks.trips.length > 0) {
    line(
      "trips",
      <BadgeCheckGlyph size="sm" aria-hidden />,
      says("trips"),
      asks.trips.map((t) => <p key={t.name}>{t.label}</p>),
    );
  }
  const scripts = asks.runs.filter((r) => !r.text);
  if (scripts.length > 0) {
    line(
      "runs",
      <SquareTerminalGlyph size="sm" aria-hidden />,
      says("runs"),
      <>
        {scripts.map((r) => (
          <p key={r.name}>{r.label}</p>
        ))}
        <p>It runs with your own rights there. You see all of it first.</p>
      </>,
    );
  }
  const texts = asks.runs.filter((r) => r.text);
  if (texts.length > 0) {
    line(
      "texts",
      <CopyGlyph size="sm" aria-hidden />,
      says("texts"),
      <>
        {texts.map((r) => (
          <p key={r.name}>{r.label}</p>
        ))}
        <p>What you paste works there with your own rights. You see all of it first.</p>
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
    ...(asks.accounts_chosen && !asks.accounts ? ["your company's account for agents"] : []),
    ...(asks.secrets.length > 0 ? [plural(asks.secrets.length, "secret")] : []),
    ...(asks.hosts.length > 0 ? [plural(asks.hosts.length, "more address", "more addresses")] : []),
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
  within,
}: {
  asks: ModuleAsks;
  /** What people call the app. */
  title: string;
  also?: boolean;
  /** What people call the app whose product this is, under that product's own line. */
  within?: string;
}) {
  const level = within ? 4 : 3;
  const sentence = (words: string) =>
    also ? `Also ${words.charAt(0).toLowerCase()}${words.slice(1)}` : words;
  const elsewhere = [also && "where it did before", within && `where ${within} does`].filter(
    (where) => typeof where === "string",
  );
  return (
    <ul className="int-asks">
      {linesOf(asks, title, elsewhere).map(({ key, glyph, says, names, after, opened }) => (
        <li key={key}>
          <Disclosure
            headingLevel={level}
            title={
              <span className="int-asks-line">
                {glyph}
                <span>
                  {sentence(says)}
                  {names && <> {names}</>}
                  {after}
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
                    If you also connect {p.title}
                    {more && <span className="int-asks-brief">: {more}</span>}
                  </span>
                </span>
              }
            >
              {asksNothing(p.asks) ? (
                <p>It asks for nothing more.</p>
              ) : (
                <Asks asks={p.asks} title={p.title} also={also} within={title} />
              )}
            </Disclosure>
          </li>
        );
      })}
    </ul>
  );
}
