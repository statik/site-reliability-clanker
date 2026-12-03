import { waitNote } from "@/api/decision";
import type { DecisionAction } from "@/api/decision";
import type { Approval, Outcome, Role, WorkItemDetail } from "@/api/types";
import { stateLabel } from "@/components/status";
import { formatTime } from "@/lib/time";

/** The states in which the core still plans a work item. */
export const PLANNING_STATES = ["Detected", "Drafting", "Planned"];

/** The states in which a work item moves on by itself, so its page loads it on a timer. */
export const MOVING_STATES = [...PLANNING_STATES, "Approved", "Applying", "Verifying"];

const ALL_ACTIONS: DecisionAction[] = ["approve", "schedule", "request_changes", "reject"];

/** A run of a runbook has no change to request: a person approves or rejects it. */
const RUNBOOK_ACTIONS: DecisionAction[] = ["approve", "schedule", "reject"];

/** Reports whether a work item is a run of a runbook, of kind runbook:<name>. */
function isRunbook(item: WorkItemDetail["work_item"]): boolean {
  return item.kind.startsWith("runbook:");
}

const RUNBOOKS_LINK = { to: "/runbooks", label: "Open the runbooks" };

/** The roles that may open a debug session, as the server checks them. */
export const DEBUG_ROLES: Role[] = ["approver", "admin"];

export interface Note {
  title: string;
  subtitle: string;
}

/**
 * How the decision section shows its form, with the comment, the window and the buttons:
 * hidden when nobody can decide any more, disabled when a decision is still to come but this
 * person cannot make it now, and open when the buttons in `open` are on.
 */
export type DecisionForm = "hidden" | "disabled" | "open";

/** The decisions that a person can make now, and why the other buttons are off. */
export interface DecisionGate {
  open: DecisionAction[];
  form: DecisionForm;
  note: Note | null;
}

function sentence(text: string): string {
  return `${text.charAt(0).toUpperCase()}${text.slice(1)}.`;
}

/**
 * Reports whether the core still plans the work item. A work item without layers, such as
 * an incident or a debug session, has no plan: it is in Detected or Drafting while it runs.
 */
function planning(detail: WorkItemDetail): boolean {
  const item = detail.work_item;
  return PLANNING_STATES.includes(item.state) && (item.layers ?? []).length > 0;
}

/** Says what the plan of a work item did so far, from its saved plans and its jobs. */
export function planProgress(detail: WorkItemDetail): string {
  const item = detail.work_item;
  const layers = [...new Set((detail.plans ?? []).filter((plan) => !plan.superseded)
    .map((plan) => plan.layer))];
  const saved = layers.length === 0 ? "No plan is saved yet."
    : `Plans saved for ${layers.join(", ")}.`;
  const running = (detail.jobs ?? []).find((job) => job.kind === "plan" && job.ended_at === "");
  if (running !== undefined) {
    return `${saved} Job ${running.id} plans ${running.layer} now.`;
  }
  if (item.state === "Planned") {
    return `${saved} The explanation and the review for the approvers are being written.`;
  }
  return `${saved} No plan job runs right now: a plan waits while other work on ${item.env} ` +
    "plans or applies.";
}

/** The states after the approval and before the end of the apply and the verification. */
const APPROVED_STATES = ["Approved", "Scheduled", "Applying", "Verifying"];

/** What an approved work item does now, or did, for each state that follows the approval. */
const AFTER_APPROVAL: Record<string, string> = {
  Approved: "It applies now.",
  Applying: "It applies now.",
  Verifying: "It was applied. The verification runs now.",
  Done: "It was applied and verified.",
};

function join(...sentences: string[]): string {
  return sentences.filter((text) => text !== "").join(" ");
}

/** Ends a clause with the reason when there is one, and with one full stop. */
function because(clause: string, reason: string): string {
  const shown = reason.trim().replace(/\.+$/, "");
  return shown === "" ? `${clause}.` : `${clause}: ${shown}.`;
}

