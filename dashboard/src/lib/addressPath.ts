/**
 * An address taken apart: its path's segments, and whether it is below another
 * address. What a link names is read from these, never from its words
 * (`lib/inlineTokens.ts`, `lib/codeHosts.ts`).
 */

/** `raw` as an address, or null for what is none. */
export function addressOf(raw: string): URL | null {
  try {
    return new URL(raw);
  } catch {
    return null;
  }
}

/**
 * A path's segments, each decoded where it decodes.
 *
 * NEVER INTO A SLASH: `a%2Fevil` is one segment, and decoded it read as two,
 * so `github.com/a%2Fevil/b/pull/1` was labelled `a/evil/b#1`, a repository
 * the address is not. A segment that decodes to a slash stays as written.
 */
export function segments(path: string): string[] {
  return path
    .split("/")
    .filter(Boolean)
    .map((part) => {
      try {
        const decoded = decodeURIComponent(part);
        return decoded.includes("/") ? part : decoded;
      } catch {
        return part;
      }
    });
}

/**
 * `path` with its trailing slashes taken off, by one walk back. A pattern
 * (`/\/+$/`) searched from every slash in a run of them, each to fail at the
 * next character that is not one.
 */
function withoutTrailingSlashes(path: string): string {
  let end = path.length;
  while (end > 0 && path[end - 1] === "/") end--;
  return path.slice(0, end);
}

/** The segments under `base` when `url` is at it (host and path prefix), else null. */
export function under(url: URL, base: string): string[] | null {
  const root = addressOf(base);
  if (root === null || url.host.toLowerCase() !== root.host.toLowerCase()) return null;
  const prefix = withoutTrailingSlashes(root.pathname);
  if (prefix !== "" && url.pathname !== prefix && !url.pathname.startsWith(`${prefix}/`))
    return null;
  return segments(url.pathname.slice(prefix.length));
}
