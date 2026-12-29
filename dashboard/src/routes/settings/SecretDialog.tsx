/**
 * Storing a credential, and editing one.
 *
 * ONE DIALOG FOR BOTH, because they are one write: `PUT /secrets/{name}` does
 * not care whether a row was there, and a second dialog would be a second
 * place for the keyring refusal, the size cap and the name rule to be handled
 * differently. What changes between them is whether the name is still the
 * operator's to choose.
 *
 * THE VALUE NEVER ARRIVES WITH THE FORM. A rotation opens on an empty secret
 * field, and that is not an oversight: the engine's one route that returns a
 * value is break-glass and logs the access, so this page has never held one
 * and must not start. [Field] refuses a default value for a secret kind for
 * the same reason.
 *
 * THE NAME RULE IS COPY, NOT A SECOND REGEX. A secret is keyed by
 * environment-variable name and the engine refuses anything else by name,
 * carrying the rule in its own refusal. A pattern written here too would be a
 * fourth copy of the ${VAR} grammar, and the two the engine already retired
 * had both drifted: one displayed a literal secret unmasked, the other would
 * mint a credential into a variable nothing reads. So the help line says the
 * rule and the engine remains the judge.
 */

import { useState } from "react";
import { Button, Callout, InlineCode, ValueField } from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { KeyGlyph } from "@crewlethq/icons/glyphs";
import { isReferenceName, isWholeReference } from "~/lib/references.ts";
import { pathSegment, rest } from "~/protocol/index.ts";
import { refusalText } from "~/lib/refusal.ts";
import { reloadFailure } from "./secretReload.ts";

export function SecretDialog({
  /** The name being edited, or "" to store a new one. */
  editing,
  /**
   * The config fields that read this name, or null when the reference index
   * could not be read. Shown on a rotation because the value a running seat
   * holds was captured when its provider was built, so an operator needs to
   * know how many of them are about to go stale.
   */
  paths,
  onClose,
  onDone,
}: {
  editing: string;
  paths: string[] | null;
  onClose: () => void;
  onDone: (name: string) => void;
}) {
  const [name, setName] = useState(editing);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // THE VALUE IS STORED AND NOT IN USE: the write answered 200, and its
  // re-activation did not land. The dialog stays to say so.
  const [unapplied, setUnapplied] = useState<string | null>(null);
  const readers = paths ?? [];

  // THE RULE THE HELP STATES, checked as it is typed: the engine refused a
  // name it breaks in a sentence about `${VAR}` at the foot of the form.
  const nameWrong = editing ? null : secretNameProblem(name.trim());

  async function submit() {
    if (busy || !name.trim() || value === "" || nameWrong) return;
    setBusy(true);
    setError(null);
    try {
      // THE PATH SEGMENT IS ENCODED, and the value goes as the body. A name
      // is the operator's text until the engine has judged it, so it cannot
      // be pasted into a URL raw.
      const answer = await rest.putText("/secrets/" + pathSegment(name.trim()), value);
      onDone(name.trim());
      const failure = reloadFailure(answer);
      if (failure) {
        setUnapplied(failure);
        return;
      }
      onClose();
    } catch (err) {
      // IN A PERSON'S WORDS, NEVER EMPTY AND NEVER A CODE: the engine's, or
      // who answered where it did not ([refusalText]). `message` said a
      // gateway's detail as the engine's, and the engine's bare code where its
      // refusal named nothing more.
      setError(refusalText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal
      open
      title={editing ? `Edit ${editing}` : "Add secret"}
      icon={<KeyGlyph size="md" />}
      onClose={onClose}
      // WHILE THE WRITE IS IN FLIGHT the veil, Escape and the close control
      // all stop closing, and the control says why rather than looking inert:
      // a credential whose outcome the operator has not seen must not be
      // abandoned by a stray press.
      dismissable={!busy}
      closeDisabledReason="Waiting for the store to answer."
      // `md` IS 560, AND THIS WAS 520. The number was never a decision — the
      // remove dialog one press away on this same screen has always been 560,
      // and two surfaces on one screen differing by forty pixels for no
      // stated reason is what a published scale is for. Both are `md` now.
      size="md"
      // WHAT `.dialog-body col gap-3` WAS. The body is the stack now, so the
      // fields and the banners under them are its own children.
      stackBody
      onSubmit={() => void submit()}
      footer={
        unapplied ? (
          <Button variant="primary" onClick={onClose}>
            Close
          </Button>
        ) : (
          <>
            <Button variant="ghost" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button
              type="submit"
              variant="primary"
              disabled={busy || !name.trim() || value === "" || nameWrong !== null}
            >
              {busy ? "Saving" : editing ? "Save" : "Add"}
            </Button>
          </>
        )
      }
      outcome={
        unapplied ? (
          <Callout variant="warning" role="alert">
            <span className="col" style={{ gap: 4 }}>
              <span>Saved, but the company is still using the old value.</span>
              <span className="t-caption">{unapplied}</span>
              <span className="t-caption">It switches at the next configuration change.</span>
            </span>
          </Callout>
        ) : (
          error && (
            <Callout variant="danger" role="alert">
              <span>{error}</span>
            </Callout>
          )
        )
      }
    >
      {editing ? (
        <p className="t-body secondary" style={{ margin: 0 }}>
          Replaces <InlineCode>{editing}</InlineCode> on every node.
        </p>
      ) : (
        <ValueField
          label="Name"
          value={name}
          onChange={setName}
          autoFocus
          // "e.g." so the example reads as a hint rather than as a value
          // already typed: an upper-case identifier in the tertiary tone
          // still looked like a pre-filled field at a glance.
          placeholder="e.g. SENTRY_TOKEN_SWE"
          help="Letters, digits and underscores. Can’t start with a digit."
          error={nameWrong ?? undefined}
        />
      )}

      {/* A BOX THAT KEEPS LINE BREAKS, with a file picker: a stored value may
          be a PEM key, and a one-line password box strips the lines from a
          paste, which no reader of the key then parses. */}
      <ValueField
        label={editing ? "New value" : "Value"}
        kind="secret-multiline"
        rows={3}
        isReference={isWholeReference}
        value={value}
        onChange={setValue}
        autoFocus={Boolean(editing)}
        help="Encrypted when saved. It can’t be viewed later."
      />

      {editing && readers.length > 0 && !unapplied && (
        <Callout variant="neutral">
          {/* WHEN it takes effect, because a rotation that appears to succeed
              and quietly does not is the failure the store exists to remove.
              Saving re-activates the configuration that reads it (ADR-0070);
              a run already going keeps the value it started with, and a
              re-activation that fails is said below rather than here. */}
          {readers.length === 1 ? "One field uses it." : `${readers.length} fields use it.`} Saving
          switches them to the new value. Runs already going finish on the old one.
        </Callout>
      )}
    </Modal>
  );
}

/** What is wrong with a secret's name, or null for one `${VAR}` can name. */
export function secretNameProblem(name: string): string | null {
  if (name === "" || isReferenceName(name)) return null;
  if (/^[0-9]/.test(name)) return "A name can’t start with a digit.";
  const odd = [...name].find((c) => !/[A-Za-z0-9_]/.test(c)) ?? "";
  return /\s/.test(odd)
    ? "A name has no spaces: use underscores."
    : `“${odd}” can’t be in a name: use letters, digits and underscores.`;
}
