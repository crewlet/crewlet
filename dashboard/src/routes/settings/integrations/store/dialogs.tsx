/**
 * The store's three questions: whether to install or update a module, knowing
 * what it asks for; which package an address or a file names; and whether to
 * remove one.
 */

import { Fragment, useEffect, useRef, useState, type FormEvent } from "react";
import { Button, FilePickButton, FormField, Input } from "@crewlethq/ui";
import { UploadGlyph } from "@crewlethq/icons/glyphs";
import type { ModuleOffer, ModuleRow } from "~/contract/modules.ts";
import { ModuleLogo } from "~/components/AppMark.tsx";
import { Modal } from "~/components/Modal.tsx";
import { SettingWriteStatus } from "~/components/SettingWriteStatus.tsx";
import type { SettingWrite } from "~/lib/useSettingWrite.ts";
import { refusalText } from "~/lib/refusal.ts";
import { isAbort } from "~/protocol/rest.ts";
import { href } from "~/app/router.tsx";
import { installChange, look, newer, removeChange, type Asked } from "./modules.ts";
import { Answers, Asks, asksNothing, Managed, Reworded, Unlisted } from "./parts.tsx";

/** An offer, and the store's word on who made it where the store lists it. */
export interface Listed {
  offer: ModuleOffer;
  publisher: string | null;
}

/** Saves what the last check found, or checks it: one button for both. */
function commit(write: SettingWrite, submit: () => void) {
  return () => (write.state.kind === "warned" ? write.confirm() : submit());
}

export function InstallDialog({
  listed: { offer, publisher },
  write,
  managedBy,
  onClose,
  onReload,
}: {
  listed: Listed;
  write: SettingWrite;
  /** Who manages the settings, or null where this reader changes them. */
  managedBy: readonly string[] | null;
  onClose: () => void;
  onReload: () => void;
}) {
  const { module: m, installed: was } = offer;
  const same = was?.digest === m.digest;
  const update = was !== null && newer(m.version, was.version);
  const verb = was === null ? "Install" : update ? "Update" : "Change";
  const nothingNew = asksNothing(offer.new);
  const install = () => write.submit((document) => installChange(document, offer));
  const title =
    was === null
      ? `Install ${m.title}?`
      : `${verb} ${m.title} from ${was.version} to ${m.version}?`;
  const subtitle = same
    ? "It is installed already."
    : was !== null
      ? nothingNew
        ? `It asks for nothing ${was.version} didn't.`
        : `It asks for something ${was.version} didn't.`
      : `Version ${m.version}${publisher ? `, made by ${publisher}` : ""}.`;
  return (
    <Modal
      open
      onClose={onClose}
      dismissable={!write.busy}
      title={same ? m.title : title}
      subtitle={subtitle}
      footer={
        same || managedBy ? (
          <Button onClick={onClose}>Close</Button>
        ) : (
          <>
            <Button variant="ghost" disabled={write.busy} onClick={onClose}>
              {was === null ? "Cancel" : `Keep ${was.version}`}
            </Button>
            <Button variant="primary" loading={write.busy} onClick={commit(write, install)}>
              {write.state.kind === "warned" ? `${verb} anyway` : verb}
            </Button>
          </>
        )
      }
    >
      <div className="int-dialog">
        {publisher === null && !same && <Unlisted />}
        {was !== null && was.source !== m.source && !same && (
          <p>
            {was.source
              ? `It takes the place of the one from ${was.source}.`
              : "It takes the place of the one added as a file."}
          </p>
        )}
        {!same && !nothingNew && <Asks asks={offer.new} also={was !== null} />}
        {!same && was !== null && !nothingNew && (
          <p className="t-caption">The rest stays as you agreed to it.</p>
        )}
        {!same && <Reworded words={offer.reworded} />}
        <Answers offer={offer} />
        {!same && managedBy && <Managed by={managedBy} module={m} update={was !== null} />}
        <SettingWriteStatus
          write={write}
          onReload={onReload}
          unchanged="It is installed already."
        />
      </div>
    </Modal>
  );
}

