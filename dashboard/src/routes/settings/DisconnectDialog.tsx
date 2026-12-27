/**
 * Taking an integration away, and deciding how far that goes.
 *
 * TWO DIFFERENT ACTS BEHIND ONE BUTTON, which is why this asks rather than
 * just confirming. Removing what the engine registered for ITSELF — the
 * webhooks — is never in question: nothing else uses them, and one left
 * behind delivers a company's events to an engine with no block to route
 * them. Removing the ACCOUNTS it created is a different thing: each is a
 * colleague at that third-party app with commits, comments and history
 * attached, and deleting one because somebody pressed Disconnect is not a
 * decision a button gets to make. So the checkbox is off until it is ticked.
 *
 * The disconnect is ASKED FOR, not done here. The engine keeps the block
 * until the third-party app teardown succeeds, because that block carries the
 * credential the teardown authenticates with, so the card goes to
 * Disconnecting and clears when the loop finishes.
 *
 * WHAT HOLDS ONE THAT DOES NOT FINISH IS SAID, because the two causes have
 * different ways out. A third-party app that will not let go is forced past
 * ("Disconnect anyway"). A revision the company's settings refuse is not the
 * vendor's doing, and forcing writes the same revision, so the dialog names
 * the settings (each path a chip), says where they are changed, and offers
 * Disconnect again: telling a person the vendor was in the way sent them to
 * look where nothing was wrong.
 *
 * A FORCE NOBODY CONFIRMED IS NOT FORCED AGAIN ([unconfirmedWords]): it may
 * already be the company, and a second one stores another revision. The
 * dialog says so, and where to look.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  ConsequenceList,
  InlineCode,
  ResourceName,
  type ConsequenceItem,
} from "@crewlethq/ui";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { PlugGlyph, ExternalLinkGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { marked } from "~/ui/Problems.tsx";
import { storedUnconfirmedSentence } from "~/lib/configRefusal.ts";
import { refusalText } from "~/lib/refusal.ts";
import { pathSegment, rest, RestError, retryAfterMs } from "~/protocol/index.ts";
import type { SetupConsentRevocation } from "~/contract/setup.ts";

/**
 * How long one surface is waited out in all, while the engine says a wait
 * clears what refused it: a pass holding the surface (`surface_busy`), or a
 * condition of the node a wait clears (a store too busy, a fleet it lost touch
 * with). The dialog cannot be closed while it waits, so the wait is bounded:
 * THREE of the reconcile loop's fifteen-second intervals
 * (`integration.Interval`), by which the tick it met has let go, so a surface
 * still held is a long pass (four minutes at most, `setup.PassDeadline`), and
 * a condition has been asked again at its longest hint (`RETRY_AFTER_MAX_MS`).
 * Past it the operator is told what refused, and Disconnect again resumes.
 */
const WAIT_WINDOW_MS = 45_000;

const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms));

/**
 * disconnectOne asks for one surface's disconnect, sitting out what the engine
 * says a wait clears: EVERY REFUSAL IT WROTE NAMING A WAIT, asked again on it
 * (`retryAfterMs`, bounded), a busy surface or a condition of the node, since
 * every step is idempotent. One naming none (a condition no wait clears, whose
 * sentence says what does), a proxy's and every other refusal are said at
 * once, as is a forced one whose outcome is unknown, which is no refusal: its
 * revision may already be the company, and sent again it makes another. A
 * wait that would end past the window is not begun.
 */
async function disconnectOne(
  kind: string,
  removeSeats: boolean,
  force: boolean,
  waiting: (on: RestError | null) => void,
): Promise<unknown> {
  const until = Date.now() + WAIT_WINDOW_MS;
  for (;;) {
    try {
      const answer = await rest.del(`/setup/integrations/${pathSegment(kind)}`, {
        remove_seats: removeSeats,
        force,
      });
      waiting(null);
      return answer;
    } catch (err) {
      if (!(err instanceof RestError) || err.retryHint === null) throw err;
      if (err.body.outcome === "unknown") throw err;
      const wait = retryAfterMs(err.retryHint);
      if (wait === null || Date.now() + wait > until) throw err;
      waiting(err);
      await sleep(wait);
    }
  }
}

