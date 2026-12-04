#!/usr/bin/env python3
"""Check the MCP server of a core of the local target that has the sign-in on (docs/MCP.md).

The check is an MCP client of the revision 2026-07-28, with the tokens of scope mcp of carol
(admin) and dave (viewer). It checks the path of the issues #427 and #433:
  - a request with no token is refused;
  - the API and the repositories refuse a token of scope mcp, with its scope;
  - the client lists the tools and what waits;
  - with no work item of tier T3 that waits, carol proposes to add the pack nginx;
  - the client reads the plan of the work item of tier T3;
  - when carol asked for it through MCP, her approval through MCP is refused with the page
    of the dashboard, and the work item records the refusal (#432); else her approval
    through MCP counts and names the client;
  - the first deployment gets the approvals that it still needs in the dashboard: alice's,
    and carol's when her approval through MCP did not count; carol rejects another work
    item through MCP;
  - a run of the T1 runbook restart-component under a standing approval runs to Done;
  - dave cannot start the run; a revoked token is refused;
  - the audit log names the client and the chain verifies.

Usage: scripts/verify/mcp_check.py <base URL of the core> <URL of the fake identity provider>
For example: mcp_check.py http://127.0.0.1:7480 http://127.0.0.1:7490

The core runs with CLANKER_OIDC_ISSUER set to the fake identity provider, carol is its admin,
and alice an approver. The last line is "RESULT: every check of the MCP server passed".
"""

import base64
import http.cookiejar
import json
import sys
import time
import urllib.error
import urllib.request

REVISION = "2026-07-28"
CLIENT = {"name": "mcp_check", "version": "1"}


class Person:
    """A person who signs in to the dashboard with a browser, and their MCP token."""

    def __init__(self, base, idp, name):
        self.base, self.name = base, name
        jar = http.cookiejar.CookieJar()
        self.browser = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
        post(idp + f"/person?email={name}@example.com&verified=true", None)
        try:
            self.browser.open(base + "/auth/login", timeout=30)
        except urllib.error.HTTPError as error:
            # The core of a check may serve no dashboard: the last page answers 404.
            if error.code != 404:
                raise
        made = self.api("POST", "/tokens", {"name": "mcp_check", "scope": "mcp", "days": 1})
        self.token, self.secret = made["token"], made["secret"]
        self.calls = 0

    def api(self, method, path, body=None):
        """Calls the API of the dashboard with the session of the browser."""
        request = urllib.request.Request(
            self.base + "/api/v1" + path,
            method=method,
            data=None if body is None else json.dumps(body).encode(),
            headers={"Content-Type": "application/json"},
        )
        with self.browser.open(request, timeout=60) as answer:
            return json.load(answer)

    def mcp(self, method, params, secret=None):
        """Sends one MCP request and returns the HTTP status and the JSON-RPC message."""
        self.calls += 1
        params = dict(
            params,
            _meta={
                "io.modelcontextprotocol/protocolVersion": REVISION,
                "io.modelcontextprotocol/clientInfo": CLIENT,
                "io.modelcontextprotocol/clientCapabilities": {},
            },
        )
        headers = {
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
            "MCP-Protocol-Version": REVISION,
            "Mcp-Method": method,
        }
        if "name" in params:
            headers["Mcp-Name"] = params["name"]
        if secret != "":
            headers["Authorization"] = "Bearer " + (secret or self.secret)
        body = {"jsonrpc": "2.0", "id": self.calls, "method": method, "params": params}
        return send(self.base + "/mcp", body, headers)

    def tool(self, name, arguments=None):
        """Calls a tool and returns (refused, text) of its result."""
        status, message = self.mcp("tools/call", {"name": name, "arguments": arguments or {}})
        if status != 200 or "result" not in message:
            raise RuntimeError(f"{name}: {status} {message}")
        result = message["result"]
        return result.get("isError", False), result["content"][0]["text"]

    def data(self, name, arguments=None):
        """Calls a tool that must answer, and returns its data."""
        refused, text = self.tool(name, arguments)
        if refused:
            raise RuntimeError(f"{name} refused: {text}")
        return unwrap(text)


def post(url, body):
    request = urllib.request.Request(
        url, method="POST", data=None if body is None else json.dumps(body).encode()
    )
    with urllib.request.urlopen(request, timeout=30) as answer:
        return answer.read()


