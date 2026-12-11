import Foundation

/// Where the apply of one layer stands, read from the audit events.
enum LayerStatus: Sendable, Equatable {
  case waiting, grantIssued, applying, applied, failed

  var label: String {
    switch self {
    case .waiting: "Waiting"
    case .grantIssued: "Permission granted"
    case .applying: "Applying"
    case .applied: "Applied"
    case .failed: "Failed"
    }
  }

  var symbol: String {
    switch self {
    case .waiting: "circle.dotted"
    case .grantIssued: "key.fill"
    case .applying: "gearshape.2.fill"
    case .applied: "checkmark.circle.fill"
    case .failed: "xmark.octagon.fill"
    }
  }

  var tone: Tone {
    switch self {
    case .waiting: .neutral
    case .grantIssued, .applying: .active
    case .applied: .good
    case .failed: .bad
    }
  }
}

/// The state of the short-lived permission of one layer.
enum GrantStatus: Sendable, Equatable {
  case none
  case issued(id: String, expires: String)
  case revoked(id: String)
  case revokeFailed(id: String)

  var text: String {
    switch self {
    case .none: "No permission issued yet"
    case .issued(let id, let expires):
      "Grant \(id) is active until \(Timestamps.display(expires))"
    case .revoked(let id): "Grant \(id) ended; the credential is gone"
    case .revokeFailed(let id): "Grant \(id) could NOT be revoked"
    }
  }

  var symbol: String {
    switch self {
    case .none: "key.slash"
    case .issued: "key.fill"
    case .revoked: "lock.fill"
    case .revokeFailed: "exclamationmark.lock.fill"
    }
  }
}

struct LayerProgress: Identifiable, Equatable, Sendable {
  let layer: String
  var status = LayerStatus.waiting
  var grant = GrantStatus.none
  var note = ""
  var jobID: Int?

  var id: String { layer }
}

enum VerificationResult: Sendable, Equatable {
  case pending
  case passed(checks: [String])
  case failed(reason: String, checks: [String])
}

/// One row of the run log: a state change, a grant, an apply step or the verification.
struct ProgressStep: Identifiable, Equatable, Sendable {
  let id: Int
  let time: String
  let symbol: String
  let tone: Tone
  let title: String
  let detail: String
}

/// The progress of the latest apply of a work item. It is a pure function of the audit
/// events, so the same code shows a live apply and one that finished weeks ago.
struct ApplyProgress: Equatable, Sendable {
  var layers: [LayerProgress] = []
  var verification = VerificationResult.pending
  var steps: [ProgressStep] = []
  /// What was refused and why, as a sentence: the apply by the runner, a plan by the plan
  /// guard, or the rollback by the control plane. Empty when nothing was refused.
  var refusal = ""
  var hasStarted = false

  private static let stepTypes: Set<String> = [
    "approval.recorded", "workitem.state_changed", "workitem.superseded", "grant.issued",
    "grant.revoked", "grant.revoke_failed", "grant.expired", "credential.issued",
    "credential.left_to_expire", "plan.created", "plan.failed", "plan.refused",
    "plan.within_envelope", "apply.started", "apply.succeeded", "apply.failed",
    "apply.refused", "apply.error", "pr.merged", "verify.requested", "verify.passed",
    "verify.failed", "verify.error", "rollback.authorized", "rollback.failed",
    "rollback.refused",
  ]

  private static let refusalTypes: Set<String> = [
    "apply.refused", "apply.error", "plan.refused", "rollback.refused",
  ]

