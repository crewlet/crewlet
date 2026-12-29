/**
 * The company's code hosts: which page of theirs an address is, how their
 * people write one, and the address a written reference opens.
 *
 * ONE RULE FOR EVERY CODE HOST. All that differs between them is how their
 * pages are addressed and written, which is data ([LinkForm]): the module that
 * connects one says its app's (`link_hosts`). github.com's stand here too, as a
 * host a company links to without connecting it.
 *
 * ONLY WHAT THE COMPANY OWNS IS LINKED: a page or a reference opens under an
 * owner its host names (`owners`), and nowhere where the host names none. The
 * owner and the name are the writer's words, and an agent could spell what it
 * read into them (`attacker/exfil-SECRET#1`).
 */

import type { Vendor } from "@crewlethq/icons";
import { safeHref } from "@crewlethq/ui";
import type { LinkForm, LinkHost } from "~/contract/integrations.ts";
import { addressOf, segments, under } from "./addressPath.ts";
import { linkSegment } from "./segment.ts";

/**
 * The app something belongs to, as its mark is drawn (`components/AppMark.tsx`)
 * and said before the words to a screen reader ("GitHub", "Jira", "Slack").
 */
export type LinkedApp =
  | { name: string; vendor: Vendor }
  /** One that a module connects, with the logo its author drew, an SVG file. */
  | { name: string; vendor: null; logo: string };

/** One code host, as its links are read and built. */
export interface CodeHost {
  app: LinkedApp;
  /** Where its repositories are. Any other address below is a page of the app all the same. */
  url: string;
  /** Its pages, in the order an address is held to them. */
  forms: readonly LinkForm[];
  /** Whose repositories there are the company's, in lower case. */
  owners: readonly string[];
}

/** What stands between a repository and a number or a commit where people write one. */
export type ReferenceSign = "#" | "!" | "@";

/** The one everybody can use. A link there is read in a company that did not connect it, and nothing there is the company's. */
const PUBLIC_GITHUB: CodeHost = {
  app: { name: "GitHub", vendor: "github" },
  url: "https://github.com",
  owners: [],
  forms: [
    // ISSUES FIRST: `#14` may be an issue or a pull request, and GitHub leads
    // from the issue's address to the pull request.
    ["{owner}/{name}/issues/{number}", "{repository}#{number}"],
    ["{owner}/{name}/pull/{number}", "{repository}#{number}"],
    ["{owner}/{name}/commit/{commit}", "{repository}@{commit}"],
    ["{owner}/{name}", "{repository}"],
  ].map(([path, shown]) => ({
    address: `https://github.com/${path}`,
    shown: shown!,
    change: path!.includes("/pull/"),
  })),
};

/** The hosts anybody may read, which a company need not have connected. */
export const PUBLIC_HOSTS: readonly CodeHost[] = [PUBLIC_GITHUB];

/** Whether a form is a page of a repository's, as an item or a page of an app's is not (`lib/appRecords.ts`). */
function ofRepository({ address }: LinkForm): boolean {
  return address.includes("{repository}") || address.includes("{name}");
}

/** The code hosts among the company's apps, in the answer's order. */
export function codeHosts(hosts: readonly LinkHost[]): CodeHost[] {
  return hosts.flatMap(({ url, owners = [], app }) => {
    const forms = app?.forms.filter(ofRepository) ?? [];
    if (app === undefined || forms.length === 0) return [];
    return [{ app: { name: app.title, vendor: null, logo: app.logo }, url, forms, owners }];
  });
}

/**
 * Whose `url` is rather than the app's at `root`, or null: another connection of
 * the company's may stand deeper on the same host, a tracker at `/jira` beside the
 * code at `/`, and `jira/projects` is no repository.
 *
 * THE DEEPEST THAT IT IS BELOW, by what each address of `others` begins with. That
 * is less than where the app is (`/jira/browse`), so its first part under `root`
 * is the other app's too, unless it is one of `owners`. Where none are named,
 * nothing tells a folder from a group, and it stays the code host's.
 */
export function standsBelow(
  url: URL,
  root: string,
  others: readonly LinkHost[],
  owners: readonly string[] = [],
): LinkHost | null {
  const got = under(url, root);
  const first = got?.[0]?.toLowerCase();
  if (got === null || first === undefined) return null;
  const folder = owners.length > 0 && !owners.some((owner) => owner.toLowerCase() === first);
  let found: { host: LinkHost; depth: number } | null = null;
  for (const host of others) {
    for (const { address } of host.app.forms) {
      const at = addressOf(beginning(address));
      const below = at && under(at, root);
      if (!below || below.length === 0) continue;
      const whole = below.every((part, i) => part === got[i]);
      const depth = whole ? below.length : folder && below[0]!.toLowerCase() === first ? 1 : 0;
      if (depth > (found?.depth ?? 0)) found = { host, depth };
    }
  }
  return found?.host ?? null;
}

