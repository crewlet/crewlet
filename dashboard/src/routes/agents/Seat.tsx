/**
 * A seat's profile: who it is, what it is doing, and the three things a
 * reader does about it — message it, give it work, pause it.
 *
 * THE APPROVED AGENT ARTBOARD. A head with the seat's badge, name, kind and
 * state and the line that places it (handle, unit, manager); a tab strip
 * under it whose set is decided by the seat's KIND (`seat/profile.ts`); and
 * the tab's panel below, each tab its own module in `seat/`.
 *
 * # The actions are the page bar's
 *
 * Message (a direct conversation with the seat where the company runs the
 * engine's own chat and the reader holds Chatlet, and elsewhere a task that
 * ASKS the seat, filed through the New task sheet: `lib/seatMessage.ts`'
 * `useSeatMessage`), Assign task (an existing task handed over conditionally,
 * or a new one), and the seat's Pause or Resume, the control its row and its
 * panel carry (`components/seatControls.tsx`). The bar's "More" holds the
 * rest: Ask as a task where Message is the conversation (`AskTask.tsx`),
 * Pause and stop while
 * a turn runs (a paused seat's still-finishing turn included), Steer, and the
 * secondary pair, "Events" (an agent's only: a person publishes no events
 * under a seat id for `seat=` to narrow by) and "Edit in org". All of them in
 * the bar cut the trail's own name and wrapped the bar onto two rows. Each is
 * drawn for every reader, and a reader who cannot use it sees it held with
 * the reason rather than a page with no way to act.
 *
 * WHILE IT IS WORKING the bar leads with "Watch live" — the running turn's
 * watch link, its Transcript with the phase it is on open, and the Activity
 * tab carries the pulsing mark that says a turn is running behind it, in words as
 * well as the dot. A reader who came to see what the seat is doing reached it
 * through the Overview's card alone, two screens down on a phone.
 *
 * ON A PHONE THE BAR KEEPS ONE ACTION IN VIEW, the frame's rule: Message, or
 * Resume on a paused seat — the one thing to do about a seat that is holding
 * its mail — and the rest fold into the frame's one "More" (`usePageMenu`),
 * disabled there with the same sentence the inline control is held with.
 * Three buttons and the header's "who is working" chip were 453px on a 366px
 * line, and the "More" that held Events and Edit in org sat off screen.
 *
 * A person is messaged and assigned work like anybody else and is never
 * paused: the engine runs no turn for them, so there is nothing to hold.
 *
 * # Who holds a human seat
 *
 * A human seat is held by whoever the identity directory binds to it, and the
 * company document cannot say who that is. So a person's page states it from
 * `GET /iam/seats` through the one [SeatHolding] the peek and the chart's card
 * menu share: the holder's name (and, to an admin and the holder, their login
 * and stage); or the open invitation that holds it, with its cancellation (an
 * admin's to see); or "Nobody holds this seat", with Invite and Create — the
 * two ways a person comes to exist, since every person holds a human seat.
 * Every signed-in reader is answered the listing, masked for them, and the
 * gestures are drawn only for an admin. A read that failed is said rather
 * than drawn as nothing, because the gestures live here and a page without
 * them would say nothing about why.
 *
 * # Status for everybody, the rest by access
 *
 * The page is the OVERVIEW's: anybody signed in reads a seat's state, its
 * figures and its schedules. What it is working on is Worklet's, so the
 * open work (the strip's count, the Overview's card, the Work tab) is asked
 * only of a reader holding Worklet; and what it does on Gitlet (the Work
 * tab's changes and reviews) only of a reader holding Gitlet, every other
 * reader finding that block locked in place. What it SAID (its turns, its
 * meets, its memory, a call's prompt and answer) is its trail, which the engine
 * answers to an admin and to whoever leads the seat (`seat/profile.ts`'
 * `mayReadTrail`);
 * every other reader finds those tabs drawn and locked, saying what would
 * open them, and nothing is asked. Its EMAIL is for the same people, and its
 * tab is NOT DRAWN AT ALL for anybody else, nor while there is no email
 * (`seat/mail/useSeatMail.ts`).
 *
 * # Tabs are sections
 *
 * They push a history entry, because the reader called them, and the tab is
 * in the URL so a colleague can be sent the exact view. A `tab=` naming a tab
 * this kind has not got lands on Overview (`useTab`).
 */

