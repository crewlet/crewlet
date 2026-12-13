/**
 * The org builder's canvas: the draft drawn as a chart on the design system's
 * tree canvas, in two arrangements.
 *
 * - STRUCTURE: the company at the root, its root seats and units hanging off
 *   it, each unit's seats and child units hanging off that. A root seat the
 *   engine placed in a unit by its `unit:` reference hangs off that unit,
 *   marked; one whose reference names no unit stays at the root, marked with
 *   the engine's warning.
 * - REPORTING: who each seat reports to, as the engine derived it: the seats
 *   with no manager as the tops of a forest, and the seats that manage each
 *   other in a loop under a "Reporting cycle" group. Read-only, because a
 *   reporting line is not written anywhere as such: it follows from `manages`,
 *   `lead` and the unit tree, which a seat's editor changes ("Edit reports").
 *
 * THE CHART ITSELF IS `TreeCanvas` FROM `@crewlethq/ui`, drawn in its `node`
 * appearance: a node one rank tall and as wide as its own name between a fixed
 * icon zone and a fixed actions column, with the design system's own ELBOW
 * connectors between the ranks — the orthogonal branch every chart of this
 * company is drawn with, the live org chart's included, so the chart a reader
 * edits and the chart they watch are one drawing. The `node` appearance draws
 * that branch at twice the card appearance's weight, because a node is half a
 * card's height and a hairline between two ranks of them is a thread: the
 * kit's decision, at the console chart's own ratio, and nothing here restyles
 * it. This module is what the
 * engine's own model puts into that: the layout, the connectors, the ARIA tree
 * pattern, focus and the reveal of every pointer-only control are the design
 * system's; a node's CONTENT, what a key does to a seat and what an Add offers
 * under a unit are the engine's, because only the engine knows what a seat, a
 * unit and a reporting cycle are.
 *
 * ONE HUE, FOR WHAT A SEAT IS, ON BOTH CHARTS. An agent seat is toned in the
 * agent hue and every other node keeps the chart's neutral surface
 * (`ui/orgNodes.tsx`), here and on the live org chart alike. An agent seat
 * used to carry one of six hues hashed from its key, reaching its fill, its
 * edge, its halo, its name and the branch arriving at it, which was a legend a
 * reader had to learn and could never decode, and the same seat was purple
 * here and neutral on the chart they had just left. The kind is told by shape
 * as well (the Crewlet figure, or a person inside a dashed ring), so it reads
 * to somebody who cannot separate a hue at all. What a seat is DOING is the
 * live chart's dot, and never a node's hue.
 *
 * EVERY SEAT IS A NODE OF ITS OWN. A unit's seats used to be drawn as ROWS
 * stacked inside the unit's card, which made a unit as tall as its membership
 * and drew no branch between a unit and the seats in it. They hang off the
 * unit like its child units do now, which is the one arrangement the reporting
 * chart, the outline and the console chart all already used, so a reader
 * learns one shape rather than three.
 *
 * WHAT THE READER SEES FIRST IS THE ORGANIZATION, not the tools for editing
 * it. A node says its name and what kind of thing it is; the controls (the
 * expander, Edit, Delete, and the Add that hangs on the branch below a node
 * that can take a child) appear when the node is reached, by pointer, by focus
 * or by being the selected node. The keyboard reaches all of them without any
 * of that: Enter edits, Delete or Backspace deletes, the ContextMenu key or
 * Shift+F10 opens the node's whole menu, and the toolbar mirrors the selected
 * node.
 *
 * WHAT A NODE SAYS IS WHAT IT IS, and how it is doing as one dot on its mark, which
 * the canvas's status legend explains. The state's word is its tooltip and read with
 * it. Problems are read where they are the subject: the toolbar and the table.
 *
 * WHAT NEVER MOVES A NODE. The canvas lays nodes out by measuring them, so a name
 * truncates rather than growing the card, and nothing a push changes takes room.
 *
 * AND A NODE IS ADDED IN THE CHART. Picking a kind from the Add on a branch
 * does not open a dialog over the picture: the chart makes room in the rank
 * the new node will land in, reaches a dashed branch into that place, eases
 * onto it and stands the ghost of the node about to exist THERE, with the add
 * form opened from it at the screen's own scale. It is the design system's
 * `composing` (a card the layout knows about and the draft does not), so the
 * tree's counts, keys and focus are untouched by it, and it is the console
 * chart's own gesture. The form is the engine's, in `AddNodeDialog.tsx`, and
 * so is the one case that cannot be drawn this way: an add asked while the
 * TABLE or the REPORTING chart is on screen, where there is no place in the
 * drawing for a unit's next child, or on a phone, whose canvas has no room
 * beside it, still opens the dialog (`Builder.tsx` decides which, because only
 * it knows which view is mounted).
 *
 * The chart's reading of the draft is `chartModel.ts`, and every action is
 * `nodeActions.tsx`.
 */

