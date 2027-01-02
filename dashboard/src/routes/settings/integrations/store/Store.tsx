/**
 * The store and a module's page, at `#/company/integrations/store` and
 * `#/company/integrations/store/{name}`.
 *
 * ONE COMPONENT FOR BOTH, so a search is still there on the way back, and an
 * install begun from an address goes on to the module's page with its nodes.
 */

import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { Callout, Skeleton } from "@crewlethq/ui";
import { href, useNavigator } from "~/app/router.tsx";
import type {
  ModuleOffer,
  ModuleRow,
  ModulesAnswer,
  StoreAnswer,
  StoreModule,
} from "~/contract/modules.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useViewer } from "~/lib/viewer.ts";
import type { RestResult } from "~/lib/useRest.ts";
import { useSettingWrite } from "~/lib/useSettingWrite.ts";
import { managedBlock, mayChangeConfig, useConfigWriteAccess } from "~/lib/useWriteAccess.ts";
import { isAbort } from "~/protocol/rest.ts";
import { DIRECTORY, entryOf, type Line } from "../categories.ts";
import { BUCKET_WORDS, type BuiltInService, type Model } from "../model.ts";
import { active } from "../Landing.tsx";
import { ServiceMark, serviceStatus } from "../parts.tsx";
import { EMAIL_LINE, EMAIL_NAME, EmailMark, standingWords } from "../email/words.tsx";
import { AddDialog, InstallDialog, RemoveDialog } from "./dialogs.tsx";
import { ModulePage, type Saved } from "./ModulePage.tsx";
import { look, storeHref, storePath, updateOf, useStoreModule } from "./modules.ts";
import { EntryMark } from "../EntryMark.tsx";
import { StoreMark } from "./StoreMark.tsx";
import { StorePage, type Offer } from "./StorePage.tsx";

const MARK = 24;

/** One of the engine's own as the store shows it. */
function builtIn(
  category: string,
  line: Line,
  model: Model,
  services: readonly BuiltInService[],
): Offer {
  const at = { key: line.key, category, href: href(["company", "integrations", line.key]) };
  if (line.kind === "service") {
    const s = services.find((x) => x.key === line.key)!;
    return {
      ...at,
      mark: <ServiceMark service={s} size={MARK} />,
      title: s.name,
      summary: s.sentence,
      status: s.on ? serviceStatus(s) : undefined,
    };
  }
  if (line.kind === "email") {
    const status = model.email && active(line, model, []) ? standingWords(model.email) : null;
    return {
      ...at,
      mark: <EmailMark size={MARK} />,
      title: EMAIL_NAME,
      summary: EMAIL_LINE,
      status: status ?? undefined,
    };
  }
  const entry = entryOf(line)!;
  return {
    ...at,
    mark: <EntryMark entry={entry} size={MARK} />,
    title: entry.name,
    summary: entry.description,
    apart: true,
    status: active(line, model, []) ? BUCKET_WORDS[model.byKey.get(entry.key)!.bucket] : undefined,
  };
}

/** Everything the store shows, the engine's own before other people's in each category. */
export function offersOf(
  model: Model,
  services: readonly BuiltInService[],
  listed: readonly StoreModule[],
  installed: readonly ModuleRow[],
  /** Whether this reader may install a module, and so an update. */
  may: boolean,
): Offer[] {
  const status = (m: StoreModule): Offer["status"] => {
    const has = installed.find((i) => i.name === m.name);
    if (!has) return undefined;
    return may && updateOf(has, m)
      ? { tone: "info", label: "Update" }
      : { tone: "success", label: "Installed" };
  };
  return [
    ...DIRECTORY.flatMap((g) => g.lines.map((line) => builtIn(g.key, line, model, services))),
    ...listed.map((m): Offer => ({
      key: `module:${m.name}`,
      category: m.category,
      href: storeHref(m.name),
      mark: <StoreMark module={m} size={MARK} />,
      title: m.title,
      summary: m.summary,
      publisher: m.publisher,
      products: m.products,
      status: status(m),
    })),
  ];
}

type Asking =
  | { kind: "install"; offer: ModuleOffer }
  | { kind: "add" }
  | { kind: "remove"; module: ModuleRow }
  | null;

const REREAD = "Reload to see the modules as they are now.";

