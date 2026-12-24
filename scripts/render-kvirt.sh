#!/usr/bin/env bash
# Prints the manifests of deploy/kvirt as a commit has them, with that commit's images.
#
#   ./scripts/render-kvirt.sh <full commit hash>
set -euo pipefail

commit=$1
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "not a full commit hash: $commit" >&2; exit 1; }
source=$(mktemp -d)
trap 'rm -rf "$source"' EXIT
git -C "$(git rev-parse --show-toplevel)" archive "$commit" deploy | tar -x -C "$source"
sed -i.bak "s/newTag: .*/newTag: $commit/" "$source/deploy/kvirt/kustomization.yaml"
manifests=$(kubectl kustomize "$source/deploy/kvirt")
[ "$(grep -c "image: ghcr.io/kwijung/kloudia-.*:$commit\$" <<<"$manifests")" -eq 2 ] ||
  { echo "the manifests do not use both images of $commit" >&2; exit 1; }
printf '%s\n' "$manifests"