import { useServicesRun, useServicesAsk } from "~/lib/services.ts";
import { EDITOR_OPEN, STRUCTURE_PATH, STRUCTURE_TABLE_PATH } from "~/app/routes.ts";
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { useAskTaskEntry } from "./AskTask.tsx";
import { holdScroll, placeOf, scrollerOf } from "~/lib/scroller.ts";
import {
  Button,
  ButtonLink,
  Callout,
  EmptyState,
  Menu,
  Skeleton,
  Tabs,
  Tag,
  scrollToHeading,
  tabId,
} from "@crewlethq/ui";
import {
  ActivityGlyph,
  ChartNoAxesGanttGlyph,
  EllipsisGlyph,
  MessageSquareGlyph,
  CircleStopGlyph,
  CompassGlyph,
  PauseGlyph,
  PencilGlyph,
  PlusGlyph,
  UserGlyph,
} from "@crewlethq/icons/glyphs";
import { pathOf } from "~/app/frame/objects.ts";
import { href, useNavigator, useRoute } from "~/app/router.tsx";
import {
  avatarLabel,
  seatAvatarKey,
  seatKindKey,
  seatPlaceKey,
  seatUnitKey,
} from "~/app/crumbs.ts";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { useTab } from "~/app/frame/tabs.ts";
import { usePageLabels, usePageMenu } from "~/app/Shell.tsx";
import { AnswerRunButton } from "~/components/answers.tsx";
import { AssignToSeatButton, MessageSeatButton } from "~/components/writes.tsx";
import { useSeatMessage } from "~/lib/seatMessage.ts";
import {
  SeatControlButtons,
  controlHeld,
  steerTargets,
  useSeatControls,
} from "~/components/seatControls.tsx";
import { PAUSE_NOTE_WORDS, pauseNoteOf, useLiveOrg } from "~/lib/seatLive.ts";
import { TechnicalDetails } from "~/components/common.tsx";
import { RaiseBudgetButton } from "~/components/budgetWrite.tsx";
import { waitedOn } from "~/lib/budget.ts";
import { useNow } from "~/lib/clock.ts";
import { relTime } from "~/lib/format.ts";
import { unitPath } from "~/lib/orgchart.ts";
import {
  activityOf,
  failureWords,
  handleLabel,
  indexOrg,
  isOwnSeat,
  nameOfIn,
  pauserOf,
  questionWaits,
  seatPath,
  seatResolvers,
  seatWord,
  shownStateOf,
  statusOf,
  stoppedLine,
  stuckEndingOf,
  toneOf,
  useSeatSetup,
  type Seat,
} from "~/lib/seats.ts";
import { useAgents, useOrg } from "~/lib/store-hooks.ts";
import { useRuns } from "~/lib/runs.ts";
import { runStanding } from "~/lib/runStanding.ts";
import { useViewer } from "~/lib/viewer.ts";
import { ADMIN, GITLET, WORKLET } from "~/lib/access.ts";
import { RunQuestionNotice } from "~/components/RunQuestion.tsx";
import { RepoConfigTrusts } from "~/components/RepoConfigTrusts.tsx";
import { useHumanSeats } from "~/lib/directory.ts";
import {
  canManagePeople,
  SeatHolding,
  useSeatGesture,
  type SeatGesture,
} from "~/components/people.tsx";
import type { HumanSeat } from "~/contract/identity.ts";
import type { RestResult } from "~/lib/useRest.ts";
import { GrantRequired } from "~/app/frame/GrantRequired.tsx";
import { turnIdOf, watchHref, watchLink } from "~/lib/turns.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { menuHold, useWriteAccess } from "~/lib/useWriteAccess.ts";
import type { RowChrome } from "~/components/work.tsx";
import type { AgentRow } from "~/protocol/index.ts";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { Access } from "./seat/Access.tsx";
import { HarnessMemory } from "./seat/HarnessMemory.tsx";
import { Mail } from "./seat/mail/Mail.tsx";
import { useSeatMail } from "./seat/mail/useSeatMail.ts";
import { SeatMeets } from "./seat/Meets.tsx";
import { Overview } from "./seat/Overview.tsx";
import {
  ACTIVITY_JUMPS,
  SECTION_TABS,
  seatSectionId,
  seatTabs,
  TAB_LABELS,
  TRAIL_WORDS,
  findSeat,
  liveRow,
  mayReadTrail,
  seatRun,
  sentence,
  type SeatSection,
  type SeatTab,
} from "./seat/profile.ts";
import { Schedules } from "./seat/Schedules.tsx";
import { SeatFollowUps } from "./FollowUps.tsx";
import { Sessions } from "./seat/Sessions.tsx";
import { SeatCode } from "./seat/Code.tsx";
import { Settings } from "./seat/Settings.tsx";
import { Turns } from "./seat/Turns.tsx";
import { Work } from "./seat/Work.tsx";
import { ago } from "~/lib/ago.ts";

/** How many open tasks the Work tab's list, and the Overview's card, are read from. */
const WORK_PAGE = 50;

