/**
 * Company › Integrations: one directory of everything the company works in,
 * grouped by what it is for, beside the detail of the one chosen.
 *
 * # Grouped by need, Crewlet's own service first
 *
 * Chat, Work tracking, Docs and knowledge, Code, Observability, Cloud and
 * Infrastructure, then the apps a company grows with: Mobile apps,
 * Advertising, Analytics and Ad revenue (`categories.ts`). Each of
 * Crewlet's own services opens its group (Chatlet, Worklet, Doclet, Gitlet), so
 * the built-in answer to a need sits beside the apps that answer it in its
 * place, with In use or Not in use on its line. Each names Crewlet beside
 * it as its maker, the way Jira names Atlassian. ATLASSIAN IS LISTED BY
 * PRODUCT: it is one connection that serves two needs, so Jira sits under work
 * tracking and Confluence under docs, each with its own product's state, and
 * both open the one Atlassian page, since it is one key and one account per
 * agent.
 *
 * # The address is the route
 *
 * `#/company/integrations/{kind}` selects a line: an app's key, a surface
 * (`jira`, `confluence`, the `forge` relay and `atlassian` select Jira's
 * line, on the Atlassian page), a service (`worklet`, `doclet`, `chat`,
 * `gitlet`), `email`, the agents' own addresses, or `google`, the connection
 * every Google product shares; an app's tab and form are its query (`address.ts`).
 * The bare address shows what the company has active, and `store` everything
 * it can add (`store/Store.tsx`).
 *
 * # The list is the company's own
 *
 * An Admin's list holds what is connected or in use and the modules installed;
 * the rest is in the store, behind Add integration. A reader without Admin
 * can't be told what is connected, so theirs holds everything Crewlet serves.
 *
 * # Who reads it
 *
 * Every reader. The services are the overview every reader holds (the org
 * projection says what the company runs), so a reader without Admin sees them
 * in full and the apps with no state; their pages say an admin manages them.
 * Nothing on that page asks a question the engine keeps for Admins: the
 * `integrations` question and `/setup` are read only on an Admin's page.
 *
 * # Two columns that scroll on their own
 *
 * Above a phone's width the screen asks the frame for the window's height
 * (`useFillScreen`), as the Inbox does, so the directory holds its place
 * while the detail scrolls beside it. On a
 * phone the two are one column and the page scrolls as any other.
 */

import { useMemo, type ReactNode } from "react";
import {
  Button,
  ButtonLink,
  Callout,
  DirectoryList,
  ListDetail,
  Skeleton,
  StatusDot,
  useMediaMatch,
  useScreenBelow,
  type DirectoryGroup,
} from "@crewlethq/ui";
import { ObjectHeader } from "~/app/frame/ObjectHeader.tsx";
import { VendorMark } from "@crewlethq/icons";
import { ChevronLeftGlyph, KeyGlyph, PlusGlyph } from "@crewlethq/icons/glyphs";
import { href, useRoute } from "~/app/router.tsx";
import { useFillScreen } from "~/app/fill.tsx";
import { PHONE_BREAKPOINT } from "~/app/layout.ts";
import { usePageLabels } from "~/app/Shell.tsx";
import { ModuleLogo } from "~/components/AppMark.tsx";
import { QueryState } from "~/components/common.tsx";
import { needsWords } from "~/lib/access.ts";
import { authorityWords } from "~/lib/refusal.ts";
import { useViewer } from "~/lib/viewer.ts";
import { goSignIn } from "~/lib/session.ts";
import { appHeading } from "./catalogue.tsx";
import { CATALOG, type Entry } from "./entries.ts";
import {
  BUCKET_WORDS,
  useBuiltIns,
  useIntegrations,
  toolFor,
  type BuiltInService,
  type Model,
  type Tool,
} from "./model.ts";
import { NewConnection } from "./Another.tsx";
import { AppPane } from "./AppPane.tsx";
import { SHOWN, entryOf, type Group, type Line } from "./categories.ts";
import { active, Landing } from "./Landing.tsx";
import { ServicePane } from "./ServicePane.tsx";
import { ServiceDot, ServiceMark, useDisconnect } from "./parts.tsx";
import { GOOGLE, connectionTo } from "./address.ts";
import { googlePlace } from "./google.ts";
import { GooglePane, googleWords } from "./GooglePane.tsx";
import { EmailPane } from "./email/EmailPane.tsx";
import { emailListed, useEmail } from "./email/use.ts";
import { EMAIL, EMAIL_LINE, EMAIL_NAME, EmailDot, EmailMark } from "./email/words.tsx";
import { MODULE_CATEGORIES } from "./store/categories.ts";
import { STORE, storeHref } from "./store/modules.ts";
import { EntryMark } from "./EntryMark.tsx";
import { Store } from "./store/Store.tsx";
import type { ModuleRow } from "~/contract/modules.ts";

