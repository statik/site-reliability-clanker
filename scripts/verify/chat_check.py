"""Live check of approval in Slack on the local target, with a stand-in for Slack.

Run it from the root of the checkout after scripts/verify/fresh-run.sh:

    python3 scripts/verify/chat_check.py <empty work directory>

It restarts the control plane with the sign-in (the fake identity provider) and the Slack
app. The stand-in for Slack is scripts/verify/fakeslack: the Web API, the response_url and
the Socket Mode WebSocket, which the app opens with its app-level token. The check pushes a
hand-written tier T2 change, reads the request for approval that the app posts (its facts
and the dialog of Approve), and sends clicks as envelopes on that WebSocket: with no linked
account, with another binding, from another workspace, after the link through the link
page, and a click that Slack sends again. The approval goes into the thread of the request.
A second T2 change is rejected through the form of Reject: a form with no reason is
refused, then the reason goes into the decision and into the thread. Then alice asks about
that change in the thread of its request: through the form of Ask and through a mention of
the app. A mention outside a thread gets a hint, bob with no linked account gets the link,
and a question over the limit of the check (CLANKER_TEST_SLACK_ASKS_PER_HOUR, 3) gets the
time to wait. A change of the approval settings of tier T3 gets a request with Ask and no
decision button, and its rejection on the dashboard goes into its thread. The person
removes the link at the end, and the control plane restarts as the demo. No request goes
to the real Slack.
"""
import http.cookiejar
import json
import os
import pathlib
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

BASE = "http://127.0.0.1:7070"
IDP = "http://127.0.0.1:7190"
SLACK = "http://127.0.0.1:7191"
# TEAM is the workspace of the stand-in for Slack, as auth.test answers it.
TEAM = "T0ACME"
BOT_TOKEN = "xoxb-chat-check"
APP_TOKEN = "xapp-chat-check"
# ASK_LIMIT is the number of questions of a person in an hour in this check. The core takes
# the setting only with a stand-in for Slack on this machine; the product limit is 10.
ASK_LIMIT = 3
VARS = "platform/stacks/local/50-app/terraform.tfvars"
SIGN_IN = {
    "CLANKER_OIDC_ISSUER": IDP, "CLANKER_OIDC_CLIENT_ID": "clanker",
    "CLANKER_OIDC_CLIENT_SECRET": "check", "CLANKER_PUBLIC_URL": BASE,
    "CLANKER_ADMIN_EMAIL": "carol@example.com"}
CHAT = {
    "CLANKER_SLACK_BOT_TOKEN": BOT_TOKEN, "CLANKER_SLACK_APP_TOKEN": APP_TOKEN,
    "CLANKER_SLACK_CHANNEL": "C0CHECK", "CLANKER_SLACK_API_URL": SLACK + "/api",
    "CLANKER_TEST_SLACK_ASKS_PER_HOUR": str(ASK_LIMIT)}

failures = []


def control(method, path, body=None):
    """Call the control API of the stand-in for Slack."""
    data = json.dumps(body).encode() if body is not None else None
    request = urllib.request.Request(SLACK + "/control/" + path, method=method, data=data,
                                     headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=30) as response:
        return json.loads(response.read())


def to(method):
    """Return the calls of the app to a method of the Web API, or "response" for the
    response_url, in their order."""
    return [call for call in control("GET", "calls") if call["method"] == method]


def check(ok, text):
    print(("ok      " if ok else "FAILED  ") + text, flush=True)
    if not ok:
        failures.append(text)


def eventually(what, condition, limit=420):
    deadline = time.time() + limit
    while time.time() < deadline:
        if condition():
            return
        time.sleep(2)
    raise SystemExit(f"FAILED: {what} did not happen in {limit} s")


