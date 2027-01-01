/**
 * Changing the settings of agents' email: the fields of one form (`EMAIL_FORMS`), in a side sheet
 * over the page (`SettingSheet`). A save is a conflict where somebody changed a field of the form
 * since, and a refusal that belongs to no field here is said with where it is set.
 */

import { useMemo, type ReactNode } from "react";
import { FormField, Input, Link, Select, Textarea } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { MODELS_PATH } from "~/app/routes.ts";
import { ConfigField } from "~/components/ConfigField.tsx";
import {
  EMAIL_FOOTER_MAX_RUNES,
  EMAIL_NEVER_SEND_MAX_RUNES,
  EMAIL_RELAY_PORT,
} from "~/contract/email.ts";
import { REDACTED } from "~/lib/format.ts";
import { textLength } from "~/lib/instructions.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import type { SettingWrite } from "~/lib/useSettingWrite.ts";
import { useSecretNames } from "~/lib/useSecretNames.ts";
import { seatOptions } from "~/routes/settings/DelegatedRuleDialog.tsx";
import { useModelsData } from "~/routes/settings/models/data.ts";
import { pickerOptions } from "~/routes/settings/models/modelPicker.tsx";
import {
  SettingSheet,
  type SettingFields,
  type SettingWords,
} from "~/routes/settings/SettingSheet.tsx";
import {
  BUDGET_WAYS,
  draftErrors,
  draftFrom,
  EMAIL_FORMS,
  EMAIL_PERIODS,
  emailOf,
  formPlan,
  placeProblems,
  withDomain,
  type EmailDraft,
  type EmailField,
  type EmailForm,
} from "./settings.ts";
import { EmailMark, Problems, REREAD } from "./words.tsx";

/** Each form's title, and what it is about in a sentence. */
const TITLES: Record<EmailForm, { title: string; subtitle: string }> = {
  setup: { title: "Set up email", subtitle: "What email can’t be on without, and the footer." },
  address: { title: "Addresses", subtitle: "The names that emails come to and leave by." },
  checks: {
    title: "Checks",
    subtitle:
      "One model reads every email that an agent is to read or has written. A second one has to agree before one that comes in is refused.",
  },
  relay: {
    title: "Relay",
    subtitle:
      "An account at an email service that sends for you, where your host keeps port 25 shut.",
  },
  budgets: {
    title: "Budgets",
    subtitle: "How many emails may come and go before the rest waits or is refused.",
  },
};

const WORDS: SettingWords = {
  unopened: "The settings could not be opened",
  reread: REREAD,
  unchanged: "Nothing has changed.",
  unsaved: "Your changes to email’s settings aren’t saved.",
};

export function EmailSheet({
  form,
  write,
  onClose,
  onReload,
}: {
  form: EmailForm;
  /** The page's one write of the settings, which the sheet's Save drives. */
  write: SettingWrite;
  onClose: () => void;
  onReload: () => void;
}) {
  return (
    <SettingSheet
      key={form}
      {...TITLES[form]}
      icon={<EmailMark size="sm" />}
      words={WORDS}
      write={write}
      fill={(document) => {
        const was = draftFrom(emailOf(document), form);
        return { was, draft: was };
      }}
      plan={(draft, was) => {
        const wrong = draftErrors(form, draft);
        return Object.keys(wrong).length > 0 ? wrong : formPlan(form, was, draft);
      }}
      place={(problems) => {
        const { fields, rest } = placeProblems(problems, form);
        return { fields, rest: rest.length > 0 ? <Problems problems={rest} /> : undefined };
      }}
      onClose={onClose}
      onReload={onReload}
    >
      {(sheet) => (
        <FormFields
          form={form}
          fields={{
            ...sheet,
            first: EMAIL_FORMS[form][0]!,
            set: (field, value) =>
              sheet.set(field === "domain" ? withDomain(sheet.draft, value) : { [field]: value }),
          }}
        />
      )}
    </SettingSheet>
  );
}

