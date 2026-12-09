import { useState } from "react";
import type { ChangeEvent } from "react";
import { Button, FileUploaderButton, InlineNotification, Modal, TextInput } from "@carbon/react";
import { Certificate } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { GivenInputs, InstalledPack, PackLicence, PackLicenceInput } from "@/api/types";
import { packInputsPath } from "@/api/urls";
import { ErrorNote, WorkItemLink } from "@/components/common";
import { LinkedText } from "@/components/LinkedText";

/** A licence that a person enters: the text of a key, or a file. */
export interface LicenceEntry {
  key: string;
  file: File | null;
}

export const NO_LICENCE: LicenceEntry = { key: "", file: null };

/** The largest licence file that a host takes, in bytes: a parameter of 4 KB. */
export const MAX_LICENCE_FILE = 4096;

/** The base64 of the bytes of a text in UTF-8, as the setting of a file holds it. */
function base64(text: string): string {
  let binary = "";
  for (const byte of new TextEncoder().encode(text)) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary);
}

/**
 * The values that the server takes for a licence, by the key of each input: the file in
 * base64 when the person chose one, else the key. Empty when the person entered nothing.
 */
export async function licenceValues(inputs: PackLicenceInput[],
  entry: LicenceEntry): Promise<Record<string, string>> {
  const file = inputs.find((input) => input.kind === "file");
  const key = inputs.find((input) => input.kind === "text");
  if (entry.file !== null && file !== undefined) {
    if (entry.file.size > MAX_LICENCE_FILE) {
      throw new Error(`The licence file has ${entry.file.size} bytes; a host takes at most ` +
        `${MAX_LICENCE_FILE}.`);
    }
    return { [file.key]: base64(await entry.file.text()) };
  }
  if (entry.key.trim() !== "" && key !== undefined) {
    return { [key.key]: entry.key.trim() };
  }
  return {};
}

/** The fields of a licence: a file, which Posit recommends, or a key. */
export function LicenceFields({ id, inputs, entry, onChange }: {
  id: string;
  inputs: PackLicenceInput[];
  entry: LicenceEntry;
  onChange: (entry: LicenceEntry) => void;
}) {
  const file = inputs.find((input) => input.kind === "file");
  const key = inputs.find((input) => input.kind === "text");
  return (
    <div className="app-stack-tight">
      {file !== undefined && (
        <div className="app-row">
          <FileUploaderButton id={`${id}-file`} labelText={`Choose the ${file.title.toLowerCase()}`}
            buttonKind="tertiary" size="sm" disableLabelChanges
            onChange={(event: ChangeEvent<HTMLInputElement>) => onChange(
              { ...entry, file: event.target.files?.item(0) ?? null })} />
          <span className="app-secondary">{entry.file?.name ?? "No file chosen"}</span>
        </div>
      )}
      {key !== undefined && (
        <TextInput id={`${id}-key`} labelText={`Or the ${key.title.toLowerCase()}`}
          autoComplete="off" value={entry.key} disabled={entry.file !== null}
          onChange={(event) => onChange({ ...entry, key: event.target.value })} />
      )}
    </div>
  );
}

function GiveLicence({ env, pack, inputs, onClose }: {
  env: string;
  pack: InstalledPack;
  inputs: PackLicenceInput[];
  onClose: () => void;
}) {
  const [entry, setEntry] = useState<LicenceEntry>(NO_LICENCE);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [given, setGiven] = useState<GivenInputs | null>(null);
  const give = () => {
    setBusy(true);
    setError(null);
    licenceValues(inputs, entry).then((values) => {
      if (Object.keys(values).length === 0) {
        throw new Error("Choose the licence file or enter the licence key.");
      }
      return apiPost<GivenInputs>(packInputsPath(env, pack.name), { values });
    }).then(
      (answer) => setGiven(answer),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <Modal open size="sm" modalLabel={env}
      modalHeading={`Give a licence to ${pack.title}`}
      primaryButtonText={given === null ? "Give the licence" : "Close"}
      secondaryButtonText="Cancel" primaryButtonDisabled={busy}
      onRequestClose={onClose} onRequestSubmit={given === null ? give : onClose}>
      <div className="app-stack-tight">
        {given === null ? (
          <>
            <p>
              The core writes the licence into the parameters of the machine of {pack.title}.
              A work item then runs the step licence on that machine, after its approvals.
              It never makes a new machine.
            </p>
            <LicenceFields id={`${pack.name}-licence`} inputs={inputs} entry={entry}
              onChange={setEntry} />
          </>
        ) : (
          <>
            <InlineNotification kind="success" lowContrast hideCloseButton
              className="app-note" title="The licence is saved." subtitle={given.note} />
            {given.work_item !== null && (
              <WorkItemLink id={given.work_item.id}>
                {given.work_item.id} · {given.work_item.title}
              </WorkItemLink>
            )}
          </>
        )}
        {error !== null && <ErrorNote title="The licence was not saved." message={error} />}
      </div>
    </Modal>
  );
}

/** Who gave the licence of a pack and when. */
function givenText(licence: PackLicence): string {
  return `${licence.given_by ?? "A person"} gave ${licence.given.join(" and ")} at ` +
    `${licence.given_at ?? "an earlier time"}.`;
}

/**
 * The licence of a host pack (docs/PACKS.md E.12). Without a licence on its host: what the
 * pack says about its licence and "Give a licence". With one: who gave it, and "Give a new
 * licence", for a bought licence after a trial or a renewal; the core cannot see a trial end.
 * Both show the status of the licence manager from the newest step on the host. Only an
 * approver or an admin gives a licence.
 */
export function PackLicencePanel({ env, pack, canGive }: {
  env: string;
  pack: InstalledPack;
  canGive: boolean;
}) {
  const [giving, setGiving] = useState(false);
  const licence = pack.licence;
  if (licence === null) {
    return null;
  }
  return (
    <div className="app-stack-tight">
      {licence.needed ? (
        <>
          <h4 className="app-heading">{pack.title} needs a licence</h4>
          <p>
            It runs, and answers 402 until it has a licence.{" "}
            <LinkedText text={pack.description} />
          </p>
          {licence.given.length > 0 && (
            <p className="app-secondary">
              {givenText(licence)} The work item of the new inputs brings it to the machine
              after its approvals.
            </p>
          )}
        </>
      ) : (
        <>
          <h4 className="app-heading">The licence of {pack.title}</h4>
          <p className="app-secondary">
            {givenText(licence)} It is on the machine. At the end of a trial licence, give
            the licence that you bought.
          </p>
        </>
      )}
      {licence.status.length > 0 && (
        <div className="app-stack-tight">
          <p className="app-label">
            The licence manager on the machine{licence.status_at === undefined ? "" :
              `, at ${licence.status_at}`}:
          </p>
          <pre className="app-mono">{licence.status.join("\n")}</pre>
        </div>
      )}
      {canGive && (
        <div className="app-row">
          <Button size="sm" kind={licence.needed ? "primary" : "tertiary"}
            renderIcon={Certificate} onClick={() => setGiving(true)}>
            {licence.needed ? "Give a licence" : "Give a new licence"}
          </Button>
        </div>
      )}
      {giving && (
        <GiveLicence env={env} pack={pack} inputs={licence.inputs}
          onClose={() => setGiving(false)} />
      )}
    </div>
  );
}
