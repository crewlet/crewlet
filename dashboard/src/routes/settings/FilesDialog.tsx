/**
 * Where the company's files are to be kept, in one form: several settings of
 * the whole fleet say it together, and none of them says it alone.
 *
 * THE ENGINE JUDGES IT, and says what becomes of the files, in the review that
 * opens over the form (`FleetSettingReview`). Whoever goes back from there finds
 * all that they typed, with what was refused under its field.
 *
 * A KEY IS NAMED AND NEVER TYPED HERE: every node reads these settings, and so
 * does whoever may see them. One that the company doesn't keep yet is added to
 * its secrets without leaving the form.
 */

import { Button, Checkbox, ChoiceCards, Disclosure, Section } from "@crewlethq/ui";
import { DatabaseGlyph } from "@crewlethq/icons/glyphs";
import { useState } from "react";
import { ConfigField } from "~/components/ConfigField.tsx";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import {
  BUCKET,
  filesRefused,
  filesValues,
  filesWrong,
  openFiles,
  type FilesDraft,
  type FilesField,
  type FilesKey,
} from "~/lib/filesChange.ts";
import { BROKER, FILES_AT } from "~/lib/fleetFiles.ts";
import { settingLabel } from "~/lib/nodeSettings.ts";
import { useSecretNames } from "~/lib/useSecretNames.ts";
import { FleetSettingReview } from "./FleetSettingReview.tsx";
import { SecretDialog } from "./SecretDialog.tsx";
import type { FleetSettingsSaid } from "./useFleetSettings.ts";

const STORES = [
  {
    value: BROKER,
    label: "Inside the fleet",
    description: "On the nodes, copied like the rest of the company’s data.",
  },
  {
    value: BUCKET,
    label: "In an S3 bucket",
    description: "At Amazon S3, or in any store that works like it, such as R2 or MinIO.",
  },
];

export function FilesDialog({
  said,
  reread,
  onClose,
}: {
  said: FleetSettingsSaid;
  reread: () => Promise<void>;
  onClose: () => void;
}) {
  const [opened] = useState(() => openFiles(said));
  const [draft, setDraft] = useState(opened);
  /** Whether somebody asked for the review: until then an empty field is only not filled in yet. */
  const [asked, setAsked] = useState(false);
  const [reviewed, setReviewed] = useState<Record<string, unknown> | null>(null);
  const [refused, setRefused] = useState<Partial<Record<FilesField, string>>>({});
  const [adding, setAdding] = useState<FilesKey | null>(null);
  const [discarding, setDiscarding] = useState(false);
  const wrong = filesWrong(draft);
  const label = settingLabel(FILES_AT);

  function set(change: Partial<FilesDraft>) {
    setDraft((held) => ({ ...held, ...change }));
    setRefused({});
  }

  function review() {
    setAsked(true);
    if (Object.keys(wrong).length === 0) setReviewed(filesValues(draft));
  }

  function close() {
    if (JSON.stringify(draft) === JSON.stringify(opened)) onClose();
    else setDiscarding(true);
  }

  return (
    <>
      <Modal
        open
        title={label}
        icon={<DatabaseGlyph size="md" />}
        size="md"
        stackBody
        onClose={close}
        onSubmit={review}
        footer={
          <>
            <Button variant="ghost" onClick={close}>
              Cancel
            </Button>
            <Button type="submit" variant="primary">
              Review change
            </Button>
          </>
        }
      >
        <ChoiceCards
          label={label}
          density="compact"
          minCardWidth="sm"
          options={STORES}
          value={draft.backend}
          onChange={(backend) => set({ backend })}
        />
        {draft.backend === BUCKET && (
          <Bucket
            draft={draft}
            errors={asked ? { ...refused, ...wrong } : refused}
            set={set}
            onAdd={setAdding}
          />
        )}
      </Modal>
      {reviewed && (
        <FleetSettingReview
          said={said}
          values={reviewed}
          reread={reread}
          onMade={() => {
            onClose();
            void reread();
          }}
          onClose={(err) => {
            setRefused(filesRefused(err));
            setReviewed(null);
          }}
        />
      )}
      {adding && (
        <SecretDialog
          editing=""
          paths={null}
          onClose={() => setAdding(null)}
          onDone={(name) => set({ [adding]: `\${${name}}` })}
        />
      )}
      <ConfirmModal
        open={discarding}
        destructive
        title="Discard your changes?"
        message="The files stay where they are."
        cancelLabel="Keep editing"
        confirmLabel="Discard changes"
        onClose={() => setDiscarding(false)}
        onConfirm={onClose}
      />
    </>
  );
}

/** Which bucket, and how the nodes reach it. */
function Bucket({
  draft,
  errors,
  set,
  onAdd,
}: {
  draft: FilesDraft;
  errors: Partial<Record<FilesField, string>>;
  set: (change: Partial<FilesDraft>) => void;
  onAdd: (key: FilesKey) => void;
}) {
  const { names, refresh } = useSecretNames();
  const [more, setMore] = useState(
    draft.endpoint !== "" || draft.prefix !== "" || draft.path_style,
  );
  const field = (name: FilesField) => ({
    value: draft[name],
    error: errors[name],
    onChange: (value: string) => set({ [name]: value }),
  });
  const key = (name: FilesKey, label: string) => (
    <div className="col gap-1">
      <ConfigField
        {...field(name)}
        label={label}
        kind="secret"
        required={false}
        placeholder="${NAME}"
        secrets={names}
        onSecretsNeeded={refresh}
      />
      {draft[name] === "" && (
        <div>
          <Button size="small" variant="ghost" flush onClick={() => onAdd(name)}>
            Add it to the secrets
          </Button>
        </div>
      )}
    </div>
  );
  return (
    <>
      <ConfigField {...field("bucket")} label="Bucket" kind="id" required />
      <ConfigField
        {...field("region")}
        label="Region"
        kind="id"
        required
        help="R2 takes auto, and MinIO us-east-1."
      />
      <Disclosure
        title="Other S3 stores and shared buckets"
        size="compact"
        flush
        headingLevel="none"
        // WHAT IS REFUSED IN IT is never behind its closed door.
        open={more || Boolean(errors.endpoint ?? errors.prefix)}
        onOpenChange={setMore}
      >
        <div className="col gap-3">
          <ConfigField
            {...field("endpoint")}
            label="Address"
            kind="url"
            required={false}
            help="Where the store answers, when it isn’t Amazon’s own."
          />
          <Checkbox
            label="The address has the bucket in its path"
            description="As MinIO and most stores on your own machines do."
            checked={draft.path_style}
            onCheckedChange={(on) => set({ path_style: on })}
          />
          <ConfigField
            {...field("prefix")}
            label="Key prefix"
            kind="id"
            required={false}
            placeholder="acme/"
            help="What each file’s name starts with, where companies share the bucket."
          />
        </div>
      </Disclosure>
      <Section title="How the nodes sign in" spacing="tight">
        <p className="t-caption">
          Each key by the name of the secret that holds it: type $ to pick one. With neither, a node
          signs in as its own machine may.
        </p>
        {key("access_key_id", "Access key id")}
        {key("secret_access_key", "Secret access key")}
      </Section>
    </>
  );
}