def send(url, body, headers):
    """Posts a JSON-RPC message and reads the answer, as JSON or as server-sent events."""
    request = urllib.request.Request(
        url, method="POST", data=json.dumps(body).encode(), headers=headers
    )
    try:
        with urllib.request.urlopen(request, timeout=120) as answer:
            text, status = answer.read().decode(), answer.status
    except urllib.error.HTTPError as error:
        return error.code, {"error": error.read().decode()}
    for line in text.splitlines():
        if line.startswith("data: "):
            return status, json.loads(line[len("data: ") :])
    return status, json.loads(text)


def unwrap(text):
    """Returns the JSON inside the tags that mark the data of a result."""
    head, _, rest = text.partition("<untrusted-data>\n")
    body, _, tail = rest.partition("\n</untrusted-data>")
    if not head or tail or "untrusted-data>" in body:
        raise RuntimeError("the result is not data inside one pair of tags: " + text[:300])
    return json.loads(body)


class Check:
    def __init__(self):
        self.failures = 0

    def expect(self, ok, what):
        print(("ok: " if ok else "FAILED: ") + what)
        if not ok:
            self.failures += 1


def wait_state(person, work_item, states, seconds):
    """Waits until the work item is in one of the states, and returns its state."""
    state = ""
    for _ in range(seconds // 5):
        state = person.data("get_work_item", {"id": work_item})["work_item"]["state"]
        if state in states:
            return state
        time.sleep(5)
    return state


def status_of(url, authorization):
    """Sends a GET request with the header Authorization and returns the status and the body."""
    request = urllib.request.Request(url, headers={"Authorization": authorization})
    try:
        with urllib.request.urlopen(request, timeout=30) as answer:
            return answer.status, answer.read().decode()
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode()


def check_scope(check, dave):
    """Checks that the API and the repositories refuse the token of scope mcp, and record the
    refusal."""
    password = base64.b64encode(f"x:{dave.secret}".encode()).decode()
    for path, authorization in (
        ("/api/v1/me", "Bearer " + dave.secret),
        ("/git/platform-live.git/info/refs?service=git-upload-pack", "Basic " + password),
    ):
        status, text = status_of(dave.base + path, authorization)
        check.expect(
            status == 403 and "has the scope mcp" in text,
            f"the token of scope mcp is refused on {path} ({status})",
        )
    refused = dave.api("GET", "/events?types=token.refused&limit=10")
    check.expect(
        any(e["data"].get("token") == dave.token["id"] for e in refused),
        "the audit log records the refusals of the token",
    )


def check_reading(check, dave):
    """Checks the tools that read, and returns the work items that wait."""
    status, _ = dave.mcp("tools/list", {}, secret="")
    check.expect(status == 401, f"a request with no token is refused ({status})")
    status, listed = dave.mcp("tools/list", {})
    names = {tool["name"] for tool in listed.get("result", {}).get("tools", [])}
    check.expect(
        status == 200 and {"get_overview", "get_plan", "run_runbook", "decide_work_item"} <= names,
        f"the client lists {len(names)} tools",
    )
    overview = dave.data("get_overview")
    waiting = overview["waiting"]
    check.expect(
        True,
        "the overview lists what waits: "
        + (", ".join(f"{w['id']} {w['tier']}" for w in waiting) or "nothing"),
    )
    return overview["environments"][0]["name"], waiting


def waiting_t3(check, carol, env, waiting):
    """Returns a work item of tier T3 that waits. With none, carol proposes to add the pack
    nginx through MCP, which opens one."""
    t3 = next((w for w in waiting if w["tier"] == "T3"), None)
    if t3 is not None:
        return t3
    added = carol.data("add_pack", {"env": env, "name": "nginx"})
    state = wait_state(carol, added["id"], {"AwaitingApproval", "Failed"}, 900)
    check.expect(
        state == "AwaitingApproval",
        f"the addition {added['id']} of nginx through MCP waits ({state})",
    )
    return carol.data("get_work_item", {"id": added["id"]})["work_item"]


def check_plan(check, dave, work_item):
    """Checks that the client reads the plan of the first layer of a work item."""
    plans = dave.data("get_work_item", {"id": work_item})["plans"]
    plan = dave.data("get_plan", {"work_item": work_item, "layer": plans[0]["layer"]})
    check.expect(
        len(plan.get("plan_sha256", "")) == 64,
        f"the plan of {work_item} {plans[0]['layer']} is read",
    )


def check_reject(check, carol, work_item):
    """Checks that a rejection through MCP ends the work item and names the client."""
    wi = carol.data(
        "decide_work_item",
        {"work_item": work_item, "decision": "reject", "comment": "the MCP check rejects it"},
    )
    events = carol.api("GET", f"/events?work_item={work_item}&types=approval.recorded")
    named = any(e["data"].get("origin", {}).get("client") == CLIENT["name"] for e in events)
    check.expect(
        wi["state"] == "Rejected" and named,
        f"{work_item} is {wi['state']} through MCP and names the client",
    )


def asked_through_mcp(carol, work_item):
    """Reports whether carol asked for the work item through MCP, as it records it."""
    events = carol.api("GET", f"/events?work_item={work_item}&types=workitem.created")
    via = events[0]["data"].get("requested_via", {}) if events else {}
    return via.get("platform") == "mcp" and via.get("person") == "carol"


def check_approval(check, carol, work_item):
    """Checks an approval of carol through MCP: refused with the page of the dashboard for
    work that she asked for through MCP, else counted with the client. Returns whether it
    counted."""
    asked = asked_through_mcp(carol, work_item)
    refused, text = carol.tool("decide_work_item", {"work_item": work_item, "decision": "approve"})
    if asked:
        check.expect(
            refused and "you asked for" in text and f"/work/{work_item}" in text,
            f"an approval of {work_item}, which carol asked for through MCP, is refused: {text}",
        )
        events = carol.api("GET", f"/events?work_item={work_item}&types=approval.refused")
        check.expect(
            any(e["data"].get("via") == "mcp" for e in events),
            f"{work_item} records the refused approval",
        )
        return False
    events = carol.api("GET", f"/events?work_item={work_item}&types=approval.recorded")
    check.expect(
        not refused and any(e["data"].get("client") == CLIENT["name"] for e in events),
        f"the approval of {work_item} by carol through MCP counts and names the client",
    )
    return True


def deploy(check, carol, alice, work_item, counted):
    """Approves the first deployment in the dashboard, as alice and, when her approval through
    MCP did not count, as carol, and waits for its end."""
    for person in (alice,) if counted else (carol, alice):
        person.api("POST", f"/work-items/{work_item}/decision", {"decision": "approve"})
    state = wait_state(carol, work_item, {"Done", "Failed", "RolledBack"}, 1800)
    check.expect(state == "Done", f"the first deployment {work_item} ends {state}")


def check_runbook(check, carol, dave, env):
    """Checks a run of a T1 runbook under a standing approval, and a refused run."""
    carol.api("POST", "/runbooks/paperboat/restart-component/standing-approval")
    arguments = {
        "pack": "paperboat",
        "name": "restart-component",
        "env": env,
        "params": {"component": "api"},
    }
    run = carol.data("run_runbook", arguments)
    check.expect(run["state"] == "Approved", f"the T1 run {run['id']} starts at once")
    state = wait_state(carol, run["id"], {"Done", "Failed"}, 600)
    check.expect(state == "Done", f"the T1 run {run['id']} ends {state}")
    refused, text = dave.tool("run_runbook", arguments)
    check.expect(refused and "403" in text, f"dave cannot start the run: {text}")


def main():
    base, idp = sys.argv[1].rstrip("/"), sys.argv[2].rstrip("/")
    check = Check()
    carol, alice, dave = (Person(base, idp, name) for name in ("carol", "alice", "dave"))
    check_scope(check, dave)
    env, waiting = check_reading(check, dave)
    t3 = waiting_t3(check, carol, env, waiting)
    check_plan(check, dave, t3["id"])
    counted = check_approval(check, carol, t3["id"])
    if t3["kind"] == "blank-slate":
        deploy(check, carol, alice, t3["id"], counted)
    else:
        check_reject(check, carol, t3["id"])
    check_runbook(check, carol, dave, env)
    dave.api("DELETE", f"/tokens/{dave.token['id']}")
    status, _ = dave.mcp("tools/list", {})
    check.expect(status == 401, f"the revoked token of dave is refused ({status})")
    calls = carol.data("list_events", {"type_prefix": "mcp.", "limit": 500})
    check.expect(
        any(e["data"].get("client") == CLIENT["name"] for e in calls),
        f"the audit log records {len(calls)} calls with their client",
    )
    check.expect(carol.data("verify_audit_chain")["ok"], "the audit chain verifies")
    if check.failures:
        print(f"RESULT: {check.failures} checks of the MCP server failed")
        sys.exit(1)
    print("RESULT: every check of the MCP server passed")


if __name__ == "__main__":
    main()
