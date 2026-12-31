/**
 * Taking an integration away, and deciding how far that goes.
 *
 * THE QUESTION IS WHAT THE KIND OF CONNECTION MAKES IT. A module's may have
 * made each agent an ACCOUNT, a colleague at that app with work and history
 * attached, and deleting one because somebody pressed Disconnect is not a
 * decision a button gets to make, so its checkbox is off until it is ticked.
 * SSH (no `module`) makes nothing at a server for an agent: what goes is the
 * list of servers, and what stays is the authority each of them trusts.
 *
 * The disconnect is ASKED FOR, not done here. The engine keeps the block
 * until the third-party app teardown succeeds, because that block carries the
 * credential the teardown authenticates with, so the card goes to
 * Disconnecting and clears when the loop finishes.
 *
 * WHAT HOLDS ONE THAT DOES NOT FINISH IS SAID, because the two causes have
 * different ways out. A third-party app that will not let go is forced past,
 * which is ANOTHER QUESTION in the place of the first: nothing is taken away
 * at the app any more, so it says what stays there and what a person does with
 * it, and its one button is "Disconnect anyway". "Try again" asks the first way
 * once more. A revision the company's settings refuse is not the
 * vendor's doing, and forcing writes the same revision, so the dialog names
 * the settings (each path a chip), says where they are changed, and offers
 * Disconnect again: telling a person the vendor was in the way sent them to
 * look where nothing was wrong.
 *
 * A FORCE NOBODY CONFIRMED IS NOT FORCED AGAIN ([unconfirmedWords]): it may
 * already be the company, and a second one stores another revision. The
 * dialog says so, and where to look.
 */