/** Reads a package by its address or out of a file, and shows which it is. */
export function AddDialog({
  onClose,
  onContinue,
}: {
  onClose: () => void;
  onContinue: (offer: ModuleOffer) => void;
}) {
  const [address, setAddress] = useState("");
  const [offer, setOffer] = useState<ModuleOffer | null>(null);
  const [error, setError] = useState("");
  const [looking, setLooking] = useState(false);
  const inflight = useRef<AbortController | null>(null);
  useEffect(() => () => inflight.current?.abort(), []);

  const read = async (asked: Asked) => {
    inflight.current?.abort();
    const controller = new AbortController();
    inflight.current = controller;
    setOffer(null);
    setError("");
    setLooking(true);
    try {
      const found = await look(asked, controller.signal);
      if (inflight.current === controller) setOffer(found);
    } catch (err) {
      if (inflight.current === controller && !isAbort(err)) setError(refusalText(err));
    } finally {
      if (inflight.current === controller) setLooking(false);
    }
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (offer) onContinue(offer);
    else if (address.trim()) void read({ address: address.trim() });
  };
  return (
    <Modal
      open
      onClose={onClose}
      title="Add from an address"
      subtitle="For a module that isn't in the store."
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            type="submit"
            form="int-add-module"
            variant="primary"
            loading={looking}
            disabled={!offer && address.trim() === ""}
          >
            {offer ? "Continue" : "Look it up"}
          </Button>
        </>
      }
    >
      <form id="int-add-module" className="int-dialog" onSubmit={submit}>
        <FormField label="Address" error={error}>
          {(field) => (
            <Input
              id={field.id}
              value={address}
              onChange={(e) => {
                // WHAT IS SHOWN BELOW IS THE ADDRESS'S: another one is looked
                // up before it can be agreed to.
                inflight.current?.abort();
                setLooking(false);
                setOffer(null);
                setError("");
                setAddress(e.target.value);
              }}
              placeholder="ghcr.io/example/crewlet-crm:1.2.0"
              autoComplete="off"
              spellCheck={false}
              error={error !== ""}
              aria-describedby={field.describedBy}
              aria-invalid={field.invalid}
            />
          )}
        </FormField>
        <FilePickButton
          size="small"
          variant="secondary"
          leadingIcon={<UploadGlyph size="sm" />}
          accept=".tgz,.gz,application/gzip"
          onFiles={(files) => {
            if (files[0]) void read({ file: files[0].file });
          }}
        >
          Choose a file instead
        </FilePickButton>
        {offer && (
          <div className="int-found" role="status">
            <ModuleLogo logo={offer.module.logo} size={28} />
            <div>
              <p className="int-found-name">
                {offer.module.title} {offer.module.version}
              </p>
              <p>{offer.module.summary}</p>
            </div>
          </div>
        )}
      </form>
    </Modal>
  );
}

export function RemoveDialog({
  module: m,
  write,
  onClose,
  onReload,
}: {
  module: ModuleRow;
  write: SettingWrite;
  onClose: () => void;
  onReload: () => void;
}) {
  if (m.connections.length > 0) {
    return (
      <Modal
        open
        onClose={onClose}
        title={`${m.title} is connected`}
        footer={<Button onClick={onClose}>Close</Button>}
      >
        <p>
          To remove it, disconnect{" "}
          {m.connections.map((name, i) => (
            <Fragment key={name}>
              {i > 0 && (i === m.connections.length - 1 ? " and " : ", ")}
              <a className="t-link prose-link" href={href(["company", "integrations", name])}>
                {name}
              </a>
            </Fragment>
          ))}{" "}
          first.
        </p>
      </Modal>
    );
  }
  return (
    <Modal
      open
      onClose={onClose}
      dismissable={!write.busy}
      title={`Remove ${m.title}?`}
      subtitle={
        m.source
          ? "You can install it again."
          : "It was added as a file. You need that file to add it again."
      }
      footer={
        <>
          <Button variant="ghost" disabled={write.busy} onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="danger"
            loading={write.busy}
            onClick={commit(write, () => write.submit(() => removeChange(m)))}
          >
            {write.state.kind === "warned" ? "Remove anyway" : "Remove"}
          </Button>
        </>
      }
    >
      <SettingWriteStatus write={write} onReload={onReload} unchanged="It is removed already." />
    </Modal>
  );
}