/** What an approval covers: the commit and the hash of each plan. */
function coverage(approval: Approval): string {
  const hashes = Object.entries(approval.plan_hashes ?? {})
    .toSorted(([left], [right]) => left.localeCompare(right));
  return JSON.stringify([approval.commit, hashes]);
}

/**
 * Lists the people whose approval let the work item go on: the approvers of the commit and the
 * plans that the newest approval covers. The field valid_approvers cannot tell this after the
 * approval, because a layer that is planned at apply time adds a plan that no approval covers.
 */
export function approvedBy(approvals: Approval[]): string[] {
  const approved = approvals.filter((approval) => approval.decision === "approve");
  const newest = approved.at(-1);
  if (newest === undefined) {
    return [];
  }
  const covered = approved.filter((approval) => coverage(approval) === coverage(newest));
  return [...new Set(covered.map((approval) => approval.approver))];
}

/** Reports whether the work item went on to its apply after the approval of its current plan. */
function approvedToApply(detail: WorkItemDetail): boolean {
  const from = detail.outcome.from;
  switch (detail.work_item.state) {
    case "Approved":
    case "Scheduled":
    case "Applying":
    case "Verifying":
    case "RolledBack":
      return true;
    case "Done":
      return !PLANNING_STATES.includes(from);
    case "Failed":
      return APPROVED_STATES.includes(from);
    case "Rejected":
      return from === "Scheduled";
    default:
      return false;
  }
}

/**
 * The approvers that the decision section shows: the people who approved the work item when it
 * went on to its apply, and else the approvers of its current plan.
 */
export function shownApprovers(detail: WorkItemDetail): string[] {
  return approvedToApply(detail) ? approvedBy(detail.approvals ?? [])
    : detail.valid_approvers ?? [];
}

/**
 * Says what the applies of a work item that stopped left in the environment. An apply can stop
 * after some layers, when a later layer needs a new plan and a new approval.
 */
function appliedText(detail: WorkItemDetail): string {
  const applies = (detail.jobs ?? []).filter((job) => job.kind === "apply");
  if (applies.length === 0) {
    return "Nothing was applied.";
  }
  return applies.some((job) => job.status === "succeeded")
    ? "The layers that were applied before stay applied." : "";
}

function approvedText(detail: WorkItemDetail): string {
  const names = approvedBy(detail.approvals ?? []);
  return names.length === 0 ? "" : `Approved by ${names.join(", ")}.`;
}

/** The person who made the last decision of this kind, with the comment. */
function lastDecision(detail: WorkItemDetail, decision: string): { by: string; comment: string } {
  const found = (detail.approvals ?? []).filter((approval) => approval.decision === decision)
    .at(-1);
  return found === undefined ? { by: detail.outcome.by, comment: detail.outcome.reason }
    : { by: found.approver, comment: found.comment };
}

function failedText(outcome: Outcome): string {
  const during = outcome.from === "" ? "" : ` during ${stateLabel(outcome.from)}`;
  return because(`It failed${during}`, outcome.reason);
}

/** Says how a work item that stopped can go on. */
function againText(detail: WorkItemDetail): string {
  if (detail.links.retried_by !== "") {
    return `It runs again as ${detail.links.retried_by}.`;
  }
  if (detail.run_again.possible) {
    return "To try again, use Run again at the top of the page.";
  }
  return detail.verify_again.possible ? "To check it again, use Verify again at the top of " +
    "the page." : "The top of the page says what to do next.";
}

function failedNote(detail: WorkItemDetail): Note {
  const from = detail.outcome.from;
  const failed = failedText(detail.outcome);
  if (APPROVED_STATES.includes(from)) {
    return { title: "This work item was approved, then it failed.",
      subtitle: join(approvedText(detail), failed, againText(detail)) };
  }
  const title = PLANNING_STATES.includes(from) ? "The plan failed. No decision is possible."
    : "This work item failed before a decision. No decision is possible.";
  return { title, subtitle: join(failed, againText(detail)) };
}

