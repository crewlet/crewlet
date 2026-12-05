/**
 * A native sheet: an artifact whose content is its datastore, drawn by the
 * design system's `SheetGrid` from the schema alone, so there is nothing for a
 * model to get wrong and no page script at all (D03).
 *
 * # Honest instant edits (D23)
 *
 * The one place the dashboard draws a value before the engine holds it: a
 * cell the reader edits shows their value at once, marked Saving, and turns
 * solid when the engine confirms it; a refusal reverts the cell and says why
 * on it, and a change nobody could confirm is said not confirmed, never not
 * saved (the data store's doc says what it draws). What is drawn solid is
 * what the engine holds. Every other write the dashboard makes stays
 * confirmed, not optimistic.
 *
 * # Everyone in the cell they are in
 *
 * Collaborators are outlined on the cell they are on, in their presence hue,
 * with their name flag beside it (D22), and the reader's own cell is told to
 * the room. Others' edits arrive as the room's pushes; one that lands on the
 * cell being edited keeps the editor open and names who changed it.
 */

import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import {
  Button,
  EmptyState,
  IconButton,
  Input,
  LinkInterstitial,
  Select,
  SheetGrid,
  Skeleton,
  TableTextCell,
  drawnColumns,
  externalUrl,
  sheetLabels,
  sortRows,
  useAnnouncer,
  type PresenceMember,
  type SheetCellRef,
  type SheetSort,
  type SheetSyncState,
} from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { PlusGlyph, TableGlyph, XGlyph } from "@crewlethq/icons/glyphs";
import { useParam } from "~/app/router.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { QueryState } from "~/components/common.tsx";
import { ledgerColumns } from "~/components/ledgerGrid.tsx";
import { useNow } from "~/lib/clock.ts";
import { openSentence, plural } from "~/lib/format.ts";
import { useKeyedGesture } from "~/lib/keyedWrite.ts";
import { useConnection } from "~/lib/store-hooks.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { DATA_COLUMNS_MAX, STATE_COLLECTION } from "~/contract/artifactsworkspace.ts";
import type { ArtifactDetail, DataCollection } from "~/protocol/index.ts";
import { configureSchema } from "~/lib/artifacts/api.ts";
import { stepRefusal, type ArtifactDataStore } from "~/lib/artifacts/datastore.ts";
import type { ArtifactRoom } from "~/lib/artifacts/room.ts";
import { cellPresence, useArtifactPeople } from "~/lib/artifacts/people.ts";
import { sheetColumnsProblem, sheetSchemaOf } from "~/lib/artifacts/schema.ts";
import { inferredColumns, sheetColumns, sheetRows } from "~/lib/artifacts/sheet.ts";
import { useStoreVersion } from "~/lib/artifacts/useDataStore.ts";
import { actorName, cellChangeWords, draftRowsWords, roleIncludes } from "~/lib/artifacts/words.ts";
import { useRowDelete } from "./RowDelete.tsx";
import type { PresenceReport } from "./presence.ts";

/**
 * What a sheet's strip says of changes nobody could confirm, in place of the
 * kit's "Could not save." and "not saved", since an earlier sending of each
 * may have landed: those a Retry still sends (`retryable` writes), else the
 * cells no Retry will send (`unconfirmed`), beside the cells that were not
 * saved: the rest of the kit's `refused`, which counts every cell whose mark
 * the reader has not dismissed, those it lets go included. Null where nothing
 * is unconfirmed.
 */
export function unconfirmedSyncWords(
  retryable: number,
  unconfirmed: number,
  refused: number,
): string | null {
  if (retryable > 0) return "Could not confirm.";
  if (unconfirmed === 0) return null;
  const words = `${plural(unconfirmed, "change")} not confirmed`;
  const notSaved = refused - unconfirmed;
  return notSaved > 0 ? `${words}, ${plural(notSaved, "change")} not saved` : words;
}