/** Which line a route segment selects: Atlassian and its relay select Jira's. */
function selects(line: Line, kind: string | undefined): boolean {
  if (!kind) return false;
  if (line.key === kind) return true;
  return line.key === "jira" && (kind === "atlassian" || kind === "forge");
}

/**
 * The directory's groups as the list draws them: each line's mark, its name
 * (and its maker's, for a product), its state, and whether it is the one open.
 */
export function directoryGroups(
  shown: readonly Group[],
  {
    kind,
    model,
    services,
    catalog = CATALOG,
  }: {
    kind?: string | undefined;
    model: Model | null;
    services: BuiltInService[];
    catalog?: readonly Entry[];
  },
): DirectoryGroup[] {
  return shown.map((group) => ({
    key: group.key,
    label: group.label,
    items: group.lines.map((line) => {
      const selected = selects(line, kind);
      const itemHref = href(["company", "integrations", line.key]);
      if (line.kind === "service") {
        const s = services.find((x) => x.key === line.key)!;
        return {
          key: line.key,
          href: itemHref,
          selected,
          mark: <ServiceMark service={s} size="md" />,
          label: s.name,
          ...(s.vendor ? { hint: s.vendor } : {}),
          status: <ServiceDot service={s} />,
        };
      }
      if (line.kind === "email") {
        return {
          key: line.key,
          href: itemHref,
          selected,
          mark: <EmailMark size="md" />,
          label: EMAIL_NAME,
          hint: "Crewlet",
          ...(model?.email ? { status: <EmailDot reading={model.email} /> } : {}),
        };
      }
      if (line.kind === "google") {
        const words = model ? googleWords(googlePlace(model)) : null;
        return {
          key: line.key,
          href: itemHref,
          selected,
          mark: <VendorMark vendor="google" size="md" />,
          label: "Google",
          ...(words ? { status: <StatusDot tone={words.tone}>{words.label}</StatusDot> } : {}),
        };
      }
      const app = entryOf(line, catalog)!;
      const appTool = model?.byKey.get(app.key);
      // A PRODUCT'S STATE IS ITS OWN: Jira says nothing while only
      // Confluence is connected.
      const on =
        appTool &&
        (line.kind === "product"
          ? appTool.sections.some((s) => s.tool.key === line.key && s.tool.configured)
          : appTool.configured);
      const words = appTool && on ? BUCKET_WORDS[appTool.bucket] : undefined;
      return {
        key: line.key,
        href: itemHref,
        selected,
        mark: <EntryMark entry={app} size="md" />,
        label: line.kind === "product" ? line.name : app.name,
        ...(line.kind === "product" ? { hint: app.name } : {}),
        ...(words ? { status: <StatusDot tone={words.tone}>{words.label}</StatusDot> } : {}),
      };
    }),
  }));
}

/** The groups of an Admin's list: each line in use, email set up, and a group with one left. */
export function groupsInUse(
  shown: readonly Group[],
  model: Model,
  services: readonly BuiltInService[],
): Group[] {
  return shown
    .map((group) => ({
      ...group,
      lines: group.lines.filter((line) =>
        line.kind === "google"
          ? googleWords(googlePlace(model)) !== null
          : line.kind === "email"
            ? model.email !== undefined && emailListed(model.email)
            : active(line, model, services),
      ),
    }))
    .filter((group) => group.lines.length > 0);
}

/**
 * `groups` with the modules installed, last under their category: each
 * connection to one, and one nobody has connected at the store's page of it.
 */
