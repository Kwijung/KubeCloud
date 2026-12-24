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

"$root/scripts/render-kvirt.sh" "$commit" > "$work/fjord.yaml"

if [ -n "$(git -C "$root" ls-remote origin refs/heads/deploy)" ]; then
  git -C "$root" fetch -q origin deploy
  git -C "$root" worktree add -q --detach "$work/branch" FETCH_HEAD
  deployed=$(cat "$work/branch/COMMIT")
  # Two pushes to main build side by side, and the older one may finish last.
  if git -C "$root" merge-base --is-ancestor "$commit" "$deployed" 2>/dev/null; then
    echo "$deployed is already published and includes $commit"
    exit 0
  fi
  # A version without a feature does not look after what users made with it, such as load balancers.
  known=$(cd "$root" && ./scripts/db-tables.sh "$deployed")
  kept=$(cd "$root" && ./scripts/db-tables.sh "$commit")
  messages=$(git -C "$root" log --format=%B "$deployed..$commit")
  for table in $(comm -23 <(echo "$known") <(echo "$kept")); do
    grep -qx "Removes-Table: $table" <<<"$messages" && continue
    echo "$commit does not know the table $table, which $deployed uses. Delete what is in it through the console," \
      "then push a commit with the line \"Removes-Table: $table\" in its message." >&2
    exit 1
  done
  checks() { git -C "$root" ls-tree --name-only "$1:deploy/rollback-checks" 2>/dev/null | grep '\.sql$' | sort || true; }
  for check in $(comm -23 <(checks "$deployed") <(checks "$commit")); do
    grep -qxF "Removes-Check: $check" <<<"$messages" && continue
    echo "$commit removes the rollback check $check; see deploy/rollback-checks/README.md" >&2
    exit 1
  done
else
  git -C "$root" worktree add -q --detach "$work/branch" "$commit"
  git -C "$work/branch" checkout -q --orphan "deploy-$(basename "$work")"
  git -C "$work/branch" rm -rfq .
fi

# Flux applies every file in it, so none may be left from an older version.
rm -rf "$work/branch/kvirt"
mkdir -p "$work/branch/kvirt"
cp "$work/fjord.yaml" "$work/branch/kvirt/fjord.yaml"
echo "$commit" > "$work/branch/COMMIT"
git -C "$work/branch" add COMMIT kvirt
git -C "$work/branch" commit -qm "Deploy $commit"
git -C "$work/branch" push -q origin HEAD:refs/heads/deploy
echo "published $commit"