import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { plural } from "~/lib/format.ts";
import { doingLine, withWord } from "~/lib/seatLive.ts";
import {
  useBuilder,
  useBuilderView,
  type AddKind,
  type BuilderApi,
  type ChartKind,
} from "./BuilderContext.tsx";
import {
  CYCLE_GROUP,
  seatsUnder,
  unitCount,
  type NodeView,
  type ReportingItem,
  type SeatView,
  type Structure,
  type UnitView,
} from "./chartModel.ts";
import { AddNodeGhost, addLabel } from "./AddNodeDialog.tsx";
import { COMPANY_KEY, type NodeKey } from "./model/keys.ts";
import {
  addSections,
  cardMenu,
  heldEdits,
  isDeletable,
  leadChipLabel,
  leadMenu,
  refusedEntry,
  leadSentence,
  editLabel,
  editsInPlace,
  moveKey,
  reportingMenu,
  type OpenScreen,
} from "./nodeActions.tsx";
import { nodeTone, ReportingMarks, SeatMarks, UnitMarks, handleLabel } from "./nodeMarks.tsx";
import { NodeGlyph, NodeToggle, seatMark, unitTypeLabel } from "~/ui/orgNodes.tsx";
import { useAdoptedMark } from "~/lib/brand/useBrand.ts";
import { useReorder, type Reorder } from "./reorder.ts";
import { useOpenScreen, useReporting, useStructure } from "./useCharts.ts";
import {
  NetworkGlyph,
  PencilGlyph,
  XGlyph,
  Repeat2Glyph,
  TrashGlyph,
} from "@crewlethq/icons/glyphs";
import {
  AddPill,
  EmptyState,
  IconButton,
  Kbd,
  Menu,
  type MenuEntry,
  OrgNodeLabel,
  OrgNodeLead,
  StatusDot,
  TreeCanvas,
  type TreeCanvasHandle,
  type OrgLabelMark,
  type TreeCardContext,
  type TreeCardTone,
  type TreeCardInput,
  type TreeComposing,
  type TreeInput,
  type TreeItemAction,
  type TreeModel,
  VisuallyHidden,
} from "@crewlethq/ui";
import { CANVAS_LABELS, CHART_FIT_FLOOR } from "~/ui/canvasView.ts";
import {
  liveHandleOf,
  useSeatDimmed,
  useSeatLive,
  useChartFilter,
  type SeatRef,
} from "../structureLive.tsx";
import { baseKeyOf, useChartPlace } from "./chartPlace.ts";
import { StatusLegendBar, useDrawnSeatCount } from "../structureParts.tsx";

/**
 * The builder's canvas.
 *
 * WHICH CHART IS THE BUILDER'S. The Builder owns the `chart` section param (its
 * toolbar is where the chart is chosen) and hands the answer in, so this view
 * never reads the URL a second time, where the two readings could disagree.
 */
export function CanvasView({
  chart,
  chrome = {},
  about = null,
  adding = null,
  fitRequest = 0,
}: {
  chart: ChartKind;
  chrome?: Chrome;
  /** Raised by a layout action that may change no card (Expand all, Collapse all): fit again. */
  fitRequest?: number;
  /**
   * The node a surface opened OVER the chart is about: the parent an add will
   * hang from, the node an editor is editing. Null while nothing is open.
   *
   * WHAT IT IS FOR. Named here, the chart pushes itself back behind the
   * surface, blurred and faded by the design system's canvas, so the decision
   * being made has the organization it is about behind it.
   *
   * THE VIEW DOES NOT MOVE FOR IT. The chart used to ease onto the node a
   * surface was about and zoom back out when it closed, which turned every
   * edit into two zooms the reader had not asked for: the node is the one
   * they just pressed, so it is already on screen, at the zoom they chose.
   */
  about?: string | null;
  /**
   * An add the Builder has handed to the chart to draw, rather than opening a
   * dialog for it. Only the structure chart takes one: see [Adding].
   */
  adding?: Adding | null;
}) {
  useDrawnSeatCount();
  const api = useBuilder();
  const open = useOpenScreen();
  const structure = useStructure(api.state);
  // THE FIT FOLLOWS EVERY LAYOUT ACTION that changes no card as well.
  const fit: ChartFit = { chart, request: fitRequest };
  if (chart === "reporting") {
    return (
      <ReportingChart
        api={api}
        structure={structure}
        open={open}
        chrome={chrome}
        about={about}
        fit={fit}
      />
    );
  }
  return (
    <StructureChart
      api={api}
      structure={structure}
      open={open}
      chrome={chrome}
      about={about}
      adding={adding}
      fit={fit}
    />
  );
}

/**
 * An add drawn in the chart: which parent it hangs from, which kind it opened
 * on, which opening of it this is, and how it ends.
 *
 * ONE MOUNT PER OPENING, keyed on `opening`, for the reason the Builder's own
 * dialog host keys on it: every opening builds its form afresh (another node,
 * or the same node again), while the node it is about may be re-keyed under it
 * by the first check without the form being torn down and its focus thrown
 * away.
 */
export interface Adding {
  /** A unit's key, or `null` for the company root. */
  parent: NodeKey | null;
  kind?: AddKind;
  opening: number;
  onClose: () => void;
}

/**
 * The ghost's card id. No key of the draft can collide with it: `model/keys.ts`
 * mints `company`, `seat:`, `unit:`, `seat@`, `unit@` and `new:` and nothing else.
 *
 * ONE ID PER OPENING, because the canvas eases onto a ghost and asks for focus
 * once per id: a second Add pressed while a ghost stands would otherwise mount
 * a fresh form the canvas never focuses, and the form opens on that focus.
 */
const addGhost = (opening: number) => `adding:${opening}`;

/** Which chart is drawn, and how many times a layout action that changes no card has asked it to fit. */
interface ChartFit {
  readonly chart: ChartKind;
  readonly request: number;
}

