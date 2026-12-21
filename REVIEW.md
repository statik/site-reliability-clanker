# Review rules

Report a finding only with the file and line that prove it, and with the input or state that
makes it fail. Report at most five nits.

## What counts as important here

A change is unsafe when it lets one of these happen:

- A change runs without the approval that its risk tier needs, or something other than the
  approved commit and plan runs.
- The model decides its own risk tier, holds a cloud credential or gets a tool that applies a
  change.
- A role gets write access that lasts longer than one approved job, or that reaches past its
  layer or environment.
- A secret or a detail of a cloud account gets into a log, a prompt, an audit event or this
  public repository.
- An event is missing from the audit log, or the hash chain can break.
- A removal or an upgrade deletes data, or a resource that belongs to someone else.
- A test, a policy, `scripts/check.sh` or a CI job gets weaker so that a change passes.

## What to skip

CI already checks formatting, types, lint, size limits, OpenTofu validation and the Rego tests.
