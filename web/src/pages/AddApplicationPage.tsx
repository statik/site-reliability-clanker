import { useState } from "react";
import { Button, InlineNotification, ListItem, Tag, Tile, UnorderedList } from "@carbon/react";
import { Add, TaskComplete } from "@carbon/icons-react";
import { useSearchParams } from "react-router-dom";
import { apiPost, errorMessage } from "@/api/client";
import type { CatalogPack, PackCatalog, User, WorkItem } from "@/api/types";
import { catalogPath, environmentPacksPath } from "@/api/urls";
import { AppLink, Empty, ErrorNote, Loaded, PageHeader, WorkItemLink } from "@/components/common";
import { LinkedText } from "@/components/LinkedText";
import { StatusTag } from "@/components/status";
import { useApi, workItemEvent } from "@/hooks/useApi";
import { changesPacks } from "@/pages/overview/ApplicationsPanel";
import { LicenceFields, licenceValues, NO_LICENCE } from "@/pages/overview/PackLicence";
import type { LicenceEntry } from "@/pages/overview/PackLicence";
import { useSession } from "@/state/session";

/** How the server starts a need that a person must give, such as a licence. */
const INPUT_NEED = "a value that a person gives: ";

/** Where a person puts a value that a pack needs, as docs/PACKS.md part D says. */
export const INPUT_NOTE = "Put each setting in secrets.env in the data directory on the " +
  "local target (plain text, mode 0600), or in Parameter Store as a SecureString on AWS, " +
  "then start the control plane again.";

/** What a person does with the licence of a host pack, as docs/PACKS.md E.12 says. */
export const LICENCE_NOTE = "Give the licence file or key now, or later with \"Give a " +
  "licence\" on the Overview. Without one the application runs and answers 402.";

/** Says why this person cannot add an application now, or "" when the person can. */
export function addRefusal(user: User | null, pastTime: boolean): string {
  if (!changesPacks(user)) {
    return `Only an approver or an admin adds an application. You are ` +
      `${user?.display ?? "a user"} (${user?.role ?? "unknown role"}).`;
  }
  return pastTime ? "You are viewing a past time. Go back to now to add an application." : "";
}

function PackTile({ pack, disabled, onAdd }: {
  pack: CatalogPack;
  disabled: boolean;
  onAdd: (pack: CatalogPack, licence: LicenceEntry) => void;
}) {
  const [licence, setLicence] = useState<LicenceEntry>(NO_LICENCE);
  const blocked = pack.blocked ?? "";
  const takesLicence = pack.licence_inputs.length > 0;
  const inputs = !takesLicence && pack.needs.some((need) => need.startsWith(INPUT_NEED));
  return (
    <Tile className="app-stack-tight">
      <div className="app-row app-spread">
        <h3 className="app-heading">{pack.title}</h3>
        {pack.installed && <StatusTag status="current" label="Installed" size="sm" />}
      </div>
      <p><LinkedText text={pack.description} /></p>
      <p className="app-label">
        Pack version {pack.version} · first release {pack.first_release}
      </p>
      {!pack.installed && (
        <>
          <p className="app-label">It needs:</p>
          <UnorderedList>
            {pack.needs.map((need) => <ListItem key={need}>{need}</ListItem>)}
          </UnorderedList>
          {inputs && <p className="app-secondary">{INPUT_NOTE}</p>}
          {takesLicence && blocked === "" && (
            <>
              <p className="app-secondary">{LICENCE_NOTE}</p>
              <LicenceFields id={`${pack.name}-add-licence`} inputs={pack.licence_inputs}
                entry={licence} onChange={setLicence} />
            </>
          )}
          {blocked !== "" && (
            <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
              title="It cannot be added now." subtitle={blocked} />
          )}
          <div className="app-row">
            <Button size="sm" renderIcon={Add} disabled={disabled || blocked !== ""}
              onClick={() => onAdd(pack, licence)}>
              Add
            </Button>
          </div>
        </>
      )}
    </Tile>
  );
}

function Added({ item }: { item: WorkItem }) {
  // Carbon's inline notification may hold no link, so the link follows it.
  return (
    <div className="app-stack-tight">
      <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
        title="The addition started."
        subtitle="It plans, then waits for the approvals of tier T3." />
      <WorkItemLink id={item.id}>{item.id} · {item.title}</WorkItemLink>
    </div>
  );
}

/**
 * The packs of the catalog for one environment. Each pack that is not installed shows what it
 * needs and an Add button, which opens a work item of tier T3. Installed packs come last.
 */
export function CatalogList({ catalog, user, pastTime }: {
  catalog: PackCatalog;
  user: User | null;
  pastTime: boolean;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [added, setAdded] = useState<WorkItem | null>(null);
  const refusal = addRefusal(user, pastTime);
  const packs = catalog.packs.toSorted((a, b) => Number(a.installed) - Number(b.installed));
  const add = (pack: CatalogPack, licence: LicenceEntry) => {
    setBusy(true);
    setError(null);
    setAdded(null);
    licenceValues(pack.licence_inputs, licence).then((inputs) =>
      apiPost<WorkItem>(environmentPacksPath(catalog.env), Object.keys(inputs).length === 0 ?
        { name: pack.name } : { name: pack.name, inputs }),
    ).then(
      (item) => setAdded(item),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <div className="app-stack">
      <div className="app-row">
        <span className="app-label">Environment</span>
        <Tag type="outline" size="sm">{catalog.env}</Tag>
      </div>
      {refusal !== "" && <p className="app-secondary">{refusal}</p>}
      {error !== null && <ErrorNote title="The addition did not start." message={error} />}
      {added !== null && <Added item={added} />}
      {packs.every((pack) => pack.installed) && (
        <Empty icon={<TaskComplete size={32} />}>
          Every application of the catalog is installed in {catalog.env}.
        </Empty>
      )}
      <div className="app-grid">
        {packs.map((pack) => (
          <PackTile key={pack.name} pack={pack} disabled={busy || refusal !== ""}
            onAdd={add} />
        ))}
      </div>
    </div>
  );
}

/** Adds an application of the catalog to the environment of the query, or to the first. */
export function AddApplicationPage() {
  const [search] = useSearchParams();
  const { user, asOf } = useSession();
  const catalog = useApi<PackCatalog>(catalogPath(search.get("env") ?? ""),
    { ignoreAsOf: true, live: workItemEvent });
  return (
    <>
      <PageHeader title="Add an application">
        An addition opens a work item of tier T3 with a pull request. It plans, then waits for
        approval.
      </PageHeader>
      <div className="app-stack">
        <AppLink to="/">Back to the overview</AppLink>
        <Loaded state={catalog} what="the catalog">
          {(data) => <CatalogList catalog={data} user={user} pastTime={asOf !== null} />}
        </Loaded>
      </div>
    </>
  );
}
