import { useState } from "react";
import { Button, PasswordInput } from "@carbon/react";
import { Copy, View } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { InstalledPack, PackCredential } from "@/api/types";
import { packCredentialsPath } from "@/api/urls";
import { ErrorNote } from "@/components/common";

interface Loaded {
  credentials: PackCredential[];
}

/** Says whether the panel offers the generated inputs of the packs to a role. */
export function readsCredentials(role: string | undefined): boolean {
  return role === "admin";
}

/**
 * The generated inputs of one pack, such as the password of its first administrator. The
 * values load only when the admin asks, and the server records each read in the audit log.
 * Each value is in a password field with Show, and Copy puts it on the clipboard. A value
 * that the server checked with a sign-in shows the user that it signed in as.
 */
export function PackCredentials({ env, pack }: { env: string; pack: InstalledPack }) {
  const [values, setValues] = useState<PackCredential[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState<string | null>(null);
  const load = () => {
    setBusy(true);
    setError(null);
    apiPost<Loaded>(packCredentialsPath(env, pack.name), {}).then(
      (answer) => setValues(answer.credentials),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  const copy = (credential: PackCredential) => {
    const write = navigator.clipboard?.writeText(credential.value) ??
      Promise.reject(new Error("this page has no clipboard"));
    write.then(
      () => setCopied(`${credential.title} copied.`),
      () => setCopied("Copy did not work here: press Show and copy the value by hand."),
    );
  };
  if (values === null) {
    const titles = pack.credentials.map((credential) => credential.title).join(", ");
    return (
      <div className="app-stack-tight">
        <div className="app-row app-spread">
          <p>{pack.title}: {titles}</p>
          <Button size="sm" kind="tertiary" renderIcon={View} disabled={busy} onClick={load}>
            Show the sign-in of {pack.title}
          </Button>
        </div>
        {error !== null && <ErrorNote title="The sign-in did not load." message={error} />}
      </div>
    );
  }
  return (
    <div className="app-stack-tight">
      {values.map((credential) => (
        <div key={credential.key} className="app-row">
          <PasswordInput id={`${pack.name}-${credential.key}`} readOnly size="sm"
            labelText={`${pack.title}: ${credential.title}`} value={credential.value}
            helperText={credential.user === undefined ? undefined :
              `Sign in as ${credential.user}`}
            autoComplete="off" showPasswordLabel="Show" hidePasswordLabel="Hide" />
          <Button size="sm" kind="ghost" renderIcon={Copy} onClick={() => copy(credential)}>
            Copy
          </Button>
        </div>
      ))}
      {copied !== null && <p className="app-secondary" role="status">{copied}</p>}
    </div>
  );
}