function FormFields({ form, fields }: { form: EmailForm; fields: Fields }) {
  switch (form) {
    case "setup":
      return (
        <>
          <AddressFields fields={fields} />
          <ModelFields fields={fields} />
          <FooterField fields={fields} />
        </>
      );
    case "address":
      return (
        <>
          <AddressFields fields={fields} outgoing />
          <FooterField fields={fields} />
        </>
      );
    case "checks":
      return (
        <>
          <ModelFields fields={fields} />
          <LongField
            fields={fields}
            field="checks.never_send"
            label="What must never leave"
            helper="In your own words, such as prices you have not published. The model that reads every email is shown it with each one that goes to somebody outside."
            max={EMAIL_NEVER_SEND_MAX_RUNES}
          />
        </>
      );
    case "relay":
      return <RelayFields fields={fields} />;
    case "budgets":
      return <BudgetFields fields={fields} />;
  }
}

/** What every field of the sheet reads, and how it changes. */
interface Fields extends Omit<SettingFields<EmailDraft, EmailDraft, EmailField>, "set"> {
  /** The one that has the focus once the settings are read. */
  first: EmailField;
  set: (field: EmailField, value: string) => void;
}

function TextField({
  fields,
  field,
  label,
  helper,
  placeholder,
  kind = "text",
  optional = false,
}: {
  fields: Fields;
  field: EmailField;
  label: string;
  helper?: ReactNode;
  placeholder?: string;
  kind?: "text" | "numeric";
  optional?: boolean;
}) {
  return (
    <FormField label={label} helper={helper} error={fields.errorOf(field)} optional={optional}>
      {(control) => (
        <Input
          id={control.id}
          aria-describedby={control.describedBy}
          aria-invalid={control.invalid || undefined}
          error={control.invalid}
          value={fields.draft[field] ?? ""}
          inputMode={kind === "numeric" ? "numeric" : undefined}
          autoComplete="off"
          autoFocus={field === fields.first}
          spellCheck={false}
          placeholder={placeholder}
          disabled={fields.busy}
          onChange={(e) => fields.set(field, e.target.value)}
        />
      )}
    </FormField>
  );
}

function LongField({
  fields,
  field,
  label,
  helper,
  max,
}: {
  fields: Fields;
  field: EmailField;
  label: string;
  helper: string;
  max: number;
}) {
  const text = fields.draft[field] ?? "";
  const length = textLength(text);
  return (
    <FormField
      label={label}
      optional
      helper={helper}
      error={
        fields.errorOf(field) ?? (length > max ? `Shorten it to ${max} characters.` : undefined)
      }
      limit={{ length, max }}
    >
      {(control) => (
        <Textarea
          id={control.id}
          aria-describedby={control.describedBy}
          aria-invalid={control.invalid || undefined}
          error={control.invalid}
          autoResize
          rows={3}
          value={text}
          readOnly={fields.busy}
          onChange={(e) => fields.set(field, e.target.value)}
        />
      )}
    </FormField>
  );
}

function AddressFields({ fields, outgoing = false }: { fields: Fields; outgoing?: boolean }) {
  const { seats } = useOrgIndex();
  const agents = useMemo(
    () => seatOptions(seats, "agent").map((o) => ({ ...o, label: o.label ?? o.value })),
    [seats],
  );
  return (
    <>
      <TextField
        fields={fields}
        field="domain"
        label="Domain"
        helper="What stands behind the @ of every agent’s address. Best one below your own that carries no other mail."
        placeholder="agents.example.com"
      />
      <TextField
        fields={fields}
        field="server_name"
        label="Mail server’s name"
        helper="The mail server’s own name. It can’t be the domain itself."
        placeholder="mx.agents.example.com"
      />
      {outgoing && (
        <TextField
          fields={fields}
          field="outgoing_name"
          label="Name it sends by"
          helper="Only where email leaves by another address than it comes in at, as on Kubernetes."
          optional
        />
      )}
      <TextField
        fields={fields}
        field="contact"
        label="Contact"
        helper="Where somebody turns when their email went wrong: a page or an address, and none of an agent’s."
        placeholder="https://example.com/contact"
      />
      <FormField
        label="Postmaster"
        helper="The agent who reads what is written to postmaster and abuse."
        error={fields.errorOf("postmaster")}
      >
        {(control) => (
          <Select
            id={control.id}
            aria-describedby={control.describedBy}
            error={control.invalid}
            value={fields.draft.postmaster || undefined}
            options={agents}
            placeholder="Choose an agent"
            disabled={fields.busy}
            onChange={(next) => fields.set("postmaster", String(next))}
          />
        )}
      </FormField>
    </>
  );
}

