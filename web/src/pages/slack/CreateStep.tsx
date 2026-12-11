import { useState } from "react";
import { Button, CodeSnippet, InlineNotification, PasswordInput, Tile } from "@carbon/react";
import { ArrowRight, Download, Launch } from "@carbon/icons-react";
import { apiPost, errorMessage } from "@/api/client";
import type { SlackDraft, SlackManifest } from "@/api/types";
import { ErrorNote, Loaded } from "@/components/common";
import { useApi } from "@/hooks/useApi";

/** The name of the file that Download gives the manifest. */
export const MANIFEST_FILE = "slack-app-manifest.json";

/** Gives the browser a file with the manifest. */
function download(text: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: "application/json" }));
  const link = document.createElement("a");
  link.href = url;
  link.download = MANIFEST_FILE;
  link.click();
  URL.revokeObjectURL(url);
}

/** Step 1: the manifest of the app, to copy or download, and the link that creates the app. */
export function CreateStep({ onNext }: { onNext: () => void }) {
  const manifest = useApi<SlackManifest>("/settings/slack/manifest", { ignoreAsOf: true });
  return (
    <Tile className="app-stack-tight">
      <h3 className="app-heading">Create the Slack app</h3>
      <p>
        Create the app in Slack from this manifest. It uses Socket Mode: the control plane
        opens the connection to Slack, so Slack needs no address of the control plane. Create
        the Slack app opens Slack with the manifest filled in. You can also copy or download
        it, and paste it into Create an app, From a manifest.
      </p>
      <Loaded state={manifest} what="the manifest of the Slack app">
        {(data) => {
          const text = JSON.stringify(data.manifest, null, 2);
          return (
            <>
              <div className="app-row">
                <Button size="sm" renderIcon={Launch} href={data.create_url} target="_blank"
                  rel="noopener noreferrer">
                  Create the Slack app
                </Button>
                <Button size="sm" kind="tertiary" renderIcon={Download}
                  onClick={() => download(text)}>
                  Download the manifest
                </Button>
              </div>
              <CodeSnippet type="multi" feedback="Copied" className="app-full"
                aria-label="The manifest of the Slack app">
                {text}
              </CodeSnippet>
            </>
          );
        }}
      </Loaded>
      <div className="app-row">
        <Button size="sm" kind="secondary" renderIcon={ArrowRight} onClick={onNext}>
          Next: install and paste the tokens
        </Button>
      </div>
    </Tile>
  );
}

/**
 * Step 2: how to install the app and make the two tokens, two fields for them, and Check.
 * The fields are empty again after a check: the tokens stay on the server, under the draft.
 */
export function PasteStep({ expired, onChecked }: {
  expired: boolean;
  onChecked: (draft: SlackDraft) => void;
}) {
  const [bot, setBot] = useState("");
  const [app, setApp] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const check = () => {
    setBusy(true);
    setError(null);
    apiPost<SlackDraft>("/settings/slack/check", { bot_token: bot, app_token: app }).then(
      (draft) => {
        setBot("");
        setApp("");
        onChecked(draft);
      },
      (failure: unknown) => setError(errorMessage(failure)),
    ).finally(() => setBusy(false));
  };
  return (
    <Tile className="app-stack-tight">
      <h3 className="app-heading">Install the app and paste its tokens</h3>
      {expired && (
        <InlineNotification kind="warning" lowContrast hideCloseButton className="app-note"
          title="The check of the tokens is over."
          subtitle="It lasts 15 minutes. Paste the tokens again and check them." />
      )}
      <ol className="app-steps">
        <li>
          In the settings of the new app in Slack, open <b>Install App</b> and install the app
          in your workspace. Copy the <b>Bot User OAuth Token</b>: it starts with xoxb-.
        </li>
        <li>
          Open <b>Basic Information</b>, <b>App-Level Tokens</b>, and generate a token with the
          scope connections:write. Copy it: it starts with xapp-.
        </li>
      </ol>
      <PasswordInput id="slack-bot-token" labelText="Bot token (xoxb-)" size="sm" value={bot}
        autoComplete="off" onChange={(event) => setBot(event.target.value)} />
      <PasswordInput id="slack-app-token" labelText="App-level token (xapp-)" size="sm"
        value={app} autoComplete="off" onChange={(event) => setApp(event.target.value)} />
      {error !== null && <ErrorNote title="The tokens were not accepted." message={error} />}
      <div className="app-row">
        <Button size="sm" disabled={busy || bot.trim() === "" || app.trim() === ""}
          onClick={check}>
          {busy ? "Checking" : "Check"}
        </Button>
      </div>
    </Tile>
  );
}
