/**
 * What an integration's address shows where the company has none of that name: that
 * the app isn't installed, with the way to its page in the store, or that there is no
 * such integration at all.
 */

import { ButtonLink, EmptyState, Skeleton } from "@crewlethq/ui";
import { PlugGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import type { ModuleRow, StoreModule } from "~/contract/modules.ts";
import { storeHref, useShelf } from "./store/modules.ts";

/** The listed module that `kind` names, or the one it is a product of. */
function offered(kind: string, listed: readonly StoreModule[]) {
  const named = listed.find((m) => m.name === kind);
  if (named) return { title: named.title, module: named };
  for (const module of listed) {
    const product = module.newest?.asks.products.find((p) => p.name === kind);
    if (product) return { title: product.title, module };
  }
  return undefined;
}

export function NotHere({
  kind,
  installed = [],
}: {
  kind: string;
  installed?: readonly ModuleRow[];
}) {
  const shelf = useShelf(true);
  const icon = <PlugGlyph size={32} />;

  // JUST INSTALLED: the list has it before its form can be drawn.
  const arriving = installed.find((m) => m.name === kind);
  if (arriving) {
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title={`${arriving.title} is getting ready`}
        description="It's installed. What it asks for shows here in a moment."
      />
    );
  }
  if (shelf.loading && !shelf.data) {
    return <Skeleton variant="text" rows={3} label="Looking in the store" />;
  }

  const found = offered(kind, shelf.data?.modules ?? []);
  if (found) {
    const part = found.title !== found.module.title;
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title={`${found.title} isn't installed`}
        description={
          part
            ? `It comes with ${found.module.title}. See in the store what that does and install it.`
            : "See in the store what it does and install it."
        }
        action={
          <ButtonLink href={storeHref(found.module.name)}>
            See {found.module.title} in the store
          </ButtonLink>
        }
      />
    );
  }

  // THE STORE'S LIST MAY BE WHERE IT IS: unread, it isn't said to have none.
  const unread = shelf.error !== null || !!shelf.data?.problem;
  return (
    <EmptyState
      size="compact"
      icon={icon}
      title={`There is no integration called “${kind}”`}
      description={
        unread
          ? "The company has none, and the store's list can't be read right now."
          : "Neither the company nor the store has one."
      }
      action={
        <ButtonLink href={href(["company", "integrations"])}>See all integrations</ButtonLink>
      }
    />
  );
}