/**
 * What the dialog says while it sits a refusal out: its own sentence for a
 * busy surface, which is no fault, and the engine's for a condition of the
 * node, as a screen waiting one out draws it (`RefusedByTheNode`).
 */
function waitWords(name: string, refusal: RestError): string {
  return refusal.code === "surface_busy"
    ? `Waiting for ${name} to finish provisioning.`
    : refusal.detail || refusal.sentence;
}

/**
 * What a FORCED disconnect nobody could confirm says, or null for an answer
 * that settles it. The engine's unknown outcome stored the revision dropping
 * the block and got no answer to its activation
 * (`configapi.RefuseActivationUnknown`), said as every config write says it,
 * with the active revision as where to look; one the engine did not write
 * ([RestError.unanswered]) says who answered ([refusalText]). Neither is a
 * refusal.
 */
function unconfirmedWords(err: unknown): string | null {
  if (!(err instanceof RestError)) return null;
  const unsure = "The change may or may not have landed. Open Configuration before trying again.";
  if (err.unanswered) return `${refusalText(err)} ${unsure}`;
  if (err.body.outcome !== "unknown") return null;
  const stored = typeof err.body.stored_revision_id === "string" ? err.body.stored_revision_id : "";
  const node = typeof err.body.node === "string" ? err.body.node : "";
  return stored ? storedUnconfirmedSentence(stored, node, "Open Configuration") : unsure;
}

