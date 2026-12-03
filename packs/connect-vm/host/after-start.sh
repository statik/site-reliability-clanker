#!/usr/bin/env bash
# The hook after_start of the pack connect-vm (docs/PACKS.md E.6). The host runs it as root
# after each start of Connect in a step of the core, with FIRST_START=1 the first time.
#
# This version only prints the status of the licence into the output of the step: whether
# Connect runs on an evaluation, and how many days it has, or on a licence. A status that
# is not valid does not fail the step, so that the output shows it. A line with a key shows
# only its name, because the output of a step is in the command history of the account.
set -euo pipefail

echo "The licence of Posit Connect (FIRST_START=${FIRST_START:-0}):"
status=0
/opt/rstudio-connect/bin/license-manager status 2>&1 |
  sed -E 's/^([^:=]*[Kk][Ee][Yy][^:=]*[:=]).*/\1 (not shown)/' || status=$?
echo "license-manager status ended with ${status}"