function rejectedNote(detail: WorkItemDetail): Note {
  const { by, comment } = lastDecision(detail, "reject");
  const rejected = because(by === "" ? "Rejected" : `Rejected by ${by}`, comment);
  if (detail.outcome.from === "Scheduled") {
    return { title: "This work item was approved, then rejected.",
      subtitle: join(approvedText(detail), rejected, "The apply did not start.",
        appliedText(detail)) };
  }
  return { title: "This work item was rejected.",
    subtitle: join(rejected, appliedText(detail)) };
}

function changesNote(detail: WorkItemDetail): Note {
  const { by, comment } = lastDecision(detail, "request_changes");
  return { title: "Changes were requested.",
    subtitle: join(because(by === "" ? "Requested" : `Requested by ${by}`, comment),
      appliedText(detail), againText(detail)) };
}

/** A rollback runs under the approval of the change that it rolls back. */
function rollbackNote(detail: WorkItemDetail): Note {
  const item = detail.work_item;
  const now = item.state === "Failed"
    ? join(failedText(detail.outcome), "The top of the page says what to do next.")
    : AFTER_APPROVAL[item.state] ?? "";
  return { title: "This rollback needs no new approval.",
    subtitle: join(`The approval of ${item.rollback_of} covers it.`, now) };
}

/** Says what happened to a work item with layers after the decision, for each state. */
function afterDecisionNote(detail: WorkItemDetail): Note {
  const state = detail.work_item.state;
  switch (state) {
    case "Approved":
    case "Applying":
    case "Verifying":
      return { title: "This work item has been approved.",
        subtitle: join(approvedText(detail), AFTER_APPROVAL[state] ?? "") };
    case "Done":
      if (PLANNING_STATES.includes(detail.outcome.from)) {
        return { title: "This work item needed no approval.",
          subtitle: "Its plans change nothing, so nothing was applied." };
      }
      return { title: "This work item has been approved.",
        subtitle: join(approvedText(detail), AFTER_APPROVAL[state] ?? "") };
    case "Failed":
      return failedNote(detail);
    case "RolledBack":
      return { title: "This work item was approved, then rolled back.",
        subtitle: join(approvedText(detail), "It was applied, but the verification failed. " +
          "The change was rolled back.", againText(detail)) };
    case "Rejected":
      return rejectedNote(detail);
    case "ChangesRequested":
      return changesNote(detail);
    case "Superseded":
      return { title: "This work item was superseded.",
        subtitle: supersededUpdate(detail)
          ? `${supersededBy(detail)} brings a newer release of the platform code, with the ` +
            "changes of this one. Nothing is left to decide."
          : `${supersededBy(detail)} ended Done later, and its verification checked the ` +
            "whole environment. Nothing is left to decide." };
    default:
      return { title: `State: ${stateLabel(state)}.`,
        subtitle: "No decision is possible in this state." };
  }
}

/** Says what happened to a work item that nobody can decide on now. */
function closedNote(detail: WorkItemDetail): Note {
  const item = detail.work_item;
  if (item.state === "NeedsHuman") {
    return { title: "This incident does not need approval.",
      subtitle: "A person decides its next step with the actions at the top of the page." };
  }
  if (isRunbook(item)) {
    return runbookNote(detail);
  }
  if ((item.layers ?? []).length === 0) {
    return { title: "This work item does not need approval.",
      subtitle: "It changes no layer of the environment, so there is nothing to decide." };
  }
  return item.rollback_of === "" ? afterDecisionNote(detail) : rollbackNote(detail);
}

/** What a run of a runbook does now, or did, for each state after its approval. */
const RUNBOOK_AFTER: Record<string, string> = {
  Approved: "It runs now.",
  Applying: "It runs now.",
  Done: "It ran.",
  Failed: "Then it failed.",
};

/**
 * Says who approved a run of a runbook: a standing approval, or the decision of approvers. A
 * rejected run says who rejected it.
 */
function runbookNote(detail: WorkItemDetail): Note {
  const item = detail.work_item;
  if (item.state === "Rejected") {
    return rejectedNote(detail);
  }
  const after = RUNBOOK_AFTER[item.state] ?? "";
  if (item.tier_rule === "standing-approval") {
    return { title: "A standing approval covers this run.",
      subtitle: join(item.summary, "Nobody needs to decide.", after) };
  }
  return { title: "This run was approved.", subtitle: join(approvedText(detail), after) };
}