export function Store({
  name,
  model,
  services,
  modules,
  shelf,
}: {
  /** The module the address names, or none for the store itself. */
  name: string | undefined;
  model: Model;
  services: readonly BuiltInService[];
  /** The modules installed, which the list beside this reads too. */
  modules: RestResult<ModulesAnswer>;
  /** What the store offers, which the page's address is named by too. */
  shelf: RestResult<StoreAnswer>;
}): ReactNode {
  const viewer = useViewer();
  const access = useConfigWriteAccess();
  const nav = useNavigator();
  const [asking, setAsking] = useState<Asking>(null);
  const [looking, setLooking] = useState(false);
  const [refused, setRefused] = useState("");
  // WHICH MODULE THE INSTALL WAS OF, so its nodes are shown on its own page
  // alone.
  const [done, setDone] = useState<(Saved & { name: string }) | null>(null);
  const inflight = useRef<AbortController | null>(null);
  const { reload: reread } = modules;
  const reinstalled = useCallback(() => void reread({ quiet: true }), [reread]);
  const write = useSettingWrite({ reread: REREAD, onApplied: reinstalled });

  // A LOOK, WHAT IT WAS REFUSED AND THE QUESTION IT LED TO belong to the page that
  // asked. A save under way is left to end: its toast says that it did.
  useEffect(() => {
    setAsking(null);
    setRefused("");
    setLooking(false);
    return () => inflight.current?.abort();
  }, [name]);

  const { state, reset } = write;
  useEffect(() => {
    if (state.kind !== "saved" || asking === null) return;
    if (asking.kind === "install") {
      const { name: installed, digest } = asking.offer.module;
      setDone({
        name: installed,
        digest,
        write: { revisionId: state.revisionId, epoch: state.epoch },
      });
      if (installed !== name) nav.to(storePath(installed));
    } else {
      setDone(null);
      nav.to(storePath());
    }
    setAsking(null);
  }, [state, asking, name, nav]);

  const managedBy = managedBlock(viewer) === null ? null : viewer.configManagedBy;
  const held = access.can || access.block === "managed" ? null : access.reason;
  const installed = modules.data?.modules ?? [];
  const listed = shelf.data?.modules ?? [];
  const has = installed.find((m) => m.name === name);
  const offered = listed.find((m) => m.name === name);
  // WHAT IS INSTALLED SPEAKS FOR ITSELF, so nothing more is read of the store's: not before
  // it is known what is, unless that can't be read.
  const settled = modules.data !== null || modules.error !== null;
  const beside = useStoreModule(offered && settled && !has ? offered.name : null);
  const close = () => {
    reset();
    setAsking(null);
  };
  const reload = () => {
    close();
    void modules.reload();
  };
  const ask = (offer: ModuleOffer) => {
    reset();
    setAsking({ kind: "install", offer });
  };
  const askFor = async (m: StoreModule) => {
    inflight.current?.abort();
    const controller = new AbortController();
    inflight.current = controller;
    setRefused("");
    setLooking(true);
    try {
      const offer = await look({ name: m.name }, controller.signal);
      if (inflight.current !== controller) return;
      ask(offer);
    } catch (err) {
      if (inflight.current === controller && !isAbort(err)) setRefused(refusalText(err));
    }
    if (inflight.current === controller) setLooking(false);
  };

  const problem = shelf.error ? refusalText(shelf.error) : (shelf.data?.problem ?? "");
  let page: ReactNode;
  if (name) {
    if (has || offered) {
      page = (
        <ModulePage
          key={name}
          installed={has}
          offered={offered}
          beside={beside}
          looking={looking}
          held={held}
          managedBy={managedBy}
          saved={done?.name === name ? done : null}
          onReady={reinstalled}
          onInstall={() => void askFor(offered!)}
          onRemove={() => {
            reset();
            setAsking({ kind: "remove", module: has! });
          }}
        />
      );
    } else if (shelf.loading || modules.loading || done?.name === name) {
      // JUST INSTALLED FROM A FILE, and this node hasn't got it yet.
      page = <Skeleton variant="text" rows={6} label="Loading the module" />;
    } else {
      page = (
        <p className="t-caption">
          {problem || `The store has no module called “${name}”, and none is installed.`}
        </p>
      );
    }
  } else if (shelf.loading && !shelf.data) {
    page = <Skeleton variant="text" rows={8} label="Loading the store" />;
  } else {
    page = (
      <StorePage
        offers={offersOf(model, services, listed, installed, mayChangeConfig(viewer))}
        problem={problem}
        off={shelf.data?.off === true}
        readAt={shelf.data?.read_at ?? null}
        onAgain={() => void shelf.reload()}
        onAdd={() => setAsking({ kind: "add" })}
        held={held}
      />
    );
  }

  return (
    <>
      {refused !== "" && (
        <Callout variant="danger" title="It can't be installed">
          {refused}
        </Callout>
      )}
      {page}
      {asking?.kind === "add" && <AddDialog onClose={close} onContinue={ask} />}
      {asking?.kind === "install" && (
        <InstallDialog
          offer={asking.offer}
          write={write}
          managedBy={managedBy}
          onClose={close}
          onReload={reload}
        />
      )}
      {asking?.kind === "remove" && (
        <RemoveDialog
          module={asking.module}
          nameOf={(connection) => model.byKey.get(connection)?.entry.name ?? connection}
          write={write}
          onClose={close}
          onReload={reload}
        />
      )}
    </>
  );
}
