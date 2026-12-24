#!/usr/bin/env bash
# Renders deploy/kvirt with the images of a commit and pushes the result to the deploy branch, which Flux
# applies to the cluster. CI runs it on main once the commit's tests passed and its images are pushed.
#
#   ./scripts/publish-manifests.sh <full commit hash>
set -euo pipefail

commit=$1
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "not a full commit hash: $commit" >&2; exit 1; }
root=$(git rev-parse --show-toplevel)
work=$(mktemp -d)
trap 'git -C "$root" worktree remove --force "$work/branch" 2>/dev/null || true; rm -rf "$work"' EXIT

# Render the commit itself, whatever is checked out.
mkdir "$work/source"
git -C "$root" archive "$commit" deploy | tar -x -C "$work/source"
sed -i.bak "s/newTag: .*/newTag: $commit/" "$work/source/deploy/kvirt/kustomization.yaml"
kubectl kustomize "$work/source/deploy/kvirt" > "$work/kloudia.yaml"
[ "$(grep -c "image: ghcr.io/kwijung/kloudia-.*:$commit\$" "$work/kloudia.yaml")" -eq 2 ] ||
  { echo "the manifests do not use both images of $commit" >&2; exit 1; }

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
