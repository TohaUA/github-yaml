#!/usr/bin/env bash
# Fails if owner-specific data leaked into the public engine.
# The engine module path is the only allowed mention of its publisher.
set -u
cd "$(dirname "$0")/.."
hits=$(grep -rniE '<redacted>' \
  --exclude-dir=.git --exclude-dir=.superpowers --exclude=LICENSE --exclude=check-no-owner-data.sh . \
  | grep -v 'github.com/TohaUA/github-yaml')
if [ -n "$hits" ]; then
  printf '%s\n' "$hits"
  exit 1
fi
