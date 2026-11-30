package clanker.guard_test

import data.clanker.guard
import rego.v1

# Every identifier in these tests is invented.
env := "test-env"

own_tags := {"tags": null, "tags_all": {"clanker_env": env, "clanker_layer": "20-cluster"}}

refusals(plan) := got if {
	got := guard.refusals with input as {"env": env, "kind": "change", "layer": "20-cluster", "plan": plan}
}

rules(plan) := {r.rule | some r in refusals(plan)}

change(type, name, actions, before, after) := {
	"address": sprintf("%s.%s", [type, name]),
	"mode": "managed",
	"type": type,
	"name": name,
	"change": {"actions": actions, "before": before, "after": after, "after_unknown": {}, "importing": null},
}

# in_module puts a change in a module. module is the module address, with instance keys.
in_module(rc, module) := object.union(rc, {
	"address": sprintf("%s.%s", [module, rc.address]),
	"module_address": module,
})

# unknown is a change whose attribute is known only at apply.
unknown(rc, attribute) := json.patch(rc, [
	{"op": "replace", "path": "/change/after", "value": object.remove(rc.change.after, [attribute])},
	{"op": "replace", "path": "/change/after_unknown", "value": {attribute: true}},
])

config(type, name, attribute, references) := {
	"address": sprintf("%s.%s", [type, name]),
	"mode": "managed",
	"type": type,
	"name": name,
	"expressions": {attribute: {"references": references}},
}

state(type, name, mode, values) := {
	"address": sprintf("%s.%s", [type, name]),
	"mode": mode,
	"type": type,
	"name": name,
	"values": values,
}

ingress(security_group) := change(
	"aws_vpc_security_group_ingress_rule", "api", ["create"], null,
	object.union(own_tags, {"security_group_id": security_group, "cidr_ipv4": "10.0.0.0/8"}),
)

test_a_normal_create_is_allowed if {
	plan := {"resource_changes": [
		change("aws_eks_cluster", "this", ["create"], null, object.union(own_tags, {"name": "clanker-test-env"})),
		change("aws_iam_role", "node", ["create"], null, object.union(own_tags, {"name": "clanker-test-env-node"})),
		change("helm_release", "app", ["create"], null, {"name": "app"}),
		change("aws_eks_node_group", "default", ["no-op"], own_tags, own_tags),
	]}
	count(refusals(plan)) == 0
}

test_an_import_is_refused if {
	imported := object.union(
		change("random_password", "adopted", ["no-op"], {"length": 20}, {"length": 20}),
		{"change": {"actions": ["no-op"], "importing": {"id": "an-invented-secret"}}},
	)
	got := refusals({"resource_changes": [imported]})
	rules({"resource_changes": [imported]}) == {"import"}
	some refusal in got
	refusal.address == "random_password.adopted"
	not contains(refusal.text, "an-invented-secret")
}

test_an_import_into_the_cluster_is_refused_too if {
	imported := object.union(
		change("kubernetes_namespace_v1", "app", ["create"], null, {}),
		{"change": {"actions": ["create"], "importing": {"id": "app"}}},
	)
	rules({"resource_changes": [imported]}) == {"import"}
}

test_taking_over_a_default_resource_is_refused if {
	every type in ["aws_default_security_group", "aws_default_route_table", "aws_default_vpc"] {
		plan := {"resource_changes": [change(type, "adopted", ["create"], null, own_tags)]}
		[refusal] := [r | some r in refusals(plan)]
		refusal.rule == "import"
		contains(refusal.text, "takes over a default resource of AWS that exists")
	}
}

test_a_foreign_delete_is_refused if {
	every before in [
		{"id": "vpc-0a1b2c3d4e5f60718", "tags": {"team": "other"}, "tags_all": {"team": "other"}},
		{"id": "vpc-0a1b2c3d4e5f60718", "tags": null, "tags_all": {"clanker_env": "another-env"}},
		{"id": "vpc-0a1b2c3d4e5f60718", "tags": null, "tags_all": {}},
	] {
		plan := {"resource_changes": [change("aws_vpc", "shared", ["delete"], before, null)]}
		[refusal] := [r | some r in refusals(plan)]
		refusal.rule == "foreign-change"
		contains(refusal.text, "aws_vpc.shared: the plan destroys a resource")
		contains(refusal.text, "clanker_env=test-env")
	}
}