/**
 * What the PAGE hangs in the canvas's own control group.
 *
 * WHY THE PAGE STILL OWNS THEM. Both of these act on the canvas, so both
 * belong beside it: the chart this is drawn from keeps its zoom bar, its key
 * hint and its chart switch in one column in the canvas's top right corner,
 * and measured on this build the switch and the fullscreen toggle had ended up
 * in the page's toolbar 800px from the bar they belong to. But the fullscreen
 * toggle acts on the builder's whole container and the switch writes the
 * builder's own section param, and neither of those is this view's to hold: the
 * Builder hands them in, and this view says WHERE they are drawn.
 */
export interface Chrome {
  /** Drawn at the end of the zoom bar: the fullscreen toggle. */
  controls?: ReactNode;
  /** A bar in the opposite corner, mirroring the zoom bar: the Reporting view switch. */
  start?: ReactNode;
}

// ---------------------------------------------------------------------------
// The two charts
// ---------------------------------------------------------------------------

function StructureChart({
  api,
  structure,
  open,
  chrome,
  about,
  adding,
  fit,
}: {
  api: BuilderApi;
  structure: Structure;
  open: OpenScreen;
  chrome: Chrome;
  about: string | null;
  adding: Adding | null;
  fit: ChartFit;
}) {
  const reorder = useReorder(api, structure);
  const dimmed = useSeatDimmed();
  /*
   * THE GHOST OF THE NODE ABOUT TO EXIST. The parent is a card of this chart,
   * so a ghost is only asked for where the parent is still in the draft: an
   * add left open across a delete of its own parent has nothing to hang from,
   * and the form then falls back to nothing rather than to a card floating at
   * the origin. The refusal a reader needs in that case is in the form itself
   * ("That unit is no longer in the draft"), which is why it stays in the
   * fields rather than in the dialog shell.
   */
  const composing: TreeComposing | null = useMemo(() => {
    if (adding === null) return null;
    const parent = adding.parent ?? COMPANY_KEY;
    const view = structure.nodes.get(parent);
    if (!view) return null;
    return {
      id: addGhost(adding.opening),
      parent,
      label: addLabel(view.name),
      onCancel: adding.onClose,
      render: () => (
        <AddNodeGhost
          key={adding.opening}
          parent={adding.parent}
          {...(adding.kind ? { kind: adding.kind } : {})}
          onClose={adding.onClose}
        />
      ),
    };
  }, [adding, structure]);
  const cards = useCallback(
    (model: TreeModel, expanded: ReadonlySet<string>): TreeCardInput[] => {
      const card = (id: string): TreeCardInput => {
        const view = structure.nodes.get(id);
        if (!expanded.has(id) || view === undefined || view.type === "seat") {
          return { id, children: [] };
        }
        return { id, children: [...view.seats, ...view.units].map(card) };
      };
      return model.roots.map(card);
    },
    [structure],
  );
  const onNodeKey = useCallback(
    (id: string, action: Exclude<TreeItemAction, "menu">): boolean => {
      const view = structure.nodes.get(id);
      if (!view) return false;
      if (action === "activate") {
        // THE COMPANY HAS NO EDIT ([editsInPlace]): Enter and a double-click
        // on it do nothing, as a pencil is drawn on it nowhere.
        if (!editsInPlace(view)) return false;
        api.openEditor(id);
      } else {
        if (!isDeletable(view) || api.readOnly) return false;
        api.openDelete(id);
      }
      return true;
    },
    [api, structure],
  );
  return (
    <Chart
      label="Structure chart"
      chrome={chrome}
      about={about}
      fit={fit}
      composing={composing}
      nodes={structure.tree}
      cards={cards}
      cardOf={(id) => id}
      cardTone={(id) => nodeTone(structure.nodes.get(id))}
      cardDimmed={(id) => dimmed(structure.nodes.get(id))}
      onNodeKey={onNodeKey}
      /*
       * ALT WITH AN ARROW MOVES A NODE among the siblings it is drawn beside,
       * which is the key the outline already binds. This is the view where a
       * reader reaches for it first: a chart draws siblings left to right in
       * exactly the order the move changes, and passing one can change which
       * seat manages this one (`reorder.ts`).
       */
      onNodeKeyDown={(id, event) => !api.readOnly && moveKey(reorder, id as NodeKey, event)}
      isNode={(id) => structure.nodes.has(id)}
      hasNodeMenu={(id) => structure.nodes.has(id)}
      renderCard={(id, card) => (
        <StructureCard
          api={api}
          structure={structure}
          id={id}
          card={card}
          open={open}
          reorder={reorder}
        />
      )}
      // THE ADD IS ON THE BRANCH, under the node whose children it makes, and
      // it is ALONE there. It used to be a third button crowding the node's
      // own name, where "add a unit under Engineering" was a menu on
      // Engineering's top right corner rather than a control on the line its
      // units hang from; then the expander shared the strip with it, and an
      // add pill splitting open covered the expander. The expander is on the
      // node's leading edge now (`leading` on every label below), which is
      // where every hierarchy a reader has used puts a disclosure.
      renderUnder={(id) => {
        const view = structure.nodes.get(id);
        if (!view || view.type === "seat" || api.readOnly) return null;
        return <AddButton api={api} view={view} />;
      }}
    />
  );
}

