/**
 * What a person chooses for one agent at one product: its access, its scope
 * and its grants, in the agent's opened row and nowhere else.
 *
 * The table's columns say what is chosen and give way where the page is
 * narrow. A control in a cell went with its column, and an agent could then
 * be turned on but not given the level and projects its review asks for.
 */

import type { ReactNode } from "react";
import {
  DescriptionList,
  EmptyValue,
  IconButton,
  Inline,
  Link,
  ListOverflow,
  Select,
  Stack,
  Tag,
  type SelectOption,
} from "@crewlethq/ui";
import { PencilGlyph, PlusGlyph } from "@crewlethq/icons/glyphs";
import type { AccessDesired, AccessSeat } from "~/contract/access.ts";
import type { PlacedRefusal } from "~/lib/seatAccess/api.ts";
import { GrantsCell } from "./Grants.tsx";
import {
  choosesAccess,
  goneWords,
  hasLevels,
  levelName,
  levelsHeading,
  levelsUnread,
  permissionCount,
  permissionWords,
  scopeLabel,
  scopeQuiet,
  scopeUnavailable,
  type Lane,
  type OpenChoice,
} from "./logic.ts";
import { laneWords } from "./words.ts";

/** Whether an agent that is on has anything to choose at a product. */
export function hasChoices(lane: Lane): boolean {
  return (
    (choosesAccess(lane) && (hasLevels(lane) || lane.permissions !== undefined)) ||
    Boolean(lane.scoped && laneWords(lane).scope) ||
    lane.grants !== undefined
  );
}

/**
 * The access chosen, in words: a level, or a count of permissions that names them on hover.
 * A LEVEL IS SAID WHILE THE VENDOR DOES NOT ANSWER TOO, by the name it had last.
 */
export function AccessHeld({ lane, want }: { lane: Lane; want: AccessDesired }) {
  if (!hasLevels(lane) && lane.permissions)
    return (
      <span title={permissionWords(lane, want.permissions)}>
        {permissionCount(lane, want.permissions)}
      </span>
    );
  if (!hasLevels(lane)) return null;
  return want.level ? (
    <span>{levelName(lane, want.level)}</span>
  ) : (
    <span className="agent-access-quiet">Not chosen yet</span>
  );
}

/** The scope chosen, on one line: the first entry, then a count that names the rest. */
export function ScopeHeld({ lane, want }: { lane: Lane; want: AccessDesired }) {
  const words = laneWords(lane).scope;
  if (!words || !lane.scoped) return null;
  const held = want.scope ?? [];
  const names = held.map((id) => scopeLabel(lane, id));
  const rest = names.slice(1);
  if (names.length === 0) return <span className="agent-access-quiet">{words.empty}</span>;
  // EACH NAME WITH ITS IDS, the chip's on hover and the rest's in the count's.
  const titled = held.map((id, i) => [names[i], scopeQuiet(lane, id)].filter(Boolean).join(" · "));
  return (
    <>
      {/* AN INLINE OF ITS OWN, whose minimum width is none where a flex item's
          is its content, so a long name ends in an ellipsis and what follows
          it keeps its line. */}
      <Inline>
        <Tag appearance="outline" size="xs" title={titled[0]}>
          {names[0]}
        </Tag>
      </Inline>
      {rest.length > 0 && (
        <ListOverflow
          size="xs"
          noun={{ one: words.singular, other: words.noun.toLowerCase() }}
          items={rest.map((name, i) => (
            <Tag key={`${i}:${name}`} appearance="outline" size="xs" title={titled[i + 1]}>
              {name}
            </Tag>
          ))}
        />
      )}
    </>
  );
}

function levelOptions(lane: Lane): SelectOption[] {
  // WHERE THE LIST COMES FROM is the menu's own heading. A level the
  // connection cannot grant yet is offered disabled, saying why.
  const group = levelsHeading(lane);
  return lane.levels.map((l) => ({
    value: l.id,
    label: l.name,
    ...(l.unavailable
      ? { description: l.unavailable, disabled: true }
      : l.note
        ? { description: l.note }
        : {}),
    group,
  }));
}

/** Why the vendor's own list offers nothing to choose, with the page that says how to make one. */
function ScopeUnavailable({ lane, want }: { lane: Lane; want: AccessDesired }) {
  const unavailable = scopeUnavailable(lane, want.scope);
  if (!unavailable) return null;
  return (
    <span className="agent-access-quiet">
      {unavailable.words}
      {unavailable.link && (
        <>
          {". "}
          <Link href={unavailable.link.href} external size="inherit">
            {unavailable.link.label}
          </Link>
        </>
      )}
    </span>
  );
}

/** The button that opens a choice's dialog, ringed as the kit rings a picker once the engine refused what it changes. */
function Opener({ refused, children }: { refused?: boolean; children: ReactNode }) {
  return (
    <span className="agent-access-opener" data-refused={refused || undefined}>
      {children}
    </span>
  );
}

