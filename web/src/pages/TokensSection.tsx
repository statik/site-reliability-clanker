import { useState } from "react";
import { Button, InlineNotification, Select, SelectItem, TextInput, Tile } from "@carbon/react";
import { Add, TrashCan } from "@carbon/icons-react";
import { apiDelete, apiPost, errorMessage } from "@/api/client";
import type { MadeToken, Token, User } from "@/api/types";
import { ErrorNote, Loaded, Section } from "@/components/common";
import { SimpleTable } from "@/components/SimpleTable";
import type { Column } from "@/components/SimpleTable";
import { useApi } from "@/hooks/useApi";
import { formatTime } from "@/lib/time";

/** The lives that a person can give a new token, in days. The server takes 1 to 90. */
export const TOKEN_DAYS = [1, 7, 30, 90];

/** The address of the platform repository, which git clones. */
export function platformRemote(origin: string): string {
  return `${origin}/git/platform-live.git`;
}

function kindLabel(token: Token): string {
  return token.kind === "personal" ? "Personal" : "clanker login";
}

function columns(admin: boolean, revoke: (token: Token) => void, busy: number | null):
Column<Token>[] {
  const list: Column<Token>[] = [
    { key: "name", header: "Name", value: (row) => row.name },
    { key: "kind", header: "Made by", value: kindLabel },
    { key: "created", header: "Made", value: (row) => row.created_at,
      render: (row) => formatTime(row.created_at) },
    { key: "expires", header: "Ends", value: (row) => row.expires,
      render: (row) => formatTime(row.expires) },
  ];
  if (admin) {
    list.splice(1, 0, { key: "email", header: "Person", value: (row) => row.email });
  }
  list.push({ key: "revoke", header: "", value: (row) => row.id,
    render: (row) => (
      <Button size="sm" kind="danger--ghost" renderIcon={TrashCan} disabled={busy !== null}
        onClick={() => revoke(row)}>
        {busy === row.id ? "Revoking" : "Revoke"}
      </Button>
    ) });
  return list;
}

/** Shows a new token once, with what git needs to use it. */
function MadeNote({ made }: { made: MadeToken }) {
  return (
    <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
      title={`The token "${made.token.name}" works until ${formatTime(made.token.expires)}.`}
      subtitle="Copy it now. Nothing shows it again.">
      <p className="app-mono">{made.secret}</p>
      <p>
        git asks for a user name and a password: give any user name and this token as the
        password. The repository is{" "}
        <span className="app-mono">{platformRemote(window.location.origin)}</span>
      </p>
    </InlineNotification>
  );
}

/** The form that makes a personal access token. */
function MakeToken({ onMade }: { onMade: (made: MadeToken) => void }) {
  const [name, setName] = useState("");
  const [days, setDays] = useState(30);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const make = () => {
    setBusy(true);
    setError(null);
    apiPost<MadeToken>("/tokens", { name, days }).then(
      (made) => {
        setName("");
        onMade(made);
      },
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <Tile className="app-stack-tight">
      <h3 className="app-heading">Make a token</h3>
      <p>
        A token lets git and scripts work as you, with your role, until it ends or you revoke
        it. The control plane keeps only a hash of it.
      </p>
      <div className="app-row">
        <TextInput id="token-name" labelText="Name" size="sm" value={name}
          placeholder="Such as the name of your laptop"
          onChange={(event) => setName(event.target.value)} />
        <Select id="token-days" labelText="Life" size="sm" value={String(days)}
          onChange={(event) => setDays(Number(event.target.value))}>
          {TOKEN_DAYS.map((count) => (
            <SelectItem key={count} value={String(count)}
              text={count === 1 ? "1 day" : `${count} days`} />
          ))}
        </Select>
      </div>
      {error !== null && <ErrorNote title="No token was made." message={error} />}
      <div className="app-row">
        <Button size="sm" renderIcon={Add} disabled={busy || name.trim() === ""} onClick={make}>
          {busy ? "Making" : "Make a token"}
        </Button>
      </div>
    </Tile>
  );
}

/**
 * The section "Tokens for git and scripts": the tokens of the person, or of everybody for an
 * admin, a form to make one and a button to revoke each one.
 */
export function TokensSection({ user }: { user: User | null }) {
  const tokens = useApi<Token[]>("/tokens", { ignoreAsOf: true });
  const [made, setMade] = useState<MadeToken | null>(null);
  const [busy, setBusy] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  const revoke = (token: Token) => {
    setBusy(token.id);
    setError(null);
    apiDelete<Token>(`/tokens/${token.id}`).then(
      () => setMade((shown) => (shown?.token.id === token.id ? null : shown)),
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => {
      setBusy(null);
      tokens.reload();
    });
  };
  const admin = user?.role === "admin";
  return (
    <Section title="Tokens for git and scripts">
      <MakeToken onMade={(answer) => {
        setMade(answer);
        tokens.reload();
      }} />
      {made !== null && <MadeNote made={made} />}
      {error !== null && <ErrorNote title="The token was not revoked." message={error} />}
      <Loaded state={tokens} what="the tokens">
        {(rows) => (
          <SimpleTable title={admin ? "The tokens of every person" : "Your tokens"}
            rows={rows} rowId={(row) => String(row.id)} columns={columns(admin, revoke, busy)}
            size="sm" empty="No token. Make one above, or run clanker login." />
        )}
      </Loaded>
    </Section>
  );
}