function ReportingChart({
  api,
  structure,
  open,
  chrome,
  about,
  fit,
}: {
  api: BuilderApi;
  structure: Structure;
  open: OpenScreen;
  chrome: Chrome;
  about: string | null;
  fit: ChartFit;
}) {
  const chart = useReporting(api.state);
  const dimmed = useSeatDimmed();
  const cards = useCallback((model: TreeModel, expanded: ReadonlySet<string>): TreeCardInput[] => {
    const card = (id: string): TreeCardInput => ({
      id,
      children: expanded.has(id) ? (model.children.get(id) ?? []).map(card) : [],
    });
    return model.roots.map(card);
  }, []);
  const seatOf = (id: string): SeatView | undefined => {
    const item = chart.items.get(id);
    const view = item?.key ? structure.nodes.get(item.key) : undefined;
    return view?.type === "seat" ? view : undefined;
  };
  const onNodeKey = (id: string, action: Exclude<TreeItemAction, "menu">): boolean => {
    const seat = seatOf(id);
    // Enter on the reporting chart is its menu's first entry, Edit reports.
    if (action === "activate" && seat) {
      api.openEditor(seat.key, "reports");
      return true;
    }
    return false;
  };

  if (!chart.known) {
    return (
      <EmptyState
        icon={<NetworkGlyph />}
        title="Reporting lines appear after the check"
        description="The check runs as you edit."
      />
    );
  }
  if (chart.roots.length === 0 && chart.cycles.length === 0) {
    return (
      <EmptyState
        icon={<NetworkGlyph />}
        title="No seats to report on"
        description="Add a seat to see reporting lines."
      />
    );
  }
  const stale = api.state.check.generation !== api.state.generation;
  return (
    <Chart
      label="Reporting chart"
      chrome={chrome}
      about={about}
      fit={fit}
      overlay={
        // Over the canvas rather than above it: a note that came and went
        // with every check would resize the viewport under the operator.
        stale && <p className="bchart-note">From the last check.</p>
      }
      nodes={chart.tree}
      cards={cards}
      cardOf={(id) => id}
      cardTone={(id) => nodeTone(seatOf(id))}
      cardDimmed={(id) => dimmed(seatOf(id))}
      onNodeKey={onNodeKey}
      isNode={(id) => seatOf(id) !== undefined}
      hasNodeMenu={(id) => seatOf(id) !== undefined}
      renderCard={(id, card) =>
        id === CYCLE_GROUP ? (
          <CycleGroupCard card={card} count={chart.cycles.length} />
        ) : (
          <ReportingCard
            api={api}
            item={chart.items.get(id)!}
            seat={seatOf(id)}
            card={card}
            open={open}
          />
        )
      }
    />
  );
}

// ---------------------------------------------------------------------------
// The chart: the design system's, wired to the Builder
// ---------------------------------------------------------------------------

/**
 * The design system's tree canvas, holding the Builder's selection, its
 * anchor and its view handle.
 *
 * It is a component of its own rather than four props repeated at each chart,
 * because the three things wired here are the same on both and each was a
 * defect the first time it was written twice: which node a relayout keeps
 * still, which ids a selection may hold, and the handle the toolbar's Expand
 * all, Collapse all and focus-a-node go through. The appearance and the
 * connector shape are here for the same reason: two charts of one organization
 * drawn in two languages is the defect this whole module exists to stop.
 */
