#!/usr/bin/env bash
# Fails if owner-specific data leaked into the public engine.
# The engine's own addresses are the only allowed mentions of its publisher:
# its Go module path and its published schema URLs (schema $id and the
# yaml-language-server header every config file carries).
#
# Usage: check-no-owner-data.sh            scan the working tree
#        check-no-owner-data.sh --history  scan every commit's diff and message
#                                          (all refs); needs a full clone
# Exit: 0 clean, 1 hits found (printed), 2 usage error or shallow clone.
set -u
cd "$(dirname "$0")/.."

PATTERN='<redacted>'
ALLOW='github\.com/TohaUA/github-yaml|raw\.githubusercontent\.com/TohaUA/github-yaml/'

filter() { grep -niE "$PATTERN" | grep -vE "$ALLOW"; }

case "${1:-}" in
"")
  hits=$(grep -rniE "$PATTERN" \
    --exclude-dir=.git --exclude-dir=.superpowers --exclude=LICENSE --exclude=check-no-owner-data.sh . \
    | grep -vE "$ALLOW")
  ;;
--history)
  if [ "$(git rev-parse --is-shallow-repository)" = "true" ]; then
    echo "history scan needs a full clone (fetch-depth: 0)" >&2
    exit 2
  fi
  # Diffs of every commit, minus the two files allowed to name the owner.
  # The pathspec also drops commits that touch only those files, so their
  # messages are covered by the message scan below.
  diffs=$(git log --all -p --format='%s%n%b' -- . ':(exclude)scripts/check-no-owner-data.sh' ':(exclude)LICENSE' | filter)
  # Every commit message, including empty commits and merges.
  msgs=$(git log --all --format='%s%n%b' | filter)
  hits=$(printf '%s\n%s' "$diffs" "$msgs" | sed '/^$/d')
  ;;
*)
  echo "usage: $0 [--history]" >&2
  exit 2
  ;;
esac

if [ -n "$hits" ]; then
  printf '%s\n' "$hits"
  exit 1
fi
exit 0