/**
 * Says which decision buttons are on. They are on only while the work item waits for
 * approval, and Reject also while it waits for its window. A viewer gets none. While the plan
 * runs, or for a viewer, the form shows with its buttons off. When nobody can decide any more,
 * the form is hidden and the note says what happened to the work item and who decided.
 *
 * @param role The role of the person, or undefined while the users are not loaded.
 * @param name The name of the person, to tell the person who asked for a run of a runbook.
 */
export function decisionGate(detail: WorkItemDetail, role: Role | undefined,
  name?: string): DecisionGate {
  const item = detail.work_item;
  if (planning(detail)) {
    return { open: [], form: "disabled", note: { title: "The plan is still running.",
      subtitle: `${planProgress(detail)} The buttons turn on when the work item waits for ` +
        "approval. The page follows it by itself." } };
  }
  const waiting = isRunbook(item) ? RUNBOOK_ACTIONS : ALL_ACTIONS;
  const open: DecisionAction[] = item.state === "AwaitingApproval" ? waiting
    : item.state === "Scheduled" ? ["reject"] : [];
  if (open.length === 0) {
    return { open, form: "hidden", note: closedNote(detail) };
  }
  if (role === "viewer") {
    return { open: [], form: "disabled", note: { title: "You are signed in as a viewer.",
      subtitle: "Only an approver or an admin can decide. The server refuses a viewer." } };
  }
  if (isRunbook(item) && item.state === "AwaitingApproval") {
    return runDecision(detail, open, name);
  }
  if (detail.author !== undefined && item.state === "AwaitingApproval") {
    return changeDecision(detail, open, name);
  }
  if (item.state === "Scheduled") {
    return { open, form: "open", note: { title: sentence(waitNote(item)),
      subtitle: join(approvedText(detail) || "The change is approved.", "To cancel the " +
        "apply, an approver or an admin can reject it. The other decisions are off.") } };
  }
  return { open, form: "open", note: null };
}

/** Says who asked for a run of a runbook and who may approve it. */
function requesterText(detail: WorkItemDetail): string {
  const requester = detail.requester;
  if (requester === undefined) {
    return "";
  }
  return requester.may_approve
    ? `${requester.name} asked for it. The approval settings let one person approve alone, ` +
      `so ${requester.name} may approve it too.`
    : `${requester.name} asked for it, so another approver decides. ${requester.name} can ` +
      "still reject it.";
}

/**
 * The decision of a run of a runbook: approve or reject, and no change to request. The person
 * who asked for it may only reject it, unless the approval settings let one person approve
 * alone.
 */
function runDecision(detail: WorkItemDetail, open: DecisionAction[],
  name: string | undefined): DecisionGate {
  const requester = detail.requester;
  if (requester !== undefined && requester.name === name && !requester.may_approve) {
    return { open: ["reject"], form: "open", note: { title: "You asked for this run.",
      subtitle: "The approval settings need another person to approve it. Ask another " +
        "approver or an admin to decide on this page. You can still reject it." } };
  }
  return { open, form: "open", note: { title: "This run waits for a decision.",
    subtitle: join(requesterText(detail), "Approve it to run the runbook with the inputs in " +
      "section 1, or reject it. A run has no change to request.") } };
}

/**
 * The decision on a change that a person proposed with a push. At tier T3 the author may only
 * reject it, unless the approval settings let one person approve alone.
 */
function changeDecision(detail: WorkItemDetail, open: DecisionAction[],
  name: string | undefined): DecisionGate {
  const author = detail.author;
  if (author === undefined) {
    return { open, form: "open", note: null };
  }
  const branch = detail.pull?.branch ?? "a branch";
  if (author.name === name && !author.may_approve) {
    return { open: ["reject"], form: "open", note: { title: "You proposed this change.",
      subtitle: "A change of tier T3 needs other people to approve it. Ask other approvers " +
        "or an admin to decide on this page. You can still reject it." } };
  }
  return { open, form: "open", note: { title: `${author.name} proposed this change with a ` +
    `push to ${branch}.`,
  subtitle: author.may_approve ? `${author.name} may approve it too.`
    : `A change of tier T3 needs other people than ${author.name} to approve it. ` +
      `${author.name} can still reject it.` } };
}