/** What every address of a form begins with, before the first part that varies. */
export function beginning(address: string): string {
  const open = address.indexOf("{");
  return open < 0 ? address : address.slice(0, open);
}

/** Whether the repository at `path` is under an owner the host names, in any case. */
export function ownsPath(host: CodeHost, path: string): boolean {
  const under = path.toLowerCase();
  return host.owners.some((owner) => under.startsWith(`${owner.toLowerCase()}/`));
}

/** A page of a code host: the repository it is of, as written, and the number or commit it shows. */
export interface CodePage {
  form: LinkForm;
  path: string;
  /** An issue's or a change's number, a commit's id, or null for the repository itself. */
  id: string | null;
}

/**
 * A repository's owner or name, or a group's: letters, digits, `.`, `_` and
 * `-`, starting with a letter or a digit. A label is built from these alone; a
 * segment that is anything else (`a%2Fevil`) makes the address its host and
 * path, which say what it is.
 */
const CODE_NAME = /^[A-Za-z0-9][\w.-]*$/u;

/** What may stand at each of a form's places that is one segment. */
const PLACES: Record<string, RegExp> = {
  "{owner}": CODE_NAME,
  "{name}": CODE_NAME,
  "{number}": /^[1-9]\d*$/u,
  // As it is written: whole, or as short as people cut it.
  "{commit}": /^[0-9a-f]{7,64}$/iu,
};

/** Which of the host's pages `url` is, or null for one that is none of them. */
export function pageAt(host: CodeHost, url: URL): CodePage | null {
  for (const form of host.forms) {
    const at = addressOf(form.address);
    if (at === null || at.host !== url.host) continue;
    const read = fit(segments(at.pathname), segments(url.pathname));
    if (read !== null) return { form, ...read };
  }
  return null;
}

/**
 * What the segments of a path have at the places of `want`, or null where they
 * are another page's. What is below an issue or a change is still that one's
 * (`/pull/14/files`), and what is below a repository is a page of its own.
 *
 * A REPOSITORY IN GROUPS IS THE FEWEST SEGMENTS THAT FIT, two at the least,
 * found in one walk: it is a form's only place that varies in length.
 */
function fit(want: readonly string[], path: readonly string[]): Omit<CodePage, "form"> | null {
  const shows = want.findIndex((part) => part === "{number}" || part === "{commit}");
  const got = shows < 0 ? withoutGit(path) : path;
  const same = (parts: readonly string[], from: number) =>
    parts.every((part, i) => {
      const said = got[from + i];
      if (said === undefined) return false;
      return PLACES[part]?.test(said) ?? part.toLowerCase() === said.toLowerCase();
    });
  const ends = (rest: readonly string[], from: number) =>
    same(rest, from) && (shows >= 0 || from + rest.length === got.length);

  const whole = want.indexOf("{repository}");
  if (whole < 0) {
    if (!ends(want, 0)) return null;
    const at = (place: string) => got[want.indexOf(place)];
    return { path: `${at("{owner}")}/${at("{name}")}`, id: shows < 0 ? null : got[shows]! };
  }
  if (!same(want.slice(0, whole), 0)) return null;
  const rest = want.slice(whole + 1);
  for (let end = whole; end < got.length && CODE_NAME.test(got[end]!);) {
    end++;
    if (end - whole < 2 || !ends(rest, end)) continue;
    return {
      path: got.slice(whole, end).join("/"),
      id: shows < 0 ? null : got[end + shows - whole - 1]!,
    };
  }
  return null;
}

/**
 * The change to a repository of the company's that `url` is a page of, as one name for all
 * of its pages, or null for any other address: what a room previews.
 *
 * THE ENGINE READS IT AGAIN AND DECIDES (`codehost.Hosts.Change`). This keeps the rest off
 * a message, which carries few links.
 */
export function changeAt(url: URL, hosts: readonly LinkHost[]): string | null {
  for (const host of codeHosts(hosts)) {
    if (url.protocol !== addressOf(host.url)?.protocol) continue;
    const page = pageAt(host, url);
    const { href } = page?.form.change ? drawnPage(host, page) : { href: null };
    if (href !== null) return href;
  }
  return null;
}

/** A repository's path as git clones it, `.git` behind its name, is the repository's. */
function withoutGit(path: readonly string[]): readonly string[] {
  return path.map((part, i) => (i === path.length - 1 ? part.replace(/\.git$/u, "") : part));
}

/**
 * The address of a page of the company's, from the repository and the number or
 * commit alone, or null for a repository that is not the company's there.
 */
