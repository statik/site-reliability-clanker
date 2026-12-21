# Repository instructions

## Rules

- Run `scripts/check.sh` before you say that a change is done. It is the one command for the
  fast checks. CI also runs the checks that are too slow for it.
- Merge a pull request without asking only in a session that a person watches, after CI passed
  and you ran the change. Use a squash merge and delete the branch. An unattended session
  (`CLANKER_UNATTENDED=1`) commits to its branch and stops, because nobody sees a bad merge.
- Do not push to `main`: CI then runs too late, and a change in `site/` goes live at once.
- Ask the owner before you create or change anything in a cloud account, and give the expected
  cost. The accounts are real and shared, and the owner pays.
- Keep names, IDs, domains and other details of the cloud accounts out of the repository, issues
  and pull requests, because they are public.
- A change to the control plane also needs a run of the real program. `scripts/verify/README.md`
  lists a check for each part. Those checks need Docker, which the sandbox of an unattended
  session blocks: say in the last message which of them must still run.

## Where the decisions are

- `docs/PLAN.md` decides the architecture and the build order. When the code and the plan do not
  agree, ask.
- `docs/HANDOFF.md` says what ran for real and what was only validated.
- `platform/CONTRACT.md` and `apps/paperboat/SPEC.md` are interfaces: a change there affects
  every target.
