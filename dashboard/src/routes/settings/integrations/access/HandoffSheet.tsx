/**
 * The sheet a person sets an agent up in at a vendor that lets only a person
 * make the agent's token (DigitalOcean): make it there with the chosen level's
 * scopes, and paste it here for Crewlet to check and keep.
 *
 * ONE SHEET FOR EVERY HANDOFF, an agent's first token and a new one alike. A
 * rotate starts at the paste, its token step one step back. What the person
 * does is the engine's to say (the sync's wait, read by [handoffOf]); only the
 * vendor's nouns are this screen's.
 *
 * THE VALUE IS NEVER KEPT HERE: it lives in the field until the engine has
 * answered, is sent once, and is cleared the moment the engine accepts it. A
 * refusal is the engine's words beside the field, which keeps the value so a
 * person can see what they pasted is still there.
 */

import { Fragment, useState, type ReactNode } from "react";
import {
  Button,
  ButtonLink,
  Callout,
  Copyable,
  DescriptionList,
  FormField,
  InlineCode,
  Input,
  List,
  Stepper,
  Text,
  type StepperStep,
} from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import type { AccessSeat } from "~/contract/access.ts";
import type { SetupVerdict } from "~/protocol/index.ts";
import { marked } from "~/ui/Problems.tsx";
import { VerdictResult } from "../../VerdictResult.tsx";
import type { RefusalParts } from "~/lib/seatAccess/api.ts";
import { scopeGuide, type Handoff, type Lane, type ScopeSection } from "./logic.ts";
import { laneWords, type HandoffWords } from "./words.ts";

/** Which of the sheet's steps is drawn. */
type StepId = "token" | "paste";

const STEPS: readonly StepId[] = ["token", "paste"];

export interface HandoffSheetProps {
  seat: AccessSeat;
  lane: Lane;
  handoff: Handoff;
  onClose: () => void;
  /** Sends the pasted token; resolves with the engine's verdict, or rejects with its refusal. */
  onPaste: (token: string) => Promise<SetupVerdict>;
  /** Turns a refusal into what is drawn beside the field and what to do below it. */
  refusal: (err: unknown) => RefusalParts;
}

export function HandoffSheet(props: HandoffSheetProps) {
  const words = laneWords(props.lane).handoff;
  return words ? <Walk {...props} words={words} /> : null;
}

/** Opens the vendor's page for the step, in a new tab, so the sheet stays where it was; nothing where the engine named none. */
function OpenVendor({ lane, url }: { lane: Lane; url: string | undefined }) {
  if (!url) return null;
  return (
    <span className="agent-access-actions">
      <ButtonLink size="small" variant="secondary" href={url} external>
        Open {lane.name}
      </ButtonLink>
    </span>
  );
}

/** What to choose at the vendor, over what never to choose in its place. */
function Noted({ value, note }: { value: string; note: string }) {
  return (
    <span className="agent-access-handoff-role">
      <Text>{value}</Text>
      <Text variant="caption" tone="secondary">
        {note}
      </Text>
    </span>
  );
}

/**
 * The name to give the token, to copy, as a fact. ONLY A NAME THE ENGINE SENT:
 * without one there is no row, never a name made up here.
 */
function nameFact(handoff: Handoff, label: string): [ReactNode, ReactNode][] {
  if (!handoff.name) return [];
  return [
    [
      label,
      <Copyable
        key="name"
        variant="block"
        monospace
        value={handoff.name}
        ariaLabel="Copy the token's name"
      />,
    ],
  ];
}

function Walk({
  seat,
  lane,
  handoff,
  onClose,
  onPaste,
  refusal,
  words,
}: HandoffSheetProps & { words: HandoffWords }) {
  const start: StepId = handoff.rotating ? "paste" : "token";
  const [at, setAt] = useState<StepId>(start);
  const [reached, setReached] = useState<StepId>(start);
  const [token, setToken] = useState("");
  const [refused, setRefused] = useState<RefusalParts | null>(null);
  const [checking, setChecking] = useState(false);
  const [said, setSaid] = useState<SetupVerdict | null>(null);

  // A ROTATE RENEWS IN PLACE where the vendor can: the same token, its name
  // and scopes kept, and the old value dead at once.
  const regenerate = handoff.rotating ? words.token.regenerate : undefined;

  const pasting = at === "paste";
  const labelOf = (id: StepId): StepperStep =>
    id === "paste"
      ? { id, label: "Paste it here", description: "Crewlet checks it and keeps it" }
      : {
          id,
          label: regenerate
            ? "Regenerate its token"
            : `${words.token.verb} ${handoff.renew ? "a new" : "its"} token`,
          description: `${regenerate ?? words.token.mint}, shown once`,
        };

  const check = async () => {
    if (token.trim() === "" || checking) return;
    setChecking(true);
    setRefused(null);
    try {
      const kept = await onPaste(token);
      setToken("");
      setSaid(kept);
    } catch (err) {
      setRefused(refusal(err));
    } finally {
      setChecking(false);
    }
  };

  const content: Record<StepId, ReactNode> = {
    token: <TokenForm lane={lane} handoff={handoff} words={words} regenerate={regenerate} />,
    paste: said ? (
      <div className="int-key-check">
        <VerdictResult verdict={said} />
      </div>
    ) : (
      <>
        <FormField
          label="Token"
          helper={`Crewlet checks it at ${lane.name} and seals it. It is never shown again.`}
          error={refused?.said}
        >
          {({ id, describedBy, invalid }) => (
            <Input
              id={id}
              type="password"
              autoFocus
              value={token}
              error={invalid}
              aria-describedby={describedBy}
              onChange={(e) => {
                setToken(e.target.value);
                if (refused) setRefused(null);
              }}
            />
          )}
        </FormField>
        {refused?.action && (
          <Callout variant="danger" live="polite">
            {marked(refused.action, "inherit")}
          </Callout>
        )}
      </>
    ),
  };

  const footer = said ? (
    <Button size="small" variant="primary" onClick={onClose}>
      Done
    </Button>
  ) : pasting ? (
    <>
      <Button size="small" variant="ghost" onClick={() => setAt("token")}>
        Back
      </Button>
      <Button
        size="small"
        variant="primary"
        loading={checking}
        disabledReason={token.trim() === "" ? "Paste the token first." : undefined}
        onClick={() => void check()}
      >
        Check and save
      </Button>
    </>
  ) : (
    <Button
      size="small"
      variant="primary"
      onClick={() => {
        setAt("paste");
        setReached("paste");
      }}
    >
      Continue
    </Button>
  );

  // A FIRST TOKEN IS A SET-UP: nothing else exists for the agent at the vendor yet.
  const setUp = handoff.step === "create" || !handoff.renew;
  const title = setUp ? `Set up ${seat.name} on ${lane.name}` : `New token for ${seat.name}`;
  const label = labelOf(at);

  return (
    <Modal
      open
      variant="sheet"
      size="md"
      stackBody
      onClose={onClose}
      title={title}
      subtitle={words.why}
      footer={footer}
      onSubmit={pasting && !said ? () => void check() : undefined}
    >
      <Stepper
        orientation="vertical"
        label={`Setting up ${seat.name} on ${lane.name}`}
        steps={STEPS.map(labelOf)}
        current={said ? null : at}
        reached={reached}
        onSelect={said ? undefined : (id) => setAt(id as StepId)}
      />
      <section className="agent-access-handoff" aria-label={label.label as string}>
        {content[at]}
      </section>
    </Modal>
  );
}