/**
 * The choices themselves, a pair each: the words a column has for it, and the
 * control. A reader who may change nothing here reads what is chosen.
 */
export function AccessChoices({
  seat,
  lane,
  want,
  readOnly,
  shut,
  scopeOnly,
  editsPermissions,
  editsScope,
  refused,
  choiceId,
  onLevel,
  onPermissions,
  onScope,
  onGrant,
  onRemoveGrant,
}: {
  seat: AccessSeat;
  lane: Lane;
  want: AccessDesired;
  /** Nothing here is changed from the dashboard: the choices are words. */
  readOnly: boolean;
  /** Nothing may change now: a held tab, a sync, or an agent that has left. */
  shut: boolean;
  /** The agent is off, and only its scope is shown: an entry it keeps is gone. */
  scopeOnly: boolean;
  editsPermissions: boolean;
  editsScope: boolean;
  /** What a control the engine refused carries: the mark, and the id of the sentence. */
  refused: (field: PlacedRefusal["field"]) => { error?: boolean; "aria-describedby"?: string };
  /** The id of the place a choice is made, for whoever leads a reader to it. */
  choiceId: (field: OpenChoice["field"]) => string;
  onLevel: (level: string) => void;
  onPermissions: () => void;
  onScope: () => void;
  onGrant: () => void;
  onRemoveGrant: (index: number) => void;
}) {
  const scope = lane.scoped ? laneWords(lane).scope : undefined;
  const held = want.scope ?? [];
  const gone = goneWords(lane, held);
  const items: [string, ReactNode][] = [];
  const unread = levelsUnread(lane);
  if (!scopeOnly && choosesAccess(lane) && (hasLevels(lane) || lane.permissions))
    items.push([
      "Access",
      <span key="access" id={choiceId("level")} className="agent-access-choice">
        {readOnly || lane.levels.length === 0 ? (
          <AccessHeld lane={lane} want={want} />
        ) : (
          <Select
            size="sm"
            width="full"
            ariaLabel={`${seat.name}'s ${lane.name} access`}
            {...refused("level")}
            value={want.level ?? ""}
            options={levelOptions(lane)}
            placeholder="Choose one"
            disabled={shut}
            onChange={(v) => onLevel(String(v))}
          />
        )}
        {unread && !readOnly && !shut && <span className="agent-access-quiet">{unread}</span>}
        {editsPermissions && (
          <Opener refused={refused("permissions").error}>
            <IconButton
              size="sm"
              variant="ghost"
              icon={<PencilGlyph size="sm" />}
              label={`Edit ${seat.name}'s ${lane.name} permissions`}
              title={permissionWords(lane, want.permissions)}
              disabled={shut}
              aria-describedby={refused("permissions")["aria-describedby"]}
              onClick={onPermissions}
            />
          </Opener>
        )}
      </span>,
    ]);
  if (scope)
    items.push([
      scope.noun,
      // WHAT IS GONE HAS A LINE OF ITS OWN: beside the first name, a phone's
      // line left the name two letters.
      <Stack key="scope" gap={1}>
        <span id={choiceId("scope")} className="agent-access-choice">
          {!readOnly && !editsScope ? (
            <ScopeUnavailable lane={lane} want={want} />
          ) : (
            <ScopeHeld lane={lane} want={want} />
          )}
          {/* CHANGED IN A DIALOG, as permissions are: a pencil where entries are
              chosen, a plus where none is yet. */}
          {editsScope && (
            <Opener refused={refused("scope").error}>
              <IconButton
                size="sm"
                variant="ghost"
                icon={held.length > 0 ? <PencilGlyph size="sm" /> : <PlusGlyph size="sm" />}
                label={`${held.length > 0 ? "Edit" : "Choose"} ${seat.name}'s ${lane.name} ${scope.noun.toLowerCase()}`}
                disabled={shut}
                aria-describedby={refused("scope")["aria-describedby"]}
                onClick={onScope}
              />
            </Opener>
          )}
        </span>
        {gone && <span className="agent-access-quiet">{gone}</span>}
      </Stack>,
    ]);
  if (!scopeOnly && lane.grants !== undefined)
    items.push([
      "Grants",
      <GrantsCell
        key="grants"
        seat={seat}
        lane={lane}
        want={want}
        disabled={shut || readOnly}
        onRemove={onRemoveGrant}
        onAdd={onGrant}
      />,
    ]);
  return (
    <DescriptionList
      uniform
      dense
      fit
      className="agent-access-choices"
      aria-label={`What ${seat.name} may do on ${lane.name}`}
      items={items}
    />
  );
}

/** A cell of an agent that is off: it holds nothing, said to a screen reader too. */
export function OffCell() {
  return <EmptyValue label="None while off" />;
}