function FooterField({ fields }: { fields: Fields }) {
  return (
    <LongField
      fields={fields}
      field="footer"
      label="Below every email"
      helper="Your company’s details and a link to your privacy notice."
      max={EMAIL_FOOTER_MAX_RUNES}
    />
  );
}

const MODEL_FIELDS = [
  {
    field: "checks.model",
    label: "Reads every email",
    helper:
      "Every email that an agent is to read or has written, before it goes any further. It alone reads what leaves, so choose the more careful of your two models.",
  },
  {
    field: "checks.second_model",
    label: "Has to agree to a no",
    helper:
      "It has to agree before an email that comes in is refused. Best from another maker than the first.",
  },
] as const satisfies readonly { field: EmailField; label: string; helper: string }[];

function ModelFields({ fields }: { fields: Fields }) {
  const { models, fleets, executors, loading } = useModelsData();
  const options = useMemo(
    () => pickerOptions(models, fleets?.fleets ?? [], { helper: true, executors }),
    [models, fleets, executors],
  );
  return (
    <>
      {MODEL_FIELDS.map(({ field, label, helper }) => (
        <FormField key={field} label={label} helper={helper} error={fields.errorOf(field)}>
          {(control) => (
            <Select
              id={control.id}
              aria-describedby={control.describedBy}
              error={control.invalid}
              value={fields.draft[field] || undefined}
              options={options}
              autoFocus={field === fields.first}
              placeholder={loading ? "Reading the models…" : "Choose a model"}
              disabled={fields.busy}
              onChange={(next) => fields.set(field, String(next))}
            />
          )}
        </FormField>
      ))}
      {!loading && models.length === 0 && (
        <p className="t-caption">
          The company has no model yet.{" "}
          <Link size="inherit" href={href([...MODELS_PATH])}>
            Add one
          </Link>{" "}
          first.
        </p>
      )}
    </>
  );
}

function RelayFields({ fields }: { fields: Fields }) {
  const secrets = useSecretNames();
  const kept = fields.draft["relay.password"] === REDACTED;
  return (
    <>
      <TextField
        fields={fields}
        field="relay.host"
        label="Relay’s name"
        helper="Empty every field to send without a relay."
        placeholder="smtp.example.net"
      />
      <TextField
        fields={fields}
        field="relay.port"
        label="Port"
        kind="numeric"
        placeholder={String(EMAIL_RELAY_PORT)}
        optional
      />
      <ConfigField
        label="User name"
        value={fields.draft["relay.username"] ?? ""}
        error={fields.errorOf("relay.username")}
        secrets={secrets.names}
        onSecretsNeeded={secrets.refresh}
        disabled={fields.busy}
        onChange={(next) => fields.set("relay.username", next)}
      />
      <ConfigField
        label="Password"
        kind="secret"
        value={kept ? "" : (fields.draft["relay.password"] ?? "")}
        placeholder={kept ? "Kept. Write another to change it." : "${RELAY_PASSWORD}"}
        help="As a reference to the secret store, such as ${RELAY_PASSWORD}."
        error={fields.errorOf("relay.password")}
        secrets={secrets.names}
        onSecretsNeeded={secrets.refresh}
        disabled={fields.busy}
        // AN EMPTIED FIELD KEEPS WHAT IS STORED, which nobody can read here.
        onChange={(next) =>
          fields.set("relay.password", next || (fields.was["relay.password"] ?? ""))
        }
      />
    </>
  );
}

function BudgetFields({ fields }: { fields: Fields }) {
  return (
    <>
      {BUDGET_WAYS.map(({ way, title, unwritten }) => {
        // WITH ALL THREE EMPTY A BUDGET IS THE ENGINE'S OWN, so the day's field shows that figure.
        const empty = EMAIL_PERIODS.every((period) => !fields.draft[`${way}.${period}`]?.trim());
        const own = empty && unwritten !== null ? unwritten.toLocaleString() : null;
        return (
          <fieldset key={way} className="int-email-budget" disabled={fields.busy}>
            <legend>{title}</legend>
            <div className="int-email-periods">
              {EMAIL_PERIODS.map((period) => (
                <TextField
                  key={period}
                  fields={fields}
                  field={`${way}.${period}`}
                  label={`A ${period}`}
                  kind="numeric"
                  placeholder={(period === "day" && own) || "No limit"}
                />
              ))}
            </div>
            {own && <p className="t-caption">It is {own} a day while all three are empty.</p>}
          </fieldset>
        );
      })}
    </>
  );
}
