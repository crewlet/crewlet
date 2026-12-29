/**
 * What a person is told before they press something the engine wants a recent sign-in
 * for: doing ("Saving", "Approving") asks for it unless one counts still. The engine says
 * which acts want one, never whether this person's still counts, so neither does the
 * page. No full stop, as a card's foot has none.
 */
export function stepUpAhead(doing: string): string {
  return `${doing} asks you to confirm it’s you unless you did recently`;
}