export function SeatScreen({ handle }: { handle: string }) {
  const nav = useNavigator();
  const viewer = useViewer();
  const org = useOrg();
  const agents = useAgents();
  const now = useNow();
  const index = useMemo(() => indexOrg(org), [org]);
  const seat = findSeat(index, handle);
  const human = seat?.kind === "human";
  // THE TRAIL NAMES THE SEAT, not the slug the URL addresses it by — keyed on
  // the RAW SEGMENT, which is what `crumbsFor` looks up (a link built from a
  // document entry declaring no handle addresses the seat by name). And where it sits: its
  // unit, as a way back to the team, and its kind, which the crumb's badge
  // draws as the outline every other seat badge wears. Nothing for a seat
  // with no name, which would title the tab " · Crewlet".
  usePageLabels(
    seat?.name
      ? {
          [handle]: seat.name,
          [seatKindKey(handle)]: human ? "human" : "agent",
          ...(seat.avatar ? { [seatAvatarKey(handle)]: avatarLabel(seat.avatar) } : {}),
          ...(seat.unit
            ? { [seatUnitKey(handle)]: seat.unit.id, [seatPlaceKey(handle)]: unitPath(seat.unit) }
            : {}),
        }
      : {},
  );
  const runs = useServicesRun();
  const ask = useServicesAsk();
  const mail = useSeatMail(seat, viewer, index);
  const tabs = seatTabs(human, runs, mail.shown);
  const [tab, setTab] = useTab<SeatTab>("tab", tabs);
  // A `tab=` NAMING A SECTION lands on the tab holding it, scrolled to the section.
  const route = useRoute();
  const asked = route.query.get("tab") ?? "";
  const holder = SECTION_TABS[asked as SeatSection] as SeatTab | undefined;
  const [scrollTo, setScrollTo] = useState<SeatSection | null>(null);
  useEffect(() => {
    if (!holder) return;
    setScrollTo(asked as SeatSection);
    nav.replace(route.path, { ...Object.fromEntries(route.query), tab: holder });
  }, [holder, asked, route.path, route.query, nav]);
  // SPENT ONLY ONCE THE SECTION IS DRAWN: Activity's sections wait for the
  // reader's access. HELD while the tab fills (`holdScroll`): scrolled once,
  // Memory landed short, the cards below it not yet tall enough to scroll to.
  const sectionHold = useRef<(() => void) | null>(null);
  useEffect(() => {
    if (!scrollTo || SECTION_TABS[scrollTo] !== tab) return;
    const el = document.getElementById(seatSectionId(scrollTo));
    const scroller = scrollerOf(el);
    if (!el || !scroller) return;
    sectionHold.current?.();
    sectionHold.current = holdScroll(scroller, () => placeOf(el, scroller));
    setScrollTo(null);
  });
  useEffect(() => () => sectionHold.current?.(), []);
  const panelId = useId();
  const agent = liveRow(agents, handle, seat);
  // THE OPEN WORK ON THE SEAT, asked once for the strip's count, the
  // Overview's card and the Work tab's list — three readings of one answer,
  // so they can never name three numbers.
  //
  // EVERY ROW FILTERED ON ITS OWN (`subtasks: separate`): the grammar's
  // default filters a ROOT and lets its whole subtree ride along, which on a
  // seat's page listed the sub-tasks of an epic it owns under other people's
  // names as its own.
  const work = useQuery(
    "work_items",
    {
      assignee: seat?.handle ?? "",
      status_group: "not_started,active",
      subtasks: "separate",
      sort: "-priority,updated",
      limit: WORK_PAGE,
    },
    // WORKLET'S QUESTION, asked only of a reader holding it. ON THE PUSH for
    // the seat's record, which comes for the reader's own seat alone: work
    // handed to them or taken off them writes them a notice
    // (`lib/useQueueCount.ts`).
    {
      enabled: !!seat?.handle && viewer.worklet && ask.tracker,
      pollMs: 30_000,
      refetchOnInboxOf: seat?.handle ?? "",
    },
  );
  // WHAT THE SEAT SAID is its lead's and an admin's to read — see the file's
  // doc.
  const trail = !!seat && mayReadTrail(viewer, index, seat.handle);
  // THE GUARDED HALF, read once for every tab that draws it.
  const setup = useSeatSetup(seat?.handle ?? "");
  const chrome: RowChrome = useMemo(() => seatResolvers(index), [index]);
  const nameOf = useMemo(() => nameOfIn(index), [index]);
  // WHAT HOLDS A HUMAN SEAT, read once for the holding callout and the
  // Overview: a seat nobody holds has no person to have a day or open work,
  // so the Overview draws neither. Nothing asked before somebody has said who
  // this is.
  const readsSeats = human && !viewer.asking && !viewer.anonymous;
  const humanSeats = useHumanSeats(readsSeats);
  const holding = humanSeats.data?.find((s) => s.handle === seat?.handle);
  const unheld = holding !== undefined && !holding.holder;
  // ONE DIALOG FOR THE PAGE'S TWO HOLDING STATES. The open seat's empty state
  // (in the Overview) and the held seat's notice (above the tabs) are drawn in
  // different places, and adding a person moves the seat from the first to
  // the second: the dialog that shows their first password link is the
  // page's, so that move cannot close it.
  const seatGesture = useSeatGesture(viewer.grants);

  // WHAT THE PHONE'S "MORE" HOLDS: every action but the one the bar keeps in
  // view (see the file's doc), each opening what its inline control opens.
  const [assigning, setAssigning] = useState(false);
  const live = useLiveOrg().live.get(seat?.handle ?? "");
  const controls = useSeatControls();
  const paused = !!agent?.paused;
  // THE TURN TO WATCH, while the engine says the seat is working on one with
  // an id: a working seat a frame ahead of its turn id has nothing to watch.
  const watching = !human && activityOf(agent) === "working" ? turnIdOf(agent) : "";
  // THE BUTTON'S OWN RULE, own-seat hold included, so the folded entry is
  // held in the words the inline control is.
  const message = useSeatMessage(seat?.handle ?? "");
  const assignAccess = useWriteAccess("update_work_item");
  const pauseAccess = useWriteAccess("pause_seat");
  const steerAccess = useWriteAccess("steer_turn");
  // THE ENTRIES BOTH "MORE" MENUS HOLD: the header's, beside the actions it
  // keeps in view, and a phone's, which folds every action into it.
  const steerHeld = live ? controlHeld(steerAccess, live) : undefined;
  const askEntry = useAskTaskEntry(seat?.handle ?? "");
  const turnEntries =
    live && seat
      ? [
          ...(live.state === "working" || live.state === "needs"
            ? [
                {
                  key: "stop",
                  label: "Pause and stop",
                  icon: <CircleStopGlyph size="sm" />,
                  onSelect: () => controls.open("stop", [live]),
                  ...menuHold(pauseAccess),
                },
              ]
            : []),
          ...steerTargets(live).map((t) => ({
            key: `steer-${t.turnId}`,
            label: `Steer its turn${t.which}`,
            icon: <CompassGlyph size="sm" />,
            onSelect: () => controls.steer(live, t.turnId),
            ...(steerHeld ? { disabled: true, description: steerHeld } : {}),
          })),
        ]
      : [];
  const placeEntries = seat
    ? [
        ...(human
          ? []
          : [
              {
                key: "events",
                label: "Events",
                description: "Everything the engine published about this seat",
                icon: <ChartNoAxesGanttGlyph size="sm" />,
                onSelect: () => nav.to(["live", "events"], { seat: seat.handle }),
              },
            ]),
        {
          key: "edit",
          label: "Edit in org",
          description: "Change this seat in the org editor",
          icon: <PencilGlyph size="sm" />,
          onSelect: () => nav.to(STRUCTURE_PATH, { seat: seat.handle, ...EDITOR_OPEN }),
        },
      ]
    : [];
  usePageMenu(
    seat
      ? [
          ...(watching
            ? [
                {
                  key: "watch",
                  label: "Watch live",
                  icon: <ActivityGlyph size="sm" />,
                  onSelect: () => {
                    const watch = watchLink(watching);
                    nav.to(watch.path, watch.query);
                  },
                },
              ]
            : []),
          ...(paused && message
            ? [
                {
                  key: "message",
                  label: "Message",
                  icon: <MessageSquareGlyph size="sm" />,
                  onSelect: message.open,
                  ...(message.held ? { disabled: true, description: message.held } : {}),
                },
              ]
            : []),
          ...askEntry,
          ...(runs.tracker
            ? [
                {
                  key: "assign",
                  label: "Assign task",
                  icon: <PlusGlyph size="sm" />,
                  onSelect: () => setAssigning(true),
                  ...menuHold(assignAccess),
                },
              ]
            : []),
          ...(human || paused || !live
            ? []
            : [
                {
                  key: "pause",
                  label: "Pause",
                  icon: <PauseGlyph size="sm" />,
                  onSelect: () => controls.open("pause", [live]),
                  ...menuHold(pauseAccess),
                },
              ]),
          ...turnEntries,
          ...placeEntries,
        ]
      : [],
  );

  if (!seat) {
    // NOT "NO SUCH SEAT" BEFORE THE ORG HAS ARRIVED: that is a page still loading.
    if (org === null) return <Skeleton variant="text" rows={6} label="Loading the seat" />;
    return (
      <EmptyState
        icon={<UserGlyph size={32} />}
        title={`No seat called “${handle}”`}
        description="It may have been renamed or removed."
        action={
          <Button variant="primary" onClick={() => nav.to(STRUCTURE_TABLE_PATH)}>
            All seats
          </Button>
        }
      />
    );
  }

  const openWork = work.data?.total_hint;
  return (
    <div className="prof-frame">
      <PageActions>
        {/* WATCH LIVE ONLY WHILE IT IS WORKING, first, as a task page's is.
            Folded on a phone like every action but the one kept in view. */}
        {watching && (
          <span className="page-action-folds">
            <ButtonLink
              size="small"
              variant="secondary"
              leadingIcon={<ActivityGlyph size="sm" />}
              href={watchHref(watching)}
            >
              Watch live
            </ButtonLink>
          </span>
        )}
        {/* FOLDED ON A PHONE into the bar's "More" (published above), all
            but the one action the bar keeps in view. */}
        {/* MESSAGE AND ASSIGN TASK, and their wrappers with them: where
            there is no Message (no Chatlet to open a conversation in and no
            Worklet to file an ask in) or no Worklet for Assign task, the
            buttons draw nothing, and their empty spans still took the bar's
            gap. */}
        {message && (
          <span className={paused ? "page-action-folds" : undefined}>
            {/* A DIRECT CONVERSATION WHERE ONE CAN BE, the ask elsewhere, and
                held on your own seat by itself (`useSeatMessage`), as
                everywhere the button is drawn. */}
            <MessageSeatButton handle={seat.handle} />
          </span>
        )}
        {runs.tracker && (
          <span className="page-action-folds">
            <AssignToSeatButton
              handle={seat.handle}
              name={seat.name}
              open={assigning}
              onOpenChange={setAssigning}
            />
          </span>
        )}
        {/* PAUSE OR RESUME in the bar, for an admin or a lead above the seat;
            Pause and stop and Steer in its "More". All of them in the bar
            cut the trail's own name and wrapped the bar onto two rows. */}
        {live && (
          <span className={paused ? undefined : "page-action-folds"}>
            <SeatControlButtons s={live} controls={controls} labelled compact />
          </span>
        )}
        <span className="page-action-folds">
          <Menu
            label={`More on ${seat.name}`}
            icon={<EllipsisGlyph size="sm" />}
            triggerVariant="ghost"
            align="end"
            items={[...askEntry, ...turnEntries, ...placeEntries]}
          />
        </span>
      </PageActions>

      <header className="prof-head">
        <SeatHead seat={seat} agent={agent} />
        {/* WHAT DOES NOT FIT FOLDS INTO "MORE", the tab the reader is on
            always drawn: scrolled, a phone's strip hid Settings past its edge
            with nothing to say it was there. */}
        <Tabs
          overflow="menu"
          variant="underline"
          ariaLabel={`${seat.name}'s sections`}
          className="prof-tabs"
          value={tab}
          onValueChange={(next) => setTab(next as SeatTab)}
          panelId={panelId}
          items={tabs.map((value) => ({
            value,
            label: TAB_LABELS[value],
            // THE ENGINE'S COUNT of the seat's open work, the same answer the
            // Overview's card and the Work tab read.
            ...(value === "work" && openWork !== undefined ? { count: openWork } : {}),
            // A TURN RUNNING BEHIND THE TAB, by the engine's word for the
            // seat: the strip's pulsing mark, said in words as well.
            ...(value === "activity" && !human && activityOf(agent) === "working"
              ? { live: "running now" }
              : {}),
          }))}
        />
      </header>

      <div className="prof-body">
        {/* A SEAT NOBODY HOLDS says so in its Overview's empty state, with
            the ways to fill it; the notice is for a seat somebody holds, a
            listing that could not say, and the seat's other tabs. */}
        {readsSeats && seat.handle && (!unheld || tab !== "overview") && (
          <Holder
            seat={{ handle: seat.handle, name: seat.name }}
            seats={humanSeats}
            onGesture={seatGesture.open}
          />
        )}
        <Notices seat={seat} agent={agent} now={now} nameOf={nameOf} />
        {/* THEIR STRIP, OUR PANEL: the kit's `TabPanel` spreads nothing, so
            it cannot take the `tabIndex={0}` that puts the content in the tab
            order — and without it a reader who picks a tab and presses Tab
            leaves the widget past everything they chose. */}
        <div
          className="tabpanel"
          role="tabpanel"
          id={panelId}
          aria-labelledby={tabId(panelId, tab)}
          tabIndex={0}
        >
          {tab === "overview" && (
            <Overview
              seat={seat}
              agent={agent}
              index={index}
              work={work}
              reading={setup.reading}
              nameOf={nameOf}
              now={now}
              unheld={unheld}
              humanSeats={humanSeats}
              onSeatGesture={seatGesture.open}
            />
          )}
          {tab === "work" && (
            <div className="col gap-4">
              {runs.tracker &&
                (viewer.loading ? (
                  <AccessPending />
                ) : viewer.worklet ? (
                  <Work seat={seat} index={index} work={work} chrome={chrome} now={now} />
                ) : (
                  <GrantRequired size="compact" grants={[WORKLET]} reader={viewer.login} />
                ))}
              {/* GITLET'S, as the block above is Worklet's: every read in it
                  is a code question, which the engine refuses a reader
                  without the app (ADR-0110), so none is asked and the lock
                  says what to ask for. A holder's rows are held to their
                  grant on each repository. */}
              {runs.code && (
                <SeatSectionBlock section="code">
                  {viewer.loading ? (
                    <AccessPending />
                  ) : viewer.gitlet ? (
                    <SeatCode seat={seat} human={human} />
                  ) : (
                    <GrantRequired size="compact" grants={[GITLET]} reader={viewer.login} />
                  )}
                </SeatSectionBlock>
              )}
            </div>
          )}
          {tab === "activity" &&
            !human &&
            (viewer.loading ? (
              <AccessPending />
            ) : trail ? (
              <div className="col gap-4">
                <ActivityJumps />
                <Turns seat={seat} agent={agent} now={now} />
                <SeatMeets seat={seat} now={now} />
                <SeatSectionBlock section="memory" title="Memory">
                  <HarnessMemory seat={seat} now={now} />
                </SeatSectionBlock>
                <section id={seatSectionId("sessions")} className="prof-section">
                  <Sessions seat={seat} now={now} />
                </section>
              </div>
            ) : (
              <GrantRequired
                size="compact"
                grants={[ADMIN]}
                reader={viewer.login}
                also={TRAIL_WORDS}
              />
            ))}
          {tab === "mail" && (
            <Mail
              seat={seat}
              address={mail.address}
              admin={viewer.admin}
              nameOf={nameOf}
              now={now}
            />
          )}
          {tab === "settings" && (
            <div className="col gap-4">
              <Settings seat={seat} agent={agent} setup={setup} />
              {!human && (
                <SeatSectionBlock section="schedules" title="Schedules">
                  <div className="col gap-4">
                    <Schedules seat={seat} index={index} now={now} />
                    <SeatFollowUps seat={seat} index={index} trail={trail} now={now} />
                  </div>
                </SeatSectionBlock>
              )}
              {!human && (
                <SeatSectionBlock section="access" title="Access">
                  <Access handle={seat.handle} name={seat.name} />
                </SeatSectionBlock>
              )}
              {/* AN ADMINISTRATOR'S, as Settings › Access › Repository configs
                  is: anybody else is told what would open it, and nothing is
                  asked. Asked by the seat's agent id, which its live row carries. */}
              {!human && (
                <SeatSectionBlock section="repo-configs" title="Repository configs">
                  {viewer.loading ? (
                    <AccessPending />
                  ) : !viewer.admin ? (
                    <GrantRequired size="compact" grants={[ADMIN]} reader={viewer.login} />
                  ) : agent ? (
                    <RepoConfigTrusts seat={agent.agent_id} />
                  ) : (
                    <Skeleton variant="text" rows={3} label="Loading the seat" />
                  )}
                </SeatSectionBlock>
              )}
            </div>
          )}
        </div>
      </div>
      {controls.dialog}
      {seatGesture.dialog}
    </div>
  );
}

