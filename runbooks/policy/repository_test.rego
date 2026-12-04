package clanker.repository_test

import data.clanker.tier
import rego.v1

repository_change(paths, standing) := {"kind": "runbooks-change", "paths": paths, "standing": standing}

test_a_change_of_the_routes_is_t2 if {
	d := tier.decision with input as repository_change(["notifications/routes.json"], [])
	d.tier == "T2"
	d.rule == "runbooks-change"
	d.reasons == ["files changed: notifications/routes.json"]
}

test_a_change_of_the_tier_rules_is_t3 if {
	d := tier.decision with input as repository_change(["policy/tier.rego"], [])
	d.tier == "T3"
	d.rule == "policy-rules"
}

test_a_change_of_the_plan_guard_is_t3 if {
	d := tier.decision with input as repository_change(["notifications/routes.json", "policy/guard.rego"], [])
	d.tier == "T3"
	d.rule == "policy-rules"
}

test_a_new_rule_file_is_t3 if {
	d := tier.decision with input as repository_change(["policy/extra.rego"], [])
	d.tier == "T3"
}

test_a_test_file_is_t2 if {
	d := tier.decision with input as repository_change(["policy/tier_test.rego"], [])
	d.tier == "T2"
}

test_a_runbook_with_a_standing_approval_is_t3 if {
	paths := ["jobs/paperboat/restart-component.sh"]
	d := tier.decision with input as repository_change(paths, ["paperboat/restart-component"])
	d.tier == "T3"
	d.rule == "standing-runbook"
}

test_a_runbook_without_a_standing_approval_is_t2 if {
	paths := ["jobs/nginx/restart-component.json", "jobs/nginx/restart-component.sh"]
	d := tier.decision with input as repository_change(paths, ["paperboat/restart-component"])
	d.tier == "T2"
}
