/**
 * The identity directory's closed sets that People offers back to the
 * engine — the permissions a person, an invitation or a token may carry, the
 * login grammars, the kinds of finding the directory reports — the shapes of
 * the answers the seat surfaces and the reset screen read, and the header a
 * tab names who it is read by in.
 *
 * EXACTLY THE ENGINE'S — each held by the gate its doc names. A permission the
 * engine grew that this lacks is one no administrator can confer from the
 * dashboard; one this keeps that the engine dropped is a checkbox every write
 * refuses; and a seat listing's member renamed on one side alone draws every
 * invited seat as vacant.
 */

/**
 * Every permission, in the engine's own order (`iam.AllGrants`): admin, which
 * runs the company and includes every app, then one per app. The wire field is
 * still `grants`; the dashboard calls the concept "Access".
 */
export const GRANTS = [
  "admin",
  "worklet",
  "doclet",
  "artifacts",
  "chatlet",
  "gitlet",
  "atlas",
] as const;

/**
 * The apps (`iam.Apps`), the one place the engine declares one. Admin
 * includes every one of them, so the access picker ticks and locks these when
 * Admin is ticked, and an invitation or a create offers [DEFAULT_APPS].
 *
 * `artifacts` GATES AUTHORING ONLY: creating, publishing and reshaping an
 * artifact. Somebody without it still opens, comments on and fills in every
 * artifact shared with them, because a share is a relation, not a permission.
 *
 * `gitlet` IS EVERY DOOR TO THE COMPANY'S CODE: the Gitlet workspace, git
 * itself, the code tools a person's assistant calls and the code half of the
 * inbox. Somebody without it reaches no repository at all (ADR-0110).
 *
 * `atlas` IS THE COMPANY'S MAP of everything it runs on, private addresses
 * included. A holder reads all of it (ADR-0127).
 */
export const APPS = ["worklet", "doclet", "artifacts", "chatlet", "gitlet", "atlas"] as const;

/**
 * What an invitation or a person's create offers ticked (`iam.DefaultApps`):
 * every app but the opt-in ones. `atlas` IS OPT-IN: its map of servers and
 * addresses is a decision about the person, so it starts unticked, and only
 * Admin includes it without being ticked (ADR-0127).
 */
export const DEFAULT_APPS = ["worklet", "doclet", "artifacts", "chatlet", "gitlet"] as const;

/**
 * The two login grammars, as the engine holds them (`iam.ValidLoginFor`):
 * lowercase words of letters and digits with inner hyphens, a person's joined
 * by DOTS and a machine's by a COLON, at most [MAX_LOGIN] characters — and a
 * machine's never in a credential's class ([CREDENTIAL_CLASSES]).
 *
 * HELD BY BEHAVIOUR, not by spelling:
 * `internal/api/iamapi.TestTheDashboardChecksALoginByTheEnginesGrammar` reads
 * these four, compiles the two patterns and runs a corpus of logins through
 * them and through the engine's own check, failing on any login the two
 * answer differently. Before the forms held a login to them, `Frank` was
 * posted and came back as a 400 carrying the domain's own sentence.
 *
 * STRINGS rather than regular expressions, because a contract module is data
 * and `lib/login.ts` is where they are compiled.
 */
export const PERSON_LOGIN = "^[a-z0-9]+(?:-[a-z0-9]+)*(?:\\.[a-z0-9]+(?:-[a-z0-9]+)*)+$";

/** A machine's login: see [PERSON_LOGIN]. */
export const MACHINE_LOGIN = "^[a-z0-9]+(?:-[a-z0-9]+)*(?::[a-z0-9]+(?:-[a-z0-9]+)*)+$";

/** The longest login either grammar admits (`iam.MaxLogin`): a seat handle's own width. */
export const MAX_LOGIN = 64;

/**
 * A seat's handle, as the engine holds one (`iam.ValidSeatHandle`): a
 * lowercase letter or a digit, then lowercase letters, digits and hyphens, at
 * most [MAX_LOGIN] characters. HELD BY BEHAVIOUR, as the login grammars are:
 * `internal/api/iamapi.TestTheDashboardChecksASeatHandleByTheEnginesGrammar`
 * runs a corpus through it and through the engine's own check.
 */
