# Plan guard. Input:
#   input.env     the name of the environment: the value of the tag clanker_env of its
#                 resources
#   input.plan    the output of `tofu show -json`
#
# The result is data.clanker.guard.refusals: one entry for each part of the plan that reaches
# outside its environment. The core does not apply a plan with a refusal, and no approval
# covers it. The account of a cloud can hold the resources of other teams.
#
# The rules:
#   import              The plan imports an existing resource, or creates an aws_default_*
#                       resource, which takes over one that exists. The core creates what it
#                       manages and never needs an import.
#   foreign-change      The plan updates, replaces or destroys a cloud resource whose tags
#                       before the plan do not include clanker_env=<env>. A type without
#                       tags is in the state of this layer, and the state is trusted.
#   foreign-attachment  The plan creates an attachment (see attachments) to a target that
#                       this environment did not create.
#
# A target of an attachment is of this environment when:
#   - its identifier is known at plan and is the identifier of a managed resource in the
#     state of this layer before the plan (prior_state);
#   - or its identifier is known at plan, a managed resource of this plan has it, and the
#     configuration of the attachment refers to that resource. The attachment then waits for
#     that resource, so a create that fails stops the attachment;
#   - or every reference in the configuration of the target attribute is the identifier of a
#     managed resource (or a part of that reference), directly or through one output of a
#     module call.
#
# What the guard cannot see:
#   - The state of the other layers. A target that another layer of the same environment
#     created is refused.
#   - A target behind a local value, a variable, a data source, a computed index or a second
#     module output. Such a target is refused when its identifier is not in this layer.
#   - Attachments of other types, and the attachments of Google Cloud and Azure. Their tags
#     are checked by foreign-change.
#   - Kubernetes, Helm, kind and Docker resources. They are inside the cluster of the
#     environment. Only the import rule applies to them.
# The guard trusts the plan JSON that the runner reports and the state of the layer.
package clanker.guard

import rego.v1

environment := object.get(input, "env", "")

# The types of a cloud resource start with the name of its provider.
cloud_prefixes := ["aws_", "google_", "azurerm_"]

cloud_resource(rc) if {
	some prefix in cloud_prefixes
	startswith(rc.type, prefix)
}

refusals contains refusal if {
	some rc in input.plan.resource_changes
	rc.change.importing != null
	refusal := {
		"rule": "import",
		"address": rc.address,
		"text": sprintf(
			"%s: the plan imports an existing resource. The core creates what it manages and never imports",
			[rc.address],
		),
	}
}

# A resource aws_default_* takes over a resource that exists without an import block: the
# default security group, route table or network ACL of a VPC, or a default VPC or subnet.
refusals contains refusal if {
	some rc in input.plan.resource_changes
	startswith(rc.type, "aws_default_")
	"create" in rc.change.actions
	refusal := {
		"rule": "import",
		"address": rc.address,
		"text": sprintf(
			"%s: the plan takes over a default resource of AWS that exists. The core creates what it manages and never imports",
			[rc.address],
		),
	}
}

# The attributes that hold the tags before the plan. tags_all has the default tags of the
# provider too. Google Cloud calls tags labels.
tag_attributes := ["tags_all", "tags", "effective_labels", "labels"]

has_tags(values) if {
	some name in tag_attributes
	name in object.keys(values)
}

of_environment(values) if {
	some name in tag_attributes
	values[name].clanker_env == environment
}

verb(actions) := "replaces" if {
	"create" in actions
	"delete" in actions
} else := "destroys" if {
	"delete" in actions
} else := "updates"

refusals contains refusal if {
	some rc in input.plan.resource_changes
	cloud_resource(rc)
	some action in rc.change.actions
	action in {"update", "delete"}
	is_object(rc.change.before)
	has_tags(rc.change.before)
	not of_environment(rc.change.before)
	refusal := {
		"rule": "foreign-change",
		"address": rc.address,
		"text": sprintf(
			"%s: the plan %s a resource whose tags do not include clanker_env=%s. This environment did not create it",
			[rc.address, verb(rc.change.actions), environment],
		),
	}
}

# The attachment types whose target the plan shows, and the attribute that names the target.
attachments := {
	"aws_security_group_rule": "security_group_id",
	"aws_vpc_security_group_ingress_rule": "security_group_id",
	"aws_vpc_security_group_egress_rule": "security_group_id",
	"aws_iam_role_policy_attachment": "role",
	"aws_iam_role_policy": "role",
	"aws_s3_bucket_policy": "bucket",
	"aws_route": "route_table_id",
	"aws_ec2_tag": "resource_id",
}

# The resources that have the identifier of a target: a pattern of their type, the path of
# the identifier in their values, and the pattern of a reference to it after the address of
# the resource. EKS creates the security group of a cluster, so the cluster has its
# identifier.
identifiers := {
	"security_group_id": [
		{"type": "aws_security_group", "path": ["id"], "ref": `\.id`},
		{
			"type": "aws_eks_cluster",
			"path": ["vpc_config", 0, "cluster_security_group_id"],
			"ref": `\.vpc_config\[0\]\.cluster_security_group_id`,
		},
	],
	"role": [
		{"type": "aws_iam_role", "path": ["name"], "ref": `\.name`},
		{"type": "aws_iam_role", "path": ["id"], "ref": `\.id`},
	],
	"bucket": [
		{"type": "aws_s3_bucket", "path": ["bucket"], "ref": `\.bucket`},
		{"type": "aws_s3_bucket", "path": ["id"], "ref": `\.id`},
	],
	"route_table_id": [{"type": "aws_route_table", "path": ["id"], "ref": `\.id`}],
	"resource_id": [{"type": "aws_[a-z0-9_]+", "path": ["id"], "ref": `\.id`}],
}