export function withModules(
  groups: readonly DirectoryGroup[],
  modules: readonly ModuleRow[],
  tools: readonly Tool[],
  { kind, module }: { kind: string | undefined; module: string | undefined },
): DirectoryGroup[] {
  const known = new Set(MODULE_CATEGORIES.map((c) => c.key));
  const connected = tools.filter((t) => t.entry.module && t.configured);
  const all = [
    ...connected.map((t) => ({
      category: t.entry.module!.category,
      item: {
        key: `module:${t.entry.key}`,
        href: href(["company", "integrations", t.entry.key]),
        selected: t.entry.key === kind,
        mark: <EntryMark entry={t.entry} size="md" />,
        label: t.entry.name,
        status: (
          <StatusDot tone={BUCKET_WORDS[t.bucket].tone}>{BUCKET_WORDS[t.bucket].label}</StatusDot>
        ),
      },
    })),
    ...modules
      .filter((m) => !connected.some((t) => t.entry.module!.name === m.name))
      .map((m) => ({
        category: m.category,
        item: {
          key: `module:${m.name}`,
          href: storeHref(m.name),
          selected: m.name === module || m.name === kind,
          mark: <ModuleLogo logo={m.logo} size={16} />,
          label: m.title,
          status: <StatusDot tone="neutral">Not set up</StatusDot>,
        },
      })),
  ];
  return MODULE_CATEGORIES.flatMap(({ key, heading }) => {
    const items = all
      .filter((x) => (known.has(x.category) ? x.category : "other") === key)
      .map((x) => x.item);
    const group = groups.find((g) => g.key === key);
    if (!group && items.length === 0) return [];
    return [{ key, label: group?.label ?? heading, items: [...(group?.items ?? []), ...items] }];
  });
}

export function Integrations({
  kind,
  module,
}: {
  kind?: string | undefined;
  module?: string | undefined;
}) {
  const viewer = useViewer();
  const phone = useMediaMatch(`(width < ${PHONE_BREAKPOINT}px)`);
  // THE LIST AND THE PANE EACH SCROLL ON THEIR OWN, so the screen takes the
  // window's height above a phone, where the two are one column.
  useFillScreen(!phone);
  // WHO THE READER IS COULD NOT BE READ: said, with its Try again, never a
  // skeleton waiting for an answer that is not coming.
  if (viewer.failed !== null)
    return <QueryState error={viewer.failed} refusal={viewer.failedRefusal} loading={false} />;
  if (viewer.loading) return <Skeleton variant="text" rows={6} label="Checking your access" />;
  return viewer.admin ? (
    <AdminPage kind={kind} module={module} />
  ) : (
    <Directory kind={kind} module={module} model={null} />
  );
}

/**
 * An Admin's page: the model the directory's states and the apps' panes read.
 * A reader without Admin never builds one.
 */
function AdminPage({ kind, module }: { kind?: string | undefined; module?: string | undefined }) {
  // EMAIL'S PAGE RESTS ON ANSWERS OF ITS OWN, so it and its stop stand while the apps' can't be read.
  const alone = kind === EMAIL;
  const model = { ...useIntegrations(), email: useEmail(alone) };
  if (model.loading && !alone)
    return <Skeleton variant="text" rows={8} label="Loading integrations" />;
  return (
    <>
      {model.managed !== null && <Callout variant="neutral">{model.managed}</Callout>}
      {model.guarded && (
        <Callout variant="neutral">
          {authorityWords("Reading the integrations' setup state", model.refused)}
        </Callout>
      )}
      <QueryState error={model.error} refusal={model.refusal} loading={false} held={alone}>
        <Directory kind={kind} module={module} model={model} />
      </QueryState>
    </>
  );
}

