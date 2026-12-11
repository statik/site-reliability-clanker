"""Live check of the Slack settings on the local target, with a stand-in for Slack.

Run it from the root of the checkout after scripts/verify/fresh-run.sh:

    python3 scripts/verify/slack_admin_check.py <empty work directory>

It restarts the control plane with the sign-in (the fake identity provider) and with no
Slack settings. The admin then sets up Slack through the API, as the dashboard does: a check
of the two tokens, the channel picker, Join, a test message and its Confirm, and Save. Slack
turns on with no restart of the control plane. A linked person approves a tier T2 change in
Slack (the steps of chat_check.py), Slack revokes the tokens, and the admin disconnects
Slack. At the end it restarts the control plane as the demo. The stand-in for Slack is
scripts/verify/fakeslack. No request goes to the real Slack.
"""
import os
import pathlib
import subprocess
import sys

import chat_check as chat
from chat_check import BASE, BOT_TOKEN, APP_TOKEN, SLACK, check, control, eventually, to

SECRETS = pathlib.Path(".clanker/secrets.env")
NAMES = ["CLANKER_SLACK_APP_TOKEN", "CLANKER_SLACK_BOT_TOKEN", "CLANKER_SLACK_CHANNEL"]
CHANNEL = "C0GENERAL"


def slack_lines():
    """Return the names of the Slack settings in secrets.env of the data directory."""
    if not SECRETS.exists():
        return []
    names = [line.split("=", 1)[0] for line in SECRETS.read_text().splitlines()]
    return sorted(name for name in names if name in NAMES)


def clear_slack_lines():
    """Remove the Slack settings from secrets.env, so that the demo starts with no Slack app
    after a check that failed in the middle."""
    if SECRETS.exists():
        kept = [line for line in SECRETS.read_text().splitlines()
                if line.split("=", 1)[0] not in NAMES]
        SECRETS.write_text("".join(line + "\n" for line in kept))


def core_pids():
    """Return the process IDs of the control plane of this checkout."""
    found = subprocess.run(["pgrep", "-f", "clanker up"], capture_output=True, text=True)
    pids = []
    for pid in found.stdout.split():
        cwd = subprocess.run(["lsof", "-a", "-d", "cwd", "-Fn", "-p", pid],
                             capture_output=True, text=True).stdout
        if "n" + os.getcwd() in cwd.splitlines():
            pids.append(pid)
    return pids


def slack(person, path="", body=None):
    """Call the Slack settings as a person and return the status and the text."""
    method = "GET" if body is None else "POST"
    return person.send(method, BASE + "/api/v1/settings/slack" + path, body=body)


def confirm(value):
    """Click Confirm of the test message as alice, in the workspace of the app."""
    payload = {"type": "block_actions", "user": {"id": "U0ALICE", "username": "alice"},
               "team": {"id": "T0ACME", "domain": "acme"}, "response_url": SLACK + "/response",
               "actions": [{"type": "button", "action_id": "clanker_confirm", "value": value}]}
    return control("POST", "envelope", {"type": "interactive", "payload": payload})


def set_up(carol, alice):
    """Set up Slack as the admin: check, channels, join, test, Confirm and Save."""
    status = carol.api("GET", "/settings/slack")
    check(status["state"] == "not_configured" and status["writable"],
          f"Slack starts not configured, and the core can write its settings: {status}")
    code, _ = slack(alice)
    check(code == 200, f"an approver reads the status of Slack ({code})")
    code, _ = slack(alice, "/check", {"bot_token": BOT_TOKEN, "app_token": APP_TOKEN})
    check(code == 403, f"an approver cannot check tokens ({code})")
    code, text = slack(carol, "/check", {"bot_token": APP_TOKEN, "app_token": BOT_TOKEN})
    check(code == 400 and BOT_TOKEN not in text and APP_TOKEN not in text,
          f"swapped tokens are refused with no token in the answer ({code})")
    draft = carol.api("POST", "/settings/slack/check",
                      {"bot_token": BOT_TOKEN, "app_token": APP_TOKEN})
    check(draft["workspace"] == "Acme" and draft["app"] == "A0FAKE" and not draft.get("warning"),
          f"the check names the workspace and the app: {draft['workspace']}, {draft['app']}")
    check(slack_lines() == [], "the check wrote no setting")
    draft = draft["draft"]
    channels = carol.api("POST", "/settings/slack/channels", {"draft": draft})["channels"]
    names = {c["id"]: c for c in channels}
    check(CHANNEL in names and not names[CHANNEL]["member"] and names["C0PARTNERS"]["shared"]
          and "G0HIDDEN" not in names, f"the picker lists {sorted(names)}")
    code, text = slack(carol, "/join", {"draft": draft, "channel": "C0PARTNERS"})
    check(code == 400 and "Slack Connect" in text, f"a Slack Connect channel is refused ({code})")
    joined = carol.api("POST", "/settings/slack/join", {"draft": draft, "channel": CHANNEL})
    check(joined["member"], "the app joins the public channel")
    carol.api("POST", "/settings/slack/test", {"draft": draft, "channel": CHANNEL})
    tests = [c for c in to("chat.postMessage")
             if "clanker_confirm" in chat.buttons(c["body"]) and c["body"]["channel"] == CHANNEL]
    check(len(tests) == 1, "the test message with Confirm is in the channel")
    eventually("the connection of the test", lambda: control("GET", "sockets")["open"] == 1,
               limit=30)
    confirm(chat.buttons(tests[0]["body"])["clanker_confirm"])
    eventually("the click on Confirm", lambda: "Click received from alice"
               in (carol.api("GET", "/settings/slack").get("test") or {}).get("text", ""), limit=30)
    check(True, "the status shows: Click received from alice in acme")
    before = core_pids()
    status = carol.api("POST", "/settings/slack/save", {"draft": draft, "channel": CHANNEL})
    eventually("Slack connects", lambda: carol.api("GET", "/settings/slack")["state"] == "connected",
               limit=30)
    check(core_pids() == before and len(before) == 1,
          f"Save turned Slack on with no restart of the control plane (process {before})")
    check(slack_lines() == NAMES, f"secrets.env holds the three Slack settings: {slack_lines()}")
    check(status["channel"] == CHANNEL and control("GET", "sockets")["open"] == 1,
          "the app runs in the channel with the connection of the test")


