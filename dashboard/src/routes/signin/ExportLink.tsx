/**
 * `#/export/<id>.<secret>`: fetching a company export's archive from the
 * link the engine mailed to the person who asked for it.
 *
 * The secret rides the link's FRAGMENT, which no browser sends, and goes on
 * only beside the id: the `X-Crewlet-Export-Secret` header for the status
 * read, and the field of a form POST for the archive (`auth.downloadExport`),
 * so the browser saves the archive as a file while it streams and no URL ever
 * holds the secret.
 * Holding the link is the credential: no session is asked for.
 *
 * THE DOWNLOAD READS THE EXPORT AGAIN FIRST: a form post the engine refuses
 * would leave the screen for a raw JSON body, so an export that expired,
 * failed or went unreadable since the screen opened is said here instead.
 */

import { useCallback, useEffect, useState } from "react";
import { Button, Callout, Skeleton } from "@crewlethq/ui";
import { fmtBytes, fmtDateTime } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { auth, RestError, type ExportView } from "~/protocol/index.ts";
import { parseLink } from "./link.ts";
import { SignInPage } from "./SignInPage.tsx";

type Read =
  | { state: "loading" }
  | { state: "ready"; view: ExportView }
  | { state: "closed"; title: string; sentence: string }
  | { state: "failed"; sentence: string };

export function ExportLink({ link }: { link: string }) {
  const parsed = parseLink(link);
  if (!parsed) {
    return <SignInPage title="This export link is incomplete" lede="Copy the whole link." />;
  }
  return <Export id={parsed.id} secret={parsed.secret} />;
}

function Export({ id, secret }: { id: string; secret: string }) {
  const [read, setRead] = useState<Read>({ state: "loading" });
  const [fetching, setFetching] = useState(false);

  const load = useCallback(() => {
    setRead({ state: "loading" });
    let live = true;
    auth.viewExport(id, secret).then(
      (view) => live && setRead({ state: "ready", view }),
      (err: unknown) => live && setRead(refused(err)),
    );
    return () => {
      live = false;
    };
  }, [id, secret]);

  useEffect(load, [load]);

  const download = useCallback(() => {
    setFetching(true);
    auth.viewExport(id, secret).then(
      () => {
        setFetching(false);
        auth.downloadExport(id, secret);
      },
      (err: unknown) => {
        setFetching(false);
        setRead(refused(err));
      },
    );
  }, [id, secret]);

  switch (read.state) {
    case "loading":
      return (
        <SignInPage title="Opening your export">
          <Skeleton variant="text" rows={2} label="Reading the export link" />
        </SignInPage>
      );
    case "closed":
      return <SignInPage title={read.title} lede={read.sentence} />;
    case "failed":
      return (
        <SignInPage title="Your export link could not be read">
          <Callout
            variant="warning"
            role="alert"
            action={
              <Button size="small" variant="secondary" onClick={load}>
                Try again
              </Button>
            }
          >
            {read.sentence}
          </Callout>
        </SignInPage>
      );
    case "ready":
      return (
        <SignInPage
          title="Your company export is ready"
          lede={`One zip archive of ${fmtBytes(read.view.size_bytes)}: the company document, its agents and their turns, pages, files, work, chat rooms and artifacts. The link works until ${fmtDateTime(read.view.expires_at)}.`}
        >
          <Button variant="primary" loading={fetching} onClick={download}>
            Download the archive
          </Button>
        </SignInPage>
      );
  }
}

/** What a refused read of the export says. */
function refused(err: unknown): Read {
  // CLOSED ON THE ENGINE'S WORD ALONE: a refusal something in front of it
  // wrote says nothing of the link.
  if (err instanceof RestError && !err.unanswered && [404, 409, 410].includes(err.status)) {
    return { state: "closed", title: closedTitle(err.status), sentence: refusalText(err) };
  }
  return { state: "failed", sentence: refusalText(err) };
}

function closedTitle(status: number): string {
  switch (status) {
    case 410:
      return "This export link has expired";
    case 409:
      return "This export is not ready";
    default:
      return "This export link doesn’t open an export";
  }
}