test_a_foreign_update_or_replace_is_refused if {
	before := {"id": "i-0a1b2c3d4e5f60718", "tags": {"team": "other"}, "tags_all": {"team": "other"}}
	update := change("aws_instance", "app", ["update"], before, before)
	replace := change("aws_instance", "app", ["create", "delete"], before, before)
	[updated] := [r.text | some r in refusals({"resource_changes": [update]})]
	contains(updated, "the plan updates a resource")
	[replaced] := [r.text | some r in refusals({"resource_changes": [replace]})]
	contains(replaced, "the plan replaces a resource")
}

test_an_own_update_is_allowed if {
	before := object.union(own_tags, {"id": "clanker-test-env:default", "scaling_config": [{"desired_size": 2}]})
	after := object.union(own_tags, {"id": "clanker-test-env:default", "scaling_config": [{"desired_size": 3}]})
	plan := {"resource_changes": [
		change("aws_eks_node_group", "default", ["update"], before, after),
		change("aws_launch_template", "node", ["delete", "create"], own_tags, own_tags),
		change("google_storage_bucket", "evidence", ["update"], {"effective_labels": {"clanker_env": env}, "labels": {}}, {}),
	]}
	count(refusals(plan)) == 0
}

test_a_type_without_tags_in_the_state_is_trusted if {
	before := {"role": "clanker-test-env-node", "policy_arn": "arn:aws:iam::aws:policy/ReadOnlyAccess"}
	plan := {"resource_changes": [change("aws_iam_role_policy_attachment", "node", ["delete"], before, null)]}
	count(refusals(plan)) == 0
}

test_resources_in_the_cluster_are_not_checked_for_tags if {
	before := {"metadata": [{"name": "coredns", "labels": {}}], "data": {}}
	plan := {"resource_changes": [
		change("kubernetes_config_map_v1_data", "coredns", ["update"], before, before),
		change("kind_cluster", "this", ["delete"], {"name": "clanker"}, null),
		change("docker_container", "registry", ["update"], {"labels": [{"label": "app", "value": "registry"}]}, {}),
	]}
	count(refusals(plan)) == 0
}

test_the_guard_refuses_an_update_when_it_has_no_environment if {
	plan := {"resource_changes": [change("aws_eks_node_group", "default", ["update"], own_tags, own_tags)]}
	got := guard.refusals with input as {"kind": "change", "layer": "20-cluster", "plan": plan}
	{r.rule | some r in got} == {"foreign-change"}
}

test_a_rule_on_a_foreign_security_group_is_refused if {
	plan := {
		"resource_changes": [ingress("sg-0f0e0d0c0b0a09080")],
		"configuration": {"root_module": {"resources": [config(
			"aws_vpc_security_group_ingress_rule", "api", "security_group_id",
			["var.shared_security_group"],
		)]}},
	}
	[refusal] := [r | some r in refusals(plan)]
	refusal.rule == "foreign-attachment"
	refusal.address == "aws_vpc_security_group_ingress_rule.api"
	contains(refusal.text, "the security group sg-0f0e0d0c0b0a09080, which is not in the state")
}

test_a_rule_on_a_security_group_of_the_plan_is_allowed if {
	group := in_module(unknown(change("aws_security_group", "this", ["create"], null, own_tags), "id"), "module.data")
	rule := in_module(unknown(ingress("unknown"), "security_group_id"), "module.data")
	plan := {
		"resource_changes": [group, rule],
		"configuration": {"root_module": {"module_calls": {"data": {"module": {"resources": [config(
			"aws_vpc_security_group_ingress_rule", "api", "security_group_id",
			["aws_security_group.this.id", "aws_security_group.this"],
		)]}}}}},
	}
	count(refusals(plan)) == 0
}

cluster_config := {"root_module": {
	"resources": [config(
		"aws_vpc_security_group_ingress_rule", "api", "security_group_id",
		["module.cluster.node_security_group_id", "module.cluster"],
	)],
	"module_calls": {"cluster": {"module": {"outputs": {"node_security_group_id": {"expression": {"references": [
		"aws_eks_cluster.this.vpc_config[0].cluster_security_group_id",
		"aws_eks_cluster.this.vpc_config[0]",
		"aws_eks_cluster.this.vpc_config",
		"aws_eks_cluster.this",
	]}}}}}},
}}