/**
 * One section of a tab, under its heading, with the id a `tab=` naming it is
 * scrolled to.
 */
function SeatSectionBlock({
  section,
  title,
  children,
}: {
  section: SeatSection;
  /** Its heading; left out for a section whose own cards name it (Turns, Code). */
  title?: string;
  children: ReactNode;
}) {
  const id = seatSectionId(section);
  return (
    <section
      className="prof-section"
      id={id}
      {...(title ? { "aria-labelledby": `${id}-title` } : {})}
    >
      {title && (
        <h3 className="prof-section-title" id={`${id}-title`}>
          {title}
        </h3>
      )}
      {children}
    </section>
  );
}

/**
 * The way to a section of the Activity tab from its head.
 *
 * BUTTONS, NOT `tab=` LINKS: an address naming a section lands on the tab for
 * one render before it is written back, and on the tab already open that would
 * remount it, losing the transcripts a reader had open. A press moves focus
 * too, so a keyboard carries on reading from the section it chose.
 */
function ActivityJumps() {
  return (
    <nav className="row gap-1 wrap" aria-label="Sections of this tab">
      <span className="t-caption">Jump to</span>
      {ACTIVITY_JUMPS.map(({ section, label }) => (
        <Button
          key={section}
          size="small"
          variant="ghost"
          onClick={() => scrollToHeading(seatSectionId(section))}
        >
          {label}
        </Button>
      ))}
    </nav>
  );
}