function Directory({
  kind,
  module,
  model,
}: {
  kind?: string | undefined;
  /** The module the store's address names. */
  module?: string | undefined;
  model: Model | null;
}) {
  const services = useBuiltIns();
  const installed = model?.modules.data?.modules;
  const store = kind === STORE;
  // A CONNECTION NOBODY HAS MADE YET, named by its address with what it is to.
  const to = connectionTo(useRoute().query);
  const service = services.find((s) => s.key === kind);
  const tool = model ? toolFor(model, kind) : undefined;
  const entry = CATALOG.find((e) => e.key === kind || e.surfaces.some((s) => s.key === kind));
  const product = SHOWN.flatMap((g) => g.lines).find(
    (l): l is Extract<Line, { kind: "product" }> => l.kind === "product" && l.key === kind,
  );
  // THE CRUMB NAMES WHAT THE PAGE IS ABOUT, not the segment.
  const google = kind === GOOGLE;
  const crumb = google
    ? "Google"
    : kind === EMAIL
      ? EMAIL_NAME
      : store
        ? "Store"
        : (service?.name ?? product?.name ?? entry?.name ?? tool?.entry.name);
  const title = installed?.find((m) => m.name === module)?.title;
  usePageLabels(
    useMemo(
      () => ({
        ...(kind && crumb ? { [kind]: crumb } : {}),
        ...(module && title ? { [`store/${module}`]: title } : {}),
      }),
      [kind, crumb, module, title],
    ),
  );
  const { disconnect, node } = useDisconnect(model);

  // THE SCREEN'S WIDTH, the question the kit's one-pane rule answers.
  const onePane = useScreenBelow(PHONE_BREAKPOINT);
  const groups = useMemo(() => {
    if (!model) return directoryGroups(SHOWN, { kind, model, services });
    const inUse = directoryGroups(groupsInUse(SHOWN, model, services), { kind, model, services });
    return withModules(inUse, installed ?? [], model.tools, { kind, module });
  }, [kind, model, services, installed, module]);

  let pane: ReactNode;
  const cloud = model?.byKey.get("google_cloud");
  if (store) {
    pane = model ? (
      <Store name={module} model={model} services={services} modules={model.modules} />
    ) : (
      <AdminNote />
    );
  } else if (service) {
    pane = <ServicePane key={service.key} service={service} model={model} />;
  } else if (kind === EMAIL) {
    pane = model?.email ? <EmailPane reading={model.email} /> : <EmailHeld />;
  } else if (google && model && cloud) {
    pane = <GooglePane model={model} onDisconnect={() => disconnect(cloud)} />;
  } else if (google && !model) {
    pane = <GoogleHeld />;
  } else if (tool && model) {
    pane = (
      <AppPane
        key={tool.entry.key}
        tool={tool}
        model={model}
        onDisconnect={() => disconnect(tool)}
      />
    );
  } else if (kind && model && to) {
    pane = <NewConnection key={kind} name={kind} to={to} model={model} />;
  } else if (entry) {
    pane = <HeldPane key={entry.key} entry={entry} />;
  } else if (kind) {
    pane = <p className="t-caption">This build serves no integration called “{kind}”.</p>;
  } else {
    pane = <Landing model={model} services={services} note={<AdminNote />} />;
  }

  const list = (
    <>
      {model && (
        <ButtonLink
          className="int-add"
          block
          variant={store && !module ? "accent" : "secondary"}
          leadingIcon={<PlusGlyph size="sm" />}
          href={storeHref()}
          {...(store && !module ? { "aria-current": "page" as const } : {})}
        >
          Add integration
        </ButtonLink>
      )}
      <DirectoryList label="Integrations" groups={groups} />
    </>
  );
  // ON ONE PANE THE BARE ADDRESS IS THE LANDING, then the directory: the list
  // alone left what waits on the reader in a pane a phone never draws.
  const landingFirst = onePane && !kind;
  return (
    <>
      <ListDetail
        showing={kind || landingFirst ? "detail" : "list"}
        list={landingFirst ? null : list}
      >
        {/* ONE COLUMN THE PAGE'S PARTS ARE SPACED IN, where a lone control
            keeps its own width rather than the column's. */}
        <div className="int-detail">
          {kind && (
            <ButtonLink
              className="int-back"
              size="small"
              variant="ghost"
              href={module ? storeHref() : href(["company", "integrations"])}
            >
              <ChevronLeftGlyph size="sm" aria-hidden /> {module ? "Store" : "All integrations"}
            </ButtonLink>
          )}
          {pane}
          {landingFirst && list}
        </div>
      </ListDetail>
      {node}
    </>
  );
}

/**
 * What a reader without Admin is told on an app's page and the summary.
 *
 * THE DOOR, FOR A READER WHO IS NOBODY: a note that only names the missing
 * access leaves them nothing on the page that can supply it. A signed-in
 * reader lacks a permission, which signing in again as themselves would not
 * change, so they get the sentence alone.
 */
function AdminNote() {
  const viewer = useViewer();
  return (
    <Callout
      variant="neutral"

      title="Admins connect and manage apps"
      action={
        viewer.anonymous ? (
          <Button size="small" leadingIcon={<KeyGlyph size="sm" />} onClick={goSignIn}>
            Sign in
          </Button>
        ) : undefined
      }
    >
      {needsWords("Seeing which apps are connected and how they are doing", ["admin"])}
    </Callout>
  );
}

/** An app's page for a reader without Admin: what it is, and who manages it. */
function HeldPane({ entry }: { entry: Entry }) {
  return (
    <>
      <ObjectHeader {...appHeading(entry, 36)} description={entry.description} />
      <AdminNote />
    </>
  );
}

/** Email's page for a reader without Admin. */
function EmailHeld() {
  return (
    <>
      <ObjectHeader
        kind="Built into Crewlet"
        icon="plug"
        mark={<EmailMark size={36} />}
        title={EMAIL_NAME}
        description={EMAIL_LINE}
      />
      <AdminNote />
    </>
  );
}

/** The Google page for a reader without Admin. */
function GoogleHeld() {
  return (
    <>
      <ObjectHeader
        kind="Integration"
        icon="plug"
        mark={<VendorMark vendor="google" size={36} />}
        title="Google"
        description="One connection for every Google product your agents use."
      />
      <AdminNote />
    </>
  );
}
