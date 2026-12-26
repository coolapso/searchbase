#!/usr/bin/env bash
# Print the version tag for locally built images.
#
# On a release tag: that version (1.5.7). After one: a pre-release of the next
# patch version (1.5.8-dev.<commits>.g<sha>[.dirty]), because semver would sort
# the bare `git describe` output (1.5.7-5-g...) before 1.5.7.
set -euo pipefail

described=$(git describe --tags --always --dirty=.dirty)

if [[ $described =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)(-([0-9]+)-(g[0-9a-f]+))?(\.dirty)?$ ]]; then
  major=${BASH_REMATCH[1]} minor=${BASH_REMATCH[2]} patch=${BASH_REMATCH[3]}
  commits=${BASH_REMATCH[5]:-0} sha=${BASH_REMATCH[6]} dirty=${BASH_REMATCH[7]}
  if [[ $commits == 0 && -z $dirty ]]; then
    echo "$major.$minor.$patch"
  else
    sha=${sha:-g$(git rev-parse --short HEAD)}
    echo "$major.$minor.$((patch + 1))-dev.$commits.$sha$dirty"
  fi
else
  # No release tag reachable: fall back to the commit.
  echo "${described#v}"
fi
