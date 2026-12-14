/**
 * The remedy an account the directory binds to no seat is offered, wherever a
 * screen draws what it lacks: Home's decisions, My work, the Inbox and
 * Chatlet. A module apart from the directory's writes
 * (`components/people.tsx`), which none of those screens draws.
 */

import { InlineCode } from "@crewlethq/ui";
import { tierATokenOf } from "~/lib/login.ts";
import { useViewer } from "~/lib/viewer.ts";

/**
 * What a credential the directory binds to no seat lacks, and how it gets it.
 *
 * ONLY A CREDENTIAL IS EVER UNBOUND — a service account or a Tier A token's
 * session acting as itself, which is ordinary — since a person holds a human
 * seat for as long as they exist (ADR-0032). Binding its row to a human seat
 * is what would add the seat's work, and on Chatlet the seat's rooms — so `to`
 * says what the binding opens on the screen that draws it.
 *
 * THE COMMAND SAYS WHAT GOES IN IT. `bind` takes the account's person id,
 * which no screen holds, so its arguments are drawn as placeholders and the
 * line names the two commands that list them, the first already searching by
 * this reader's own login. Each command is one chip, never broken mid-line.
 */
export function UnboundRemedy({ to = "get work here" }: { to?: string }) {
  const { login } = useViewer();
  // A TOKEN THE NODE'S CONFIG DECLARES is no directory record, so nothing can
  // bind it: the way in is a person, or a service account bound to a seat.
  //
  // THE COMMAND ENDS THE SENTENCE, never inside parentheses: drawn whole, it
  // wraps as one piece, and wrapped in a parenthetical it left the "(" alone
  // at the end of one line and a space before the ")" on the next.
  if (tierATokenOf(login)) {
    return (
      <>
        A token from the node&rsquo;s config can&rsquo;t hold a seat. To {to}, sign in as yourself,
        or use a service account bound to an open seat:{" "}
        <InlineCode whole>{"crewlet iam bind <id> <seat>"}</InlineCode>
      </>
    );
  }
  return (
    <>
      To {to}, bind this account to an open seat with{" "}
      <InlineCode close="." whole>
        {"crewlet iam bind <id> <seat>"}
      </InlineCode>{" "}
      Its id is listed by{" "}
      <InlineCode close="," whole>
        {login ? `crewlet iam people -q ${login}` : "crewlet iam people"}
      </InlineCode>{" "}
      and the open seats by{" "}
      <InlineCode close="." whole>
        crewlet iam seats -unheld
      </InlineCode>
    </>
  );
}
