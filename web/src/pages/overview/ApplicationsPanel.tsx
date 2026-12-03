import { useState } from "react";
import {
  Button,
  InlineNotification,
  Link,
  Modal,
  StructuredListBody,
  StructuredListCell,
  StructuredListHead,
  StructuredListRow,
  StructuredListWrapper,
  Tile,
} from "@carbon/react";
import { Launch, TrashCan } from "@carbon/icons-react";
import { apiDelete, errorMessage } from "@/api/client";
import type { InstalledPack, User, WorkItem } from "@/api/types";
import { environmentPacksPath, query } from "@/api/urls";
import { AppLink, ErrorNote, ScrollRegion, WorkItemLink } from "@/components/common";
import { HealthTag, StatusTag } from "@/components/status";
import { PackCredentials, readsCredentials } from "@/pages/overview/PackCredentials";
import { PackLicencePanel } from "@/pages/overview/PackLicence";
import { useSession } from "@/state/session";

/** Reports whether a person may add or remove an application, as the server checks. */
export function changesPacks(user: User | null): boolean {
  return user?.role === "approver" || user?.role === "admin";
}

/** Says why no application of an environment can be removed now, or "" when one can. */
export function removeRefusal(count: number, pastTime: boolean): string {
  if (pastTime) {
    return "You are viewing a past time. Go back to now to remove an application.";
  }
  if (count <= 1) {
    return "An environment keeps at least one application, so this one cannot be removed.";
  }
  return "";
}

/** The page that adds an application to an environment. */
export function addApplicationPath(env: string): string {
  return `/applications/add${query({ env })}`;
}

function PackRow({ pack, remove }: {
  pack: InstalledPack;
  /** Asks to remove the pack, or undefined for a person who may not. */
  remove: { disabled: boolean; ask: (pack: InstalledPack) => void } | undefined;
}) {
  return (
    <StructuredListRow>
      <StructuredListCell>
        <p>{pack.title}</p>
        <p className="app-mono app-secondary">{pack.name}</p>
      </StructuredListCell>
      <StructuredListCell>
        {pack.url === "" ? <span className="app-secondary">Not applied yet</span> : (
          <Link href={pack.url} target="_blank" rel="noreferrer" renderIcon={Launch}>
            {pack.url}
          </Link>
        )}
      </StructuredListCell>
      <StructuredListCell noWrap>{pack.release === "" ? "–" : pack.release}</StructuredListCell>
      <StructuredListCell>
        {pack.licence?.needed === true ? <StatusTag status="needs a licence" size="sm" /> :
          <HealthTag health={pack.health} size="sm" />}
      </StructuredListCell>
      {remove !== undefined && (
        <StructuredListCell noWrap>
          <Button size="sm" kind="danger--tertiary" renderIcon={TrashCan}
            disabled={remove.disabled} onClick={() => remove.ask(pack)}>
            Remove
          </Button>
        </StructuredListCell>
      )}
    </StructuredListRow>
  );
}

function ConfirmRemove({ env, pending, busy, onClose, onConfirm }: {
  env: string;
  pending: InstalledPack | null;
  busy: boolean;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const title = pending?.title ?? "";
  return (
    <Modal open={pending !== null} size="sm" danger modalLabel={`Tier T3 · ${env}`}
      modalHeading={`Remove ${title} from ${env}?`}
      primaryButtonText={`Remove ${title}`} secondaryButtonText="Cancel"
      primaryButtonDisabled={busy} onRequestClose={onClose} onRequestSubmit={onConfirm}>
      <div className="app-stack-tight">
        <p>
          This opens a work item of tier T3. After its approvals, the apply removes {title},
          its database and the data of the application.
        </p>
        <p>The data cannot be brought back. Back it up first if you need it.</p>
      </div>
    </Modal>
  );
}

function Removed({ item }: { item: WorkItem }) {
  // Carbon's inline notification may hold no link, so the link follows it.
  return (
    <div className="app-stack-tight">
      <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
        title="The removal started."
        subtitle="It plans, then waits for the approvals of tier T3." />
      <WorkItemLink id={item.id}>{item.id} · {item.title}</WorkItemLink>
    </div>
  );
}

/**
 * The installed applications of one environment in the order of their installation: the
 * address, the release and the health of each. An approver or an admin can remove one,
 * which opens a work item of tier T3. A host pack that runs without a licence shows "Needs a
 * licence" instead of its health, and an approver or an admin can give it one. An admin can
 * read the generated sign-in of a pack, such as the password of the first administrator of
 * Posit Connect, once the pack has its licence.
 */
export function ApplicationsPanel({ env, packs }: { env: string; packs: InstalledPack[] }) {
  const { user, asOf } = useSession();
  const [pending, setPending] = useState<InstalledPack | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [removed, setRemoved] = useState<WorkItem | null>(null);
  const sorted = packs.toSorted((a, b) => a.position - b.position);
  const unlicensed = sorted.filter((pack) => pack.licence?.needed === true);
  const signIns = sorted.filter((pack) => pack.credentials.length > 0 &&
    pack.licence?.needed !== true);
  const decides = changesPacks(user);
  const refusal = removeRefusal(packs.length, asOf !== null);
  const confirm = () => {
    if (pending === null) {
      return;
    }
    setBusy(true);
    setError(null);
    setRemoved(null);
    apiDelete<WorkItem>(environmentPacksPath(env, pending.name)).then(
      (item) => setRemoved(item),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => {
      setBusy(false);
      setPending(null);
    });
  };
  const remove = decides ? { disabled: busy || refusal !== "", ask: setPending } : undefined;
  const label = `Applications of ${env}`;
  return (
    <Tile className="app-stack-tight">
      <div className="app-row app-spread">
        <h3 className="app-heading">{env}</h3>
        <AppLink to={addApplicationPath(env)}>Add an application</AppLink>
      </div>
      {sorted.length === 0 ? <p className="app-secondary">No application is installed.</p> : (
        <ScrollRegion label={label}>
          <StructuredListWrapper aria-label={label}>
            <StructuredListHead>
              <StructuredListRow head>
                <StructuredListCell head>Application</StructuredListCell>
                <StructuredListCell head>Address</StructuredListCell>
                <StructuredListCell head>Release</StructuredListCell>
                <StructuredListCell head>Health</StructuredListCell>
                {decides && <StructuredListCell head>Change</StructuredListCell>}
              </StructuredListRow>
            </StructuredListHead>
            <StructuredListBody>
              {sorted.map((pack) => <PackRow key={pack.name} pack={pack} remove={remove} />)}
            </StructuredListBody>
          </StructuredListWrapper>
        </ScrollRegion>
      )}
      {decides && sorted.length > 0 && refusal !== "" && (
        <p className="app-secondary">{refusal}</p>
      )}
      {unlicensed.map((pack) => (
        <PackLicencePanel key={pack.name} env={env} pack={pack}
          canGive={decides && asOf === null} />
      ))}
      {readsCredentials(user?.role) && signIns.length > 0 && (
        <div className="app-stack-tight">
          <h4 className="app-heading">Sign-in to the applications</h4>
          {signIns.map((pack) => <PackCredentials key={pack.name} env={env} pack={pack} />)}
        </div>
      )}
      {error !== null && <ErrorNote title="The removal did not start." message={error} />}
      {removed !== null && <Removed item={removed} />}
      {decides && (
        <ConfirmRemove env={env} pending={pending} busy={busy}
          onClose={() => setPending(null)} onConfirm={confirm} />
      )}
    </Tile>
  );
}