/** The collections a reader is offered as sheets: every one but the engine's per-viewer state. */
export function sheetCollections(collections: readonly DataCollection[]): DataCollection[] {
  return collections.filter((c) => c.name !== STATE_COLLECTION);
}

/**
 * The collection on show, from the address (`sheet=`): the artifact's view and its Data panel
 * read the same one, and the first collection is the default the address
 * leaves out.
 */
export function useSheetParam(
  collections: readonly DataCollection[],
): [DataCollection | undefined, (name: string) => void] {
  const [sheetParam, setSheet] = useParam("sheet", "");
  const collection = collections.find((c) => c.name === sheetParam) ?? collections[0];
  const set = useCallback(
    (name: string) => setSheet(name === collections[0]?.name ? "" : name),
    [setSheet, collections],
  );
  return [collection, set];
}

/**
 * Puts the cursor on a new row's cell, so the reader types into the row rather
 * than into the page's shortcuts. The grid takes a cell focused by a script as
 * its active cell, and a long sheet draws its last rows only once scrolled to.
 */
function useCursorOnNewRow(
  box: RefObject<HTMLElement | null>,
  target: { rowId: string; column: number } | null,
  arrived: () => void,
): void {
  useEffect(() => {
    if (!target) return;
    let frames = 0;
    let frame = 0;
    const seek = () => {
      const cell = box.current?.querySelector<HTMLElement>(
        `[data-row-id="${target.rowId}"] [role="gridcell"][aria-colindex="${target.column + 2}"]`,
      );
      if (cell) {
        cell.focus({ preventScroll: true });
        arrived();
        return;
      }
      const scroller = box.current?.querySelector<HTMLElement>(".crewlet-sheet-grid__scroller");
      if (scroller) scroller.scrollTop = scroller.scrollHeight;
      if (frames >= CURSOR_FRAMES) return arrived();
      frames += 1;
      frame = requestAnimationFrame(seek);
    };
    seek();
    return () => cancelAnimationFrame(frame);
  }, [box, target, arrived]);
}

/** How long a new row is waited for: its own render, then the scroll that draws it. */
const CURSOR_FRAMES = 10;

