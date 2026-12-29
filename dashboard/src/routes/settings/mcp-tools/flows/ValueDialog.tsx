/**
 * Replace a header or variable's value, or set one the server is sent and
 * the store does not hold (`PUT /mcp-servers/{name}/values/{key}`).
 *
 * WRITE-ONLY. The field takes a new value and nothing shows the old one: the
 * engine seals it on a row no reveal answers, decides the variable it is
 * sealed under, and points the key at it (or re-activates the revision that
 * already reads it), so the running server restarts with it.
 *
 * TESTED FIRST. The engine tests the server as it would run with the value,
 * where it runs, and a value the server refuses stores nothing: the refusal
 * is said on the field, with what the test found under it. Where no node
 * answered the test, the person may store it untested, as they may for a
 * per-agent server's own value, which is tested as each agent when that
 * agent's instance starts.
 *
 * AN OAUTH CLIENT'S SECRET (`oauth.client_secret`) is named as one. A service
 * identity's is tested by signing in with it; a person's sign-in sends its
 * client's secret only when the grant renews, which a test does not do, so
 * that one is stored untested (the engine refuses to test it).
 *
 * A RECENT STEP-UP is asked by the engine (`step_up_required`), which the
 * dashboard's one ceremony answers and replays.
 */

import { useState } from "react";
import { Button, Disclosure, FormField, Input, useToast } from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { Refused } from "~/components/Refused.tsx";
import type {
  McpMemberServerStatus,
  McpValueAnswer,
  McpValueRefusal,
  McpValueState,
} from "~/contract/mcp.ts";
import { codeWords } from "~/lib/refusal.ts";
import { CLIENT_SECRET, storeValue } from "../api.ts";
import { TestResult } from "./TestDialog.tsx";

/** What a store came to, beyond a plain success. */
type Outcome =
  | { kind: "idle" }
  | { kind: "refused"; message: string; check: McpValueRefusal["check"] | null }
  /** No node answered the test: the value may be stored untested. */
  | { kind: "unanswered"; message: string }
  /**
   * Nothing the engine wrote came back (no answer, or something in front of
   * it answered): whether the value was stored is not known, and sending the
   * same value again settles it.
   */
  | { kind: "unconfirmed"; message: string };

/** What the toast says of a stored value, by whether its revision is active. */
function storedWords(answer: McpValueAnswer): { variant: "success" | "warning"; message: string } {
  if (answer.reload?.error) {
    return {
      variant: "warning",
      message: `It is sealed as ${answer.variable}, and the revision that reads it is not active yet: ${answer.reload.detail || codeWords(answer.reload.error)}`,
    };
  }
  return {
    variant: "success",
    message: answer.tested
      ? "Tested and sealed. The server restarts with it, and each agent's next turn uses it."
      : "Sealed untested. The server restarts with it, and each agent's next turn uses it.",
  };
}

export function ValueDialog({
  server,
  valueKey,
  grant,
  value,
  onClose,
  onDone,
}: {
  server: McpMemberServerStatus;
  valueKey: string;
  /** The server's OAuth grant (`authorization_code`, `client_credentials`), "" with none. */
  grant: string;
  /** The key as the server's answer lists it; null where it lists no such key yet. */
  value: McpValueState | null;
  onClose: () => void;
  onDone: () => void;
}) {
  const toast = useToast();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState<Outcome>({ kind: "idle" });
  const secret = valueKey === CLIENT_SECRET;
  // A PER-AGENT SERVER'S OWN VALUE is tested as each agent, and a person's
  // sign-in's client secret at its next renewal, so each is stored untested.
  const untested = !server.shared || (secret && grant !== "client_credentials");
  const named = secret ? "Client secret" : valueKey;

  const save = async (test: boolean) => {
    setBusy(true);
    setOutcome({ kind: "idle" });
    const answer = await storeValue(server.name, valueKey, text, { test });
    if (answer.kind === "ok") {
      const words = storedWords(answer.value);
      toast.show({
        variant: words.variant,
        title: `${named} ${value?.set ? "replaced" : "stored"}`,
        message: words.message,
      });
      onDone();
      onClose();
      return;
    }
    setBusy(false);
    if (answer.code === "value_test_failed") {
      const body = answer.body as Partial<McpValueRefusal>;
      setOutcome({ kind: "refused", message: answer.sentence, check: body.check ?? null });
    } else if (answer.code === "" || answer.status === 0) {
      // NO ANSWER OF THE ENGINE'S (`settle` names no code for one it did not
      // write): a gateway's 503 is no test nobody answered, and nothing says
      // whether the value was stored.
      setOutcome({ kind: "unconfirmed", message: answer.sentence });
    } else if (answer.status === 503) {
      setOutcome({ kind: "unanswered", message: answer.sentence });
    } else if (answer.body.stored === true) {
      // SEALED, AND THE CONFIGURATION NOT POINTED AT IT: sending it again finishes the change.
      setOutcome({
        kind: "refused",
        message: `${answer.sentence} The value is sealed; send it again to finish.`,
        check: null,
      });
    } else {
      setOutcome({ kind: "refused", message: answer.sentence, check: null });
    }
  };

  return (
    <Modal
      open
      onClose={onClose}
      title={`${value?.set ? "Replace" : "Set"} ${secret ? "the client secret" : valueKey}`}
      subtitle={server.title}
      size="md"
      onSubmit={() => void save(!untested)}
      footer={
        <>
          <Button variant="secondary" onClick={onClose}>
            Cancel
          </Button>
          {outcome.kind === "unanswered" ? (
            <Button
              variant="secondary"
              loading={busy}
              disabled={text.trim().length === 0}
              onClick={() => void save(false)}
            >
              Save untested
            </Button>
          ) : null}
          <Button
            variant="primary"
            type="submit"
            loading={busy && outcome.kind !== "unanswered"}
            disabled={text.trim().length === 0}
          >
            {untested ? "Save" : "Test and save"}
          </Button>
        </>
      }
      outcome={
        outcome.kind === "unanswered" ? (
          <Refused variant="warning" title="No node answered the test">
            {outcome.message} Nothing was stored. Save it untested to store it anyway.
          </Refused>
        ) : outcome.kind === "unconfirmed" ? (
          <Refused variant="warning" title="Couldn’t confirm the value was stored">
            {outcome.message} Save it again to be sure: the same value is stored.
          </Refused>
        ) : null
      }
    >
      <div className="mcp-stack">
        {/* The title names the header or variable, so the label need not, and
            a label in capitals would rewrite its name. One line says what
            happens to the value; the toast says when it applies. */}
        <FormField
          label="New value"
          helper={
            secret && untested
              ? `Sent to the authorization server when the sign-in renews. The old secret is kept until you save.`
              : untested
                ? `Each agent's instance is started with it. The old value is kept until you save.`
                : `Tested against ${server.title} first. The old value stays if it is refused.`
          }
          error={outcome.kind === "refused" ? outcome.message : undefined}
        >
          {(field) => (
            <Input
              id={field.id}
              aria-describedby={field.describedBy}
              aria-invalid={field.invalid || undefined}
              error={field.invalid}
              type="password"
              spellCheck={false}
              placeholder={value?.set ? "Stored. Type a new value to replace it" : undefined}
              value={text}
              onChange={(e) => setText(e.target.value)}
            />
          )}
        </FormField>
        {outcome.kind === "refused" && outcome.check ? (
          <Disclosure title="What the test found" size="compact" headingLevel="none" flush>
            <TestResult answer={outcome.check} />
          </Disclosure>
        ) : null}
      </div>
    </Modal>
  );
}
