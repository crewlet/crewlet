/**
 * What a credential check found, for every form with a Test control. One
 * renderer, so every vendor's answer reads the same way.
 */
import { ButtonLink, Callout, DescriptionList, Disclosure, StatusDot } from "@crewlethq/ui";
import type { SetupVerdict, VerifyOutcome } from "~/protocol/index.ts";
import { marked } from "~/ui/Problems.tsx";
import "~/styles/integrations.css";

/**
 * The outcome's tone. A refusal is never drawn as success, nor an outage as a
 * refusal, and what works in part is not the green of what works.
 */
const VERDICT_TONE: Record<VerifyOutcome, "success" | "danger" | "warning" | "neutral"> = {
  works: "success",
  partly: "warning",
  refused: "danger",
  unreachable: "warning",
  unchecked: "neutral",
};

/**
 * Its answer, what it read as pairs, and each thing to act on as its own
 * callout. None of that waits behind a disclosure, because a risk that has to be
 * opened to be read is one that goes unread. What a program or a network said,
 * word for word, does ([WordForWord]): the answer already says what it comes to.
 */
export function VerdictResult({
  verdict,
  app,
}: {
  verdict: SetupVerdict;
  /** The app's own name, for the button that goes there. */
  app: string;
}) {
  const facts = verdict.facts ?? [];
  const warnings = verdict.warnings ?? [];
  return (
    <>
      {/* THE ANSWER WRAPS rather than being cut, since it has to be read whole. */}
      <StatusDot tone={VERDICT_TONE[verdict.outcome] ?? "neutral"} wrap>
        {verdict.summary}
      </StatusDot>
      {(facts.length > 0 || warnings.length > 0 || verdict.said) && (
        <div className="int-verdict">
          {/* A VALUE IS DRAWN AS IT CAME, because it is not a sentence the engine
              wrote: an address must not be read as a config path, and a vendor's
              own words must not become a link in an administrator's console. */}
          {facts.length > 0 && (
            <DescriptionList dense items={facts.map((f) => [f.label, f.value] as const)} />
          )}
          {warnings.map((w, i) => (
            <Callout
              key={i}
              variant={verdict.outcome === "refused" ? "danger" : "warning"}
              title={w.title ? marked(w.title, "inherit") : undefined}
              // THE FORM KEEPS ITS ONE PRIMARY, Connect or Save, right below.
              action={
                w.action_url && <FixAtVendor app={app} href={w.action_url} variant="secondary" />
              }
              live="polite"
            >
              <span className="int-verdict-action">{marked(w.action, "inherit")}</span>
            </Callout>
          ))}
          {verdict.said && <WordForWord said={verdict.said} />}
        </div>
      )}
    </>
  );
}

/**
 * A fix that is made at the vendor, at the address of it: a finding's and a Test's
 * alike. THE BUTTON SAYS THE FIX, where it leads being half of what there is to do.
 */
export function FixAtVendor({
  app,
  href,
  variant,
}: {
  app: string;
  href: string;
  variant: "primary" | "secondary";
}) {
  return (
    <ButtonLink size="small" variant={variant} external href={href}>
      Fix on {app}
    </ButtonLink>
  );
}

/** What a program or a network said of a failure, word for word, folded away under what it comes to. */
export function WordForWord({ said }: { said: string }) {
  return (
    <Disclosure title="Details" size="compact" flush headingLevel="none">
      <p className="mono int-said-words">{said}</p>
    </Disclosure>
  );
}