test_a_rule_on_the_security_group_of_a_new_cluster_is_allowed if {
	cluster := in_module(change("aws_eks_cluster", "this", ["create"], null, own_tags), "module.cluster")
	plan := {
		"resource_changes": [cluster, unknown(ingress("unknown"), "security_group_id")],
		"configuration": cluster_config,
	}
	count(refusals(plan)) == 0
}

test_a_rule_on_the_security_group_of_a_cluster_in_the_state_is_allowed if {
	values := object.union(own_tags, {"vpc_config": [{
		"cluster_security_group_id": "sg-0123456789abcdef0",
		"security_group_ids": ["sg-0f0e0d0c0b0a09080"],
	}]})
	plan := {
		"resource_changes": [ingress("sg-0123456789abcdef0")],
		"prior_state": {"values": {"root_module": {"child_modules": [{
			"address": "module.cluster",
			"resources": [state("aws_eks_cluster", "this", "managed", values)],
		}]}}},
		"configuration": {"root_module": {"resources": [config(
			"aws_vpc_security_group_ingress_rule", "api", "security_group_id",
			["var.shared_security_group"],
		)]}},
	}
	count(refusals(plan)) == 0

	# An identifier that the cluster only uses is not of the environment.
	foreign := json.patch(plan, [{"op": "replace", "path": "/resource_changes/0", "value": ingress("sg-0f0e0d0c0b0a09080")}])
	rules(foreign) == {"foreign-attachment"}
}

test_a_target_known_only_at_apply_must_be_named_by_the_configuration if {
	rule := unknown(ingress("unknown"), "security_group_id")
	every references in [
		["data.aws_security_group.shared.id", "data.aws_security_group.shared"],
		["local.security_group"],
		["var.security_group"],
		["aws_security_group.this", "each.key"],
		[
			"aws_instance.probe.vpc_security_group_ids", "aws_instance.probe",
			"aws_security_group.this.id", "aws_security_group.this",
		],
		[],
	] {
		plan := {
			"resource_changes": [rule],
			"configuration": {"root_module": {"resources": [config("aws_vpc_security_group_ingress_rule", "api", "security_group_id", references)]}},
		}
		[refusal] := [r | some r in refusals(plan)]
		refusal.rule == "foreign-attachment"
		contains(refusal.text, "known only at apply")
	}
}

# The roles of the cluster module: the name is known at plan, and the index is computed.
role_attachment(module, role) := in_module(
	change(
		"aws_iam_role_policy_attachment", "this", ["create"], null,
		{"role": role, "policy_arn": "arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy"},
	),
	module,
)

nested_config(references) := {"root_module": {"module_calls": {"stack": {"module": {"module_calls": {"cluster": {"module": {"resources": [config("aws_iam_role_policy_attachment", "this", "role", references)]}}}}}}}}

test_a_policy_on_a_role_of_the_plan_is_allowed if {
	module := `module.stack["a"].module.cluster`
	role := in_module(change("aws_iam_role", "this", ["create"], null, object.union(own_tags, {"name": "clanker-test-env-node"})), module)
	plan := {
		"resource_changes": [role, role_attachment(module, "clanker-test-env-node")],
		"configuration": nested_config(["aws_iam_role.this", "each.value.role", "each.value"]),
	}
	count(refusals(plan)) == 0
}

test_a_policy_on_a_foreign_role_is_refused if {
	module := `module.stack["a"].module.cluster`
	attachment := role_attachment(module, "an-existing-role")
	[literal] := [r.text | some r in refusals({
		"resource_changes": [attachment],
		"configuration": nested_config([]),
	})]
	contains(literal, "the role an-existing-role, which is not in the state")

	# A role of the plan with the same name does not help when the attachment does not wait
	# for it.
	decoy := in_module(change("aws_iam_role", "decoy", ["create"], null, {"name": "an-existing-role"}), module)
	rules({
		"resource_changes": [decoy, attachment],
		"configuration": nested_config(["aws_iam_role.this", "each.value.role", "each.value"]),
	}) == {"foreign-attachment"}

	# Nor does a data source that reads the role under the address of a managed resource.
	read := object.union(
		in_module(change("aws_iam_role", "this", ["read"], null, {"name": "an-existing-role"}), module),
		{"address": sprintf("%s.data.aws_iam_role.this", [module]), "mode": "data"},
	)
	rules({
		"resource_changes": [read, attachment],
		"configuration": nested_config(["aws_iam_role.this", "data.aws_iam_role.this.name", "data.aws_iam_role.this"]),
	}) == {"foreign-attachment"}
}

