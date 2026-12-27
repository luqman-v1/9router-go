#!/bin/sh
# Usage:
#   scripts/sanitation-check.sh            # diff against origin/main
#   scripts/sanitation-check.sh <base>     # diff against an explicit base
#
# Exits non-zero on any violation.

set -eu

BASE="${1:-main}"
fail=0

if ! git rev-parse -q --verify "refs/remotes/origin/$BASE" >/dev/null 2>&1 \
   && ! git rev-parse -q --verify "refs/heads/$BASE" >/dev/null 2>&1; then
  echo "sanitation-check: no such base $BASE" >&2
  exit 2
fi

MERGE_BASE="$(git merge-base origin/"$BASE" HEAD 2>/dev/null || git merge-base "$BASE" HEAD)"


if { git diff --name-only HEAD; git diff --name-only "$MERGE_BASE"...HEAD; \
     git status --porcelain | cut -c4-; } | grep -qx 'CHANGELOG.md'; then
  echo "VIOLATION: CHANGELOG.md must not appear in a PR diff (§7.6, §10.1)" >&2
  fail=1
fi


count="$( { git diff --numstat "$MERGE_BASE"...HEAD; } \
  | awk '{add+=$1; del+=$2} END {print add+del+0}')"
if [ "$count" -gt 300 ]; then
  echo "VIOLATION: PR diff is $count changed lines (> ~300; one responsibility per PR, §10.1)" >&2
  fail=1
fi


if git diff -U0 "$MERGE_BASE"...HEAD -- '*.go' \
   | grep '^+' | grep -v '^+++' \
   | grep -iE '/\*\s*(if|for|switch|func|return|var|const|fmt\.(Print|Printf|Println)|log\.(Print|Printf|Fatal)|println)' >/dev/null; then
  echo "VIOLATION: commented-out code corpses added in the diff (§10.1.6)" >&2
  git diff -U0 "$MERGE_BASE"...HEAD -- '*.go' \
    | grep '^+' | grep -v '^+++' \
    | grep -iE '\/\*\s*(if|for|switch|func|return|var|const|fmt\.(Print|Printf|Println)|log\.(Print|Printf|Fatal)|println)' >&2
  fail=1
fi

exit "$fail"
