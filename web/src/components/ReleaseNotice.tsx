import { useId } from "react";
import { Callout, Link } from "@carbon/react";
import type { User, VersionInfo } from "@/api/types";
import { useApi } from "@/hooks/useApi";
import { useSession } from "@/state/session";

/** The core asks GitHub once a day, so the dashboard reads its answer once an hour. */
const POLL_MS = 60 * 60 * 1000;

/**
 * Tells an admin that a newer release of S.R.C. is out than the control plane runs, with the
 * release notes and how to upgrade. The API gives the newer release to an admin only.
 */
export function ReleaseNoticeView({ info, user }: {
  info: VersionInfo | null;
  user: User | null;
}) {
  const titleId = useId();
  const newer = info?.newer_release;
  if (user?.role !== "admin" || newer === undefined) {
    return null;
  }
  return (
    <Callout kind="info" lowContrast className="app-note" titleId={titleId}
      title={`S.R.C. ${newer.latest} is out. The control plane runs ${newer.running}.`}
      subtitle={"To upgrade, choose Check for Updates… in the S.R.C. menu of the desktop " +
        "app and run the setup again, or download the new clanker and run clanker install."}>
      <div className="app-notice-action">
        <Link href={newer.url} target="_blank" rel="noopener noreferrer"
          aria-describedby={titleId}>
          Release notes
        </Link>
      </div>
    </Callout>
  );
}

/** Loads the version of the control plane and shows the notice of a newer release. */
export function ReleaseNotice() {
  const { user } = useSession();
  const version = useApi<VersionInfo>("/version", { ignoreAsOf: true, pollMs: POLL_MS });
  return <ReleaseNoticeView info={version.data} user={user} />;
}