test_a_policy_on_a_role_in_the_state_is_allowed if {
	plan := {
		"resource_changes": [change("aws_iam_role_policy", "inline", ["create"], null, {"role": "clanker-test-env-node"})],
		"prior_state": {"values": {"root_module": {"resources": [state("aws_iam_role", "node", "managed", {"name": "clanker-test-env-node", "id": "clanker-test-env-node"})]}}},
	}
	count(refusals(plan)) == 0
}

test_a_bucket_policy_needs_a_bucket_of_the_environment if {
	own := {
		"resource_changes": [
			unknown(change("aws_s3_bucket", "this", ["create"], null, object.union(own_tags, {"bucket": "clanker-test-env-evidence"})), "id"),
			unknown(change("aws_s3_bucket_policy", "tls_only", ["create"], null, {"policy": "{}"}), "bucket"),
		],
		"configuration": {"root_module": {"resources": [config("aws_s3_bucket_policy", "tls_only", "bucket", ["aws_s3_bucket.this.id", "aws_s3_bucket.this"])]}},
	}
	count(refusals(own)) == 0

	foreign := {"resource_changes": [change("aws_s3_bucket_policy", "shared", ["create"], null, {"bucket": "another-team-bucket", "policy": "{}"})]}
	[text] := [r.text | some r in refusals(foreign)]
	contains(text, "the bucket another-team-bucket")
}

test_a_route_needs_a_route_table_of_the_environment if {
	route := change("aws_route", "egress", ["create"], null, {"route_table_id": "rtb-0a1b2c3d4e5f60718", "destination_cidr_block": "0.0.0.0/0"})
	read := state("aws_route_table", "existing", "data", {"id": "rtb-0a1b2c3d4e5f60718"})
	managed := state("aws_route_table", "private", "managed", object.union(own_tags, {"id": "rtb-0a1b2c3d4e5f60718"}))

	rules({
		"resource_changes": [route],
		"prior_state": {"values": {"root_module": {"resources": [read]}}},
	}) == {"foreign-attachment"}

	count(refusals({
		"resource_changes": [route],
		"prior_state": {"values": {"root_module": {"resources": [managed]}}},
	})) == 0
}

test_a_tag_on_an_existing_subnet_is_refused if {
	tag := change("aws_ec2_tag", "internal_elb", ["create"], null, {"resource_id": "subnet-0a1b2c3d4e5f60718", "key": "kubernetes.io/role/internal-elb", "value": "1"})
	existing := state("aws_subnet", "existing", "data", {"id": "subnet-0a1b2c3d4e5f60718"})
	cluster := state("aws_eks_cluster", "this", "managed", {"vpc_config": [{"subnet_ids": ["subnet-0a1b2c3d4e5f60718"]}]})
	rules({
		"resource_changes": [tag],
		"prior_state": {"values": {"root_module": {"resources": [existing, cluster]}}},
	}) == {"foreign-attachment"}

	own := state("aws_subnet", "private", "managed", object.union(own_tags, {"id": "subnet-0a1b2c3d4e5f60718"}))
	count(refusals({
		"resource_changes": [tag],
		"prior_state": {"values": {"root_module": {"resources": [own]}}},
	})) == 0
}

test_only_the_resource_lists_of_the_state_count if {
	# A data source can hold any value, also one that looks like the state of a module.
	remote := state("terraform_remote_state", "network", "data", {"outputs": {"value": {
		"resources": [state("aws_security_group", "fake", "managed", {"id": "sg-0f0e0d0c0b0a09080"})],
	}}})
	rules({
		"resource_changes": [ingress("sg-0f0e0d0c0b0a09080")],
		"prior_state": {"values": {"root_module": {"resources": [remote]}}},
	}) == {"foreign-attachment"}
}