/** Lists the people whose approval was for an older plan of the work item and no longer counts. */
export function outdatedApprovers(valid: string[], approvals: Approval[]): string[] {
  const names = approvals.filter((approval) => approval.decision === "approve")
    .map((approval) => approval.approver)
    .filter((name) => !valid.includes(name));
  return [...new Set(names)].toSorted();
}

export type NextAction = "run-again" | "verify-again" | "debug-session";

/** What the top of the work item page says: what happened, and what a person can do next. */
export interface NextStep {
  kind: "info" | "success" | "warning" | "error";
  title: string;
  /** What happened: who or what made the last change, and why. */
  happened: string;
  /** What the person can do next, in words. */
  next: string;
  /** A page to open next. */
  link?: { to: string; label: string };
  /** The action that the page offers. */
  action?: NextAction;
  /** A second action that the page offers next to the first one. */
  alternative?: NextAction;
  /** The page offers the actions of an incident that needs a human. */
  incident?: boolean;
}

/** Says who or what made the last change of state of a work item, when, and why. */
export function outcomeText(outcome: Outcome): string {
  const by = outcome.by === "" ? "" : ` by ${outcome.by}`;
  const during = outcome.from === "" ? "" : `, during ${stateLabel(outcome.from)}`;
  const reason = outcome.reason === "" ? "." : `: ${outcome.reason}`;
  return `${stateLabel(outcome.state)}${by} at ${formatTime(outcome.at)}${during}${reason}`;
}

function workLink(id: string): { to: string; label: string } {
  return { to: `/work/${id}`, label: `Open ${id}` };
}

const DEBUG_NEXT = "Open a debug session to find the cause. It reads the environment and " +
  "changes nothing.";

/** The next step of a work item of a kind that does not run again. */
function otherKindStep(detail: WorkItemDetail): Partial<NextStep> | null {
  const kind = detail.work_item.kind;
  if (kind.startsWith("runbook:")) {
    return { next: sentence(detail.run_again.reason ?? "this run cannot run again"),
      link: RUNBOOKS_LINK };
  }
  if (kind === "debug-session") {
    return { next: "Open a new debug session.", action: "debug-session" };
  }
  return null;
}

const VERIFY_NEXT = "Every layer was applied. Verify again checks the application again, " +
  "without a new plan or apply. When it passes, this work item is done. To find the cause " +
  "first, open a debug session. It reads the environment and changes nothing.";

/**
 * The next step of a work item that failed during its verification and cannot be verified
 * again now: a debug session, and the work item that stands in the way.
 */
function verifyFailedStep(detail: WorkItemDetail, reason: string): Partial<NextStep> {
  const { links, verify_again: verify } = detail;
  const blocker = links.rolled_back_by === "" ? verify.blocker : links.rolled_back_by;
  const why = verify.blocker === undefined ? "" : sentence(verify.reason ?? "");
  return { next: join(reason, why), action: "debug-session",
    ...(blocker === undefined ? {} : { link: workLink(blocker) }) };
}

const LAYERS_AGAIN = "Run again opens a new work item for the same layers, with a new plan " +
  "and a new approval. This work item stays as it is.";

const RUNBOOK_AGAIN = "Run again starts the runbook again with the same inputs on the same " +
  "environment: at once under a standing approval, or after a new decision. This work item " +
  "stays as it is.";

/** The next step of a work item that failed or has changes requested. */
function stoppedStep(detail: WorkItemDetail): Partial<NextStep> {
  const { links, run_again: again, verify_again: verify, outcome } = detail;
  if (links.retried_by !== "") {
    return { next: `It runs again as ${links.retried_by}.`, link: workLink(links.retried_by) };
  }
  if (again.possible) {
    return { next: isRunbook(detail.work_item) ? RUNBOOK_AGAIN : LAYERS_AGAIN,
      action: "run-again" };
  }
  if (verify.possible) {
    return { next: VERIFY_NEXT, action: "verify-again", alternative: "debug-session" };
  }
  const other = otherKindStep(detail);
  if (other !== null) {
    return other;
  }
  const reason = sentence(again.reason ?? "nothing can continue this work item");
  if (outcome.from === "Verifying") {
    return verifyFailedStep(detail, reason);
  }
  return again.blocker === undefined ? { next: reason }
    : { next: reason, link: workLink(again.blocker) };
}