def revoke_and_disconnect(carol):
    """Slack revokes the tokens, then the admin disconnects Slack."""
    control("POST", "event", {"type": "tokens_revoked"})
    eventually("Disconnected", lambda: carol.api("GET", "/settings/slack")["state"] == "disconnected",
               limit=30)
    status = carol.api("GET", "/settings/slack")
    check("tokens_revoked" in status.get("last_error", ""),
          f"tokens_revoked moves Slack to Disconnected: {status.get('last_error')}")
    answer = carol.api("POST", "/settings/slack/disconnect", {})
    revokes = to("auth.revoke")
    check(answer["revoked"] == "revoked" and len(revokes) == 1 and revokes[0]["token"] == BOT_TOKEN,
          f"Disconnect revokes the bot token with auth.revoke: {answer['revoked']}")
    check("app-level token" in answer["app_token"], "Disconnect says what to do with the "
          "app-level token")
    check(slack_lines() == [] and answer["status"]["state"] == "not_configured",
          "Disconnect clears the three settings")
    check(control("GET", "sockets")["open"] == 0, "the app has no Socket Mode connection")
    code, _ = slack(carol, "/disconnect", {})
    check(code == 409, f"a second Disconnect is refused ({code})")


def audit_trail(carol):
    events = carol.api("GET", "/events?type_prefix=chat.slack_&order=asc&limit=100")
    events = events["events"] if isinstance(events, dict) else events
    slack_events = [(e["type"], e["actor"]) for e in events]
    want = [("chat.slack_tested", "carol"), ("chat.slack_configured", "carol"),
            ("chat.slack_disconnected", "chatops"), ("chat.slack_revoked", "carol"),
            ("chat.slack_disconnected", "carol")]
    check(slack_events == want, f"the audit events of Slack: {slack_events}")
    text = str(events)
    check(BOT_TOKEN not in text and APP_TOKEN not in text, "no audit event holds a token")
    check(carol.api("GET", "/audit/verify").get("ok") is True, "the audit chain verifies")


def main():
    work = pathlib.Path(sys.argv[1]).resolve()
    work.mkdir(parents=True, exist_ok=True)
    for name in ["fakeidp", "fakeslack"]:
        subprocess.run(["go", "build", "-o", str(work / name), "./scripts/verify/" + name],
                       check=True)
    provider = subprocess.Popen([str(work / "fakeidp"), "--addr", "127.0.0.1:7190"])
    fake = subprocess.Popen([str(work / "fakeslack"), "--addr", "127.0.0.1:7191",
                             "--bot-token", BOT_TOKEN, "--app-token", APP_TOKEN])
    try:
        clear_slack_lines()
        chat.start_control_plane({**chat.SIGN_IN, "CLANKER_SLACK_API_URL": SLACK + "/api"})
        carol = chat.Client().sign_in("carol@example.com")
        set_up(carol, chat.Client().sign_in("alice@example.com"))
        _, alice = chat.run(work / "clone", channel=CHANNEL)
        chat.unlink(alice, "U0ALICE")
        revoke_and_disconnect(carol)
        audit_trail(carol)
    finally:
        provider.kill()
        fake.kill()
        clear_slack_lines()
        chat.start_control_plane({})
    print("RESULT:", "FAILED: " + "; ".join(chat.failures) if chat.failures else
          "an admin set up Slack with no restart, a linked person approved in Slack, and "
          "the admin disconnected Slack")
    sys.exit(1 if chat.failures else 0)


if __name__ == "__main__":
    main()