function Chart({
  label,
  chrome,
  about,
  fit,
  composing = null,
  nodes,
  cards,
  cardOf,
  renderCard,
  renderUnder,
  onNodeKey,
  onNodeKeyDown,
  hasNodeMenu,
  isNode,
  overlay,
  cardTone,
  cardDimmed,
}: {
  label: string;
  chrome: Chrome;
  about: string | null;
  /** Which chart this is, and how many times a layout action has asked it to fit again. */
  fit: ChartFit;
  /** Whether the legend's pressed key leaves a card's seat out. */
  cardDimmed: (id: string) => boolean;
  /** A node being composed in the chart: the design system draws the ghost. */
  composing?: TreeComposing | null;
  nodes: readonly TreeInput[];
  cards: (model: TreeModel, expanded: ReadonlySet<string>) => TreeCardInput[];
  cardOf: (id: string) => string;
  renderCard: (id: string, card: TreeCardContext) => ReactNode;
  renderUnder?: (id: string, card: TreeCardContext) => ReactNode;
  onNodeKey: (id: string, action: Exclude<TreeItemAction, "menu">) => boolean;
  onNodeKeyDown?: (id: string, event: KeyboardEvent<HTMLElement>) => boolean;
  hasNodeMenu: (id: string) => boolean;
  /** Whether an id names a node of the draft, which is what a selection can hold. */
  isNode: (id: string) => boolean;
  overlay?: ReactNode;
  /** The hue a card and the branch into it are drawn in: an agent seat's, or none. */
  cardTone: (id: string) => TreeCardTone | undefined;
}) {
  const api = useBuilder();
  const view = useRef<TreeCanvasHandle>(null);

  /*
   * EVERY CHART OPENS WHOLE, what it draws fitted to the canvas and centred,
   * and one too wide to read then opens on its top ranks ([useChartPlace]). It
   * fits again after every layout action, at any width (`minZoom`), which is
   * what `fitKey` names: a branch opened or closed, Expand all or Collapse all,
   * the arrangement switched, a legend key pressed, the company reloaded. A
   * reader's own zoom or pan holds until the next of those, and a live update,
   * which changes no card, never moves the view.
   *
   * WHICH BRANCHES ARE CLOSED AND WHERE THE VIEW IS are kept in the page's
   * address ([useChartPlace]), so a Back, a reload and a seat page's crumb
   * put the chart back as the reader left it.
   */
  const [show] = useChartFilter();
  // THE VIEW IS TAGGED WITH WHAT THE CHART IS (its arrangement and legend key),
  // never with what refits it: the fit count and the loaded company start
  // again on every mount, and a return that compared them dropped its view.
  const place = useChartPlace(
    nodes,
    `${fit.chart}|${show}`,
    `${fit.request}|${baseKeyOf(api.state.base)}`,
    { keep: api.selection.key, whole: composing !== null },
  );

  // ONE IDENTITY FOR THE BUILDER'S LIFETIME, read through a ref: the Builder
  // registers a view in an effect, and a handle that changed identity would
  // register the mounted view again after every edit and every answer.
  const handle = useMemo(
    () => ({
      focusNode: (key: string) => view.current?.focusNode(key),
      expandAll: () => view.current?.expandAll(),
      collapseAll: () => view.current?.collapseAll(),
    }),
    [],
  );
  useBuilderView(handle);

  return (
    <div className="bchart">
      <TreeCanvas
        key={place.drawing}
        className="bchart-canvas"
        ref={view}
        label={label}
        labels={CANVAS_LABELS}
        minZoom={CHART_FIT_FLOOR}
        fitKey={place.fitKey}
        initialView={place.saved}
        // A FIT THE READER HAS NOT MOVED FOLLOWS THE BOX: a narrower window or
        // a panel opening beside the chart cut off cards nobody chose to lose,
        // and a wider one left the chart off centre. Their own view holds.
        refitOnResize
        onViewChange={place.onViewChange}
        expanded={place.expanded}
        onExpandedChange={place.onExpandedChange}
        appearance="node"
        // THE SAME DOTTED FIELD AS THE LIVE CHART, so the chart a reader edits
        // and the one they watch are drawn on one ground, and the field says
        // it pans before anybody drags it.
        ground="dotted"
        // THE DESIGN SYSTEM'S OWN CONNECTOR, named rather than defaulted so
        // the choice is on the page: this chart drew the console's single
        // cubic once, and beside the live chart's elbows the two charts of
        // one organization read as two products.
        connector="elbow"
        // AN AGENT SEAT IS TONED, as the console chart draws one, and every
        // other node keeps the chart's neutral surface. The design system
        // tints the card and the branch arriving at it together.
        cardTone={cardTone}
        // A SEAT THE LEGEND'S PRESSED KEY LEAVES OUT is drawn in grey, at full contrast.
        cardDimmed={cardDimmed}
        // THE STATUS LEGEND, in the canvas's corner opposite its controls: the
        // fit is made in the room it leaves, so no card is drawn under it.
        overlayEnd={<StatusLegendBar />}
        nodes={nodes}
        cards={cards}
        cardOf={cardOf}
        renderCard={renderCard}
        renderUnder={renderUnder}
        onNodeKey={onNodeKey}
        onNodeKeyDown={onNodeKeyDown}
        hasNodeMenu={hasNodeMenu}
        // PUSHED BACK BEHIND A SURFACE ABOUT ONE OF ITS NODES, so what is
        // being decided has the part of the chart it is about behind it rather
        // than a veil over a picture nobody can see any more. An add is NOT
        // such a surface any more: its form opens from a ghost in the chart,
        // so the chart stays sharp and pannable beside it and the reader can
        // read the organization they are adding to while they fill it in.
        dimmed={about !== null}
        composing={composing}
        // THE CHART'S OWN CHROME, in the chart's own corners: the zoom bar and
        // the fullscreen toggle at the top right, the arrangement's switch on
        // a bar mirroring it at the top left.
        controlsExtra={chrome.controls}
        controlsStart={chrome.start}
        hint={<FullscreenHint />}
        // SELECTION FOLLOWS FOCUS, for nodes of the draft: the selection is
        // what the toolbar acts on and what the URL names, and a group heading
        // is neither.
        selectedId={api.selection.key}
        onSelect={(id) => {
          if (isNode(id)) api.selection.select(id);
        }}
        // THE NODE THE OPERATOR ACTED ON stays where it was across a relayout.
        anchorNode={api.state.last?.focus ?? null}
        overlay={overlay}
      />
    </div>
  );
}

// ---------------------------------------------------------------------------
// Nodes
// ---------------------------------------------------------------------------

function StructureCard({
  api,
  structure,
  id,
  card,
  open,
  reorder,
}: {
  api: BuilderApi;
  structure: Structure;
  id: string;
  card: TreeCardContext;
  open: OpenScreen;
  reorder: Reorder;
}) {
  const view = structure.nodes.get(id);
  if (!view) return null;
  if (view.type === "seat") {
    return (
      <>
        <SeatItem card={card} id={id} name={view.name} seat={view}>
          <SeatLabel
            // A SEAT LEADS WITH ITS MARK, as the console chart draws it: the
            // Crewlet figure on an agent's toned card, a person inside a
            // dashed ring on the neutral one. The card's own edge stays solid
            // for both, since a dashed card means only "a place nothing fills
            // yet".
            mark={seatMark(view.kind, view.avatar)}
            name={view.name}
            seat={view}
            captionMarks={<SeatMarks view={view} />}
          />
        </SeatItem>
        <NodeToggle card={card} id={id} name={view.name} />
        <NodeActions
          api={api}
          card={card}
          id={id}
          label={view.name}
          view={view}
          open={open}
          reorder={reorder}
        />
      </>
    );
  }
  // THE SEATS IN IT AND IN EVERY UNIT UNDER IT, as the Table counts them
  // ([seatsUnder]): a department whose seats sit in its teams is not empty.
  const seatCount = (seatsUnder(structure).get(id) ?? []).length;
  if (view.type === "company") {
    const counts = `${plural(seatCount, "seat")}, ${plural(unitCount(structure), "unit")}`;
    return (
      <>
        <div {...card.item(id)} title={counts}>
          <CompanyLabel name={view.name} counts={counts} />
        </div>
        <NodeToggle card={card} id={id} name={view.name || "the company"} />
        <NodeActions
          api={api}
          card={card}
          id={id}
          label={view.name || "the company"}
          view={view}
          open={open}
          reorder={reorder}
        />
      </>
    );
  }
  const counts = plural(seatCount, "seat");
  return (
    <>
      <div {...card.item(id)} title={`${view.name} · ${counts}`}>
        {/* WHAT IT HOLDS IS DRAWN, as the Table says it: a chart opened on its
            top ranks has to say a closed team is not an empty one. */}
        <OrgNodeLabel
          icon={<NodeGlyph kind="unit" />}
          name={view.name}
          caption={`${unitTypeLabel(view)} · ${counts}`}
          captionMarks={<UnitMarks view={view} />}
        />
        <VisuallyHidden>{leadSentence(view)}</VisuallyHidden>
      </div>
      <NodeToggle card={card} id={id} name={view.name} />
      <NodeActions
        api={api}
        card={card}
        id={id}
        label={view.name}
        view={view}
        open={open}
        reorder={reorder}
      />
      <LeadChip api={api} structure={structure} unit={view} card={card} />
    </>
  );
}