export const SEAT_HANDLE = "^[a-z0-9][a-z0-9-]*$";

/**
 * The runs of a name a handle's slug replaces with one hyphen, once the name
 * is trimmed and lowercased (`org.NonSlugPattern`, which `org.Slugify`
 * applies): the org builder offers a new seat the handle its name slugs to,
 * which reads as the one the engine would derive only while the two agree.
 * Held by `internal/org.TestTheOrgBuilderSlugsANameAsTheEngineDoes`.
 */
export const NON_SLUG_PATTERN = "[^a-z0-9]+";

/**
 * The prefixes that name a CREDENTIAL in the operator column (`pat:` a
 * machine token, `session:` a browser session), which no machine's login may
 * begin with.
 */
export const CREDENTIAL_CLASSES = ["pat:", "session:"] as const;

/**
 * The class the Dashboard Assistant's grant is recorded under in the operator
 * column (`iam.AssistPrefix`): a write the assistant made for a person carries
 * the person as its author and `assist:<grant>` as the credential it came
 * through. Held by
 * `internal/api/iamapi.TestTheDashboardKnowsTheAssistantsCredentialClass`. A
 * screen says such a write is the person's "with the assistant" and never
 * prints the grant id (`lib/attribution.ts`).
 */
export const ASSIST_CREDENTIAL_PREFIX = "assist:";

/**
 * The login the engine records for what the Advisor did with nobody asked
 * (`queries.AdvisorPrincipal`), which a screen says as "the Advisor"
 * (`lib/attribution.ts`). Held by
 * `internal/api/queries.TestTheDashboardKnowsTheAdvisorsLogin`.
 */
export const ADVISOR_LOGIN = "engine:advisor";

/**
 * How long a machine token lives when its mint names no lifetime, in days
 * (`credential.DefaultTokenLifetime`), and the most it may be minted for
 * (`credential.MaxTokenLifetime`) — held by
 * `internal/api/iamapi.TestTheDashboardMintsWithinTheEnginesTokenLifetimes`.
 * The token dialog refuses a lifetime past the second before it posts.
 */
export const TOKEN_DEFAULT_DAYS = 90;

/** See [TOKEN_DEFAULT_DAYS]. */
export const TOKEN_MAX_DAYS = 365;

/**
 * The most rows one page of the directory answers (`iamdomain.MaxPageSize`):
 * a larger ask is clamped to it, so Access reads in pages this large. Held by
 * `internal/api/iamapi.TestTheDashboardPagesTheDirectoryAtTheEnginesSize`.
 */
export const DIRECTORY_PAGE_MAX = 200;

/**
 * The kinds of finding `GET /iam/check` reports, in the engine's order
 * (`iamapi.FindingKinds`) — which is the order the report is sorted in, so a
 * company's worst problem (nobody can administer it) comes first.
 *
 * HELD BY `internal/api/iamapi.TestTheDashboardWordsEveryFindingKindInTheEnginesOrder`
 * in both directions and in order. People words each one
 * (`FINDING_WORDS`, keyed on this list so a kind left unworded does not
 * compile); a kind the engine grew that this lacks is drawn as its raw code.
 */
export const FINDING_KINDS = [
  "no_admin_holder",
  "person_without_credential",
  "sign_in_key_missing",
  "binding_dangling",
  "admin_clamped_by_node",
] as const;

/**
 * `GET /iam/seats`: every human seat of the running company and what holds it
 * — everybody's, as the org chart is, and masked per reader (`?unheld=true`,
 * an admin's: only the seats nothing holds — no person, no open invitation —
 * which are exactly the ones a create, an invitation or a move may name).
 *
 * THE SEAT LISTING'S SHAPES are held by
 * `internal/api/iamapi.TestTheSeatSurfacesReadWhatTheSeatListingSends`, which
 * reads these four interfaces by name and holds the answer to each in both
 * directions. The org chart's card, the seat peek, a person's seat page and
 * People all read it, and a key renamed on the engine's side alone
 * would draw an invited seat as vacant on every one of them.
 */