  init(workItem: WorkItem, events: [AuditEvent]) {
    let ordered = events.sorted { $0.seq < $1.seq }
    let start = ordered.lastIndex { Self.startsRun($0) }
    guard let start else {
      // The plan guard refuses a plan before any apply, and the work item fails.
      layers = workItem.layers.map { LayerProgress(layer: $0) }
      if let refused = ordered.last(where: { $0.type == "plan.refused" }) {
        refusal = Self.refusal(of: refused)
      }
      return
    }
    hasStarted = true
    // The decision that released the apply comes just before the state change to Applying.
    let releaseIndex = ordered[..<start].lastIndex { $0.type == "approval.recorded" } ?? start
    let run = Array(ordered[releaseIndex...])
    var byLayer: [String: LayerProgress] = [:]
    for event in run where Self.stepTypes.contains(event.type) {
      Self.apply(event, to: &byLayer)
      note(event)
      steps.append(Self.step(for: event))
    }
    var order = workItem.layers
    for layer in byLayer.keys.sorted() where !order.contains(layer) {
      order.append(layer)
    }
    layers = order.map { byLayer[$0] ?? LayerProgress(layer: $0) }
  }

  private static func startsRun(_ event: AuditEvent) -> Bool {
    event.type == "workitem.state_changed" && event.string("to") == "Applying"
  }

  private mutating func note(_ event: AuditEvent) {
    if Self.refusalTypes.contains(event.type) {
      refusal = Self.refusal(of: event)
      return
    }
    switch event.type {
    case "verify.requested":
      // Verify again checks once more, without a new apply.
      verification = .pending
      refusal = ""
    case "verify.passed":
      verification = .passed(checks: event.data["checks"]?.stringArray ?? [])
    case "verify.failed":
      verification = .failed(
        reason: event.string("reason"), checks: event.data["checks"]?.stringArray ?? [])
    default:
      break
    }
  }

  /// The sentence that says what was refused, or what stopped, and why.
  static func refusal(of event: AuditEvent) -> String {
    switch event.type {
    case "apply.refused":
      "The runner refused the apply: \(event.string("reason"))"
    case "rollback.refused":
      "The control plane did not roll back the change: \(event.string("reason"))"
    default:
      sentenceCase(event.summary)
    }
  }

  private static func apply(_ event: AuditEvent, to layers: inout [String: LayerProgress]) {
    guard !event.layer.isEmpty else { return }
    var progress = layers[event.layer] ?? LayerProgress(layer: event.layer)
    let grantID = event.string("grant")
    switch event.type {
    case "grant.issued":
      progress.status = .grantIssued
      progress.grant = .issued(id: grantID, expires: event.string("expires"))
    case "apply.started":
      progress.status = .applying
      progress.note = event.string("credential")
    case "grant.revoked", "grant.expired":
      progress.grant = .revoked(id: grantID)
    case "grant.revoke_failed":
      if case .issued(let id, _) = progress.grant { progress.grant = .revokeFailed(id: id) }
    case "apply.succeeded":
      progress.status = .applied
      progress.jobID = event.data["job"]?.intValue
    case "apply.failed", "plan.failed", "plan.refused":
      // A layer without an approved plan is planned during the apply, and that plan can
      // fail or be refused.
      progress.status = .failed
      progress.note =
        event.type == "plan.refused" ? sentenceCase(event.summary) : event.string("error")
      progress.jobID = event.data["job"]?.intValue
    default:
      break
    }
    layers[event.layer] = progress
  }

  static func step(for event: AuditEvent) -> ProgressStep {
    let look = appearance(of: event)
    return ProgressStep(
      id: event.seq, time: event.ts, symbol: look.symbol, tone: look.tone,
      title: title(of: event), detail: detail(of: event))
  }

  private static func title(of event: AuditEvent) -> String {
    switch event.type {
    case "workitem.state_changed":
      let from = WorkState(name: event.string("from")).label
      let to = WorkState(name: event.string("to")).label
      return "\(from) → \(to)"
    case "approval.recorded":
      return "Decision by \(event.actor): \(event.string("decision").replacing("_", with: " "))"
    default:
      return sentenceCase(event.summary)
    }
  }

