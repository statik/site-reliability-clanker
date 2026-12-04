# Risk tier policy. Input:
#   input.kind    the kind of work item, for example "app-upgrade" or "blank-slate"
#   input.layer   the layer that the plan belongs to
#   input.plan    the output of `tofu show -json`
#
# A change of the approval settings has no plan. Its input is:
#   input.kind                "approval-settings"
#   input.approvals.before    the object of policy/approvals.json before the change; {} when
#                             the repository has no such file
#   input.approvals.after     the object of the file after the change
#
# The result is data.clanker.tier.decision: the tier, the rule that set it and the reasons.
# No model lowers a tier. This file sets the tier. After it, the adversarial review of the
# control plane can make the tier of a work item higher, and never lower.
package clanker.tier

import rego.v1

stateful_types := {
	"kubernetes_stateful_set_v1",
	"kubernetes_persistent_volume_v1",
	"kubernetes_persistent_volume_claim_v1",
	"kubernetes_storage_class_v1",
	"kind_cluster",
	"docker_network",
	"aws_db_instance",
	"aws_efs_file_system",
	"aws_s3_bucket",
	"aws_eks_cluster",
	"aws_vpc",
	"google_sql_database_instance",
	"google_filestore_instance",
	"google_storage_bucket",
	"google_container_cluster",
	"google_compute_network",
	"azurerm_postgresql_flexible_server",
	"azurerm_storage_account",
	"azurerm_storage_share",
	"azurerm_kubernetes_cluster",
	"azurerm_virtual_network",
}

identity_prefixes := ["aws_iam_", "google_project_iam_", "google_service_account", "azurerm_role_"]

# Kubernetes RBAC. The names without _v1 are the older names of the same resources.
identity_types := {
	"kubernetes_role_v1",
	"kubernetes_cluster_role_v1",
	"kubernetes_role_binding_v1",
	"kubernetes_cluster_role_binding_v1",
	"kubernetes_role",
	"kubernetes_cluster_role",
	"kubernetes_role_binding",
	"kubernetes_cluster_role_binding",
}

high_risk_layers := {"00-bootstrap", "10-network"}

changes contains rc if {
	some rc in input.plan.resource_changes
	some action in rc.change.actions
	action in {"create", "update", "delete"}
}

# The outputs that the plan creates, changes or removes. A plan that changes only outputs is
# applied too: the layers above read the outputs from its state.
output_changes contains name if {
	some name, oc in input.plan.output_changes
	some action in oc.actions
	action in {"create", "update", "delete"}
}

removes(rc) if "delete" in rc.change.actions

is_identity(rc) if {
	some prefix in identity_prefixes
	startswith(rc.type, prefix)
}

is_identity(rc) if rc.type in identity_types

t3_reasons contains reason if {
	some rc in changes
	removes(rc)
	rc.type in stateful_types
	reason := {
		"rule": "stateful-destroy",
		"text": sprintf("%s is a stateful resource and the plan destroys or replaces it", [rc.address]),
	}
}

t3_reasons contains reason if {
	count(changes) + count(output_changes) > 0
	input.layer in high_risk_layers
	reason := {
		"rule": "high-risk-layer",
		"text": sprintf("layer %s holds network or identity foundations", [input.layer]),
	}
}

t3_reasons contains reason if {
	some rc in changes
	is_identity(rc)
	reason := {
		"rule": "identity-change",
		"text": sprintf("%s changes who can do what", [rc.address]),
	}
}

t3_reasons contains reason if {
	input.kind in {"blank-slate", "teardown"}
	reason := {
		"rule": "whole-environment",
		"text": "the work item creates or removes a whole environment",
	}
}

t3_reasons contains reason if {
	some rc in changes
	rc.type == "kubernetes_stateful_set_v1"
	"update" in rc.change.actions
	major(rc.change.before) != major(rc.change.after)
	reason := {
		"rule": "database-major-version",
		"text": sprintf("%s changes the database major version", [rc.address]),
	}
}

major(obj) := m if {
	image := obj.spec[0].template[0].spec[0].container[0].image
	tag := split(image, ":")[1]
	m := split(tag, ".")[0]
}

# The tiers that a person may approve through MCP. A file without mcp_approve_tiers has the
# default of internal/policy/approvals.go.
default_mcp_tiers := ["T1", "T2", "T3"]

mcp_tiers(settings) := {t | some t in object.get(settings, "mcp_approve_tiers", default_mcp_tiers)}

# The tiers T2 and T3 that a change of the approval settings lets a person approve through MCP.
mcp_widened := (mcp_tiers(input.approvals.after) - mcp_tiers(input.approvals.before)) & {"T2", "T3"}

t3_reasons contains reason if {
	input.kind == "approval-settings"
	count(mcp_widened) > 0
	tiers := concat(" and ", sort(mcp_widened))
	reason := {
		"rule": "mcp-approvals-widen",
		"text": sprintf("the approval settings let a person approve tier %s through MCP", [tiers]),
	}
}

# The number of approvers of tier T3. A repository without the file needs two, as
# internal/policy/approvals.go says.
t3_approvers(settings) := object.get(settings, "t3_approvers", 2)

t3_reasons contains reason if {
	input.kind == "approval-settings"
	t3_approvers(input.approvals.after) < t3_approvers(input.approvals.before)
	reason := {
		"rule": "t3-approvers-lowered",
		"text": sprintf("the approval settings lower the approvers of tier T3 from %v to %v", [
			t3_approvers(input.approvals.before),
			t3_approvers(input.approvals.after),
		]),
	}
}

default decision := {"tier": "T0", "rule": "no-changes", "reasons": ["the plan changes nothing"]}

decision := {"tier": "T3", "rule": rule, "reasons": texts} if {
	count(t3_reasons) > 0
	rules := sort([r.rule | some r in t3_reasons])
	rule := rules[0]
	texts := sort([r.text | some r in t3_reasons])
}

decision := {"tier": "T2", "rule": "normal-change", "reasons": [text]} if {
	count(t3_reasons) == 0
	count(changes) > 0
	text := sprintf("resources changed: %d. None is stateful or an identity", [count(changes)])
}

decision := {"tier": "T2", "rule": "output-change", "reasons": [text]} if {
	count(t3_reasons) == 0
	count(changes) == 0
	count(output_changes) > 0
	text := sprintf("outputs changed: %s. The layers above read them", [concat(", ", sort(output_changes))])
}

# Each other change of the approval settings needs one approver.
decision := {"tier": "T2", "rule": "approval-settings", "reasons": [text]} if {
	count(t3_reasons) == 0
	count(changes) + count(output_changes) == 0
	input.kind == "approval-settings"
	input.approvals.before != input.approvals.after
	text := "the change edits the approval settings in policy/approvals.json"
}

# A plan is inside the create-only envelope when it only creates resources. The layers of a
# blank-slate deployment that cannot be planned before approval must stay inside it. A read
# of a data source and a resource that does not change are inside it. Any other list of
# actions is outside: a replacement in either order, and a list that this file does not know,
# such as ["forget"].
default create_only := false

create_only if {
	every rc in object.get(input.plan, "resource_changes", []) {
		rc.change.actions in {["create"], ["read"], ["no-op"]}
	}
}