export function SheetView({
  detail,
  store,
  room,
  presence,
  drawn,
}: {
  detail: ArtifactDetail;
  store: ArtifactDataStore;
  room: ArtifactRoom;
  presence: PresenceReport;
  drawn: PresenceMember[];
}) {
  useStoreVersion(store);
  const people = useArtifactPeople();
  const connection = useConnection();
  const announce = useAnnouncer();
  useEffect(() => {
    if (!store.schema) void store.loadSchema();
  }, [store]);
  const collections = useMemo(
    () => sheetCollections(store.schema?.collections ?? []),
    [store.schema],
  );
  const [collection, setSheet] = useSheetParam(collections);
  const name = collection?.name ?? "";
  useEffect(() => {
    if (name) void store.load(name);
  }, [store, name]);
  const role = store.schema?.role ?? detail.role;
  const docs = name ? store.docsOf(name) : [];
  const view = name ? store.view(name) : null;
  const columns = useMemo(() => {
    if (!collection) return [];
    return collection.columns ? sheetColumns(collection, role) : inferredColumns(docs);
    // The inferred columns follow the documents; the declared ones follow the schema.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [collection, role, collection?.columns ? null : docs]);
  const rows = useMemo(() => store.pending.decorate(sheetRows(docs)), [docs, store.pending]);
  const [sort, setSort] = useState<SheetSort | null>(null);
  const [history, setHistory] = useState<SheetCellRef | null>(null);
  const [link, setLink] = useState<URL | null>(null);
  const cells = useMemo(() => cellPresence(room.others, drawn, name), [room.others, drawn, name]);
  const canAdd = collection
    ? roleIncludes(role, collection.create) && roleIncludes(role, "contributor")
    : false;
  const remove = useRowDelete(
    store,
    name,
    collection ? roleIncludes(role, collection.delete) && roleIncludes(role, "contributor") : false,
  );
  // A ROW IS NAMED BY ITS NUMBER AS DRAWN, in the order the reader sorted it.
  const order = useMemo(
    () =>
      sortRows(columns, rows, sort, { people: people.sheetPeople, labels: sheetLabels() }).map(
        (r) => r.id,
      ),
    [columns, rows, sort, people.sheetPeople],
  );
  const rowNumber = (rowId: string) => order.indexOf(rowId) + 1;
  const sync = store.pending.sync(!connection.connected);
  const drafts = name ? store.draftsOf(name) : [];
  // THE STRIP SAYS WHAT A NEW ROW STILL NEEDS, never "Saved" over one the
  // engine refused or nobody could confirm, and never "not saved" of a change
  // nobody could confirm.
  const addNotice = store.addNotice;
  const unconfirmed = store.unconfirmedCount;
  // THE CELLS MARKED, the kit's own count, which the strip is handed with the
  // new row's notice added.
  const marks = sync.refused ?? 0;
  const draftWords =
    drafts.length > 0
      ? draftRowsWords(
          drafts.map((d) => ({
            row: rowNumber(d.id),
            missing: d.missing.map(
              (key) => collection?.columns?.find((c) => c.key === key)?.label || key,
            ),
          })),
        )
      : null;
  const stripLabels = useMemo(
    () => ({
      sync: (state: SheetSyncState) => {
        if (state.offline) return sheetLabels().sync(state);
        const unsure = unconfirmedSyncWords(state.failed ?? 0, unconfirmed, marks);
        if (unsure) return unsure;
        if (addNotice) return addNotice;
        if (draftWords && !state.saving && !state.refused) return draftWords;
        return sheetLabels().sync(state);
      },
    }),
    [addNotice, draftWords, unconfirmed, marks],
  );
  const sheetBox = useRef<HTMLDivElement>(null);
  const [cursorRow, setCursorRow] = useState<string | null>(null);
  const clearCursorRow = useCallback(() => setCursorRow(null), []);
  const cursorField = cursorRow
    ? (drafts.find((d) => d.id === cursorRow)?.missing[0] ??
      columns.find((c) => !c.readOnly)?.field)
    : undefined;
  const cursorColumn = cursorField
    ? drawnColumns(columns).findIndex((c) => c.field === cursorField)
    : -1;
  useCursorOnNewRow(
    sheetBox,
    useMemo(
      () => (cursorRow && cursorColumn >= 0 ? { rowId: cursorRow, column: cursorColumn } : null),
      [cursorRow, cursorColumn],
    ),
    clearCursorRow,
  );

  if (store.isGone) {
    return <p className="artifact-note">This sheet's data was deleted with the artifact.</p>;
  }
  if (!store.schema) {
    return store.schemaFailure ? (
      <QueryState
        error={store.schemaFailure.message}
        refusal={store.schemaFailure.refusal}
        loading={false}
      />
    ) : (
      <Skeleton variant="table" rows={6} label={`Loading ${detail.title}`} />
    );
  }
  if (!collection) {
    return <NoColumns detail={detail} store={store} canEdit={roleIncludes(role, "editor")} />;
  }
  return (
    <div className="artifact-sheet" ref={sheetBox}>
      {collections.length > 1 && (
        <div className="artifact-sheet-bar">
          <Select
            width="auto"
            value={name}
            onChange={(value) => setSheet(String(value))}
            options={collections.map((c) => ({ value: c.name, label: c.title || c.name }))}
            ariaLabel="Sheet"
          />
        </div>
      )}
      <QueryState
        error={view?.status === "failed" ? (view.error?.message ?? "query_failed") : null}
        refusal={view?.error?.refusal ?? null}
        loading={false}
      >
        {view?.status === "loading" && rows.length === 0 ? (
          <Skeleton
            variant="table"
            rows={6}
            label={`Loading ${collection.title || collection.name}`}
          />
        ) : (
          <SheetGrid
            className="artifact-grid"
            fit="content"
            label={collection.title || detail.title}
            columns={columns}
            rows={rows}
            people={people.sheetPeople}
            mode={roleIncludes(role, "contributor") ? "edit" : "read"}
            onEdit={(edits) => void store.edit(name, edits)}
            onAddRow={
              canAdd
                ? () => {
                    store.dismissAddNotice();
                    setCursorRow(store.addRow(name));
                  }
                : undefined
            }
            onDeleteRow={
              remove.onDeleteRow
                ? (rowId) => {
                    if (store.isDraft(name, rowId)) store.discardDraft(name, rowId);
                    else remove.onDeleteRow?.({ id: rowId, name: `row ${rowNumber(rowId)}` });
                  }
                : undefined
            }
            onShowHistory={(cell) => setHistory(cell)}
            onActiveCellChange={(cell) =>
              presence.at(
                cell ? { collection: name, doc: cell.rowId, field: cell.field } : null,
                false,
              )
            }
            onEditingChange={(cell) =>
              presence.at(
                cell ? { collection: name, doc: cell.rowId, field: cell.field } : null,
                cell !== null,
              )
            }
            onUndo={() =>
              void store.undo().then((result) => {
                if (result === null) announce("Nothing of yours to undo.");
                else {
                  const refused = stepRefusal(result, "undone");
                  if (refused) announce(refused);
                }
              })
            }
            onRedo={() =>
              void store.redo().then((result) => {
                if (result === null) announce("Nothing to redo.");
                else {
                  const refused = stepRefusal(result, "redone");
                  if (refused) announce(refused);
                }
              })
            }
            onOpenLink={(raw) => {
              const url = externalUrl(raw);
              if (url) setLink(url);
            }}
            presence={cells}
            sort={sort}
            onSortChange={setSort}
            sync={{
              ...sync,
              failed: store.unsettledCount,
              refused: (sync.refused ?? 0) + (addNotice ? 1 : 0),
            }}
            labels={stripLabels}
            onRetry={() => void store.retry()}
            onDismissRefused={() => {
              store.pending.dismissAll();
              store.dismissAddNotice();
            }}
          />
        )}
      </QueryState>
      <CellHistory
        artifact={detail.id}
        collection={name}
        cell={history}
        title={(cell) =>
          `${collection.columns?.find((c) => c.key === cell.field)?.label || cell.field}, row ${rowNumber(cell.rowId)}`
        }
        onClose={() => setHistory(null)}
      />
      {remove.dialog}
      <LinkInterstitial url={link} source={detail.title} onClose={() => setLink(null)} />
    </div>
  );
}

/**
 * A sheet with nothing to draw yet: for an editor, its columns named right
 * here, and for everybody else who sets them up.
 *
 * A SHEET IS ONE TABLE, so setting one up is naming its columns, in the
 * sheet, in words: the one collection behind it, its identifier and its
 * policy are the datastore's ([sheetSchemaOf]). This control opened the
 * Data panel's schema editor, which asked for a lowercase collection name
 * before a single column, in database words. Every column starts as text,
 * the first is the one a row is named by, and Data keeps every other change
 * a column can take. Saved as one schema change, confirmed, like the editor's.
 */
function NoColumns({
  detail,
  store,
  canEdit,
}: {
  detail: ArtifactDetail;
  store: ArtifactDataStore;
  canEdit: boolean;
}) {
  const [names, setNames] = useState<string[]>([""]);
  const gesture = useKeyedGesture();
  const problem = sheetColumnsProblem(names);
  const save = async () => {
    if (problem || gesture.busy) return;
    const answer = await gesture.run(configureSchema(detail.id, sheetSchemaOf(names)));
    if (answer?.kind === "done") void store.loadSchema();
  };
  const rename = (at: number, value: string) =>
    setNames((was) => was.map((n, i) => (i === at ? value : n)));
  return (
    <EmptyState
      icon={<TableGlyph size="xl" />}
      title="No columns yet"
      description={
        canEdit
          ? "Name the columns this sheet keeps. Each starts as text, and rows can be added under them once they are saved."
          : "The people who can edit this sheet set up its columns."
      }
      action={
        canEdit ? (
          <form
            className="artifact-sheet-setup"
            aria-label="Columns"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            <ol className="artifact-sheet-setup-list">
              {names.map((name, i) => (
                <li key={i} className="artifact-sheet-setup-row">
                  <Input
                    aria-label={`Column ${i + 1}`}
                    inputSize="sm"
                    width="full"
                    value={name}
                    placeholder={i === 0 ? "What each row is, such as Name" : "Column name"}
                    autoComplete="off"
                    onChange={(e) => rename(i, e.target.value)}
                  />
                  {i > 0 && (
                    <IconButton
                      size="sm"
                      variant="ghost"
                      label={`Remove column ${i + 1}`}
                      icon={<XGlyph size="sm" />}
                      onClick={() => setNames((was) => was.filter((_, j) => j !== i))}
                    />
                  )}
                </li>
              ))}
            </ol>
            <div className="artifact-sheet-setup-actions">
              <Button
                type="button"
                size="small"
                variant="ghost"
                leadingIcon={<PlusGlyph size="sm" />}
                disabledReason={
                  names.length >= DATA_COLUMNS_MAX
                    ? `A sheet keeps at most ${DATA_COLUMNS_MAX} columns.`
                    : undefined
                }
                onClick={() => setNames((was) => [...was, ""])}
              >
                Add a column
              </Button>
              <Button
                type="submit"
                size="small"
                variant="primary"
                loading={gesture.busy}
                disabledReason={problem ?? undefined}
              >
                Save columns
              </Button>
            </div>
            {gesture.answer && gesture.answer.kind !== "done" && (
              <p className="artifact-refusal" role="alert">
                {gesture.answer.text}
              </p>
            )}
          </form>
        ) : undefined
      }
    />
  );
}

/**
 * One cell's history: who changed it, when, and from what (D50 keeps it). Read
 * from the store's own history, narrowed to the document and the field, under
 * the collection's read rule like every other read.
 */
function CellHistory({
  artifact,
  collection,
  cell,
  title,
  onClose,
}: {
  artifact: string;
  collection: string;
  cell: SheetCellRef | null;
  /** "Gate, row 1": the column and the row, as the reader sees them. */
  title: (cell: SheetCellRef) => string;
  onClose: () => void;
}) {
  const people = useArtifactPeople();
  const now = useNow();
  const answer = useQuery(
    "artifact_data_history",
    cell ? { id: artifact, collection, doc: cell.rowId, field: cell.field, limit: 50 } : undefined,
    { enabled: cell !== null },
  );
  const field = cell?.field ?? "";
  const entries = (answer.data?.entries ?? []).flatMap((e) =>
    e.changes
      .filter((c) => c.c === collection && c.d === cell?.rowId)
      .flatMap((c) =>
        (c.f ?? []).filter((f) => f.f === field).map((f) => ({ entry: e, change: c, field: f })),
      ),
  );
  return (
    <Modal open={cell !== null} onClose={onClose} title={cell ? title(cell) : ""} placement="top">
      <QueryState
        error={answer.error}
        refusal={answer.refusal}
        loading={answer.loading}
        empty={
          entries.length === 0
            ? { title: "No changes kept", hint: "Changes are kept for seven days." }
            : undefined
        }
      >
        <DataGrid
          name="artifact-cell-changes"
          aria-label="Changes to this cell, newest first"
          rows={entries}
          rowKey={({ entry, field: f }) => `${entry.seq}:${f.f}`}
          columns={ledgerColumns<(typeof entries)[number]>(
            {
              at: ({ entry }) => entry.at,
              what: ({ field: f }) => openSentence(cellChangeWords(f)),
              who: ({ entry }) => (
                <TableTextCell>{actorName(entry.actor, people.seatName)}</TableTextCell>
              ),
            },
            now,
          )}
          phoneRows="compact"
        />
      </QueryState>
    </Modal>
  );
}
