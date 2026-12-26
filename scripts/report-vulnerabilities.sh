#!/usr/bin/env bash
# Runs a scanner and puts what it says in the summary of the workflow run. Fails like the scanner does, unless
# REPORT_ONLY is true.
#
#   ./scripts/report-vulnerabilities.sh <title> <command>...
set -uo pipefail

title=$1
shift
report=$("$@" 2>&1)
code=$?
printf '%s\n' "$report"
{
  if [ "$code" = 0 ]; then echo "### $title: nothing found"; else echo "### $title: look at this"; fi
  # A summary takes 1 MiB at most.
  printf '\n```\n%s\n```\n' "$(head -c 200000 <<<"$report")"
} >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
if [ "$code" != 0 ] && [ "${REPORT_ONLY:-false}" = true ]; then
  echo "::warning::$title: the scan found something or could not run, see the summary"
  exit 0
fi
exit "$code"
