"""Check the drift report and its three actions on a running local control plane (#394).

Usage: drift_check.py [--secret-pack NAME]

The control plane must run the local target with Paperboat, and it plans with real OpenTofu
on kind. CLANKER_URL names its address and CLANKER_ENV its environment (default local). The
script stands in for the tools of a security team: kubectl writes a label or a Secret with
the field manager of that tool, such as policy-engine, kyverno or external-secrets. No
policy engine and no operator is installed.

1. Reconcile: a label on the namespace of Paperboat is a difference that names its field
   manager. The approval of the drift check removes it.
2. Keep this change: the same label again. Keep opens a pull request; after its approval the
   label stays and the next check finds no difference.
3. Delegate: another label on two namespaces. The delegation is a pull request of tier T3.
   After it, the check ends Done with no reconciliation, and the report says "owned by".
4. With --secret-pack: the Secret <name>-inputs of an installed pack with an input is
   delegated to external-secrets. The plan destroys the Secret that the platform made, a
   kubectl write puts the Secret of the other tool in its place, and the next checks find
   no drift, also after the other tool changes its data.

The approvals go through the API as the demo users, as in month.py. At the end the script
verifies the audit chain.
"""

import argparse
import json
import os
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from typing import Any

ROOT = os.environ.get("CLANKER_URL", "http://127.0.0.1:7070")
BASE = ROOT + "/api/v1"
ENV = os.environ.get("CLANKER_ENV", "local")
TERMINAL = frozenset({"Done", "Failed", "RolledBack", "Rejected", "Superseded"})
POLL_SECONDS = 5
CHANGE_SECONDS = 900
APP_NAMESPACE = "paperboat"
GATEWAY_NAMESPACE = "clanker-gateway"
KEPT_KEY = "policy.example.com/owner"
DELEGATED_KEY = "compliance.example.com/scan"


class CheckError(Exception):
    """A check of the drift report did not pass."""


def call(method: str, path: str, body: Any = None, user: str = "carol") -> Any:
    """Send one request to the API and return the decoded answer."""
    request = urllib.request.Request(
        BASE + path,
        method=method,
        headers={"X-Clanker-User": user, "Content-Type": "application/json"},
        data=json.dumps(body).encode() if body is not None else None,
    )
    try:
        with urllib.request.urlopen(request, timeout=120) as response:
            return json.load(response)
    except urllib.error.HTTPError as error:
        detail = error.read().decode()
        raise CheckError(f"{method} {path} answered {error.code}: {detail}") from error