/**
 * A seat's caption: what it does and its handle, "Software Engineer · @ada", its
 * kind in place of a title it lacks ("agent · @pm"). A reporting card's seat may
 * not be in the chart, and has no title to say.
 */
type SeatWho = Pick<SeatView, "kind" | "handle"> & { readonly title?: string };

function seatWho(seat: SeatWho): string {
  return `${seat.title || seatKindWord(seat)} · ${handleLabel(seat.handle)}`;
}

/** Which kind of seat it is, in the caption's register. */
function seatKindWord(seat: Pick<SeatView, "kind">): string {
  return seat.kind === "human" ? "human" : "agent";
}

/**
 * A seat's card item, its whole name, its state, what it is doing and its kind
 * and handle in its title, for a card that cuts its name or its caption.
 */
function SeatItem({
  card,
  id,
  name,
  seat,
  children,
}: {
  card: TreeCardContext;
  id: string;
  name: string;
  seat: SeatWho & SeatRef;
  children: ReactNode;
}) {
  const s = useSeatLive(liveHandleOf(seat));
  const live = s && seat.kind !== "human" ? [withWord(s.word, doingLine(s))] : [];
  // THE KIND ALWAYS, here where nothing cuts: a titled seat's caption says what
  // it does in place of its kind, which its mark still draws.
  const who = [seat.title, seatKindWord(seat), handleLabel(seat.handle)];
  return (
    <div {...card.item(id)} title={[name, ...live, ...who].filter(Boolean).join(" · ")}>
      {children}
    </div>
  );
}

/**
 * What a seat's card says: its mark with its live state as a dot on the corner, its
 * name, and its kind and handle under it. A person, and an agent with no state yet,
 * draw no dot. The word is read with the node, for a reader who cannot see the dot.
 */
function SeatLabel({
  mark,
  name,
  seat,
  captionMarks,
}: {
  mark: OrgLabelMark;
  name: string;
  seat: SeatWho & SeatRef;
  captionMarks: ReactNode;
}) {
  const s = useSeatLive(liveHandleOf(seat));
  const live = s && seat.kind !== "human" ? s : null;
  return (
    <>
      <OrgNodeLabel
        {...mark}
        name={name}
        caption={seatWho(seat)}
        captionMarks={captionMarks}
        {...(live
          ? { markStatus: <StatusDot tone={live.tone} pulse={live.state === "working"} /> }
          : {})}
      />
      {live && <VisuallyHidden>{live.word}</VisuallyHidden>}
    </>
  );
}

/** The company's card: its own logo where its brand has one, else the company glyph. */
function CompanyLabel({ name, counts }: { name: string; counts: string }) {
  const { mark } = useAdoptedMark();
  return (
    <OrgNodeLabel
      {...(mark
        ? { logo: { src: mark, alt: name || "The company" } }
        : { icon: <NodeGlyph kind="company" /> })}
      name={name || "Unnamed company"}
      caption={`Company · ${counts}`}
    />
  );
}

function ReportingCard({
  api,
  item,
  seat,
  card,
  open,
}: {
  api: BuilderApi;
  item: ReportingItem;
  seat: SeatView | undefined;
  card: TreeCardContext;
  open: OpenScreen;
}) {
  const standing = item.root
    ? "No manager."
    : item.cycleSize !== undefined
      ? `In a reporting cycle of ${plural(item.cycleSize, "seat")}.`
      : "";
  return (
    <>
      <SeatItem card={card} id={item.id} name={item.name} seat={seat ?? item}>
        <SeatLabel
          mark={seatMark(item.kind, item.avatar)}
          name={item.name}
          seat={seat ?? item}
          captionMarks={<ReportingMarks item={item} />}
        />
        {standing !== "" && <VisuallyHidden>{standing}</VisuallyHidden>}
      </SeatItem>
      <NodeToggle card={card} id={item.id} name={item.name} />
      <div {...card.actions(item.id)}>
        {seat && (
          <KeyboardMenu
            card={card}
            id={item.id}
            label={item.name}
            items={reportingMenu(api, seat, open)}
          />
        )}
      </div>
    </>
  );
}