/** Nothing in the core leaves the state ChangesRequested: a person makes the change. */
function changesStep(detail: WorkItemDetail): NextStep {
  const step = stoppedStep(detail);
  const first = step.action === "run-again" ? "Nothing in the core makes the change. Make it " +
    "on main or on the branch of the pull request, then run this again. " : "";
  return { kind: "warning", title: "Changes requested.", happened: outcomeText(detail.outcome),
    ...step, next: `${first}${step.next ?? ""}` };
}

function approvalStep(detail: WorkItemDetail): NextStep {
  const valid = detail.valid_approvers ?? [];
  const outdated = outdatedApprovers(valid, detail.approvals ?? []);
  const older = outdated.length === 0 ? "" : ` The approval of ${outdated.join(", ")} was for ` +
    "an older plan and no longer counts.";
  return { kind: "info", title: "This work item waits for approval.",
    happened: `${valid.length} of ${detail.approvers_required} approvers.${older}`,
    next: "An approver or an admin decides in section 9." };
}

/** The later work item that superseded this one, or "later work" when it is not known. */
function supersededBy(detail: WorkItemDetail): string {
  return detail.links.superseded_by === "" ? "Later work" : detail.links.superseded_by;
}

/** The states of a work item before its apply. */
const UNAPPLIED_STATES = [...PLANNING_STATES, "AwaitingApproval", "ChangesRequested",
  "Approved", "Scheduled"];

/**
 * Reports whether a superseded work item is an update of the platform code that a newer
 * update replaced before its apply. The other superseded work item had failed.
 */
function supersededUpdate(detail: WorkItemDetail): boolean {
  return UNAPPLIED_STATES.includes(detail.outcome.from);
}

/** The reason of the last failure of a work item, from its events, or "". */
function failureReason(detail: WorkItemDetail): string {
  const failure = (detail.events ?? []).findLast((event) =>
    event.type === "workitem.state_changed" && event.data?.["to"] === "Failed");
  const reason = failure?.data?.["reason"];
  return typeof reason === "string" ? reason : "";
}

/**
 * A failed work item whose layers later work applied and verified: its failure needs no
 * attention. Or an update of the platform code that a newer update replaced before its
 * apply: nothing of it was applied. The page links the later work.
 */
function supersededStep(detail: WorkItemDetail): NextStep {
  const by = detail.links.superseded_by;
  const next = supersededUpdate(detail)
    ? "Nothing of this work item was applied, and its pull request is closed. The newer " +
      "work item brings its changes. Nothing more to do here."
    : join(because("This work item failed before", failureReason(detail)),
      "Its failure needs no attention. Nothing more to do.");
  return { kind: "info", title: `Superseded by ${by === "" ? "later work" : by}.`,
    happened: sentence(detail.outcome.reason.replace(/\.+$/, "")), next,
    ...(by === "" ? {} : { link: workLink(by) }) };
}

/**
 * The reason of the failed verification when the core refused the rollback that would follow
 * it, or undefined. The refusal is the reason of the last change to Failed, so a later Verify
 * again that failed is not taken for it.
 */
function refusedRollbackCause(detail: WorkItemDetail): string | undefined {
  const { outcome } = detail;
  const refusal = (detail.events ?? []).findLast((event) => event.type === "rollback.refused");
  if (refusal === undefined || outcome.from !== "Verifying" ||
    refusal.data?.["reason"] !== outcome.reason) {
    return undefined;
  }
  const cause = refusal.data?.["verify_reason"];
  return typeof cause === "string" ? cause : "";
}

