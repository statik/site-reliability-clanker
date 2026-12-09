import { useState } from "react";
import { Button, InlineNotification, Select, SelectItem, TextInput, Tile } from "@carbon/react";
import { Add, TrashCan } from "@carbon/icons-react";
import { apiDelete, apiPost, errorMessage } from "@/api/client";
import type { MadeToken, Token, TokenScope, User } from "@/api/types";
import { ErrorNote, Loaded, Section } from "@/components/common";
import { SimpleTable } from "@/components/SimpleTable";
import type { Column } from "@/components/SimpleTable";
import { useApi } from "@/hooks/useApi";
import { formatTime } from "@/lib/time";

/** The lives that a person can give a new token, in days. The server takes 1 to 90. */
export const TOKEN_DAYS = [1, 7, 30, 90];

/**
 * What a person makes a token for, and its scope. A token for an AI client works only on the
 * MCP server, so that the client cannot skip the rules of the server and call the API itself.
 */
export const TOKEN_USES: readonly { scope: TokenScope; text: string }[] = [
  { scope: "mcp", text: "An AI client: only the MCP server" },
  { scope: "api", text: "git and scripts: the API and git" },
];

/** The address of the platform repository, which git clones. */
export function platformRemote(origin: string): string {
  return `${origin}/git/platform-live.git`;
}

/** The address of the MCP server, which an AI client connects to. */
export function mcpAddress(origin: string): string {
  return `${origin}/mcp`;
}

function kindLabel(token: Token): string {
  return token.kind === "personal" ? "Personal" : "clanker login";
}

function scopeLabel(token: Token): string {
  return token.scope === "mcp" ? "MCP server only" : "API and git";
}

/** The scope of a value of the form. Only "api" gives a token for the API and git. */
function scopeOf(value: string): TokenScope {
  return value === "api" ? "api" : "mcp";
}

function columns(admin: boolean, revoke: (token: Token) => void, busy: number | null):
Column<Token>[] {
  const list: Column<Token>[] = [
    { key: "name", header: "Name", value: (row) => row.name },
    { key: "kind", header: "Made by", value: kindLabel },
    { key: "scope", header: "Works on", value: scopeLabel },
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

/** What a program needs to use a new token of a scope. */
function TokenUse({ scope }: { scope: TokenScope }) {
  if (scope === "mcp") {
    return (
      <p>
        Give it to your AI client as the header{" "}
        <span className="app-mono">Authorization: Bearer &lt;token&gt;</span>. The MCP server
        is <span className="app-mono">{mcpAddress(window.location.origin)}</span>. The API
        and git refuse this token.
      </p>
    );
  }
  return (
    <p>
      git asks for a user name and a password: give any user name and this token as the
      password. The repository is{" "}
      <span className="app-mono">{platformRemote(window.location.origin)}</span>
    </p>
  );
}

/** Shows a new token once, with what its program needs to use it. */
function MadeNote({ made }: { made: MadeToken }) {
  return (
    <InlineNotification kind="success" lowContrast hideCloseButton className="app-note"
      title={`The token "${made.token.name}" works until ${formatTime(made.token.expires)}.`}
      subtitle="Copy it now. Nothing shows it again.">
      <p className="app-mono">{made.secret}</p>
      <TokenUse scope={made.token.scope} />
    </InlineNotification>
  );
}

/** The form that makes a personal access token. */
function MakeToken({ onMade }: { onMade: (made: MadeToken) => void }) {
  const [name, setName] = useState("");
  // The narrow scope is the default: a person picks git and scripts on purpose.
  const [scope, setScope] = useState<TokenScope>("mcp");
  const [days, setDays] = useState(30);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const make = () => {
    setBusy(true);
    setError(null);
    apiPost<MadeToken>("/tokens", { name, scope, days }).then(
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
        A token lets a program work as you, with your role, until it ends or you revoke it. A
        token for an AI client works only on the MCP server, so the client cannot skip the
        rules of the server. You cannot change what a token is for: make a new one. The
        control plane keeps only a hash of it.
      </p>
      <div className="app-row">
        <TextInput id="token-name" labelText="Name" size="sm" value={name}
          placeholder="Such as claude-code on laptop"
          onChange={(event) => setName(event.target.value)} />
        <Select id="token-scope" labelText="For" size="sm" value={scope}
          onChange={(event) => setScope(scopeOf(event.target.value))}>
          {TOKEN_USES.map((use) => (
            <SelectItem key={use.scope} value={use.scope} text={use.text} />
          ))}
        </Select>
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
 * The section "Tokens for git, scripts and AI clients": the tokens of the person, or of
 * everybody for an admin, with where each works, a form to make one and a button to revoke
 * each one.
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
    <Section title="Tokens for git, scripts and AI clients">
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