export interface HumanSeatsAnswer {
  seats: HumanSeat[];
}

/** One human seat and what holds it (`iamapi.SeatRow`). */
export interface HumanSeat {
  handle: string;
  name: string;
  /** The key of the unit the seat sits in, absent at the root. */
  unit?: string;
  /**
   * Whoever the directory binds to the seat, at any stage short of removal —
   * a suspended person still holds theirs — and absent for a seat nobody
   * holds.
   */
  holder?: SeatHolder;
  /**
   * The open invitation that names the seat, absent where none does — and
   * absent for every reader but an admin, since it carries the address it was
   * sent to. It holds the seat as surely as a person would: nothing else may
   * be bound to it or invited onto it until it is redeemed, cancelled or
   * lapses.
   */
  invitation?: SeatInvitation;
}

/**
 * Who holds a human seat (`iamapi.SeatHolding`) — declared once and composed
 * into [HumanSeat], which is the name a screen reads.
 *
 * EVERYBODY IS SENT THE NAME AND THE KIND, because the org chart is the
 * overview; the account — `person`, `login`, `stage` — reaches an admin and the
 * holder themselves, and is absent for everybody else.
 */
interface SeatHolder {
  /** Their id, which every `/iam` write about them names — an admin's and their own. */
  person?: string;
  /** The name they go by, opened on the engine's keyring. */
  name?: string;
  /** A name the engine's keyring cannot open — a state, never a blank. */
  sealed?: boolean;
  /**
   * `person` or `machine` (`iam.Kind`). A person holds exactly one human seat
   * for as long as they exist; a service account — a Tier A token's row
   * among them — may hold one, and is the only holder a seat is unbound from.
   */
  kind: string;
  /** The login they sign in with — an admin's and their own. */
  login?: string;
  /** How far through enrolment they are (`iam.Stage`) — an admin's and their own. */
  stage?: string;
}

/**
 * An open invitation as the seat it names reports it — never its link, which
 * was shown once.
 */
export interface SeatInvitation {
  id: string;
  /** The address it was issued to, opened on this node's keyring. */
  email?: string;
  /** An address this node's keyring cannot open — a state, never a blank. */
  sealed?: boolean;
  /** Who issued it: the seat they write as, or their login. */
  invited_by?: string;
  expires_at: string;
}

/**
 * What a password link's screen renders from, before anything is spent
 * (`GET /auth/reset/{id}`).
 *
 * HELD BY `internal/api/authapi.TestTheResetScreenReadsWhatTheResetViewSends`.
 * One screen serves two links — a reset an administrator issued to somebody
 * who has a password, and the FIRST password link a person created on a seat
 * is handed — and `first` is the only thing that tells it which to say: a
 * reset ends every session its person holds, and a first password ends none.
 */
export interface ResetView {
  /** Whose password the link sets. */
  login: string;
  /** When the link stops opening. */
  expires_at: string;
  /** The floor every password is held to. */
  min_password_length: number;
  /** The person holds no password yet: this link sets their first one. */
  first?: boolean;
}

/**
 * What a client reads before anybody signs in (`GET /auth/config`).
 *
 * HELD BY `internal/api/authapi.TestTheSignInPageReadsWhatTheEngineOffers`.
 */
export interface AuthConfig {
  /** The floor every password is held to, in characters. */
  min_password_length: number;
  /** Whether a person signing in with a password must hold a second factor. */
  second_factor: "required" | "optional";
  /** Whether this company signs people in through an issuer (ADR-0185). */
  issuer_sign_in: boolean;
}

/**
 * What a sign-in through the issuer starts with (`POST /auth/oidc/start`): the
 * issuer's address the browser goes to next. Held by the same gate.
 */
export interface IssuerStarted {
  authorization_url: string;
}