/** A failed work item: what failed, and how it can go on. */
function failedStep(detail: WorkItemDetail): NextStep {
  const happened = outcomeText(detail.outcome);
  const step: NextStep = { kind: "error", title: "This work item failed.", happened, next: "",
    ...stoppedStep(detail) };
  const cause = refusedRollbackCause(detail);
  if (cause === undefined) {
    return step;
  }
  return { ...step, title: "The verification failed. The change was not rolled back.",
    happened: join(because("The verification failed", cause), happened) };
}

/** An incident that the investigator could not mitigate waits for a person to decide. */
function needsHumanStep(detail: WorkItemDetail): NextStep {
  return { kind: "warning", title: "This incident needs a human decision.",
    happened: outcomeText(detail.outcome),
    next: "Resolve it with a note when nothing more is needed. Or run a routine runbook, " +
      "open a debug session to look closer, or ask the Author to propose a change. Each step " +
      "is recorded here, and the incident waits until a person resolves it.",
    incident: true };
}

/** Says what a work item does while it moves on by itself. */
function movingTitle(item: WorkItemDetail["work_item"]): string {
  if (isRunbook(item)) {
    return "The runbook runs.";
  }
  if (item.state === "Verifying") {
    return "The change is being verified.";
  }
  if (item.state === "Applying" || item.state === "Approved") {
    return "The change is being applied.";
  }
  if (item.kind === "incident") {
    return "The investigator works on this incident.";
  }
  return item.kind === "debug-session" ? "The debug session runs." : "This work item runs.";
}

function movingStep(detail: WorkItemDetail): NextStep {
  const running = (detail.jobs ?? []).find((job) => job.ended_at === "");
  const job = running === undefined ? "" : `Job ${running.id} runs ${running.kind}` +
    `${running.layer === "" ? "" : ` of ${running.layer}`} now.`;
  return { kind: "info", title: movingTitle(detail.work_item), happened: job,
    next: "The page follows it by itself." };
}

function closedStep(detail: WorkItemDetail): NextStep {
  const { work_item: item, outcome, links } = detail;
  const happened = outcomeText(outcome);
  if (item.state === "Done") {
    return { kind: "success", title: "Done.", happened, next: "Nothing more to do." };
  }
  if (item.state === "RolledBack") {
    return { kind: "warning", title: "The verification failed and the change was rolled back.",
      happened, next: `The environment runs the code from before the change. ${DEBUG_NEXT}`,
      action: "debug-session",
      ...(links.rolled_back_by === "" ? {} : { link: workLink(links.rolled_back_by) }) };
  }
  if (item.kind === "blank-slate") {
    return { kind: "info", title: "Rejected.", happened, next: "Nothing runs. To deploy this " +
      "environment later, start a new deployment on the Overview.",
    link: { to: "/", label: "Open the Overview" } };
  }
  if (isRunbook(item)) {
    return { kind: "info", title: "Rejected.", happened,
      next: "Nothing runs. To run it later, start it again on the Runbooks page.",
      link: RUNBOOKS_LINK };
  }
  return { kind: "info", title: "Rejected.", happened,
    next: "Nothing runs. To make this change, open a new pull request." };
}

/** Says what happened to a work item and what a person can do next, for each state. */
export function nextStep(detail: WorkItemDetail): NextStep {
  const item = detail.work_item;
  if (planning(detail)) {
    return { kind: "info", title: "The plan is still running.", happened: planProgress(detail),
      next: "The decision opens when the work item waits for approval." };
  }
  switch (item.state) {
    case "AwaitingApproval":
      return approvalStep(detail);
    case "Scheduled":
      return { kind: "info", title: "Approved. It waits for its time.",
        happened: sentence(waitNote(item)),
        next: "It applies by itself then. To cancel, reject it in section 9." };
    case "Failed":
      return failedStep(detail);
    case "ChangesRequested":
      return changesStep(detail);
    case "NeedsHuman":
      return needsHumanStep(detail);
    case "Superseded":
      return supersededStep(detail);
    case "Done":
    case "RolledBack":
    case "Rejected":
      return closedStep(detail);
    default:
      return movingStep(detail);
  }
}
