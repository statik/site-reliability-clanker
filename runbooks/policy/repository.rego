# The tier of a change of this repository, the runbooks repository. Input:
#   input.kind      "runbooks-change"
#   input.paths     the paths that the change adds, changes or removes
#   input.standing  the runbooks that have a standing approval, as "<pack>/<name>"
#
# The core evaluates these rules at main, never the rules of the change. A person approves
# each change, so the core gives it at least T2. When the approval settings change, the
# core also evaluates the rules for the input kind "approval-settings".
package clanker.tier

import rego.v1

# A rule file decides the tier of a change or refuses a plan. A test file decides nothing:
# the core does not load it.
rule_file(path) if {
	startswith(path, "policy/")
	endswith(path, ".rego")
	not endswith(path, "_test.rego")
}

t3_reasons contains reason if {
	input.kind == "runbooks-change"
	some path in input.paths
	rule_file(path)
	reason := {
		"rule": "policy-rules",
		"text": sprintf("%s holds rules that decide what needs approval", [path]),
	}
}

t3_reasons contains reason if {
	input.kind == "runbooks-change"
	some ref in input.standing
	some path in input.paths
	path in {sprintf("jobs/%s.json", [ref]), sprintf("jobs/%s.sh", [ref])}
	reason := {
		"rule": "standing-runbook",
		"text": sprintf("runbook %s has a standing approval, so it runs without a new decision", [ref]),
	}
}

decision := {"tier": "T2", "rule": "runbooks-change", "reasons": [text]} if {
	input.kind == "runbooks-change"
	count(t3_reasons) == 0
	text := sprintf("files changed: %s", [concat(", ", sort(input.paths))])
}
