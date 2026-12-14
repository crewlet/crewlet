/**
 * A message body quoted on one line, where a list shows it beside where it
 * was written: Drafts and sent's cards, a kept draft's and a sent message's,
 * and Home's mentions widget. A module apart from the body's renderer
 * (`Body.tsx`), so a reader that quotes a body fetches none of it.
 */

/**
 * The body on one line: each run of white space, a newline among them, is
 * one space, and the ends are trimmed. Its marks stay as written, and the
 * card ends the line at its edge.
 */
export function bodyExcerpt(body: string | undefined): string {
  return (body ?? "").replace(/\s+/g, " ").trim();
}