/**
 * Why a browser came back from the issuer without a session, as the callback
 * names it in the landing address's `issuer_error`: every outcome of the
 * callback's own, and the refusals it hands on from a gesture inside it.
 *
 * HELD BY `internal/api/authapi.TestTheDashboardKnowsEveryWayBackFromTheIssuer`,
 * so an outcome the engine grew has words here (`routes/signin/issuerWords.ts`).
 */
export const ISSUER_RETURNS = [
  "issuer_flight_lost",
  "issuer_cancelled",
  "issuer_refused",
  "issuer_invitation_refused",
  "issuer_unavailable",
  "issuer_not_member",
  "issuer_address_mismatch",
  "issuer_taken",
  "issuer_login_taken",
  "issuer_seat_taken",
  "issuer_second_factor",
  "issuer_second_factor_missing",
  "issuer_joined",
  "issuer_unfinished",
  "sign_in_refused",
  "invite_spent",
] as const;

/**
 * The header an invitation's secret travels in to its view:
 * `authapi.InviteSecretHeader`, held by
 * `internal/api/authapi.TestTheDashboardSendsALinksSecretInTheHeaderItsViewReads`.
 *
 * A HEADER, because the view is a GET and a GET has no body — and never the
 * query string, which every access log between the browser and the engine
 * records. The link carries the secret in its FRAGMENT precisely so that no
 * server sees it on the way to this page. Spelled differently here, the screen
 * would present no secret and every invitation it opened would be the one
 * `410` an id nobody issued answers.
 */
export const INVITE_SECRET_HEADER = "X-Crewlet-Invite-Secret";

/**
 * The header a password reset link's secret travels in to its view, for
 * `INVITE_SECRET_HEADER`'s reason: `authapi.ResetSecretHeader`, held by the
 * same gate.
 */
export const RESET_SECRET_HEADER = "X-Crewlet-Reset-Secret";

/**
 * The header every request a tab makes FOR ITS READER carries that reader in —
 * the principal id the tab recorded (`lib/reader.ts`) — beside the session
 * cookie: `httpjson.ReaderHeader`, held by
 * `internal/api/auth.TestTheDashboardNamesItsReaderInTheGuardsHeader`.
 *
 * The engine serves such a request only to that principal and refuses anybody
 * else `409 reader_changed` before it runs, so a window left open on the last
 * person's screen after somebody signed in as somebody else in another tab
 * makes no change as the new person, and is handed to them
 * (`protocol/signin.ts`). Spelled differently here, every request would name
 * nobody, be served to whoever the cookie is, and nothing would go red.
 */
export const READER_HEADER = "X-Crewlet-Reader";

/**
 * The query parameter the socket's HANDSHAKE names the tab's reader in:
 * `auth.ReaderParam`, held by
 * `internal/api/auth.TestTheDashboardsSocketNamesItsReaderInTheGuardsParameter`.
 *
 * A browser sets no header on a WebSocket, so the handshake is the one request
 * that cannot carry `READER_HEADER`. The engine reads this parameter on an
 * upgrade that carries no header, and refuses a dial made for anybody but the
 * cookie's principal `409 reader_changed` before the stream is served — which
 * the browser reports as 1006, and the socket's refusal probe reads and hands
 * the tab over on (`protocol/socket.ts`). The id is not a secret, but it is in
 * the socket's URL, so a proxy's access log of that path records it. Spelled
 * differently here, every handshake would name nobody and be served to
 * whoever the cookie is, until the tab's next request was refused.
 */
export const READER_PARAM = "reader";

/**
 * How long a tab waits for `GET /auth/session` before it says the engine has
 * not answered: `auth.SessionClientWait`, held exactly by
 * `internal/api/auth.TestTheDashboardWaitsForItsSessionAsLongAsTheEngineSays`.
 *
 * TEN SECONDS, twice the longest the guard holds this read for a session its
 * node has not applied yet. The frame asks it before anything else, so the
 * request default of thirty seconds left a person looking at placeholders for
 * that long before anything said why.
 */
export const SESSION_READ_TIMEOUT_MS = 10_000;