/** Scope names as code, in a sentence. */
function Scopes({ scopes }: { scopes: readonly string[] }) {
  return (
    <>
      {scopes.map((s, i) => (
        <Fragment key={s}>
          {i > 0 && ", "}
          <InlineCode>{s}</InlineCode>
        </Fragment>
      ))}
    </>
  );
}

/** What to tick in one section of the vendor's scope picker. */
function sectionWords(section: ScopeSection): ReactNode {
  if (section.tick.length > 0) return <Scopes scopes={section.tick} />;
  if (section.untick.length === 0) return "The whole section";
  return (
    <>
      The whole section, then untick <Scopes scopes={section.untick} />
    </>
  );
}

/**
 * How the token is made on the vendor's form: switch to what the company
 * connected, name it, set its expiry, and tick the chosen level's scopes in
 * the vendor's picker. A rotate the vendor renews in place is one control on
 * the token's row instead.
 */
function TokenForm({
  lane,
  handoff,
  words,
  regenerate,
}: {
  lane: Lane;
  handoff: Handoff;
  words: HandoffWords;
  regenerate: string | undefined;
}) {
  const { form } = words.token;
  if (regenerate) {
    return (
      <>
        <Text>
          On {lane.name}&apos;s tokens page, open the menu on the row of{" "}
          {handoff.name ? <InlineCode>{handoff.name}</InlineCode> : "the agent's token"} and choose{" "}
          {regenerate}. The token keeps its name and scopes. {words.token.once}
        </Text>
        <OpenVendor lane={lane} url={handoff.url} />
      </>
    );
  }
  const guide = scopeGuide(lane, handoff.level);
  const facts: [ReactNode, ReactNode][] = [
    ...nameFact(handoff, form.name),
    [form.expiry.label, form.expiry.advice],
    [form.scopes.label, <Noted key="scopes" value={form.scopes.custom} note={words.never} />],
  ];
  return (
    <>
      <Text>
        {form.switchTo(lane.vendor_account)} Then choose {words.token.mint} and fill it in.
      </Text>
      <DescriptionList uniform items={facts} />
      {guide && (
        <List variant="numbered" density="compact" aria-label={`Ticking the ${lane.name} scopes`}>
          <List.Item>
            <Text>
              Under {form.bulk.control}, choose {form.bulk.reads}.
            </Text>
          </List.Item>
          {guide.refused.length > 0 && (
            <List.Item>
              <Text>
                Untick these. Crewlet refuses a token that holds any of them:{" "}
                <Scopes scopes={guide.refused} />.
              </Text>
            </List.Item>
          )}
          {guide.unneeded.length > 0 && (
            <List.Item>
              <Text>
                Untick these too. Agents do not need them: <Scopes scopes={guide.unneeded} />.
              </Text>
            </List.Item>
          )}
          {guide.sections.length > 0 && (
            <List.Item>
              <Text>Find each of these sections with {form.search}, and tick:</Text>
              <DescriptionList
                uniform
                items={guide.sections.map((s): [ReactNode, ReactNode] => [
                  <InlineCode key={s.resource}>{s.resource}</InlineCode>,
                  sectionWords(s),
                ])}
              />
              <Text variant="caption" tone="secondary">
                Never use {form.bulk.others}: they select scopes Crewlet refuses.
              </Text>
            </List.Item>
          )}
        </List>
      )}
      {form.confirm && (
        <Text variant="caption" tone="secondary">
          {form.confirm}
        </Text>
      )}
      <Text>{words.token.once}</Text>
      <OpenVendor lane={lane} url={handoff.url} />
    </>
  );
}