/** The badge, the name, the kind and state, and the line that places the seat. */
function SeatHead({ seat, agent }: { seat: Seat; agent: AgentRow | undefined }) {
  const human = seat.kind === "human";
  const state = human ? undefined : shownStateOf(agent);
  const status = human ? undefined : statusOf(state);
  const note = human ? null : pauseNoteOf(agent);
  const place = unitPath(seat.unit);
  return (
    <div className="prof-id">
      <SeatAvatar
        name={seat.name}
        kind={human ? "human" : "agent"}
        avatar={seat.avatar}
        size={60}
        status={status}
        decorative
      />
      <div className="prof-who">
        <div className="prof-title">
          {/* LEVEL TWO: the page's `h1` is the trail's last crumb, which
              names the same seat — two `h1`s reading the same words are two
              page titles to a reader navigating by heading. */}
          <h2 className="prof-name">{seat.name}</h2>
          {/* ONE PILL, THE STATE: the kind is a fact, said first on the line
              under the name, where an outline "Agent" beside the state's pill
              read as two states. */}
          {/* A PAUSE THE RUNNING TURN HAS NOT REACHED is said in the pill, as
              the Table's status says it: "Working" alone beside Resume read
              as a seat nobody paused. */}
          {!human && (
            <Tag variant={toneOf(state)} dot>
              {note ? `${seatWord(agent)} · ${PAUSE_NOTE_WORDS[note].note}` : seatWord(agent)}
            </Tag>
          )}
        </div>
        <p className="prof-line">
          {[
            seat.title,
            human ? "Person" : "Agent",
            handleLabel(seat.handle),
            place || "above every unit",
          ]
            .filter(Boolean)
            .join(" · ")}
          {seat.manager ? (
            <>
              {" · reports to "}
              {/* A WORD IN THE LINE, so it carries the underline register:
                  its ink alone was 1.49:1 against the line around it. */}
              <a className="prof-line-link prose-link" href={href(seatPath(seat.manager))}>
                {seat.manager.name}
              </a>
            </>
          ) : null}
          {human && seat.availability ? ` · ${seat.availability}` : ""}
        </p>
      </div>
    </div>
  );
}

