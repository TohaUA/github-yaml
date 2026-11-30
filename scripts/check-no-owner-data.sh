#!/usr/bin/env bash
# Fails if owner-specific data leaked into the public engine.
# The engine's own addresses are the only allowed mentions of its publisher:
# its Go module path, its published schema URLs (schema $id and the
# yaml-language-server header every config file carries) and its reusable
# workflows' address (the uses: line of every rendered caller, in golden
# files, tests and docs).
#
# Usage: check-no-owner-data.sh            scan the working tree
#        check-no-owner-data.sh --history  scan every commit's diff and message
#                                          (all refs); needs a full clone
# The terms to look for come from OWNER_DATA_PATTERN, an extended regular
# expression matched case-insensitively (a CI secret; never committed, so the
# list itself does not publish what it protects).
#
# GitHub writes Co-authored-by trailers into squash merges, naming each
# commit author's GitHub account (profile name and noreply address). Those
# identities are public on GitHub already, so a trailer line whose address is
# a users.noreply.github.com one is not a hit. Any other trailer still is.
#
# Exit: 0 clean, 1 hits found (printed), 2 usage error, shallow clone or
# OWNER_DATA_PATTERN unset.
set -u
cd "$(dirname "$0")/.."

PATTERN=${OWNER_DATA_PATTERN:-}
ALLOW='github\.com/TohaUA/github-yaml|raw\.githubusercontent\.com/TohaUA/github-yaml/|TohaUA/github-yaml/\.github/workflows/'

if [ -z "$PATTERN" ]; then
  echo "OWNER_DATA_PATTERN is not set" >&2
  exit 2
fi
# A malformed regex makes grep exit 2 with no output, which would read as
# clean: refuse it before any scan.
printf '' | grep -qiE -e "$PATTERN" 2>/dev/null
if [ $? -gt 1 ]; then
  echo "OWNER_DATA_PATTERN is not a valid extended regular expression" >&2
  exit 2
fi

NOREPLY_COAUTHOR='^co-authored-by: [^<]*<[^<>@]+@users\.noreply\.github\.com>[[:space:]]*$'

filter() { grep -viE "$NOREPLY_COAUTHOR" | grep -niE -e "$PATTERN" | grep -vE "$ALLOW"; }

case "${1:-}" in
"")
  hits=$(grep -rniE -e "$PATTERN" \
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