class Cluster:
    """The kind cluster of the environment, through its own kubeconfig file."""

    def __init__(self) -> None:
        done = subprocess.run(
            ["kind", "get", "kubeconfig", "--name", f"clanker-{ENV}"],
            capture_output=True,
            text=True,
            check=False,
        )
        if done.returncode != 0:
            raise CheckError(f"kind has no cluster clanker-{ENV}: {done.stderr.strip()}")
        handle, self.path = tempfile.mkstemp(prefix="drift-check-", suffix=".kubeconfig")
        with os.fdopen(handle, "w") as config:
            config.write(done.stdout)

    def run(self, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
        done = subprocess.run(
            ["kubectl", "--kubeconfig", self.path, *args],
            capture_output=True,
            text=True,
            check=False,
        )
        if check and done.returncode != 0:
            raise CheckError(f"kubectl {' '.join(args)} failed: {done.stderr.strip()}")
        return done

    def label(self, namespace: str, key: str, value: str, manager: str) -> None:
        self.run(
            "label",
            "namespace",
            namespace,
            f"{key}={value}",
            "--overwrite",
            f"--field-manager={manager}",
        )
        print(f"  {manager} set the label {key}={value} on namespace {namespace}", flush=True)

    def labels(self, namespace: str) -> dict[str, str]:
        done = self.run("get", "namespace", namespace, "-o", "jsonpath={.metadata.labels}")
        return json.loads(done.stdout or "{}")

    def close(self) -> None:
        os.unlink(self.path)


def first_approver() -> str:
    """Return the user who approves first: the person from the wizard, or the demo user."""
    return call("GET", "/auth").get("default_user") or "alice"


def approve(detail: dict[str, Any]) -> None:
    """Approve a waiting work item as the demo approvers, as many as its tier needs."""
    item = detail["work_item"]
    approved = set(detail.get("valid_approvers") or [])
    needed = detail["approvers_required"] - len(approved)
    for user in (first_approver(), "bob"):
        if needed <= 0:
            return
        if user in approved:
            continue
        answer = call(
            "POST",
            f"/work-items/{item['id']}/decision",
            {"decision": "approve", "comment": "drift check"},
            user=user,
        )
        print(
            f"  approve {item['id']} ({item['tier']}) as {user}: {answer.get('state')}", flush=True
        )
        needed -= 1


def drive(work_item: str) -> dict[str, Any]:
    """Approve the work item whenever it waits, and return its detail at an end state."""
    deadline = time.time() + CHANGE_SECONDS
    while time.time() < deadline:
        detail = call("GET", f"/work-items/{work_item}")
        item = detail["work_item"]
        if item["state"] in TERMINAL:
            print(
                f"  {work_item} [{item['kind']}] {item['tier']} {item['tier_rule']} -> "
                f"{item['state']}: {item['title']}",
                flush=True,
            )
            return detail
        if item["state"] == "AwaitingApproval":
            approve(detail)
        time.sleep(POLL_SECONDS)
    raise CheckError(f"{work_item} is not at an end state after {CHANGE_SECONDS} s")


def wait_for_decision(work_item: str) -> dict[str, Any]:
    """Return the detail of a work item once it waits for approval or ended."""
    deadline = time.time() + CHANGE_SECONDS
    while time.time() < deadline:
        detail = call("GET", f"/work-items/{work_item}")
        state = detail["work_item"]["state"]
        if state == "AwaitingApproval" or state in TERMINAL:
            return detail
        time.sleep(POLL_SECONDS)
    raise CheckError(f"{work_item} waits for nothing after {CHANGE_SECONDS} s")


def drift_check() -> dict[str, Any]:
    """Run a drift check now and return its detail with its report."""
    work_item = call("POST", f"/environments/{ENV}/drift-check", {}, user=first_approver())[
        "work_item"
    ]
    deadline = time.time() + CHANGE_SECONDS
    while time.time() < deadline:
        detail = wait_for_decision(work_item)
        if "drift" in detail:
            report = detail["drift"]["report"]
            item = detail["work_item"]
            print(
                f"  drift check {work_item}: {item['state']} {item['tier']}, "
                f"{len(report['unexpected'])} differences, {len(report['delegated'])} "
                f"owned by another tool",
                flush=True,
            )
            for note in report.get("notes") or []:
                print(f"    note: {note}", flush=True)
            return detail
        time.sleep(POLL_SECONDS)
    raise CheckError(f"the drift check {work_item} wrote no report")


def find(lines: list[dict[str, Any]], field: str, key: str, name: str) -> dict[str, Any]:
    """Return the line of the report with the field and key on the object name."""
    for line in lines:
        if line["field"] == field and line.get("key", "") == key and line.get("name") == name:
            return line
    raise CheckError(f"the report has no {field} {key} on {name}: {json.dumps(lines)}")


def expect(condition: bool, text: str) -> None:
    if not condition:
        raise CheckError(text)
    print(f"  ok: {text}", flush=True)


def check_clean() -> None:
    """The environment matches the code before the checks."""
    print("== a drift check before any change", flush=True)
    detail = drift_check()
    expect(
        detail["work_item"]["state"] == "Done" and not detail["drift"]["report"]["unexpected"],
        "the first drift check finds no difference and ends Done",
    )


def label_difference(cluster: Cluster) -> dict[str, Any]:
    """Set the label that a policy adds, run a check and return its waiting detail."""
    cluster.label(APP_NAMESPACE, KEPT_KEY, "payments", "policy-engine")
    detail = drift_check()
    expect(
        detail["work_item"]["state"] == "AwaitingApproval", "the drift check waits for a decision"
    )
    line = find(detail["drift"]["report"]["unexpected"], "label", KEPT_KEY, APP_NAMESPACE)
    expect(
        line.get("environment") == "payments" and not line.get("code"),
        "the report shows the value in the environment and none in the code",
    )
    expect(
        "policy-engine" in (line.get("changed_by") or []),
        "the report names the field manager policy-engine",
    )
    expect(bool(line.get("keepable")), "the label can be kept")
    return detail


def check_reconcile(cluster: Cluster) -> None:
    print("== 1. an unexpected label is reconciled", flush=True)
    detail = label_difference(cluster)
    done = drive(detail["work_item"]["id"])
    expect(done["work_item"]["state"] == "Done", "the reconciliation ends Done")
    expect(KEPT_KEY not in cluster.labels(APP_NAMESPACE), "the label is gone")
    expect(drift_check()["work_item"]["state"] == "Done", "the next check finds no drift")


def check_keep(cluster: Cluster) -> None:
    print("== 2. the same label is kept through a pull request", flush=True)
    detail = label_difference(cluster)
    check_id = detail["work_item"]["id"]
    line = find(detail["drift"]["report"]["unexpected"], "label", KEPT_KEY, APP_NAMESPACE)
    answer = call(
        "POST",
        f"/environments/{ENV}/drift/keep",
        {
            "work_item": check_id,
            "differences": [line["id"]],
            "reason": "The policy of the security team needs the owner label",
        },
        user=first_approver(),
    )
    print(f"  Keep this change opened {answer['work_item']}", flush=True)
    expect(
        call("GET", f"/work-items/{check_id}")["work_item"]["state"] == "Rejected",
        "the reconciliation ends rejected",
    )
    kept = drive(answer["work_item"])
    item = kept["work_item"]
    expect(
        item["state"] == "Done" and item["kind"] == "drift-keep" and item["tier"] == "T2",
        "the kept change is a pull request of tier T2 that ends Done",
    )
    expect(cluster.labels(APP_NAMESPACE).get(KEPT_KEY) == "payments", "the label stays")
    after = drift_check()
    expect(
        after["work_item"]["state"] == "Done" and not after["drift"]["report"]["unexpected"],
        "the next check finds no difference: the code has the label",
    )


def check_delegate(cluster: Cluster) -> None:
    print("== 3. another label is delegated to kyverno", flush=True)
    for namespace in (APP_NAMESPACE, GATEWAY_NAMESPACE):
        cluster.label(namespace, DELEGATED_KEY, "passed", "kyverno")
    detail = drift_check()
    find(detail["drift"]["report"]["unexpected"], "label", DELEGATED_KEY, GATEWAY_NAMESPACE)
    answer = call(
        "POST",
        f"/environments/{ENV}/drift/delegations",
        {
            "owner": "kyverno",
            "reason": "Kyverno adds the scan label to each namespace",
            "labels": [DELEGATED_KEY],
            "annotations": [],
            "secrets": [],
            "drift": detail["work_item"]["id"],
        },
        user=first_approver(),
    )
    delegation = drive(answer["work_item"])["work_item"]
    expect(
        delegation["state"] == "Done"
        and delegation["tier"] == "T3"
        and delegation["tier_rule"] == "delegation-change",
        "the delegation is a pull request of tier T3 that ends Done",
    )
    after = drift_check()
    report = after["drift"]["report"]
    expect(
        after["work_item"]["state"] == "Done"
        and after["work_item"]["tier"] == "T0"
        and not report["unexpected"],
        "the check opens no reconciliation",
    )
    for namespace in (APP_NAMESPACE, GATEWAY_NAMESPACE):
        line = find(report["delegated"], "label", DELEGATED_KEY, namespace)
        expect(
            line["owner"] == "kyverno" and "kyverno" in (line.get("changed_by") or []),
            f"the report says the label of {namespace} is owned by kyverno",
        )
        expect(
            cluster.labels(namespace).get(DELEGATED_KEY) == "passed",
            f"the label of {namespace} stays",
        )
    approvers = after["drift"]["approvers"].get(delegation["id"]) or []
    expect(len(approvers) == 2, f"the report names the approvers {approvers}")


def check_secret(cluster: Cluster, name: str) -> None:
    print(f"== 4. the Secret {name}-inputs comes from external-secrets", flush=True)
    secret = f"{name}-inputs"
    answer = call(
        "POST",
        f"/environments/{ENV}/drift/delegations",
        {
            "owner": "external-secrets",
            "reason": "The token comes from the vault",
            "labels": [],
            "annotations": [],
            "secrets": [f"{name}/{secret}"],
        },
        user=first_approver(),
    )
    waiting = wait_for_decision(answer["work_item"])
    destroys = [
        r["address"]
        for p in waiting.get("plans") or []
        if not p["superseded"]
        for r in p["facts"]["resources"]
        if r["action"] == "destroy"
    ]
    expect(
        any(a.endswith("kubernetes_secret_v1.inputs[0]") for a in destroys),
        f"the plan destroys the Secret that the platform made: {destroys}",
    )
    expect(drive(answer["work_item"])["work_item"]["state"] == "Done", "the delegation ends Done")
    gone = cluster.run("get", "secret", secret, "-n", name, check=False)
    expect(gone.returncode != 0 and "NotFound" in gone.stderr, "the Secret is gone")
    cluster.run(
        "create",
        "secret",
        "generic",
        secret,
        "-n",
        name,
        "--from-literal=token=from-the-vault",
        "--field-manager=external-secrets",
    )
    for step in ("after the other tool wrote it", "after the other tool changed it"):
        after = drift_check()
        report = after["drift"]["report"]
        expect(
            after["work_item"]["state"] == "Done" and not report["unexpected"], f"no drift {step}"
        )
        line = find(report["delegated"], "secret", "", secret)
        expect(
            line["owner"] == "external-secrets"
            and line["environment"] == "present"
            and "external-secrets" in (line.get("changed_by") or []),
            "the report says the Secret is owned by external-secrets",
        )
        cluster.run(
            "patch",
            "secret",
            secret,
            "-n",
            name,
            "--field-manager=external-secrets",
            "-p",
            '{"stringData":{"token":"rotated"}}',
        )


def check_rules(with_secret: bool) -> None:
    print("== the rules of the environment", flush=True)
    rules = call("GET", f"/environments/{ENV}/drift")["rules"]
    kinds = sorted(rule["kind"] for rule in rules)
    want = ["delegate", "delegate", "keep"] if with_secret else ["delegate", "keep"]
    expect(kinds == want, f"main has the entries {kinds}")
    expect(all(rule["approvers"] for rule in rules), "each entry has its approvers")
    chain = call("GET", "/audit/verify")
    expect(bool(chain.get("ok")), f"the audit chain verifies: {chain}")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--secret-pack",
        default="",
        help="an installed pack with an input, for the Secret by reference",
    )
    args = parser.parse_args()
    cluster = Cluster()
    try:
        check_clean()
        check_reconcile(cluster)
        check_keep(cluster)
        check_delegate(cluster)
        if args.secret_pack:
            check_secret(cluster, args.secret_pack)
        check_rules(bool(args.secret_pack))
    except CheckError as error:
        print(f"FAILED: {error}")
        print("RESULT: the drift check did not pass")
        return 1
    finally:
        cluster.close()
    print(
        "RESULT: reconcile, keep and delegate each worked, and nothing owned by another "
        "tool showed as drift"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
