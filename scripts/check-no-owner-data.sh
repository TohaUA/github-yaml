#!/usr/bin/env bash
# Fails if owner-specific data leaked into the public engine.
# The engine's own addresses are the only allowed mentions of its publisher:
# its Go module path and its published schema URLs (schema $id and the
# yaml-language-server header every config file carries).
set -u
cd "$(dirname "$0")/.."
hits=$(grep -rniE '<redacted>' \
  --exclude-dir=.git --exclude-dir=.superpowers --exclude=LICENSE --exclude=check-no-owner-data.sh . \
  | grep -vE 'github\.com/TohaUA/github-yaml|raw\.githubusercontent\.com/TohaUA/github-yaml/')
if [ -n "$hits" ]; then
  printf '%s\n' "$hits"
  exit 1
fi
