#!/usr/bin/env bash
# Sends Claude back to work when an unattended session stops before scripts/check.sh passed
# on the files as they are now. ~/.claude/sandbox-run.json sets CLANKER_UNATTENDED.
#
# Claude Code runs hooks outside its sandbox. This hook must not run the checks, because
# they run the code that Claude wrote. It only asks if they passed.
set -euo pipefail

[ "${CLANKER_UNATTENDED:-}" = 1 ] || exit 0
input="$(cat)"
cd "${CLAUDE_PROJECT_DIR}" || exit 2

# A session that changed nothing has nothing to check.
if [ -z "$(git status --porcelain)" ] && [ "$(git rev-list --count origin/main..HEAD)" = 0 ]; then
  exit 0
fi

# The checks run in the background, and their end wakes Claude.
if jq -e 'any(.background_tasks[]?; (.command // "") | contains("scripts/check.sh"))' \
  <<<"${input}" >/dev/null; then
  exit 0
fi

tries="$(git rev-parse --git-path check-tries)"
if scripts/check.sh --passed; then
  rm -f "${tries}"
  exit 0
fi

echo try >>"${tries}"
if [ "$(wc -l <"${tries}")" -gt 3 ]; then
  rm -f "${tries}"
  echo '{"systemMessage": "Claude stopped, but scripts/check.sh did not pass on the current files"}'
  exit 0
fi

cat >&2 <<'MESSAGE'
scripts/check.sh has not passed on the files as they are now. Run it and fix what fails.
If a check is wrong or you cannot reach something, do not work around it: say what blocks you.
MESSAGE
exit 2