  private static func detail(of event: AuditEvent) -> String {
    switch event.type {
    case "workitem.state_changed": event.string("reason")
    case "approval.recorded": event.string("comment")
    case "apply.started": event.string("credential")
    case "apply.failed", "plan.failed": event.string("error")
    case "rollback.refused": "Verification: \(event.string("verify_reason"))"
    case "verify.passed", "verify.failed":
      (event.data["checks"]?.stringArray ?? []).joined(separator: "\n")
    default: ""
    }
  }

  /// The symbol and the tone of an event in a run log or a timeline.
  static func appearance(of event: AuditEvent) -> EventLook {
    if event.type == "workitem.state_changed" {
      let state = WorkState(name: event.string("to"))
      return EventLook(symbol: state.symbol, tone: state.tone)
    }
    return EventLook.of(type: event.type)
  }
}

/// A summary of the core can start with a lower-case letter, as an error text does.
private func sentenceCase(_ text: String) -> String {
  text.prefix(1).uppercased() + text.dropFirst()
}

/// How an event type reads on screen: an icon and a tone.
struct EventLook: Equatable, Sendable {
  let symbol: String
  let tone: Tone

  /// The look of an event type. A type that this app does not know is bad when its name
  /// says that something failed or was refused, and neutral otherwise.
  static func of(type: String) -> EventLook {
    if let look = known[type] { return look }
    let bad = [".failed", "_failed", ".refused", ".error"].contains { type.hasSuffix($0) }
    return bad ? failed : EventLook(symbol: "circle", tone: .neutral)
  }

  private static let failed = EventLook(symbol: "xmark.octagon.fill", tone: .bad)
  private static let refused = EventLook(symbol: "hand.raised.slash.fill", tone: .bad)
  private static let passed = EventLook(symbol: "checkmark.circle.fill", tone: .good)
  private static let issued = EventLook(symbol: "key.fill", tone: .active)
  private static let ended = EventLook(symbol: "lock.fill", tone: .neutral)
  private static let pull = EventLook(symbol: "arrow.triangle.pull", tone: .neutral)
  private static let run = EventLook(symbol: "play.circle", tone: .active)
  private static let agent = EventLook(symbol: "text.bubble", tone: .neutral)
  private static let simulator = EventLook(symbol: "wand.and.stars", tone: .neutral)

