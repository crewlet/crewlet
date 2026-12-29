/**
 * The settings of agents' email as they stand, each group with the form that changes it, and the
 * private address of every system that writes to an agent.
 */

import { useState, type ReactNode } from "react";
import {
  Button,
  Copyable,
  DescriptionList,
  EmptyValue,
  InlineCode,
  Link,
  Section,
  type DescriptionListEntry,
} from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import type { EmailSystem } from "~/contract/email.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import { wordOf } from "~/routes/settings/models/fleets/data.ts";
import {
  BUDGET_WAYS,
  limitWords,
  relayWords,
  valueIn,
  type EmailField,
  type EmailForm,
} from "./settings.ts";
import { TRY_HREF } from "./words.tsx";

/** One width for the terms of every group, so that the values stand under each other. */
const TERMS = "minmax(8rem, 14rem)";

export function EmailSettings({
  email,
  editable,
  held,
  onEdit,
}: {
  email: Record<string, unknown>;
  /** False where another system writes the settings: nothing here offers to. */
  editable: boolean;
  /** Why no change can be made at this moment, though this reader may make one. */
  held: string | undefined;
  onEdit: (form: EmailForm) => void;
}) {
  const index = useOrgIndex();
  const fleets = useQuery("llm_fleets");
  const model = (field: EmailField) => wordOf(valueIn(email, field), fleets.data?.fleets ?? []);
  const seat = (handle: string) => index.byHandle.get(handle)?.name || handle;
  const both = valueIn(email, "checks.model") && valueIn(email, "checks.second_model");
  const groups: {
    form: EmailForm;
    title: string;
    items: [string, string][];
    note?: ReactNode;
  }[] = [
    {
      form: "address",
      title: "Addresses",
      items: [
        ["Domain", valueIn(email, "domain")],
        ["Mail server’s name", valueIn(email, "server_name")],
        ...(valueIn(email, "outgoing_name")
          ? ([["Name it sends by", valueIn(email, "outgoing_name")]] as [string, string][])
          : []),
        ["Contact", valueIn(email, "contact")],
        ["Postmaster", seat(valueIn(email, "postmaster"))],
        ["Below every email", valueIn(email, "footer")],
      ],
    },
    {
      form: "checks",
      title: "Checks",
      items: [
        ["Reads every email", valueIn(email, "checks.model") && model("checks.model")],
        [
          "Has to agree to a no",
          valueIn(email, "checks.second_model") && model("checks.second_model"),
        ],
        ["Must never leave", valueIn(email, "checks.never_send")],
      ],
      // THEY ARE TRIED WHERE THEY RUN, with that machine's sign-ins, so by a command and not here.
      note: both && (
        <p className="t-caption">
          To see what the two make of some 120 invented emails, run{" "}
          <InlineCode>crewlet email eval</InlineCode> on the server that takes the email.{" "}
          <Link external size="inherit" href={TRY_HREF}>
            How to try them
          </Link>
        </p>
      ),
    },
    {
      form: "relay",
      title: "Relay",
      items: [["Sends through", relayWords(email) || "None: the mail server sends by itself"]],
    },
    {
      form: "budgets",
      title: "Budgets",
      items: BUDGET_WAYS.map((way) => [way.title, limitWords(email, way)]),
    },
  ];
  return (
    <>
      {groups.map(({ form, title, items, note }) => (
        <Section
          key={form}
          spacing="tight"
          title={title}
          actions={
            editable && (
              <Button
                size="small"
                variant="secondary"
                aria-label={`Edit ${title.toLowerCase()}`}
                disabledReason={held}
                onClick={() => onEdit(form)}
              >
                Edit
              </Button>
            )
          }
        >
          <DescriptionList
            dense
            termWidth={TERMS}
            items={items.map(([term, value]): DescriptionListEntry => [
              term,
              <Value text={value} />,
            ])}
          />
          {note}
        </Section>
      ))}
      <p className="t-caption">
        The systems and sign-ups that agents take emails of, and a budget for one agent alone, are
        changed in{" "}
        <Link size="inherit" href={href(["settings", "config"])}>
          the company’s configuration
        </Link>
        .
      </p>
    </>
  );
}

function Value({ text }: { text: string }) {
  return text ? <span className="int-email-value">{text}</span> : <EmptyValue label="Not set" />;
}

export function Systems({
  systems,
  domain,
}: {
  systems: readonly EmailSystem[];
  /** The mail domain that their addresses are at, absent while the settings name none. */
  domain: string | undefined;
}) {
  const index = useOrgIndex();
  if (systems.length === 0) return null;
  return (
    <Section spacing="tight" title="Systems that write to an agent">
      <p className="t-caption">
        Enter each address at its system, as the one its emails go to. Nobody else is to know it:
        the address starts the system’s job.
      </p>
      <DescriptionList
        dense
        termWidth={TERMS}
        items={systems.map((s): DescriptionListEntry => [
          s.name,
          <div className="int-email-system">
            <span className="t-caption">
              Writes from {s.from} to {index.byHandle.get(s.agent)?.name || s.agent}
            </span>
            <SystemAddress system={s} domain={domain} />
          </div>,
        ])}
      />
    </Section>
  );
}

/** A system's address is a credential, so it is shown on a press alone. */
function SystemAddress({ system, domain }: { system: EmailSystem; domain: string | undefined }) {
  const [shown, setShown] = useState(false);
  if (!system.address)
    return (
      <span className="t-caption">
        {domain
          ? "The server that answered can’t say its address now. It is asked again."
          : "It has an address as soon as the settings have a domain for email."}
      </span>
    );
  const parts: ReactNode = shown && (
    <Copyable
      value={system.address}
      variant="compact"
      monospace
      ariaLabel={`Copy the address of ${system.name}`}
    />
  );
  return (
    <span className="int-secret">
      {parts}
      <Button
        size="small"
        variant="secondary"
        aria-label={`${shown ? "Hide" : "Show"} the address of ${system.name}`}
        onClick={() => setShown(!shown)}
      >
        {shown ? "Hide" : "Show"}
      </Button>
    </span>
  );
}
