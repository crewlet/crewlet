/**
 * The setup step a growth product adds to a connect form, `add_identity`: an
 * identity Crewlet acts as (a seat's growth identity, or the company's read
 * identity) that a person adds at the vendor, at the role named, in the place
 * named. Only a person can, so the step shows the email to copy, the role and
 * where, and whether the engine has seen it.
 */

import { Copyable, Tag, Text, VendorUI } from "@crewlethq/ui";
import type { VendorTextPart } from "~/contract/vendortext.ts";
import { VendorWords } from "~/ui/VendorWords.tsx";
import "~/styles/growth.css";

/** Where an identity step stands: seen at the vendor, seen missing, or not looked at yet (`setup.IdentityStep.State`). */
export type IdentityState = "present" | "missing" | "unknown";

/** A `add_identity` requirement's step (`setup.IdentityStep`). */
export interface AddIdentityStep {
  /** The email the person adds at the vendor. */
  email: string;
  /** The vendor's role to give it: its own ID and its name. */
  role: { id: string; name: string };
  /** Where at the vendor the person adds it: how to reach the page, the page linked. */
  where: VendorTextPart[];
  /** Whose identity it is: the company's read identity, or one seat's. */
  level: "company" | "seat" | (string & {});
  /** The seat's name, for a seat's identity. */
  seat?: string;
  state: IdentityState | (string & {});
}

const IDENTITY_TAG: Readonly<
  Record<IdentityState, { words: string; variant: "success" | "warning" | "neutral" }>
> = {
  present: { words: "Added", variant: "success" },
  missing: { words: "Not added yet", variant: "warning" },
  unknown: { words: "Not checked yet", variant: "neutral" },
};

export function AddIdentity({
  step,
  product,
  why,
}: {
  step: AddIdentityStep;
  product: string;
  why?: VendorTextPart[] | undefined;
}) {
  const tag = IDENTITY_TAG[step.state as IdentityState] ?? IDENTITY_TAG.unknown;
  const whose =
    step.level === "company"
      ? `The company's read identity, which collects ${product}'s figures for every board.`
      : `${step.seat ?? "This agent"}'s own identity at ${product}.`;
  return (
    <section className="growth-step" aria-label={`Add ${step.email} to ${product}`}>
      <div className="growth-step__head">
        <Text as="span" variant="label">
          Add this identity at {product}
        </Text>
        <Tag size="sm" variant={tag.variant}>
          {tag.words}
        </Tag>
      </div>
      <Text as="p" tone="secondary">
        {whose}
      </Text>
      <Copyable
        value={step.email}
        variant="block"
        monospace
        truncate={false}
        ariaLabel={`Copy ${step.email}`}
      />
      <dl className="growth-step__facts">
        <dt>Role</dt>
        <dd>
          <VendorUI path={step.role.name} />
          {why && why.length > 0 ? (
            <>
              : <VendorWords text={why} />
            </>
          ) : null}
        </dd>
        <dt>Where</dt>
        <dd>
          <VendorWords text={step.where} />
        </dd>
      </dl>
    </section>
  );
}
