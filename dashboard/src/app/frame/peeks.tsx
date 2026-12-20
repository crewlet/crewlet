/**
 * Which component reads one object, for every kind the product can address.
 *
 * # Why this is a registry and not a prop
 *
 * `DetailRail` took its body as `children`, so the SCREEN that opened a peek
 * had to know how to render one — and only the tracker did. Nineteen kinds
 * were registered in `objects.ts` and exactly one of them, `item`, could ever
 * appear in the rail: `objects.ts`'s own doc comment says it exists so "a list
 * of any kind can open a peek on any other kind without either knowing about
 * the other", and that was true of the addressing and false of the rendering.
 *
 * With the body on the KIND rather than on the caller, a list opens a peek by
 * naming what it points at — `openPeek({kind: "node", id})` from the fleet
 * grid, `{kind: "turn", id}` from the spend table — and the rail resolves it.
 * The shell mounts the rail once, so no screen renders one and every screen
 * has one.
 *
 * # Each peek fetches its own object
 *
 * A peek is not a projection of the row that opened it. The row carries what
 * its own list needed; a peek answers "what is this thing", and the two differ
 * on every kind — a fleet row has a node's lag, the node peek has its posture,
 * its epoch and what it holds. So a peek takes an `id` and asks, which is also
 * what lets a peek be opened from a URL that was pasted rather than clicked.
 *
 * # What a peek is not
 *
 * Not a second page. It answers the question a reader asks WITHOUT leaving the
 * list — is this the one I meant, and what is it doing — and every one of them
 * ends at `Open ↗`, which the rail draws. A peek that grew tabs would be a
 * page in a narrow column, and the reason the rail exists is that the list
 * behind it stays on screen. The one exception is a kind with no page at all
 * (`KindSpec.peekIsPage`): a person's directory row is read here and nowhere
 * else, so their peek is their page and the rail draws no `Open` over it.
 */

import type { ObjectKind, ObjectRef } from "./objects.ts";
import { lazyScreen } from "../lazyScreen.ts";

// EACH PEEK LIVES IN ITS WORKSPACE'S CHUNK, beside the screen it previews, and
// is fetched with it: a peek imported here statically would pull every
// workspace back into the entry chunk through the frame. `PeekHost` draws
// the body inside a suspense and an error boundary of its own.
const ItemPeek = lazyScreen("worklet", (m) => m.ItemPeek);
const ProjectPeek = lazyScreen("worklet", (m) => m.ProjectPeek);
const SeatPeek = lazyScreen("agents", (m) => m.SeatPeek);
const UnitPeek = lazyScreen("agents", (m) => m.UnitPeek);
const SchedulePeek = lazyScreen("agents", (m) => m.SchedulePeek);
const TurnPeek = lazyScreen("live", (m) => m.TurnPeek);
const RunPeek = lazyScreen("live", (m) => m.RunPeek);
const ChannelPeek = lazyScreen("live", (m) => m.ChannelPeek);
const MeetPeek = lazyScreen("live", (m) => m.MeetPeek);
const EventPeek = lazyScreen("live", (m) => m.EventPeek);
const NodePeek = lazyScreen("settings", (m) => m.NodePeek);
const ToolPeek = lazyScreen("mcp-tools", (m) => m.ToolPeek);
const IntegrationPeek = lazyScreen("settings", (m) => m.IntegrationPeek);
const CredentialPeek = lazyScreen("settings", (m) => m.CredentialPeek);
const RevisionPeek = lazyScreen("settings", (m) => m.RevisionPeek);
const PersonPeek = lazyScreen("access", (m) => m.PersonPeek);
const PagePeek = lazyScreen("doclet", (m) => m.PagePeek);
const ContainerPeek = lazyScreen("doclet", (m) => m.ContainerPeek);
const ChangePeek = lazyScreen("gitlet-change", (m) => m.ChangePeek);
const AtlasPeek = lazyScreen("atlas", (m) => m.AtlasPeek);

/**
 * What every peek is handed.
 *
 * ONE ARGUMENT, because the rail knows nothing about any kind: the id out of
 * the `peek=` token, exactly as `objects.ts` parsed it. Anything else a peek
 * needs it asks for.
 */
export interface PeekProps {
  id: string;
}

/**
 * The body for each kind, or `undefined` where a kind has no peek.
 *
 * EVERY KIND `objects.ts` ADDRESSES BUT ONE, and the missing one is deliberate:
 * `notice` is addressed — an inbox row links to one — and its "peek" IS the
 * Inbox, where the notice is read in place and marked. A rail over it would
 * be the same rows in a narrower column.
 *
 * A KIND WITH NO ENTRY IS NOT AN ERROR. [PeekHost] closes the rail rather
 * than opening it empty, which is also what a `peek=` token naming a kind
 * some future build addresses and this one cannot render must do.
 */
export const PEEKS: Partial<Record<ObjectKind, (props: PeekProps) => React.ReactNode>> = {
  item: ({ id }) => <ItemPeek itemKey={id} />,
  project: ({ id }) => <ProjectPeek projectKey={id} />,
  page: ({ id }) => <PagePeek id={id} />,
  container: ({ id }) => <ContainerPeek id={id} />,
  seat: ({ id }) => <SeatPeek handle={id} />,
  unit: ({ id }) => <UnitPeek id={id} />,
  turn: ({ id }) => <TurnPeek turnId={id} />,
  run: ({ id }) => <RunPeek turnId={id} />,
  channel: ({ id }) => <ChannelPeek id={id} />,
  meet: ({ id }) => <MeetPeek id={id} />,
  event: ({ id }) => <EventPeek eventId={id} />,
  schedule: ({ id }) => <SchedulePeek scope={id} />,
  node: ({ id }) => <NodePeek id={id} />,
  tool: ({ id }) => <ToolPeek name={id} />,
  integration: ({ id }) => <IntegrationPeek kind={id} />,
  credential: ({ id }) => <CredentialPeek name={id} />,
  revision: ({ id }) => <RevisionPeek id={id} />,
  person: ({ id }) => <PersonPeek id={id} />,
  change: ({ id }) => <ChangePeek reference={id} />,
  atlas: ({ id }) => <AtlasPeek id={id} />,
};

/** Whether this kind can be peeked at all. */
export function peekable(ref: ObjectRef | null): boolean {
  return Boolean(ref && PEEKS[ref.kind]);
}