import { useEffect, useState } from "react";
import {
  Button,
  Callout,
  ButtonLink,
  ConsequenceList,
  Link,
  ResourceName,
  type ConsequenceItem,
} from "@crewlethq/ui";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import { Refused } from "~/components/Refused.tsx";
import { PlugGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { integrationDocHref } from "./integrations/docs.ts";
import { marked } from "~/ui/Problems.tsx";
import { storedUnconfirmedSentence } from "~/lib/configRefusal.ts";
import { asSentence } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { pathSegment, rest, RestError, retryAfterMs } from "~/protocol/index.ts";
import type { SetupConsentRevocation } from "~/contract/setup.ts";
import { andList } from "~/lib/words.ts";
import type { JobHeld } from "./integrations/UsedFor.tsx";
import type { AccountsThere } from "./integrations/accounts.ts";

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

/**
 * How long the question waits to know what it is about. An answer takes well
 * under a second; an app that is down answers late or never, and that is when
 * somebody disconnects it.
 */
const READ_WINDOW_MS = 10_000;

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

/**
 * The accounts that stay at the app once nobody takes them away there, and what a person does
 * about them. ALL OF THEM, since nothing in Crewlet lists them afterwards, and one that another
 * app uses too is never among those to delete.
 */
function accountsLeft(name: string, { who, shared = [] }: AccountsThere): string[] {
  if (!who)
    return [
      `An account that Crewlet made for an agent stays at ${name} and may still be on. Delete it there if nothing else uses it.`,
    ];
  const said = shared.map(({ who: of, at, unread }) => {
    const one = of.length === 1;
    const accounts = `The ${one ? "account" : "accounts"} Crewlet made for ${andList(of)}`;
    if (unread)
      return `${accounts} may also be used for ${andList(at)}, which Crewlet could not check. Delete ${one ? "it only if it isn’t" : "only those that aren’t"}.`;
    return one
      ? `${accounts} is also used for ${andList(at)}. Keep it, and take away only its access to ${name}, such as roles and tokens.`
      : `${accounts} are also used for ${andList(at)}. Keep them, and take away only their access to ${name}, such as roles and tokens.`;
  });
  if (who.length === 0) return said;
  const alone =
    who.length === 1
      ? `The account Crewlet made for ${who[0]} stays at ${name} and may still be on. Delete it there.`
      : `The accounts Crewlet made for ${andList(who)} stay at ${name} and may still be on. Delete each there.`;
  return [alone, ...said];
}

/** The agents the same steps are for: all of up to three, else two and how many more. */
function agentsNamed(who: readonly string[]): string {
  if (who.length === 1) return who[0]!;
  return `each of ${andList(who.length > 3 ? [...who.slice(0, 2), `${who.length - 2} more`] : who)}`;
}

export function DisconnectDialog({
  name,
  kinds,
  stuck,
  stuckOn,
  removing = false,
  keys = false,
  jobs: jobsRead = [],
  module,
  servers,
  accounts: accountsRead,
  onClose,
  onDone,
}: {
  /** The tool's name, as the catalogue writes it. */
  name: string;
  /** The wire key of the surface being disconnected. */
  /**
   * Every surface this card covers, in the order they are taken away.
   *
   * A CARD IS THE UNIT, not a surface: taking only the first would leave the
   * others connected under a card still reading Connected.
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
  /** The disconnect already asked for also removes the accounts, which asking again keeps to. */
  removing?: boolean;
  /** A person entered a key or a token here, which the disconnect leaves under Secrets. */
  keys?: boolean;
  /**
   * What the company uses the app for. The engine refuses to disconnect its
   * chat, tracker or knowledge base, so the dialog says what to move first
   * rather than ask a question whose yes is refused.
   */
  jobs?: readonly JobHeld[] | "reading";
  /**
   * A connection to an installed module. `address` is whether a person gave the
   * app the address its events arrive at, `events` whether it sends any, however
   * it came by the address, and `agents` whose the accounts are
   * that its agents have there: a person `gave` each what it signs in with, and
   * the account outlives the connection, or the module's program `made` them,
   * and `accounts` is what becomes of those, once the engine has said it.
   */
  module?: { address: boolean; events?: boolean; agents?: "gave" | "made" | undefined } | undefined;
  accounts?: AccountsThere | "reading" | undefined;
  /** How many servers SSH lists, once read. */
  servers?: number | undefined;
  onClose: () => void;
  onDone: () => void;
}) {
  // NOTHING IS ANSWERED BEFORE THE QUESTION IS WHOLE: whoever pressed while it
  // was still being read was never asked about the accounts, which nothing in
  // Crewlet can remove afterwards.
  const [waitedLong, setWaitedLong] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setWaitedLong(true), READ_WINDOW_MS);
    return () => clearTimeout(timer);
  }, []);
  const jobs = jobsRead === "reading" ? [] : jobsRead;
  const accounts = accountsRead === "reading" ? { made: true, off: undefined } : accountsRead;
  const reading = !waitedLong && (jobsRead === "reading" || accountsRead === "reading");
  const [removeSeats, setRemoveSeats] = useState(removing);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(stuck ?? null);
  // WHETHER THE SETTINGS HOLD IT: the loop's word for a stuck disconnect, or a
  // request the config refused (`validation_error`), which forcing would only
  // be refused again for.
  const [bySettings, setBySettings] = useState(stuckOn === "settings");
  // WHICH QUESTION IS ASKED: whether to disconnect, or, once that failed, whether to
  // disconnect anyway. Not where forcing would be refused too: by the settings, or
  // because something else has to be done first (`conflict`), as moving the
  // company's chat to another app.
  const [anyway, setAnyway] = useState(!!stuck && stuckOn !== "settings");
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
    setAnyway(force);
    setError(null);
    setUnconfirmed(null);
    setWaitingOn(null);
    try {
      // ONE AT A TIME, in order, and the first refusal stops the rest.
      //
      // A surface refused for now is RETRIED rather than skipped: carrying on
      // past it could take away what it still needs.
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
      if (left.size === 0 || !module) {
        // NOTHING TO DO NEXT. There is no credential to revoke: what SSH leaves
        // sealed is its own authority, which the question said stays.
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
        setAnyway(false);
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
      setAnyway(
        held === null && !(err instanceof RestError && !err.unanswered && err.code === "conflict"),
      );
    } finally {
      setWaitingOn(null);
      setBusy(false);
    }
  }

  // WHAT IS LEFT TO DO, once the disconnect has been asked for. The engine
  // does not delete a company's credentials and never has; this is the half
  // of that promise nobody could see.
  if (orphans) {
    const it = orphans.length === 1 ? "it" : "each one";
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
          {orphans.length === 1 ? "This key stays" : "These keys stay"} under{" "}
          <Link href={href(["settings", "secrets"])}>Secrets</Link>.
        </p>
        <ConsequenceList
          items={orphans.map((name) => ({
            kind: "fact",
            key: name,
            tone: "kept",
            text: (
              <Link href={href(["settings", "secrets", name])}>
                <ResourceName>{name}</ResourceName>
              </Link>
            ),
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
            <strong>Wait until {name} no longer shows Disconnecting</strong>: until then Crewlet
            signs in with {it} to clean up there. Then revoke {it} at {name}, and remove {it} under
            Secrets.
          </p>
        ) : (
          <p className="t-body secondary" style={{ margin: 0 }}>
            Revoke {it} at {name}, then remove {it} under Secrets.
          </p>
        )}
      </Modal>
    );
  }

  if (jobs.length > 0) {
    return (
      <Modal
        open
        title={`Disconnect ${name}`}
        icon={<PlugGlyph size="md" />}
        onClose={onClose}
        size="md"
        stackBody
        footer={
          <>
            <Button variant="ghost" onClick={onClose}>
              Cancel
            </Button>
            <ButtonLink
              variant="primary"
              href={href(["company", "integrations", kinds[0]!], { tab: "settings" })}
              onClick={onClose}
            >
              Choose another
            </ButtonLink>
          </>
        }
      >
        <p className="t-body" style={{ margin: 0 }}>
          {name} is your company’s {andList(jobs.map((j) => j.as))}, so it can’t be disconnected
          yet. Choose another first, on {name}’s Settings tab.
        </p>
        {jobs.map((j) => (
          <p key={j.as} className="t-body secondary" style={{ margin: 0 }}>
            {j.hint}
          </p>
        ))}
      </Modal>
    );
  }

  const keysKept: ConsequenceItem[] = keys
    ? [
        {
          kind: "fact",
          key: "keys",
          tone: "kept",
          text: "The key you entered stays under Secrets until you remove it there.",
        },
      ]
    : [];
  /** Removal is a choice of its own wherever Crewlet made an account that is there. */
  const removal = (description: string): ConsequenceItem => ({
    kind: "choice",
    key: "accounts",
    label: "Also remove the accounts Crewlet created",
    description,
    tone: "danger",
    checked: removeSeats,
    disabled: busy,
    onCheckedChange: setRemoveSeats,
  });
  const agentsAtModule: ConsequenceItem[] =
    module?.agents === "gave"
      ? [
          {
            kind: "fact",
            key: "agents",
            tone: "warning",
            text: "What each agent signs in with is deleted. Its account there stays.",
          },
        ]
      : module?.agents !== "made" || removeSeats || reading
        ? [] // removed, an account takes none of the steps that turn it off
        : (accounts?.off?.map(({ who, steps }) => ({
            kind: "fact" as const,
            key: `off:${steps}`,
            tone: "warning" as const,
            text: `For ${agentsNamed(who)}: ${steps}`,
          })) ?? [
            {
              kind: "fact",
              key: "agents",
              tone: "warning",
              text: "What each agent signs in with ends, and the account Crewlet made for it there is turned off or deleted.",
            },
          ]);
  const moduleConsequences: ConsequenceItem[] = [
    ...(accounts?.made && !reading
      ? [
          removal(
            "Removes what Crewlet made there for each agent, one that is off included. Once disconnected, Crewlet can’t.",
          ),
        ]
      : []),
    { kind: "fact", key: "wrote", tone: "kept", text: "What agents wrote there stays." },
    ...keysKept,
    {
      kind: "fact",
      key: "kept",
      tone: "warning",
      text: "The secrets Crewlet made for this connection itself are deleted.",
    },
    ...agentsAtModule,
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
  /** What stays at the app once nothing more is taken away there, and what a person does about it. */
  const left: ConsequenceItem[] = [
    ...(module?.agents === "made" && accounts && !reading && accounts.made
      ? accountsLeft(name, accounts).map((text, i) => ({
          kind: "fact" as const,
          key: `accounts-${i}`,
          tone: "warning" as const,
          text,
        }))
      : []),
    ...(module?.agents === "gave"
      ? [
          {
            kind: "fact" as const,
            key: "agents",
            tone: "warning" as const,
            text: `What each agent signs in with stays under Secrets and still works at ${name}. Revoke it there: the account stays.`,
          },
        ]
      : []),
    ...(keys
      ? [
          {
            kind: "fact" as const,
            key: "keys",
            tone: "warning" as const,
            text: `The key you entered stays under Secrets and still works at ${name}. Revoke it there.`,
          },
        ]
      : []),
    ...(module?.address || module?.events
      ? [
          {
            kind: "fact" as const,
            key: "address",
            tone: "warning" as const,
            text: `${name} may keep sending events until you remove Crewlet’s address there. They are refused.`,
          },
        ]
      : []),
    { kind: "fact", key: "wrote", tone: "kept", text: "What agents wrote there stays." },
  ];
  const listed =
    servers === 1
      ? "The list of 1 server and what it allows is removed."
      : `The list of ${servers ?? ""}${servers ? " " : ""}servers and what each allows is removed.`;
  const sshConsequences: ConsequenceItem[] = [
    ...(servers === 0
      ? []
      : [{ kind: "fact" as const, key: "servers", tone: "warning" as const, text: listed }]),
    {
      kind: "fact",
      key: "authority",
      tone: "kept",
      text: "The certificate authority stays under Secrets, so a server that is set up already needs no new setup when you add it again under the same ID.",
    },
    {
      kind: "fact",
      key: "trust",
      tone: "warning",
      text: (
        <>
          A server goes on trusting it. To end that for good,{" "}
          <Link href={integrationDocHref("ssh", "disconnecting-ssh")} external>
            take Crewlet’s line off the server
          </Link>
          .
        </>
      ),
    },
  ];

  // A DISCONNECT IS SEVERAL SURFACES IN ORDER, and one may be sat out for up
  // to forty-five seconds: `submitting` holds the dialog open.
  return (
    <ConfirmModal
      open
      destructive
      shape="framed"
      size="md"
      title={anyway ? `Disconnect ${name} anyway` : `Disconnect ${name}`}
      icon={<PlugGlyph size="md" />}
      onClose={onClose}
      onConfirm={() => submit(anyway)}
      submitting={busy}
      confirmDisabled={reading}
      confirmDisabledReason={`Looking at what goes with ${name} first.`}
      message={
        !module
          ? "Agents stop reaching your servers."
          : anyway
            ? `Agents stop working in ${name} at once, and Crewlet takes nothing more away there.`
            : `Agents stop working in ${name} once the disconnect has finished.`
      }
      consequencesHeading={anyway && module ? "What stays" : "When you disconnect"}
      consequences={!module ? sshConsequences : anyway ? left : moduleConsequences}
      confirmLabel={anyway ? "Disconnect anyway" : "Disconnect"}
      {...(anyway
        ? { alternative: { label: "Try again", onSelect: () => void submit(false) } }
        : {})}
      // ONE OF THESE AT A TIME: a press clears what the last one came to.
      outcome={
        <>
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
            <Refused
              variant="warning"
              title="The company’s settings refused it"
              action={
                <a className="t-link" href={href(["settings", "config"])}>
                  Open Configuration
                </a>
              }
            >
              {stuck ? `What ${name} held is removed. ` : ""}Removing {name} breaks this rule:{" "}
              {marked(error)} Change the rule, then disconnect again.
            </Refused>
          )}

          {error && !bySettings && (
            <Refused title={stuck ? `Disconnecting ${name} hasn’t finished yet` : undefined}>
              {asSentence(error)}
            </Refused>
          )}

          {/* NO FORCE OFFERED: a second one stores another revision. The ordinary
              Disconnect stays, since it stores none (every step is idempotent). */}
          <Refused
            variant="warning"
            title="Couldn’t confirm the disconnect"
            action={
              <a className="t-link" href={href(["settings", "config"])}>
                Open Configuration
              </a>
            }
          >
            {unconfirmed}
          </Refused>
        </>
      }
    >
      {reading && (
        <Callout variant="neutral" role="status">
          {accountsRead === "reading"
            ? `Looking at what your agents have at ${name}…`
            : `Looking at what your company uses ${name} for…`}
        </Callout>
      )}
    </ConfirmModal>
  );
}
