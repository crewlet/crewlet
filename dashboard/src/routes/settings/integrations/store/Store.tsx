/**
 * The store and a module's page, at `#/company/integrations/store` and
 * `#/company/integrations/store/{name}`.
 *
 * ONE COMPONENT FOR BOTH, so a search is still there on the way back, and an
 * install begun from an address goes on to the module's page with its nodes.
 */

import { useEffect, useRef, useState, type ReactNode } from "react";
import { Callout, Skeleton } from "@crewlethq/ui";
import { VendorMark } from "@crewlethq/icons";
import { href, useNavigator } from "~/app/router.tsx";
import { ModuleLogo } from "~/components/AppMark.tsx";
import type { ModuleOffer, ModuleRow, ModulesAnswer, StoreModule } from "~/contract/modules.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useViewer } from "~/lib/viewer.ts";
import type { RestResult } from "~/lib/useRest.ts";
import { useSettingWrite } from "~/lib/useSettingWrite.ts";
import { managedBlock, useConfigWriteAccess } from "~/lib/useWriteAccess.ts";
import type { ActivatedRevision } from "~/lib/nodeStanding.ts";
import { isAbort } from "~/protocol/rest.ts";
import { SHOWN, entryOf, type Line } from "../categories.ts";
import { googlePlace } from "../google.ts";
import { googleWords } from "../GooglePane.tsx";
import { BUCKET_WORDS, type BuiltInService, type Model } from "../model.ts";
import { active } from "../Landing.tsx";
import { ServiceMark, serviceStatus } from "../parts.tsx";
import { STATE_WORDS } from "../email/state.ts";
import { EMAIL_LINE, EMAIL_NAME, EmailMark } from "../email/words.tsx";
import { AddDialog, InstallDialog, RemoveDialog, type Listed } from "./dialogs.tsx";
import { ModulePage } from "./ModulePage.tsx";
import { look, storeHref, storePath, useShelf } from "./modules.ts";
import { EntryMark } from "../EntryMark.tsx";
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
    const standing = model.email?.standing;
    return {
      ...at,
      mark: <EmailMark size={MARK} />,
      title: EMAIL_NAME,
      summary: EMAIL_LINE,
      status: standing && active(line, model, []) ? STATE_WORDS[standing.state] : undefined,
    };
  }
  if (line.kind === "google") {
    const words = googleWords(googlePlace(model));
    return {
      ...at,
      mark: <VendorMark vendor="google" size={MARK} />,
      title: "Google",
      summary: "One connection for every Google product your agents use.",
      status: words ? { tone: words.tone, label: words.label } : undefined,
    };
  }
  const entry = entryOf(line)!;
  return {
    ...at,
    mark: <EntryMark entry={entry} size={MARK} />,
    title: line.kind === "product" ? line.name : entry.name,
    summary: entry.description,
    status: active(line, model, []) ? BUCKET_WORDS[model.byKey.get(entry.key)!.bucket] : undefined,
  };
}

/** Everything the store shows, the engine's own before other people's in each category. */
export function offersOf(
  model: Model,
  services: readonly BuiltInService[],
  listed: readonly StoreModule[],
  installed: readonly ModuleRow[],
): Offer[] {
  return [
    ...SHOWN.flatMap((g) => g.lines.map((line) => builtIn(g.key, line, model, services))),
    ...listed.map((m): Offer => ({
      key: `module:${m.name}`,
      category: m.category,
      href: storeHref(m.name),
      mark: <ModuleLogo logo={m.logo} size={MARK} />,
      title: m.title,
      summary: m.summary,
      publisher: m.publisher,
      products: m.newest?.asks.products ?? [],
      status: installed.some((i) => i.name === m.name)
        ? { tone: "success", label: "Installed" }
        : undefined,
    })),
  ];
}

type Asking =
  | { kind: "install"; listed: Listed }
  | { kind: "add" }
  | { kind: "remove"; module: ModuleRow }
  | null;

const REREAD = "Reload to see the modules as they are now.";

export function Store({
  name,
  model,
  services,
  modules,
}: {
  /** The module the address names, or none for the store itself. */
  name: string | undefined;
  model: Model;
  services: readonly BuiltInService[];
  /** The modules installed, which the list beside this reads too. */
  modules: RestResult<ModulesAnswer>;
}): ReactNode {
  const viewer = useViewer();
  const access = useConfigWriteAccess();
  const nav = useNavigator();
  const shelf = useShelf();
  const [asking, setAsking] = useState<Asking>(null);
  const [looking, setLooking] = useState(false);
  const [refused, setRefused] = useState("");
  // WHICH MODULE THE INSTALL WAS OF, so its nodes are shown on its own page
  // alone.
  const [done, setDone] = useState<{ name: string; write: ActivatedRevision } | null>(null);
  const inflight = useRef<AbortController | null>(null);
  const write = useSettingWrite({
    reread: REREAD,
    onApplied: () => void modules.reload({ quiet: true }),
  });

  // A LOOK AND WHAT IT WAS REFUSED belong to the page that asked.
  useEffect(() => {
    setRefused("");
    setLooking(false);
    return () => inflight.current?.abort();
  }, [name]);

  const { state, reset } = write;
  useEffect(() => {
    if (state.kind !== "saved" || asking === null) return;
    if (asking.kind === "install") {
      const installed = asking.listed.offer.module.name;
      setDone({ name: installed, write: { revisionId: state.revisionId, epoch: state.epoch } });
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
  const close = () => {
    reset();
    setAsking(null);
  };
  const reload = () => {
    close();
    void modules.reload();
  };
  const ask = (offer: ModuleOffer, publisher: string | null) => {
    reset();
    setAsking({ kind: "install", listed: { offer, publisher } });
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
      ask(offer, m.publisher);
    } catch (err) {
      if (inflight.current === controller && !isAbort(err)) setRefused(refusalText(err));
    }
    if (inflight.current === controller) setLooking(false);
  };

  const problem = shelf.error ? refusalText(shelf.error) : (shelf.data?.problem ?? "");
  let page: ReactNode;
  if (name) {
    const has = installed.find((m) => m.name === name);
    const offered = listed.find((m) => m.name === name);
    if (has || offered) {
      page = (
        <ModulePage
          key={name}
          installed={has}
          offered={offered}
          looking={looking}
          held={held}
          managedBy={managedBy}
          saved={done?.name === name ? done.write : null}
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
        offers={offersOf(model, services, listed, installed)}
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
      {asking?.kind === "add" && (
        <AddDialog
          onClose={close}
          onContinue={(offer) =>
            // IN THE STORE AFTER ALL, at the very digest: its maker is known.
            ask(
              offer,
              listed.find((m) => m.newest?.digest === offer.module.digest)?.publisher ?? null,
            )
          }
        />
      )}
      {asking?.kind === "install" && (
        <InstallDialog
          listed={asking.listed}
          write={write}
          managedBy={managedBy}
          onClose={close}
          onReload={reload}
        />
      )}
      {asking?.kind === "remove" && (
        <RemoveDialog module={asking.module} write={write} onClose={close} onReload={reload} />
      )}
    </>
  );
}