  /// The event types of docs/API.md and the other types that the core records.
  static let known: [String: EventLook] = [
    "workitem.created": EventLook(symbol: "plus.circle", tone: .neutral),
    "workitem.run_again": EventLook(symbol: "arrow.clockwise.circle", tone: .active),
    "workitem.superseded": EventLook(symbol: WorkState.superseded.symbol, tone: .neutral),
    "workitem.resumed": EventLook(symbol: "arrow.clockwise", tone: .active),
    "pr.opened": pull, "pr.updated": pull,
    "pr.merged": EventLook(symbol: "arrow.triangle.merge", tone: .good),
    "platform.update_proposed": EventLook(symbol: "shippingbox", tone: .active),
    "platform.update_conflicts": EventLook(symbol: "exclamationmark.triangle", tone: .attention),
    "platform.update_failed": failed,
    "plan.created": EventLook(symbol: "list.bullet.clipboard", tone: .neutral),
    "plan.failed": failed, "plan.refused": refused,
    "plan.within_envelope": EventLook(symbol: "checkmark.shield", tone: .good),
    "plan.rehearsed": EventLook(symbol: "checklist", tone: .neutral),
    "policy.evaluated": EventLook(symbol: "checkmark.shield", tone: .neutral),
    "review.completed": EventLook(symbol: "doc.text.magnifyingglass", tone: .neutral),
    "preview.failed": failed,
    "approval.requested": EventLook(symbol: "hand.raised.fill", tone: .attention),
    "approval.recorded": EventLook(symbol: "person.fill.checkmark", tone: .active),
    "approval.refused": refused,
    "standing_approval.signed": EventLook(symbol: "signature", tone: .good),
    "standing_approval.revoked": EventLook(symbol: "xmark.seal", tone: .neutral),
    "grant.issued": issued, "grant.debug_issued": issued, "credential.issued": issued,
    "grant.revoked": ended, "grant.expired": ended,
    "grant.revoke_failed": EventLook(symbol: "exclamationmark.lock.fill", tone: .bad),
    "credential.left_to_expire": EventLook(symbol: "timer", tone: .neutral),
    "apply.started": EventLook(symbol: "gearshape.2.fill", tone: .active),
    "apply.succeeded": passed, "apply.failed": failed, "apply.refused": refused,
    "apply.error": failed,
    "apply.waits_for_window": EventLook(symbol: "calendar.badge.clock", tone: .active),
    "verify.requested": EventLook(symbol: "stethoscope", tone: .active),
    "verify.passed": passed, "verify.failed": failed, "verify.error": failed,
    "rollback.authorized": EventLook(
      symbol: "arrow.counterclockwise.circle.fill", tone: .attention),
    "rollback.failed": failed, "rollback.refused": refused,
    "runbook.requested": run, "runbook.succeeded": passed, "runbook.failed": failed,
    "finding.opened": EventLook(symbol: "dot.radiowaves.left.and.right", tone: .attention),
    "detector.failed": failed,
    "incident.opened": EventLook(symbol: "exclamationmark.triangle.fill", tone: .bad),
    "incident.diagnosed": EventLook(symbol: "stethoscope", tone: .active),
    "incident.escalated": EventLook(symbol: WorkState.needsHuman.symbol, tone: .attention),
    "incident.resolved": passed, "incident.runbook_started": run,
    "incident.debug_session_opened": EventLook(symbol: "ladybug", tone: .active),
    "incident.change_requested": EventLook(symbol: "pencil.line", tone: .active),
    "incident.change_proposed": pull,
    "agent.drafted": agent, "agent.explained": agent, "agent.answered": agent,
    "agent.failed": failed,
    "agent.budget_reached": EventLook(symbol: "exclamationmark.triangle", tone: .attention),
    "notify.sent": EventLook(symbol: "bell.fill", tone: .neutral),
    "notify.failed": EventLook(symbol: "bell.slash.fill", tone: .bad),
    "notify.skipped": EventLook(symbol: "bell.slash", tone: .neutral),
    "chat.linked": EventLook(symbol: "link", tone: .neutral),
    "chat.unlinked": EventLook(symbol: "link", tone: .neutral), "chat.refused": refused,
    "chat.asked": EventLook(symbol: "questionmark.bubble", tone: .neutral),
    "chat.slack_configured": EventLook(symbol: "bubble.left.and.bubble.right", tone: .good),
    "chat.slack_tested": EventLook(symbol: "checkmark.bubble", tone: .neutral),
    "chat.slack_channel_changed": EventLook(symbol: "arrow.left.arrow.right", tone: .neutral),
    "chat.slack_revoked": ended,
    "chat.slack_disconnected": EventLook(
      symbol: "bubble.left.and.exclamationmark.bubble.right", tone: .attention),
    "chat.slack_connection_failed": EventLook(symbol: "wifi.exclamationmark", tone: .bad),
    "model.local_started": EventLook(symbol: "cpu", tone: .neutral),
    "model.local_stopped": EventLook(symbol: "cpu", tone: .neutral),
    "core.database_reconnected": EventLook(
      symbol: "externaldrive.badge.checkmark", tone: .attention),
    "pack.loaded": EventLook(symbol: "shippingbox", tone: .neutral),
    "packs.changed": EventLook(symbol: "shippingbox", tone: .active),
    "runner.refused": refused, "task.failed": failed,
    "sim.scene_started": simulator, "sim.clock_advanced": simulator,
    "sim.release_published": simulator, "sim.advisory_published": simulator,
    "sim.manual_change": simulator, "sim.images_published": simulator,
    "sim.volume_samples": simulator,
    "sim.fault_injected": EventLook(symbol: "bolt.fill", tone: .attention),
  ]
}