function companysPage(host: CodeHost, { form, path, id }: CodePage): string | null {
  if (!ownsPath(host, path)) return null;
  const [owner = "", name = ""] = path.split("/");
  const at: Record<string, readonly string[]> = {
    owner: [owner],
    name: [name],
    repository: path.split("/"),
    number: [id ?? ""],
    commit: [id ?? ""],
  };
  let whole = true;
  const address = form.address.replace(/\{(\w+)\}/gu, (_, place: string) => {
    const parts = (at[place] ?? [""]).map(linkSegment);
    whole &&= parts.every((part) => part !== null);
    return parts.join("/");
  });
  return whole ? safeHref(address) : null;
}

/** A code host's page as it is drawn: what its people write, and where it opens. */
export interface DrawnPage {
  /** `acme/backend#14`, a commit by its first seven digits. */
  label: string;
  /** Its address on the company's host, or null where the repository is not the company's. */
  href: string | null;
  /** What stands between the repository and the rest, or null for the repository itself. */
  sign: ReferenceSign | null;
}

/** How a page of a host's is drawn. */
export function drawnPage(host: CodeHost, page: CodePage): DrawnPage {
  const { form, path, id } = page;
  const at: Record<string, string> = {
    repository: path,
    number: id ?? "",
    commit: (id ?? "").slice(0, 7),
  };
  return {
    label: form.shown.replace(/\{(\w+)\}/gu, (_, place: string) => at[place] ?? ""),
    href: companysPage(host, page),
    sign: signOf(form),
  };
}

/** The sign a form is written with, or null for a repository's and for one that prose is not read by. */
function signOf({ shown }: LinkForm): ReferenceSign | null {
  const read = /^\{repository\}(?:([#!])\{number\}|(@)\{commit\})$/u.exec(shown);
  return ((read?.[1] ?? read?.[2]) as ReferenceSign | undefined) ?? null;
}

/** Where a written reference lives, and the address it opens, decided from the hosts alone. */
export interface ReferenceTarget {
  app: LinkedApp;
  /** Null for a repository that is not the company's: the mark is drawn, unlinked. */
  href: string | null;
}

/**
 * Where a bare reference (or a commit after one) points.
 *
 * FROM THE CODE HOSTS ALONE, since no repository list reaches a reader: the one
 * whose people write references so. Where several do, it is the one whose
 * owners hold the repository, and one that neither or both hold is no reference
 * (null) and stays text.
 *
 * WHERE NONE DOES, `#` reads as GitHub's in a company with no code host at all,
 * drawn with no link. The other signs name no vendor.
 *
 * A path the host can't have is words: a repository on GitHub is exactly
 * `owner/repo`.
 */
export function referenceTarget(
  path: string,
  sign: ReferenceSign,
  id: string,
  hosts: readonly LinkHost[],
): ReferenceTarget | null {
  const company = codeHosts(hosts);
  const writing = company.filter((host) => formWith(host, sign) !== undefined);
  const holding = writing.filter((host) => ownsPath(host, path));
  let host: CodeHost | undefined;
  if (writing.length === 1) host = writing[0];
  else if (writing.length > 1) host = holding.length === 1 ? holding[0] : undefined;
  else if (sign === "#" && company.length === 0) host = PUBLIC_GITHUB;
  const form = host && formWith(host, sign);
  if (!host || !form) return null;
  if (!form.address.includes("{repository}") && path.split("/").length !== 2) return null;
  return { app: host.app, href: companysPage(host, { form, path, id }) };
}

/** The first page a host's people write with a sign. */
function formWith(host: CodeHost, sign: ReferenceSign): LinkForm | undefined {
  return host.forms.find((form) => signOf(form) === sign);
}

/**
 * Where a bare repository points (rule 3a of `lib/inlineTokens.ts`): its
 * owner's code host, at the repository's page. Null where two hosts name the
 * owner, which could be either, so the words stay words.
 */
export function repositoryTarget(
  owner: string,
  repo: string,
  hosts: readonly LinkHost[],
): ReferenceTarget | null {
  const path = `${owner}/${repo}`;
  const [host, ...more] = codeHosts(hosts).filter((h) => ownsPath(h, path));
  const form = host?.forms.find(({ shown }) => shown === "{repository}");
  if (!host || !form || more.length > 0) return null;
  return { app: host.app, href: companysPage(host, { form, path, id: null }) };
}

/** Every owner the code hosts name, in lower case: what `inlineTokens` reads rule 3a by. */
export function codeHostOwners(hosts: readonly LinkHost[]): ReadonlySet<string> {
  return new Set(codeHosts(hosts).flatMap((host) => host.owners.map((o) => o.toLowerCase())));
}
