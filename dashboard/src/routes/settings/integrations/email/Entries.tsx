/**
 * The entries that agents' email needs in the DNS, each ready to copy into its provider's form,
 * with whether it stands. Those still to be made are drawn, the others folded, and the reverse
 * name apart: it is set where the server is rented.
 */

import {
  Button,
  Copyable,
  DescriptionList,
  Disclosure,
  Section,
  StatusDot,
  useClipboard,
  type DescriptionListEntry,
} from "@crewlethq/ui";
import { CheckGlyph, CopyGlyph } from "@crewlethq/icons/glyphs";
import { EMAIL_ADVICE_ENTRY, type EmailEntry } from "~/contract/email.ts";
import { marked } from "~/ui/Problems.tsx";
import { entriesByPlace, entriesText, entryValue, unknownValue } from "./state.ts";
import { answerWords } from "./words.tsx";

export function Entries({ entries }: { entries: readonly EmailEntry[] }) {
  const owed = entries.filter((e) => e.answer !== "yes" && e.test !== EMAIL_ADVICE_ENTRY);
  const rest = entries.filter((e) => !owed.includes(e));
  const { domain, host } = entriesByPlace(owed);
  return (
    <Section
      spacing="tight"
      title="DNS entries"
      actions={entries.length > 0 && <CopyAll text={entriesText(entries)} />}
    >
      {entries.length === 0 && (
        <p className="t-caption">
          They come within a minute: the server that answered has no key yet that your agents’
          emails are signed with. Look into its log if it stays so.
        </p>
      )}
      {domain.length > 0 && (
        <>
          <p className="t-caption">
            Make them in the DNS of your domain. Some providers put the domain behind each name by
            themselves, and a new entry can take an hour or longer to be seen.
          </p>
          <EntryList entries={domain} />
        </>
      )}
      {host.length > 0 && (
        <>
          <p className="t-caption">
            Where you rent the server, as the reverse name of its address (reverse DNS, rDNS or
            PTR):
          </p>
          <EntryList entries={host} />
        </>
      )}
      {rest.length > 0 && (
        <Disclosure
          title={owed.length === 0 ? "Every entry that email needs stands" : "The other entries"}
          count={rest.length}
          lazy
        >
          <EntryList entries={rest} />
        </Disclosure>
      )}
    </Section>
  );
}

function CopyAll({ text }: { text: string }) {
  const { state, copy } = useClipboard();
  return (
    <Button
      size="small"
      variant="secondary"
      leadingIcon={state === "copied" ? <CheckGlyph size="sm" /> : <CopyGlyph size="sm" />}
      onClick={() => void copy(text)}
    >
      {state === "copied"
        ? "Copied all entries"
        : state === "failed"
          ? "The browser refused the clipboard"
          : "Copy all as text"}
    </Button>
  );
}

function EntryList({ entries }: { entries: readonly EmailEntry[] }) {
  return (
    <ul className="int-issues">
      {entries.map((entry) => (
        <EntryRow key={`${entry.type}:${entry.name}:${entry.value ?? ""}`} entry={entry} />
      ))}
    </ul>
  );
}

/** An entry's type, and what it is for where several share the type. */
function entryTitle(entry: EmailEntry): string {
  return entry.type === "TXT" ? `TXT, for ${entry.test.toUpperCase()}` : entry.type;
}

function stateOf(entry: EmailEntry): {
  label: string;
  tone: "success" | "neutral" | "warning" | "danger";
} {
  if (entry.answer === "yes") return { label: "There", tone: "success" };
  if (entry.test === EMAIL_ADVICE_ENTRY) return { label: "Not needed", tone: "neutral" };
  return entry.answer === "no"
    ? { label: "Not right yet", tone: "danger" }
    : answerWords(entry.answer);
}

function EntryRow({ entry }: { entry: EmailEntry }) {
  const title = entryTitle(entry);
  const value = entryValue(entry);
  const { label, tone } = stateOf(entry);
  const copyable = (what: string, text: string) => (
    <Copyable value={text} variant="compact" monospace ariaLabel={`Copy ${what} of ${title}`} />
  );
  const items: DescriptionListEntry[] = [
    ["Name", copyable("the name", entry.name)],
    ["Value", value ? copyable("the value", value) : unknownValue(entry)],
  ];
  return (
    <li className="int-issue int-email-entry">
      <div className="int-issue-text">
        <span className="int-issue-problem">{title}</span>
        <DescriptionList dense fit items={items} />
        {entry.split && entry.split.length > 1 && (
          <Disclosure
            size="compact"
            flush
            title={`In ${entry.split.length} pieces of up to 255 characters`}
            headingLevel="none"
            lazy
          >
            <ol className="int-email-pieces">
              {entry.split.map((piece, at) => (
                <li key={at}>{copyable(`piece ${at + 1}`, piece)}</li>
              ))}
            </ol>
          </Disclosure>
        )}
        {entry.answer !== "yes" && <span className="t-caption">{marked(entry.said)}</span>}
      </div>
      <StatusDot tone={tone}>{label}</StatusDot>
    </li>
  );
}