class Client:
    """A browser with its own cookies, or a program with a token."""

    def __init__(self, token=""):
        self.token = token
        self.opener = urllib.request.build_opener(
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def send(self, method, address, form=None, body=None, headers=None):
        headers = dict(headers or {})
        data = None
        if form is not None:
            data = urllib.parse.urlencode(form).encode()
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        request = urllib.request.Request(address, method=method, data=data, headers=headers)
        try:
            with self.opener.open(request, timeout=120) as response:
                return response.status, response.read().decode()
        except urllib.error.HTTPError as error:
            return error.code, error.read().decode()
        except urllib.error.URLError as error:
            # The control plane does not listen yet, or not any more.
            return 0, str(error.reason)

    def api(self, method, path, body=None):
        status, text = self.send(method, BASE + "/api/v1" + path, body=body)
        if status >= 300:
            raise SystemExit(f"FAILED: {method} {path} answered {status}: {text}")
        return json.loads(text)

    def sign_in(self, email):
        self.send("POST", f"{IDP}/person?email={email}&verified=true", form={})
        status, _ = self.send("GET", BASE + "/auth/login")
        if status != 200:
            raise SystemExit(f"FAILED: the sign-in of {email} answered {status}")
        return self


def stop_control_plane():
    """Stop only the control plane that runs in this checkout. The core of another checkout
    or of aws-emulator-check.sh has another working directory."""
    found = subprocess.run(["pgrep", "-f", "clanker up"], capture_output=True, text=True)
    for pid in found.stdout.split():
        cwd = subprocess.run(["lsof", "-a", "-d", "cwd", "-Fn", "-p", pid],
                             capture_output=True, text=True).stdout
        if "n" + os.getcwd() in cwd.splitlines():
            subprocess.run(["kill", pid], check=False)


def start_control_plane(extra):
    stop_control_plane()
    time.sleep(2)
    log = open(".clanker/up.log", "a")
    subprocess.Popen(["./bin/clanker", "up"], stdout=log, stderr=log, start_new_session=True,
                     env={**os.environ, **extra})
    eventually("the control plane answers", lambda: Client().send("GET", BASE + "/healthz")[0] == 200,
               limit=90)


def program_token(person):
    """Run the device flow as a program, approved by a signed-in person."""
    program = Client()
    code = json.loads(program.send("POST", BASE + "/auth/device/code", form={})[1])
    status, _ = person.send("POST", BASE + "/auth/device",
                            form={"user_code": code["user_code"], "decision": "approve"})
    if status != 200:
        raise SystemExit(f"FAILED: the approval of the device code answered {status}")
    answer = program.send("POST", BASE + "/auth/device/token",
                          form={"device_code": code["device_code"]})[1]
    return json.loads(answer)["access_token"]


def git(token, *args, cwd):
    subprocess.run(["git", "-c", "user.name=carol", "-c", "user.email=carol@example.com",
                    "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c",
                    f"http.extraHeader=Authorization: Bearer {token}", *args],
                   cwd=cwd, check=True, capture_output=True)


def push_change(work, token):
    """Push a branch propose/... that changes the number of api replicas, and return the
    branch and the title. The push opens the pull request and the work item."""
    git(token, "clone", "-q", BASE + "/git/platform-live.git", str(work), cwd=work.parent)
    branch = f"propose/chat-check-{int(time.time())}"
    git(token, "checkout", "-q", "-b", branch, cwd=work)
    path = work / VARS
    text = path.read_text()
    found = re.search(r"api_replicas(\s*)= (\d+)", text)
    replicas = 1 if found.group(2) == "2" else 2
    path.write_text(text.replace(found.group(0), f"api_replicas{found.group(1)}= {replicas}"))
    git(token, "commit", "-q", "-am", f"Run {replicas} api replicas", cwd=work)
    git(token, "push", "-q", "origin", branch, cwd=work)
    return branch, f"Run {replicas} api replicas"


def push_t3_settings(work, token):
    """Push a branch propose/... of the runbooks repository that lowers the approvers of tier
    T3 to one, which the tier rule t3-approvers-lowered makes T3. Return the branch."""
    git(token, "clone", "-q", BASE + "/git/runbooks.git", str(work), cwd=work.parent)
    branch = f"propose/chat-check-t3-{int(time.time())}"
    git(token, "checkout", "-q", "-b", branch, cwd=work)
    (work / "policy" / "approvals.json").write_text('{"t3_approvers": 1}\n')
    git(token, "commit", "-q", "-am", "Let one person approve tier T3", cwd=work)
    git(token, "push", "-q", "origin", branch, cwd=work)
    return branch


def buttons(message):
    values = {}
    for block in message.get("blocks", []):
        if block.get("type") == "actions":
            for element in block.get("elements", []):
                values[element.get("action_id")] = element.get("value")
    return values


def element(message, action_id):
    """Return the button of a message with this action ID, or {}."""
    for block in message.get("blocks", []):
        for item in block.get("elements", []) if block.get("type") == "actions" else []:
            if item.get("action_id") == action_id:
                return item
    return {}


def texts(message, kind, key):
    """Return the text of each field of the sections, or of each element of the context."""
    return [item.get("text", "") for block in message.get("blocks", [])
            if block.get("type") == kind for item in block.get(key, [])]


def acks(envelope_id):
    return sum(1 for ack in control("GET", "acks") if ack["envelope_id"] == envelope_id)


def send(payload, envelope_id=""):
    """Send an interactive envelope on the Socket Mode connection of the app, as Slack sends
    it. An envelope_id that was sent before sends a copy. Wait for the ack and return the
    envelope_id."""
    before = acks(envelope_id) if envelope_id else 0
    sent = control("POST", "envelope", {"type": "interactive", "payload": payload,
                                        "envelope_id": envelope_id})["envelope_id"]
    eventually("the ack of the envelope", lambda: acks(sent) > before, limit=30)
    return sent


def click(person, value, envelope_id="", action="clanker_approve", team=TEAM, trigger="",
          message=None):
    """Send a click on a button, Approve by default, and return the envelope_id. A click on
    Reject or Ask has a trigger_id, with which the app opens a form. message is the channel
    and the ts of the message of the button, which a click on Ask needs."""
    payload = {"type": "block_actions", "user": {"id": "U0" + person.upper(), "username": person},
               "team": {"id": team, "domain": "chat-check"},
               "response_url": SLACK + "/response",
               "actions": [{"type": "button", "action_id": action, "value": value}]}
    if trigger:
        payload["trigger_id"] = trigger
    if message:
        payload["container"] = {"type": "message", "channel_id": message[0],
                                "message_ts": message[1], "is_ephemeral": False}
    return send(payload, envelope_id)


def submit(person, view, decision, reason):
    """Send the form of Reject as the person filled it in, and return the payload of its
    ack, or None."""
    values = {"decision": {"decision": {"type": "radio_buttons",
                                        "selected_option": {"value": decision}}},
              "reason": {"reason": {"type": "plain_text_input", "value": reason}}}
    payload = {"type": "view_submission",
               "user": {"id": "U0" + person.upper(), "username": person},
               "team": {"id": TEAM, "domain": "chat-check"},
               "view": {"id": "V0CHECK", "type": "modal", "callback_id": view["callback_id"],
                        "private_metadata": view["private_metadata"],
                        "state": {"values": values}}}
    sent = send(payload)
    return next(ack.get("payload") for ack in control("GET", "acks")
                if ack["envelope_id"] == sent)


def answer_to_click(person, value, team=TEAM):
    """Click and return the private answer and the envelope_id of the click."""
    before = len(to("response"))
    envelope_id = click(person, value, team=team)
    eventually("the private answer", lambda: len(to("response")) > before, limit=60)
    return to("response")[before]["body"]["text"], envelope_id


def replies(ts):
    """Return the texts that the app posted in the thread of a message."""
    return [c["body"].get("text", "") for c in to("chat.postMessage")
            if c["body"].get("thread_ts") == ts]


def requests(item):
    """Return the posts of the requests for approval of a work item, with no reply."""
    return [c for c in to("chat.postMessage") if "thread_ts" not in c["body"]
            and buttons(c["body"]).get("clanker_open") == item]


def open_item(program, branch, title):
    """Return the work item of the pull request of a branch."""
    item = next(pull["work_item"] for pull in program.api("GET", "/forge/pulls")
                if pull["branch"] == branch and pull["state"] == "open")
    print(f"opened {item}: {title}", flush=True)
    return item


def check_request(posted, item, branch, commit):
    """Check the facts of a request of a tier T2 change and the dialog of Approve."""
    fields = "\n".join(texts(posted["body"], "section", "fields"))
    wanted = ["*Environment*\nlocal", "*Layer*\n50-app", "*Tier*\nT2",
              "*Destroys or replaces*\nNothing", "*Approvals*\n0 of 1",
              "*Proposed by*\nCarol Reyes", "*Branch*\n" + branch]
    check(all(want in fields for want in wanted),
          "the request has the facts of the page of the work item: " + fields.replace("\n", " "))
    footer = texts(posted["body"], "context", "elements")
    check(len(footer) == 3 and footer[0] == f"Commit `{commit[:10]}`"
          and footer[1].startswith("Binding `") and footer[2].startswith("Requested "),
          f"below the facts: the commit, the short binding and the time: {footer}")
    confirm = element(posted["body"], "clanker_approve").get("confirm", {})
    check(confirm.get("title", {}).get("text") == f"Approve {item}?"
          and confirm.get("text", {}).get("text") == "The plans destroy or replace nothing."
          and confirm.get("confirm", {}).get("text") == "Approve"
          and confirm.get("style") == "primary"
          and "confirm" not in element(posted["body"], "clanker_reject"),
          f"Approve has a dialog that repeats the destroys, Reject has none: {confirm}")


def run(work, channel="C0CHECK"):
    """Approve a tier T2 change in Slack. channel is the channel of the app."""
    carol = Client().sign_in("carol@example.com")
    program = Client(program_token(carol))
    branch, title = push_change(work, program.token)
    item = open_item(program, branch, title)

    def state():
        return program.api("GET", f"/work-items/{item}")["work_item"]

    eventually(f"{item} waits for approval", lambda: state()["state"] == "AwaitingApproval")
    check(state()["tier"] == "T2", f"{item} has tier T2 (it has {state()['tier']})")

    opened = to("apps.connections.open")
    check(len(opened) > 0 and all(call["token"] == APP_TOKEN for call in opened)
          and control("GET", "sockets")["open"] == 1,
          "the app opened one Socket Mode connection with the app-level token")
    status, _ = Client().send("POST", BASE + "/chat/slack/interactions", form={"payload": "{}"})
    check(status == 401, f"the old interactivity endpoint is closed: it answers {status}")

    eventually("the app posts the request for approval", lambda: len(requests(item)) > 0,
               limit=60)
    posted = requests(item)[-1]
    value = buttons(posted["body"]).get("clanker_approve", "")
    check(posted["token"] == BOT_TOKEN and posted["body"]["channel"] == channel,
          "the request went to the channel with the bot token")
    check(value.startswith(item + " ") and "clanker_reject" in buttons(posted["body"]),
          "the request has Approve and Reject with the work item and a binding")
    check_request(posted, item, branch, state()["commit"])

    text, _ = answer_to_click("alice", value)
    link = re.search(re.escape(BASE) + r"/auth/chat-link\?code=[A-Za-z0-9_-]+", text)
    check("Nothing was decided" in text and link is not None,
          "a click of an account with no link decides nothing and gets a link")
    check(state()["state"] == "AwaitingApproval", f"{item} still waits for approval")

    alice = Client().sign_in("alice@example.com")
    status, page = alice.send("GET", link.group(0))
    check(status == 200 and "U0ALICE" in page and "alice@example.com" in page,
          "the link page shows the chat account and the email address")
    code = urllib.parse.parse_qs(urllib.parse.urlparse(link.group(0)).query)["code"][0]
    status, page = alice.send("POST", BASE + "/auth/chat-link", form={"code": code},
                              headers={"Origin": BASE})
    check(status == 200 and "The account is linked" in page, "the person links the account")
    status, _ = alice.send("POST", BASE + "/auth/chat-link", form={"code": code},
                           headers={"Origin": BASE})
    check(status == 404, "the link code works once")

    text, _ = answer_to_click("alice", item + " " + "0" * 64)
    check("changed after this request" in text, "a click with another binding is refused")
    text, _ = answer_to_click("alice", value, team="T0OTHER")
    check("another Slack workspace" in text and "Nothing was decided" in text
          and state()["state"] == "AwaitingApproval",
          "a click from another workspace is refused and decides nothing: " + text)
    text, approval = answer_to_click("alice", value)
    check("is recorded: approve" in text, "the linked click is recorded: " + text)
    ts = posted["ts"]
    eventually("the approval in the thread of the request", lambda: len(replies(ts)) > 0,
               limit=60)
    check(replies(ts) == ["Approved by Alice Ng."], f"the thread of the request: {replies(ts)}")
    eventually(f"{item} ends", lambda: state()["state"] in {"Done", "Failed", "RolledBack"})
    check(state()["state"] == "Done", f"{item} ended in {state()['state']}")

    def closed():
        return [c for c in to("chat.update")
                if c["body"].get("ts") == ts and "clanker_approve" not in buttons(c["body"])]

    eventually("the app closes the request", lambda: len(closed()) > 0, limit=60)
    check("clanker_open" in buttons(closed()[-1]["body"])
          and buttons(closed()[-1]["body"]).get("clanker_ask") == item,
          "the request in the channel was replaced: no decision button, Ask and the link stay")

    events = program.api("GET", f"/events?work_item={item}&order=asc&limit=200")
    events = events["events"] if isinstance(events, dict) else events
    recorded = [e for e in events if e["type"] == "approval.recorded"]
    origin = (recorded[0].get("data") or {}).get("origin", {}) if recorded else {}
    check(len(recorded) == 1 and recorded[0]["actor"] == "alice" and origin.get("platform") == "slack"
          and origin.get("account") == "U0ALICE", f"one approval by alice with the Slack account: {origin}")
    refused = [e for e in events if e["type"] == "chat.refused"]
    check(len(refused) == 1 and refused[0]["actor"] == "chatops"
          and "another Slack workspace" in refused[0]["summary"],
          "the audit log has the refusal of the click from another workspace")

    # Slack sends an envelope again when it misses the ack. The copy gets its ack and is
    # dropped. A copy that ran would get the answer that the change does not wait.
    answers = len(to("response"))
    click("alice", value, envelope_id=approval)
    time.sleep(5)
    check(len(to("response")) == answers, "a click that Slack sends again gets its ack and no answer")
    check(program.api("GET", "/audit/verify").get("ok") is True, "the audit chain verifies")
    return program, alice


def unlink(person, account):
    """Remove the link of a chat account on the link page, so that the next check starts
    with no link."""
    status, page = person.send("POST", BASE + "/auth/chat-link", headers={"Origin": BASE},
                               form={"action": "unlink", "platform": "slack",
                                     "workspace": TEAM, "account": account})
    check(status == 200 and "The link is removed" in page,
          f"the person removes the link of {account} ({status})")


def reject_with_reason(work, program):
    """Reject a second tier T2 change through the form of Reject, as the linked alice."""
    branch, title = push_change(work, program.token)
    item = open_item(program, branch, title)

    def state():
        return program.api("GET", f"/work-items/{item}")["work_item"]["state"]

    eventually(f"{item} waits for approval", lambda: state() == "AwaitingApproval")
    eventually("the app posts the request for approval", lambda: len(requests(item)) > 0,
               limit=60)
    posted = requests(item)[-1]
    value = buttons(posted["body"]).get("clanker_reject", "")
    trigger = f"{int(time.time())}.1.chat-check"
    click("alice", value, action="clanker_reject", trigger=trigger)

    def opened():
        return [c for c in to("views.open") if c["body"].get("trigger_id") == trigger]

    eventually("the app opens the form of Reject", lambda: len(opened()) > 0, limit=30)
    view = opened()[-1]["body"]["view"]
    options = [o["value"] for block in view["blocks"] if block.get("block_id") == "decision"
               for o in block["element"]["options"]]
    check(opened()[-1]["token"] == BOT_TOKEN and view["callback_id"] == "clanker_reject"
          and options == ["reject", "request_changes"],
          f"Reject opens a form with Reject or Request changes: {options}")

    form = submit("alice", view, "reject", "   ")
    check((form or {}).get("response_action") == "errors" and "reason" in form.get("errors", {}),
          f"a form with no reason stays open with an error: {form}")
    time.sleep(3)
    check(state() == "AwaitingApproval", f"a form with no reason decides nothing ({state()})")

    form = submit("alice", view, "reject", "Not in this freeze.")
    check(form is None, f"a form with a reason closes: {form}")
    eventually(f"{item} is rejected", lambda: state() == "Rejected", limit=60)
    detail = program.api("GET", f"/work-items/{item}")
    comments = [a.get("comment") for a in detail.get("approvals", [])]
    check(comments == ["Not in this freeze."],
          f"the reason is the comment of the decision: {comments}")
    eventually("the rejection in the thread", lambda: len(replies(posted["ts"])) > 0, limit=60)
    check(replies(posted["ts"]) == ["Rejected by Alice Ng: Not in this freeze."],
          f"the thread of the request: {replies(posted['ts'])}")
    private = [c["body"] for c in to("chat.postEphemeral")]
    check(len(private) == 1 and private[0].get("user") == "U0ALICE"
          and "is recorded: reject" in private[0].get("text", ""),
          f"the answer goes to alice alone, as an ephemeral message: {private}")
    return item, posted["ts"]


def event(body):
    """Send an events_api envelope on the Socket Mode connection of the app and wait for
    its ack."""
    sent = control("POST", "event", body)
    eventually("the ack of the event", lambda: acks(sent["envelope_id"]) > 0, limit=30)
    return sent


def mention(person, place, thread, text):
    """Send a mention of the app by a person in the thread of a message, or in the channel
    when thread is empty."""
    return event({"type": "app_mention", "user": "U0" + person.upper(), "channel": place,
                  "thread_ts": thread, "text": text})


def ephemerals():
    return [c["body"] for c in to("chat.postEphemeral")]


def private_answer(action):
    """Run an action and return the ephemeral message that the app sends after it."""
    before = len(ephemerals())
    action()
    eventually("the private answer", lambda: len(ephemerals()) > before, limit=60)
    return ephemerals()[before]


def answer_in_thread(ts, n):
    """Wait until the reply number n in the thread of ts has its answer. Return the reply as
    the app posted it and the text that chat.update put in its place."""
    def reply():
        posts = [c for c in to("chat.postMessage") if c["body"].get("thread_ts") == ts]
        if len(posts) <= n:
            return None
        updates = [c["body"].get("text", "") for c in to("chat.update")
                   if c["body"].get("ts") == posts[n]["ts"]]
        return (posts[n]["body"].get("text", ""), updates[-1]) if updates else None

    eventually("the answer in the thread", lambda: reply() is not None, limit=120)
    return reply()


def submit_question(person, view, question):
    """Send the form of Ask with a question, and return the payload of its ack, or None."""
    values = {"question": {"question": {"type": "plain_text_input", "value": question}}}
    payload = {"type": "view_submission",
               "user": {"id": "U0" + person.upper(), "username": person},
               "team": {"id": TEAM, "domain": "chat-check"},
               "view": {"id": "V0ASK", "type": "modal", "callback_id": view["callback_id"],
                        "private_metadata": view["private_metadata"],
                        "state": {"values": values}}}
    sent = send(payload)
    return next(ack.get("payload") for ack in control("GET", "acks")
                if ack["envelope_id"] == sent)


def ask_form(item, place, ts):
    """Ask about a work item through the form of Ask of its request, as alice. Return the
    question."""
    trigger = f"{int(time.time())}.2.chat-check"
    click("alice", item, action="clanker_ask", trigger=trigger, message=(place, ts))

    def opened():
        return [c for c in to("views.open") if c["body"].get("trigger_id") == trigger]

    eventually("the app opens the form of Ask", lambda: len(opened()) > 0, limit=30)
    view = opened()[-1]["body"]["view"]
    check(view["callback_id"] == "clanker_ask"
          and view["private_metadata"] == f"{item} {place} {ts}",
          f"Ask opens a form for a question about {item}: {view['private_metadata']}")
    question = "Why was this change rejected?"
    form = submit_question("alice", view, question)
    check(form is None, f"a form with a question closes: {form}")
    return question


def check_asked(program, item, question):
    """Check the audit events of the questions of alice: the length of each question and its
    way, never the text of a question or of an answer."""
    events = program.api("GET", f"/events?work_item={item}&type_prefix=chat.asked&order=asc")
    events = events["events"] if isinstance(events, dict) else events
    check(len(events) == ASK_LIMIT and all(e["actor"] == "alice" for e in events)
          and [e["data"]["via"] for e in events] == ["form", "mention", "mention"]
          and events[0]["data"]["question_length"] == len(question)
          and not any("rejected?" in json.dumps(e) or "Rejected" in json.dumps(e)
                      for e in events),
          f"each question has a chat.asked event with no text: {[e['data'] for e in events]}")
    history = program.api("GET", f"/chat?work_item={item}")
    check(any(entry["body"] == question and entry["user"] == "alice" for entry in history),
          "the question and its answer are in the Ask of the page of the work item")


def ask_in_slack(program, item, ts):
    """Ask about a work item in the thread of its request."""
    posted = next(c for c in requests(item) if c["ts"] == ts)
    check(buttons(posted["body"]).get("clanker_ask") == item, "the request has Ask")
    place = next(c["body"]["channel"] for c in to("chat.postMessage")
                 if c["body"].get("thread_ts") == ts)
    first = len(replies(ts))

    question = ask_form(item, place, ts)
    lead = f"*Alice Ng asked:* {question}\n"
    posted_text, answer = answer_in_thread(ts, first)
    check(posted_text == lead + "_Working…_",
          f"the form posts Working into the thread at once: {posted_text!r}")
    check(answer.startswith(lead) and f"{item} " in answer and "Rejected" in answer,
          f"chat.update puts the answer from the records of {item} in its place: {answer!r}")

    mention("alice", place, ts, "What does this change do?")
    posted_text, answer = answer_in_thread(ts, first + 1)
    check(posted_text == "_Working…_" and f"{item} " in answer,
          f"a mention in the thread gets the answer there: {answer!r}")

    hint = private_answer(lambda: mention("alice", place, "", "What does this change do?"))
    check(hint.get("user") == "U0ALICE" and "thread_ts" not in hint
          and hint.get("text", "").startswith("Ask in the thread of a request of S.R.C."),
          f"a mention outside a thread gets a hint that only alice sees: {hint}")

    prompt = private_answer(lambda: mention("bob", place, ts, "Why?"))
    check(prompt.get("user") == "U0BOB" and "linked account only" in prompt.get("text", "")
          and "/auth/chat-link?code=" in prompt.get("text", ""),
          f"bob with no linked account gets the link: {prompt.get('text')}")
    before = len(to("response"))
    click("bob", item, action="clanker_ask", trigger=f"{int(time.time())}.3.chat-check",
          message=(place, ts))
    eventually("the answer to the click of bob", lambda: len(to("response")) > before, limit=60)
    text = to("response")[before]["body"]["text"]
    check("linked account only" in text, f"a click on Ask with no link gets the link: {text}")

    mention("alice", place, ts, "How long did it take?")
    answer_in_thread(ts, first + 2)
    over = private_answer(lambda: mention("alice", place, ts, "And one more?"))
    check(re.fullmatch(r"You asked 3 questions in the last hour, the most that S\.R\.C\. "
                       r"answers\. Ask again in \d+ minutes?\.", over.get("text", "")) is not None,
          f"a question over the limit gets the time to wait: {over.get('text')}")
    time.sleep(3)
    check(len(replies(ts)) == first + 3, "the question over the limit has no reply in the thread")
    check_asked(program, item, question)


def t3_request(work, program):
    """Check that a request of tier T3 has no decision button, then reject it as the admin."""
    branch = push_t3_settings(work, program.token)
    item = open_item(program, branch, "Let one person approve tier T3")

    def detail():
        return program.api("GET", f"/work-items/{item}")["work_item"]

    eventually(f"{item} waits for approval", lambda: detail()["state"] == "AwaitingApproval")
    check(detail()["tier"] == "T3", f"{item} has tier T3 (it has {detail()['tier']})")
    eventually("the app posts the request for approval", lambda: len(requests(item)) > 0,
               limit=60)
    posted = requests(item)[-1]
    actions = list(buttons(posted["body"]))
    check(actions == ["clanker_ask", "clanker_open"],
          f"the request of tier T3 has only Ask and Open in S.R.C.: {actions}")
    carol = Client().sign_in("carol@example.com")
    # The comment avoids the word "check": it is the client secret of the sign-in here, and
    # the thread shows it scrubbed.
    reason = "This run rejects its own change."
    carol.api("POST", f"/work-items/{item}/decision", {"decision": "reject", "comment": reason})
    eventually("the decision of the dashboard in the thread",
               lambda: len(replies(posted["ts"])) > 0, limit=60)
    check(replies(posted["ts"]) == [f"Rejected by Carol Reyes on the dashboard: {reason}"],
          f"the rejection on the dashboard goes into the thread: {replies(posted['ts'])}")


def main():
    work = pathlib.Path(sys.argv[1]).resolve()
    work.mkdir(parents=True, exist_ok=True)
    for name in ["fakeidp", "fakeslack"]:
        subprocess.run(["go", "build", "-o", str(work / name), "./scripts/verify/" + name],
                       check=True)
    provider = subprocess.Popen([str(work / "fakeidp"), "--addr", "127.0.0.1:7190"])
    slack = subprocess.Popen([str(work / "fakeslack"), "--addr", "127.0.0.1:7191",
                              "--bot-token", BOT_TOKEN, "--app-token", APP_TOKEN])
    try:
        start_control_plane({**SIGN_IN, **CHAT})
        program, alice = run(work / "clone")
        rejected, ts = reject_with_reason(work / "clone-reject", program)
        ask_in_slack(program, rejected, ts)
        t3_request(work / "clone-runbooks", program)
        unlink(alice, "U0ALICE")
    finally:
        provider.kill()
        slack.kill()
        start_control_plane({})
    print("RESULT:", "FAILED: " + "; ".join(failures) if failures else
          "a linked person approved one tier T2 change, rejected another with a reason and "
          "asked about it in its thread in the stand-in for Slack; a tier T3 request had no "
          "decision button, and its rejection on the dashboard went into its thread")
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