function CycleGroupCard({ card, count }: { card: TreeCardContext; count: number }) {
  const note = "These seats manage each other in a loop.";
  return (
    <>
      <div {...card.item(CYCLE_GROUP)} title={note}>
        <OrgNodeLabel
          icon={<Repeat2Glyph />}
          name="Reporting cycle"
          caption={plural(count, "cycle")}
        />
        <VisuallyHidden>{note}</VisuallyHidden>
      </div>
      <NodeToggle card={card} id={CYCLE_GROUP} name="the reporting cycles" />
    </>
  );
}

/**
 * The column down a node's right edge: what it can be expanded into, Edit, and
 * Delete.
 *
 * TWO ACTIONS, where the node's whole menu has eight. Edit and Delete are what
 * the console chart puts on a node and what this chart's own keys already do
 * (Enter, Delete), so they are the pair a pointer gets without opening
 * anything, and two is also what a node one rank tall can split into cells a
 * finger can hit. Everything else (Add, Move to, Open seat, Edit reports,
 * Move up and Move down) is one list, in `nodeActions`, and it is
 * reached three ways that are all still here: the ContextMenu key or Shift+F10
 * on the node, the toolbar, which mirrors the selected node, and the Add on
 * the branch below.
 *
 * THE EXPANDER IS NOT HERE EITHER, it is on the node's LEADING edge. In this
 * column it was a third cell, which on one rank is 16px a pointer cannot land
 * on; on the branch below, beside the Add, it was covered whenever the add
 * pill split open into its three kinds, which is the one gesture a reader
 * makes right next to it. The card's leading edge is where every hierarchy a
 * reader has used puts a disclosure, and it leaves the branch to the Add
 * alone, which is what the chart this is drawn from draws there.
 *
 * THE MENU IS STILL MOUNTED even though nothing visible opens it: a menu the
 * key can open has to have somewhere to be, and `KeyboardMenu` is that anchor,
 * drawn nowhere and taking no cell.
 */
function NodeActions({
  api,
  card,
  id,
  label,
  view,
  open,
  reorder,
}: {
  api: BuilderApi;
  card: TreeCardContext;
  id: string;
  label: string;
  view: NodeView;
  open: OpenScreen;
  reorder: Reorder;
}) {
  const deletable = isDeletable(view) && !api.readOnly;
  const held = api.editsHeld ?? undefined;
  return (
    <div {...card.actions(id)}>
      {editsInPlace(view) && (
        <IconButton
          label={editLabel(label)}
          icon={<PencilGlyph />}
          size="sm"
          variant="ghost"
          tabIndex={-1}
          {...(held ? { disabledReason: held } : {})}
          onClick={(event) => {
            event.stopPropagation();
            api.openEditor(id);
          }}
        />
      )}
      {deletable && (
        <IconButton
          label={`Delete ${label}`}
          icon={<TrashGlyph />}
          size="sm"
          variant="ghost-danger"
          tabIndex={-1}
          onClick={(event) => {
            event.stopPropagation();
            api.openDelete(id);
          }}
        />
      )}
      {/*
        THE MENU IS WHAT THIS CARD DOES NOT ALREADY REACH (`cardMenu`), which
        is the question the table's row asks through the same subtraction.
        Written out as `nodeMenu` itself, it opened with an Edit drawn two
        inches to its left and ended with the Delete beside it, and dropped the
        Move up and Move down the row offered: one node, two menus, on two
        views of one draft. The three ADDS stay, because this is a tree and a
        tree item may hold no tab stop: the pill on the branch is pointer-only,
        so its kinds have nowhere else a key reaches. The toolbar draws no
        control of its own and keeps the whole list.
      */}
      <KeyboardMenu
        card={card}
        id={id}
        label={label}
        items={heldEdits(cardMenu(api, view, open, reorder), held)}
        header={held}
      />
    </div>
  );
}

/**
 * The way out of fullscreen, drawn under the canvas's controls while the
 * builder is in it.
 *
 * A READER WHO CANNOT LEAVE A SCREEN IS STUCK ON IT. Fullscreen takes the
 * browser's own chrome away with it, so the only way back is a key, and the
 * builder said nothing about which: searched on the running build, no element
 * anywhere on the page matched "press esc". The chart this is drawn from draws
 * this hint under its toolbar for exactly that reason.
 *
 * READ FROM THE DOCUMENT rather than handed in, because the state is the
 * DOCUMENT's: whichever control took the builder fullscreen, and whatever
 * takes it out again (Escape, the browser's own gesture, a second press), this
 * is the one fact that says whether a reader needs the way out. The canvas
 * draws it as a `status` region, so entering fullscreen announces it too.
 */
function FullscreenHint() {
  const [active, setActive] = useState(false);
  useEffect(() => {
    // TRUTHINESS, not a comparison with null: a browser with no element in
    // fullscreen answers null and one with no support for it at all answers
    // undefined, and the hint must be absent for both.
    const onChange = () => setActive(Boolean(document.fullscreenElement));
    onChange();
    document.addEventListener("fullscreenchange", onChange);
    return () => document.removeEventListener("fullscreenchange", onChange);
  }, []);
  if (!active) return null;
  return (
    <>
      <span>Press</span>
      <Kbd keys={["Esc"]} />
      <span>to leave fullscreen</span>
    </>
  );
}