/**
 * What holds this human seat, for every signed-in reader — see the file's
 * doc. Nothing at all, and nothing asked, before somebody has said who this
 * is.
 */
function Holder({
  seat,
  seats,
  onGesture,
}: {
  seat: { handle: string; name: string };
  seats: RestResult<HumanSeat[]>;
  onGesture: (gesture: SeatGesture, row: HumanSeat) => void;
}) {
  const viewer = useViewer();
  return (
    <div className="prof-notices">
      <SeatHolding
        seat={seat}
        seats={seats}
        manages={canManagePeople(viewer.grants)}
        you={isOwnSeat(viewer, seat.handle)}
        onGesture={onGesture}
      />
    </div>
  );
}

/**
 * What stops the seat or waits on somebody, above whichever tab is open: a
 * pause (who, when, why), another stop, a failed last turn, and its executor
 * parked on a question, with the answer to it one press away.
 *
 * ONE BANNER PER CAUSE. A stop for a fault and the failed turn that came with
 * it were two banners ("server: llm chain exhausted ..." over "This seat is
 * stopped: its model provider is unreachable"), one cause said twice and the
 * first in the engine's machine words. A fault stop now carries its failure in
 * its own banner; a pause is a person's decision and a failed turn beside it
 * is a second cause, so it keeps a banner of its own. Every headline is plain
 * words (`failureWords`); the engine's raw message is behind the kit's
 * disclosure ([TechnicalDetails]).
 */
