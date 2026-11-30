#!/usr/bin/env bash
# Checks a release tag before (locally) and after (CI, on tag push) it is
# pushed:
#   (a) every .github/workflows/ghyaml-*.yml has ENGINE_VERSION equal to the
#       tag without its prerelease suffix (v0.3.0-rc.2 -> v0.3.0);
#   (b) a final tag (no '-') points at a commit that some <tag>-rc.* also
#       marks: the release is the release candidate that passed the canary.
# CHECK_RELEASE_SKIP_RC=1 skips (b).
#
# Usage: check-release.sh TAG     Exit: 0 ok, 1 a check failed, 2 usage.
set -u
cd "$(dirname "$0")/.."

tag=${1:-}
if [ -z "$tag" ]; then
  echo "usage: $0 TAG" >&2
  exit 2
fi
want=${tag%%-*}
rc=0

shopt -s nullglob
files=(.github/workflows/ghyaml-*.yml)
if [ ${#files[@]} -eq 0 ]; then
  echo "no .github/workflows/ghyaml-*.yml found" >&2
  exit 1
fi
for f in "${files[@]}"; do
  v=$(sed -n 's/^  ENGINE_VERSION: *\([^ #]*\).*$/\1/p' "$f" | head -n 1)
  if [ "$v" != "$want" ]; then
    echo "ENGINE_VERSION ${v:-<none>} in $(basename "$f") does not match tag $tag"
    rc=1
  fi
done

if [ "${CHECK_RELEASE_SKIP_RC:-}" != 1 ] && [ "$tag" = "$want" ]; then
  if ! git tag --points-at "$tag^{commit}" | grep -q -- "^$tag-rc\."; then
    echo "tag $tag does not point at a commit marked by any $tag-rc.* tag"
    rc=1
  fi
fi
exit $rc