target_names := {
	"security_group_id": "security group",
	"role": "role",
	"bucket": "bucket",
	"route_table_id": "route table",
	"resource_id": "resource",
}

target(rc) := rc.change.after[attachments[rc.type]]

specs(rc) := identifiers[attachments[rc.type]]

# The managed resources in the state of this layer before the plan: the resources of the
# root module and of each child module.
state_resources contains resource if {
	walk(input.plan.prior_state.values.root_module, [path, resource])
	count(path) % 2 == 0
	every i, step in path {
		resource_step(i, step, count(path))
	}
	resource.mode == "managed"
}

# A path to a resource is child_modules and an index, as many times as the module is deep,
# then resources and an index.
resource_step(i, _, _) if i % 2 == 1

resource_step(i, step, length) if {
	i < length - 2
	i % 2 == 0
	step == "child_modules"
}

resource_step(i, step, length) if {
	i == length - 2
	step == "resources"
}

in_state(rc) if {
	is_string(target(rc))
	some spec in specs(rc)
	some resource in state_resources
	regex.match(sprintf("^%s$", [spec.type]), resource.type)
	object.get(resource.values, spec.path, null) == target(rc)
}

# The module address of a resource without the keys of its instances: module.a["x"].module.b
# is module.a.module.b. The root module is "".
scope(rc) := regex.replace(rc.module_address, `\[[^\]]*\]`, "") if {
	is_string(rc.module_address)
} else := ""

config_module(address) := object.get(input.plan, path, {}) if {
	names := [name | some i, name in split(address, "."); i % 2 == 1]
	steps := [step | some name in names; some step in ["module_calls", name, "module"]]
	path := array.concat(["configuration", "root_module"], steps)
}

config_resource(rc) := resource if {
	some resource in config_module(scope(rc)).resources
	resource.mode == "managed"
	resource.type == rc.type
	resource.name == rc.name
}

# The references of the target attribute in the configuration, each with the module where it
# applies. A reference to an output of a module call is replaced by the references of that
# output, once. A reference to the module call alone is left out.
resolved(rc) := {item |
	some ref in object.get(config_resource(rc), ["expressions", attachments[rc.type], "references"], [])
	some item in hop(scope(rc), ref)
}

hop(at, ref) := {{"scope": at, "ref": ref}} if not startswith(ref, "module.")

hop(at, ref) := {{"scope": child, "ref": inner} |
	[_, call, _, output] := regex.find_all_string_submatch_n(`^module\.([^.\[]+)(\[[^\]]*\])?\.([^.\[]+)`, ref, 1)[0]
	child := trim_prefix(concat(".", [at, "module", call]), ".")
	some inner in object.get(
		config_module(at),
		["module_calls", call, "module", "outputs", output, "expression", "references"],
		[],
	)
} if startswith(ref, "module.")

# extends reports whether ref is address, or address followed by an attribute or a key.
extends(ref, address) if ref == address

extends(ref, address) if {
	startswith(ref, address)
	substring(ref, count(address), 1) in {".", "["}
}

identifier_ref(rc, ref) if {
	some spec in specs(rc)
	regex.match(sprintf(`^%s\.[^.\[]+(\[[^\]]*\])?%s$`, [spec.type, spec.ref]), ref)
}

part_of_identifier(rc, _, item) if identifier_ref(rc, item.ref)

part_of_identifier(rc, items, item) if {
	some full in items
	full.scope == item.scope
	identifier_ref(rc, full.ref)
	extends(full.ref, item.ref)
}

created_by_plan(rc) if {
	is_string(target(rc))
	some item in resolved(rc)
	some spec in specs(rc)
	some planned in input.plan.resource_changes
	planned.mode == "managed"
	regex.match(sprintf("^%s$", [spec.type]), planned.type)
	is_object(planned.change.after)
	object.get(planned.change.after, spec.path, null) == target(rc)
	scope(planned) == item.scope
	extends(item.ref, sprintf("%s.%s", [planned.type, planned.name]))
}

named_by_configuration(rc) if {
	items := resolved(rc)
	some item in items
	identifier_ref(rc, item.ref)
	every other in items {
		part_of_identifier(rc, items, other)
	}
}

own_target(rc) if in_state(rc)

own_target(rc) if created_by_plan(rc)

own_target(rc) if named_by_configuration(rc)

attachment_text(rc) := sprintf(
	"%s: the plan attaches to the %s %s, which is not in the state of this layer and which this plan does not create",
	[rc.address, target_names[attachments[rc.type]], target(rc)],
) if {
	is_string(target(rc))
} else := sprintf(
	"%s: the plan attaches to a %s that is known only at apply, and the configuration does not show that this layer creates it",
	[rc.address, target_names[attachments[rc.type]]],
)

refusals contains refusal if {
	some rc in input.plan.resource_changes
	attachments[rc.type]
	"create" in rc.change.actions
	not own_target(rc)
	refusal := {
		"rule": "foreign-attachment",
		"address": rc.address,
		"text": attachment_text(rc),
	}
}