function Notices({
  seat,
  agent,
  now,
  nameOf,
}: {
  seat: Seat;
  agent: AgentRow | undefined;
  now: number;
  nameOf: (key: string) => string;
}) {
  // THE SEAT'S RUN AS EVERY SCREEN FOLDS IT (`lib/runs.ts`): the durable row
  // first, with what the engine states about it for this reader, which says
  // whether the question waits on this reader and whether they may answer it,
  // and wins over a push that has not caught up.
  const shared = seatRun(useRuns().runs, seat);
  if (seat.kind === "human" || !agent) return null;
  const state = shownStateOf(agent);
  const paused = agent.paused ?? null;
  const failure = agent.last_error ?? null;
  const sandbox = shared;
  const asking = !!sandbox && questionWaits(sandbox);
  const standing = sandbox ? runStanding(sandbox, nameOf) : null;
  // A PAUSE THE SEAT HAS NOT REACHED YET: its turn still finishing, or its executor asking.
  const note = pauseNoteOf(agent);
  // A RUN THAT CAN'T BE CLOSED, beside any other state: where its messages wait for it, resuming
  // the seat or answering by message gets nothing read. The stop's own banner says it.
  const stuck = stuckEndingOf(agent);
  const stuckLink = stuck?.turnId ? (
    <a className="t-link" href={href(pathOf({ kind: "run", id: stuck.turnId }))}>
      Open the run
    </a>
  ) : undefined;
  if (!failure && state !== "stopped" && state !== "paused" && !asking && !note && !stuck) {
    return null;
  }
  // The failed turn's own facts: when, in which phase, and the event that
  // recorded it. Said inside whichever banner owns the cause.
  const facts = failure
    ? [failure.phase && `during ${failure.phase}`, failure.at && relTime(failure.at, now)]
        .filter(Boolean)
        .join(" · ")
    : "";
  const failureFacts = failure && (
    <>
      {facts && ` (${facts})`}
      <TechnicalDetails text={failure.detail} emails={failure.emails} />
    </>
  );
  const eventLink = failure?.event_id ? (
    <a className="t-link" href={href(["live", "events", failure.event_id])}>
      The event
    </a>
  ) : undefined;
  return (
    <div className="prof-notices">
      {/* THE STATE'S OWN TONE, the pill's and the badge's: a stopped seat is
          the one red state in the seat vocabulary, and a warning callout
          under a danger pill named one fact in two colours. A PAUSE IS
          NEUTRAL, with the pause mark the pausing note wears: somebody (or
          the engine, with its reason) chose it, and in red it read as an
          error stacked over the seat's real failure. */}
      {state === "paused" && (
        <Callout variant={toneOf(state)}>
          {paused ? (
            <>
              <strong>Paused by {pauserOf(paused, nameOf)}</strong>{" "}
              {ago(paused.at, now, { clock: true })}
              {paused.reason ? `: “${sentence(paused.reason)}”` : "."}
            </>
          ) : (
            <>This seat is paused.</>
          )}
        </Callout>
      )}
      {note && (
        <Callout
          variant="neutral"

          title={PAUSE_NOTE_WORDS[note].tag}
        >
          {paused ? (
            <>
              Paused by {pauserOf(paused, nameOf)} {ago(paused.at, now, { clock: true })}
              {/* THE QUOTE ENDS THE SENTENCE: `sentence` has already stopped it. */}
              {paused.reason ? `: “${sentence(paused.reason)}” ` : ". "}
            </>
          ) : null}
          {note === "pausing"
            ? "Its running turn finishes first; then it takes no new turns until resumed."
            : "Its executor takes your answer now and carries on once resumed."}
        </Callout>
      )}
      {state === "stopped" && (
        <Callout
          variant={toneOf(state)}
          action={
            // A SPENT BUDGET IS RAISED HERE, on the scope refusing the
            // seat, by whoever may; anybody else is told who can.
            agent.stopped_reason === "budget" ? (
              <RaiseBudgetButton
                handle={seat.handle}
                name={seat.name}
                window={waitedOn(agent.budget?.windows, "refusing")}
              />
            ) : agent.stopped_reason === "ending" ? (
              stuckLink
            ) : (
              eventLink
            )
          }
        >
          This seat is stopped: {stoppedLine(agent, nameOf)}.
          {failure && (
            <>
              {" "}
              {failureWords(failure.kind).sentence}
              {failureFacts}
            </>
          )}
        </Callout>
      )}
      {stuck && agent.stopped_reason !== "ending" && (
        <Callout variant={stuck.tone} action={stuckLink}>
          {stuck.sentence}
        </Callout>
      )}
      {failure && state !== "stopped" && (
        <Callout variant="danger" action={eventLink}>
          <strong>The last turn failed.</strong> {failureWords(failure.kind).sentence}
          {failureFacts}
        </Callout>
      )}
      {sandbox && asking && standing && (
        <Callout
          variant="warning"

          action={standing.answers ? <AnswerRunButton run={sandbox} seat={seat.name} /> : undefined}
        >
          {/* WHOM IT WAITS ON, as the engine says it for this reader: the
              question is not theirs to answer where it is put to somebody
              else they may not answer for. */}
          {!standing.needs && <strong>{standing.word}. </strong>}
          {sandbox.held_call ? (
            <>
              This seat's executor asks to call <code>{sandbox.held_call.tool}</code> on{" "}
              {sandbox.held_call.server}.
            </>
          ) : (
            <>
              This seat's executor is waiting on a question:{" "}
              <RunQuestionNotice
                question={sandbox.question}
                empty="(no question recorded)"
                emails={sandbox.emails}
              />
            </>
          )}
        </Callout>
      )}
    </div>
  );
}

/**
 * A tab whose access is not decided yet — the viewer has not answered — waits
 * for it, rather than drawing a lock on a guess (a refusal nobody made, naming
 * nobody as the reader) or a tab whose reads were never sent.
 */
function AccessPending() {
  return <Skeleton variant="text" rows={4} label="Checking your access" />;
}
