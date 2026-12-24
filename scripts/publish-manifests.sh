#!/usr/bin/env bash
# Renders deploy/kvirt with the images of a commit and pushes the result to the deploy branch, which Flux
# applies to the cluster. CI runs it on main once the commit's tests passed and its images are pushed.
#
#   ./scripts/publish-manifests.sh <full commit hash>
set -euo pipefail

commit=$1
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d)
trap 'git -C "$root" worktree remove --force "$work/branch" 2>/dev/null || true; rm -rf "$work"' EXIT

"$root/scripts/render-kvirt.sh" "$commit" > "$work/kloudia.yaml"

if [ -n "$(git -C "$root" ls-remote origin refs/heads/deploy)" ]; then
  git -C "$root" fetch -q origin deploy
  git -C "$root" worktree add -q --detach "$work/branch" FETCH_HEAD
  deployed=$(cat "$work/branch/COMMIT")
  # Two pushes to main build side by side, and the older one may finish last.
  if git -C "$root" merge-base --is-ancestor "$commit" "$deployed" 2>/dev/null; then
    echo "$deployed is already published and includes $commit"
    exit 0
  fi
else
  git -C "$root" worktree add -q --detach "$work/branch" "$commit"
  git -C "$work/branch" checkout -q --orphan "deploy-$(basename "$work")"
  git -C "$work/branch" rm -rfq .
fi

mkdir -p "$work/branch/kvirt"
cp "$work/kloudia.yaml" "$work/branch/kvirt/kloudia.yaml"
echo "$commit" > "$work/branch/COMMIT"
git -C "$work/branch" add COMMIT kvirt
git -C "$work/branch" commit -qm "Deploy $commit"
git -C "$work/branch" push -q origin HEAD:refs/heads/deploy
echo "published $commit"