/**
 * The Add on a node's branch: the three kinds a company or a unit can take,
 * under the node their children hang from.
 *
 * THE MARK SPLITS INTO THE THREE rather than opening a menu of them. What can
 * go under a node is three things and the choice between them is the whole of
 * the decision, so the design system's `AddPill` asks it in place: the mark the
 * pointer arrived at grows into the kinds, each one within a few pixels of
 * where the mark was. It is the console chart's own gesture, which this chart
 * is drawn to match.
 *
 * The same list the node's own menu and the toolbar offer (`addSections` and
 * `addMenu` are one list in `nodeActions.tsx`), because there is one answer to
 * what can be added under a parent and three places that ask for it. It is
 * absent on a read-only draft rather than present and refusing.
 *
 * A MARK RATHER THAN A WORD, and both it and each of its kinds are named after
 * the node they belong to. A visible "Add" is its own accessible name, so nine
 * of them on one chart are nine controls called "Add" and which node each
 * belongs to is read off the geometry.
 *
 * THE KEYBOARD NEVER REACHES IT, and does not need to: the strip it sits in is
 * pointer-only and out of the tab order, and the same three kinds are in the
 * node's own menu, which the ContextMenu key and Shift+F10 open, and in the
 * toolbar, which mirrors the selected node.
 */
function AddButton({ api, view }: { api: BuilderApi; view: NodeView }) {
  return <AddPill label={addLabel(view.name)} sections={addSections(api, view)} tabIndex={-1} />;
}

/**
 * The node's whole menu, with nothing to press.
 *
 * It exists because the ContextMenu key and Shift+F10 open a node's menu, and
 * a menu has to be anchored to something on the node to be placed. Marked so
 * the chart's actions column neither draws it nor gives it a cell.
 */
function KeyboardMenu({
  card,
  id,
  label,
  items,
  header,
}: {
  card: TreeCardContext;
  id: string;
  label: string;
  items: MenuEntry[];
  /** Why its edits are held, said once above them. */
  header?: string | undefined;
}) {
  return (
    <span data-keyboard-only="true">
      <Menu
        label={`Actions for ${label}`}
        items={items}
        {...(header ? { header } : {})}
        triggerTabIndex={-1}
        open={card.menuOpen(id)}
        onOpenChange={(opened) => card.setMenuOpen(id, opened)}
      />
    </span>
  );
}

/**
 * A unit's lead, along the bottom edge of its node.
 *
 * IT STAYS DRAWN, unlike the controls that edit the node, because who leads a
 * unit is a FACT ABOUT THE ORGANIZATION rather than a tool for changing it: a
 * chart that hid it until the pointer arrived would be a chart you could not
 * read the leads off. What it opens is still a menu, and the press on it lands
 * on the unit's own node.
 *
 * AND ONE PRESS TAKES IT AWAY. Clearing a lead through the menu is a press, a
 * list and a choice, for the one answer a reader is most likely to want after
 * setting the wrong one; the chart this is drawn from puts a small X inside
 * the pill for exactly that. It is quiet until the node is reached, like every
 * other control on a node, and it is named after the unit it belongs to.
 */
function LeadChip({
  api,
  structure,
  unit,
  card,
}: {
  api: BuilderApi;
  structure: Structure;
  unit: UnitView;
  card: TreeCardContext;
}) {
  // THE PILL SAYS "REPORTS TO" ITSELF (`leadChipLabel`): "Reports to: VP
  // Engineering" set, "Reports to" not. The table's own column keeps
  // `leadLabel`, which says the name alone, because there the words are
  // already the column heading and the pill's wording would double them.
  //
  // THE PILL IS DRAWN EMPTY where the unit has no lead, and it still SAYS
  // which of the two nothings it is: the lead a unit inherits is derived by
  // the engine, so "Reports to" and "Reports to: known after the check" are
  // different facts, and one wording for both would hide a check that has not
  // answered behind a unit that declares nothing.
  const none = unit.lead === null || unit.lead === undefined;
  // WHAT THE X CLEARS IS A DECLARED LEAD. A lead the engine derived from an
  // ancestor is not written on this unit, so there is nothing here to take
  // away: the control is drawn where a press would change the draft and
  // nowhere else, rather than drawn everywhere and refusing on two thirds of
  // the units in the chart.
  const declared = unit.lead !== null && unit.lead !== undefined && !unit.lead.inherited;
  // A LEAD'S OWN UNIT keeps its lead: it decides who may change the unit, so
  // the pill says the lead and offers no change (`model/scope.ts`).
  const fixed = refusedEntry(api, unit.key, "lead").disabled;
  return (
    <div aria-hidden="true" {...card.press(unit.key)}>
      <OrgNodeLead
        empty={none}
        {...(declared && !fixed
          ? {
              clear: (
                <IconButton
                  label={`Clear the lead of ${unit.name}`}
                  icon={<XGlyph />}
                  size="sm"
                  variant="ghost"
                  tabIndex={-1}
                  onClick={(event) => {
                    event.stopPropagation();
                    card.activate(unit.key);
                    api.dispatch({
                      type: "record",
                      intent: { type: "setLead", target: unit.key, lead: undefined },
                    });
                  }}
                />
              ),
            }
          : {})}
      >
        {fixed ? (
          <span className="truncate" title={leadChipLabel(unit)}>
            {leadChipLabel(unit)}
          </span>
        ) : (
          <Menu
            // THE CHIP'S OWN WORDS, then the unit they are about.
            label={`${leadChipLabel(unit)} for ${unit.name}`}
            items={leadMenu(api, structure, unit)}
            triggerTabIndex={-1}
            onOpenChange={(opened) => opened && card.activate(unit.key)}
            // ITS OWN SPAN, to end in an ellipsis: the button's label is a
            // flex box, which clips its bare text mid-word rather than ending
            // it. The whole name is the trigger's tooltip.
            trigger={<span className="truncate">{leadChipLabel(unit)}</span>}
            tooltip={leadChipLabel(unit)}
          />
        )}
      </OrgNodeLead>
    </div>
  );
}