export function DisconnectDialog({
  name,
  kinds,
  stuck,
  stuckOn,
  apps,
  appPath,
  module,
  avatarOf,
  onClose,
  onDone,
}: {
  /** The tool's name, as the catalogue writes it. */
  name: string;
  /** How each agent whose app is removed is drawn, by handle, off the chart. */
  avatarOf?: (handle: string) => AgentAvatar | null | undefined;
  /** The wire key of the surface being disconnected. */
  /**
   * Every surface this card covers, in the order they are taken away.
   *
   * A CARD IS THE UNIT, not a surface: Atlassian is an organization and two
   * products, and taking only the first left the other two connected under a
   * card still reading Connected.
   */
  kinds: string[];
  /**
   * Why a disconnect already asked for has not finished, when one has not.
   *
   * THE REASON THIS IS A PROP. Forcing used to appear only after the REQUEST
   * failed — but a teardown fails in the LOOP, minutes later, so the request
   * had already answered 202 and the only way out of a permanently refusing
   * app was a shell. The card knows the surface is stuck; the dialog needs
   * telling so it can offer the way out.
   */
  stuck?: string;
  /** What holds [stuck]: the third-party app, or the company's settings. */
  stuckOn?: "vendor" | "settings";
  /**
   * The per-agent apps this disconnect cannot delete on its own, with the
   * page a person deletes each one from.
   *
   * GitHub is the case: uninstalling an app revokes its access, and that the
   * engine does, but there is no endpoint at any permission for deleting the
   * app registration. Offering the links beside the checkbox is the honest
   * shape: the engine says what it will do, and hands over what it cannot.
   */
  apps?: { handle: string; name: string; url: string }[];
  /**
   * What a person clicks at the third-party app to finish one of them off,
   * once the link has opened it. The app's own words, stated once because it
   * is the same for every agent.
   */
  appPath?: string;
  /**
   * A connection to an installed module: Crewlet made no account and no webhook
   * there, so none is offered or said to go. `address` is whether a person gave
   * the app the address its events arrive at, and `agents` whether each agent has
   * something of its own there.
   */
  module?: { address: boolean; agents: boolean } | undefined;
  onClose: () => void;
  onDone: () => void;
}) {
  const [removeSeats, setRemoveSeats] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(stuck ?? null);
  // WHETHER THE SETTINGS HOLD IT: the loop's word for a stuck disconnect, or a
  // request the config refused (`validation_error`), which forcing would only
  // be refused again for.
  const [bySettings, setBySettings] = useState(stuckOn === "settings");
  /**
   * The credentials the engine has left in the store, once it has answered.
   *
   * NAMED, NOT DELETED, deliberately: one an operator may be sharing with
   * another deployment is not something a Disconnect button decides about.
   * The API has always said so and has always returned the list — and this
   * dialog threw every response away and closed, so nobody ever saw it.
   */
  const [orphans, setOrphans] = useState<string[] | null>(null);
  /**
   * The refusal being sat out, while the engine says a wait clears it: a
   * surface busy being provisioned, or a condition of the node.
   *
   * Shown instead of the error banner, because it is not one: the disconnect
   * has not failed, it has not started yet, and the next attempt is already
   * scheduled.
   */
  const [waitingOn, setWaitingOn] = useState<RestError | null>(null);
  /**
   * What a forced disconnect nobody could confirm says ([unconfirmedWords]),
   * in place of the error banner and its force.
   */
  const [unconfirmed, setUnconfirmed] = useState<string | null>(null);
  /**
   * Whether the engine still OWES a teardown, which decides what the credential
   * list may tell somebody to do with it.
   *
   * The two answers this route gives are not the same event. Forcing drops the
   * block there and then and answers `removed: true`: nothing else is going to
   * run, so whatever the app still holds is the operator's now. The ordinary
   * path answers 202 and `disconnecting: true` — the intent is recorded and the
   * reconcile loop performs the teardown afterwards, AUTHENTICATING WITH THE
   * VERY CREDENTIALS this dialog lists.
   *
   * Read as completion, the second one put those names under the word
   * "disconnected" and told an operator to revoke each one. Doing that before
   * the loop runs leaves the teardown unable to sign in — and it retries, so
   * the surface sits in Disconnecting with a dead credential while the accounts
   * it was meant to remove stay live.
   */
  const [owed, setOwed] = useState(false);

  async function submit(force: boolean) {
    setBusy(true);
    setError(null);
    setUnconfirmed(null);
    setWaitingOn(null);
    try {
      // ONE AT A TIME, in order, and the first refusal stops the rest.
      //
      // The organization goes LAST on Atlassian because the two products are
      // reached with their own credentials and the organization's is what
      // removes the accounts: taking it first would strand whatever the
      // products still hold. Which is also why a surface refused for now is
      // RETRIED rather than skipped: carrying on past it would take the
      // organization away from a product that still needs it.
      const left = new Set<string>();
      // ANY surface, not all of them. A card is several requests, and one
      // still owing a teardown is enough to make revoking now unsafe: the
      // names are unioned, so one on the list may be what THAT surface
      // authenticates with.
      let stillOwed = false;
      for (const kind of kinds) {
        const answer = (await disconnectOne(kind, removeSeats, force, setWaitingOn)) as
          | { orphaned_secrets?: string[]; disconnecting?: boolean; oauth?: SetupConsentRevocation }
          | undefined;
        if (answer?.disconnecting) stillOwed = true;
        for (const name of answer?.orphaned_secrets ?? []) left.add(name);
      }
      setWaitingOn(null);
      onDone();
      if (left.size === 0) {
        // NOTHING TO WARN ABOUT. There is no credential to revoke early, so
        // an owed teardown is the card's business rather than this dialog's.
        onClose();
        return;
      }
      // HELD OPEN, because closing is what lost the list. The disconnect has
      // already been asked for — onDone has run — so what is left on screen
      // is the part the operator still has to do.
      setOwed(stillOwed);
      setOrphans([...left].sort());
    } catch (err) {
      const unsure = force ? unconfirmedWords(err) : null;
      if (unsure !== null) {
        setUnconfirmed(unsure);
        return;
      }
      // IN A PERSON'S WORDS, NEVER EMPTY AND NEVER A CODE (`message` fell back
      // to one): the engine's, or who answered where it did not
      // ([refusalText]). The settings' refusal is the engine's alone, and keeps
      // its detail whole, whose paths the banner marks.
      const held =
        err instanceof RestError && !err.unanswered && err.code === "validation_error" ? err : null;
      setError(held?.detail || refusalText(err));
      setBySettings(held !== null);
    } finally {
      setWaitingOn(null);
      setBusy(false);
    }
  }

  // WHAT IS LEFT TO DO, once the disconnect has been asked for. The engine
  // does not delete a company's credentials and never has; this is the half
  // of that promise nobody could see.
  if (orphans) {
    return (
      <Modal
        open
        title={owed ? `Disconnecting ${name}` : `${name} disconnected`}
        icon={<PlugGlyph size="md" />}
        onClose={onClose}
        // `md` IS 560, AND THIS WAS 520. Nothing chose 520: the setup dialog
        // this card's other button opens has always been 560, and the two
        // surfaces of one screen differing by forty pixels is exactly the
        // drift a published scale removes.
        size="md"
        // THE BODY IS THE STACK, which is what the `.col gap-3` wrapper
        // inside it used to be. One of them is enough.
        stackBody
        footer={
          <Button variant="primary" onClick={onClose}>
            Done
          </Button>
        }
      >
        <p className="t-body secondary" style={{ margin: 0 }}>
          These credentials stay in your secret store.
        </p>
        <ConsequenceList
          items={orphans.map((name) => ({
            kind: "fact",
            key: name,
            tone: "kept",
            text: <ResourceName>{name}</ResourceName>,
          }))}
        />
        {/* THE ORDER MATTERS WHILE A TEARDOWN IS STILL OWED, and getting it
            wrong is not cosmetic: the loop removes the webhooks and the
            accounts AFTERWARDS, using these very credentials. Revoke one
            first and the teardown cannot authenticate — and it retries, so
            the card sits in Disconnecting for ever over accounts that are
            still live. Told to wait, the operator does the same work in the
            order that works. */}
        {owed ? (
          <p className="t-body secondary" style={{ margin: 0 }}>
            <strong>Wait until the card stops showing Disconnecting</strong>, then revoke each one
            and remove it with <InlineCode close=".">crewlet secrets unset &lt;name&gt;</InlineCode>
          </p>
        ) : (
          <p className="t-body secondary" style={{ margin: 0 }}>
            Revoke each one at the app, then remove it with{" "}
            <InlineCode close=".">crewlet secrets unset &lt;name&gt;</InlineCode>
          </p>
        )}
      </Modal>
    );
  }

  const handedOver = removeSeats && apps !== undefined && apps.length > 0;
  const moduleConsequences: ConsequenceItem[] = [
    { kind: "fact", key: "wrote", tone: "kept", text: "What agents wrote there stays." },
    {
      kind: "fact",
      key: "kept",
      tone: "warning",
      text: "What Crewlet made and kept for this connection is deleted.",
    },
    ...(module?.agents
      ? [
          {
            kind: "fact" as const,
            key: "agents",
            tone: "warning" as const,
            text: "What each agent signs in with is deleted. Its account there stays.",
          },
        ]
      : []),
    ...(module?.address
      ? [
          {
            kind: "fact" as const,
            key: "address",
            tone: "warning" as const,
            text: `${name} keeps sending events until you remove Crewlet’s address there. They are refused.`,
          },
        ]
      : []),
  ];
  const consequences: ConsequenceItem[] = [
    {
      kind: "choice",
      key: "accounts",
      label: "Also remove the accounts Crewlet created",
      description: "Deletes each agent’s account.",
      tone: "danger",
      checked: removeSeats,
      disabled: busy,
      onCheckedChange: setRemoveSeats,
    },
    { kind: "fact", key: "wrote", tone: "kept", text: "What they wrote stays." },
    {
      kind: "fact",
      key: "given",
      tone: "kept",
      text: "Each agent is turned off there and keeps what it was given, so connecting again and turning it on restores it.",
    },
    ...(handedOver
      ? [
          {
            kind: "fact" as const,
            key: "apps",
            tone: "warning" as const,
            text: (
              <>
                Each agent’s app is uninstalled. Delete the apps yourself
                {appPath ? <> at {marked(appPath)}</> : null}.
              </>
            ),
          },
        ]
      : []),
  ];

  // A DISCONNECT IS SEVERAL SURFACES IN ORDER, and one may be sat out for up
  // to forty-five seconds: `submitting` holds the dialog open.
  return (
    <ConfirmModal
      open
      destructive
      shape="framed"
      size="md"
      title={`Disconnect ${name}`}
      icon={<PlugGlyph size="md" />}
      onClose={onClose}
      onConfirm={() => submit(false)}
      submitting={busy}
      message={
        module
          ? `Agents stop working in ${name}.`
          : `Agents stop working in ${name}, and its webhooks are removed.`
      }
      consequencesHeading="When you disconnect"
      consequences={module ? moduleConsequences : consequences}
      confirmLabel="Disconnect"
    >
      {/* WHO IS LEFT, and where: the engine uninstalls each agent's app and
          cannot delete the app itself, so each agent is named with the page
          that finishes it off. */}
      {handedOver && (
        <ul className="int-rows">
          {apps.map((app) => (
            <li key={app.handle} className="int-row int-seat-row">
              {/* DECORATIVE: the row states the agent's name beside it. */}
              <SeatAvatar
                name={app.name || app.handle}
                kind="agent"
                avatar={avatarOf?.(app.handle)}
                size="sm"
                decorative
              />
              <div className="int-row-identity">
                <span className="int-row-name">{app.name || app.handle}</span>
              </div>
              <a className="t-caption int-row-link" href={app.url} target="_blank" rel="noreferrer">
                <ExternalLinkGlyph size="xs" />
                Link to delete
              </a>
            </li>
          ))}
        </ul>
      )}

      {/* NOT AN ERROR, so not the error banner. Something else is writing
          at this surface — a reconcile tick, or an operator's own pass — or
          the node met a condition a wait clears, and the disconnect has not
          failed, it has not started yet. This dialog used to stop dead at
          that refusal, which on a card covering three surfaces left the
          tool half disconnected. */}
      {waitingOn && !error && (
        // NOT AN ERROR AND NOT A WARNING, so the neutral tone and the clock
        // rather than either feedback mark: nothing has failed, and the next
        // attempt is already scheduled.
        <Callout variant="neutral">
          <span>{waitWords(name, waitingOn)}</span>
        </Callout>
      )}

      {error && bySettings && (
        <Callout
          variant="warning"
          role="alert"
          title="The company’s settings refused it"
          action={
            <a className="t-link" href={href(["settings", "config"])}>
              Open Configuration
            </a>
          }
        >
          {stuck ? `What ${name} held is removed. ` : ""}Removing {name} breaks this rule:{" "}
          {marked(error)} Change the rule, then disconnect again.
        </Callout>
      )}

      {error && !bySettings && (
        <Callout
          variant="danger"
          role="alert"
          title={stuck ? `${name} hasn’t let the disconnect finish` : undefined}
          action={
            // The way out of a teardown that can never succeed, offered only after one failed.
            <Button
              size="small"
              variant="secondary"
              onClick={() => void submit(true)}
              disabled={busy}
            >
              Disconnect anyway
            </Button>
          }
        >
          {error} Disconnecting anyway leaves anything still there for you to remove.
        </Callout>
      )}

      {/* NO FORCE OFFERED: a second one stores another revision. The ordinary
          Disconnect stays, since it stores none (every step is idempotent). */}
      {unconfirmed && (
        <Callout
          variant="warning"
          role="alert"
          title="Couldn’t confirm the disconnect"
          action={
            <a className="t-link" href={href(["settings", "config"])}>
              Open Configuration
            </a>
          }
        >
          {unconfirmed}
        </Callout>
      )}
    </ConfirmModal>
  );
}
