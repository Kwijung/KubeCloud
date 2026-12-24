#!/usr/bin/env bash
# Tries a branch on the kvirt cluster (http://192.168.140.99), one branch at a time.
#
#   ./scripts/kvirt.sh status   what runs there, and which branch holds the cluster
#   ./scripts/kvirt.sh try      stop Flux and deploy the pushed commit of the current branch
#   ./scripts/kvirt.sh done     go back to main and give the cluster free again
#
# try may be repeated after another push. done refuses while the database has what only the branch knows, as main
# would not look after it (deploy/rollback-checks/README.md). "done --force" goes back all the same, also when another branch has the cluster.
# KLOUDIA_KUBECTL is the kubectl command that reaches the cluster (default: kubectl).
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
read -ra kubectl <<<"${KLOUDIA_KUBECTL:-kubectl}"
k() { "${kubectl[@]}" "$@"; }
flux() { k -n flux-system "$1" kustomizations.kustomize.toolkit.fluxcd.io kloudia "${@:2}"; }
fail() { echo "kvirt.sh: $*" >&2; exit 1; }
holder() { flux get -o 'jsonpath={.metadata.annotations.kloudia\.io/trial}'; }

rollout() {
  k -n kloudia-system rollout status deploy/kloudia-api --timeout=180s
  k -n kloudia-system rollout status deploy/kloudia-web --timeout=60s
}

published() {
  local token
  token=$(curl -sf "https://ghcr.io/token?scope=repository:kwijung/$1:pull" | sed 's/.*"token":"\([^"]*\)".*/\1/')
  curl -sfo /dev/null -H "Authorization: Bearer $token" \
    -H 'Accept: application/vnd.oci.image.index.v1+json' "https://ghcr.io/v2/kwijung/$1/manifests/$2"
}

status() {
  local held
  held=$(holder)
  echo "held by: ${held:-nobody}"
  echo "flux suspended: $(flux get -o 'jsonpath={.spec.suspend}')"
  k -n kloudia-system get deploy kloudia-api kloudia-web \
    -o 'jsonpath={range .items[*]}{.spec.template.spec.containers[0].image}{"\n"}{end}'
}

try() {
  local branch commit deployed held resume manifests
  branch=$(git symbolic-ref --short HEAD) || fail "check out a branch first"
  [ "$branch" != main ] || fail "main is deployed by Flux"
  git fetch -q origin
  commit=$(git rev-parse HEAD)
  [ "$(git rev-parse -q --verify "origin/$branch" || true)" = "$commit" ] || fail "push $branch first"
  deployed=$(git show origin/deploy:COMMIT)
  git merge-base --is-ancestor "$deployed" "$commit" ||
    fail "merge main into $branch first: it lacks $deployed, which the cluster runs"
  for image in kloudia-api kloudia-web; do
    published "$image" "$commit" || fail "CI has no $image image of $commit (yet); see: gh run list -b $branch"
  done
  manifests=$(./scripts/render-kvirt.sh "$commit")

  held=$(holder)
  if [ "$held" != "$branch" ]; then
    [ -z "$held" ] || fail "$held holds the cluster"
    resume=true
    [ "$(flux get -o 'jsonpath={.spec.suspend}')" != true ] || resume=false
    # Without --overwrite this is refused when another branch got here first.
    flux annotate "kloudia.io/trial=$branch" "kloudia.io/trial-resume=$resume" >/dev/null ||
      fail "another branch just took the cluster"
  fi
  flux patch --type=merge -p '{"spec":{"suspend":true}}' >/dev/null
  k apply -f - <<<"$manifests"
  rollout
  echo "running $commit; ./scripts/kvirt.sh done when finished"
}

sql() { k -n kloudia-system exec -i deploy/kloudia-postgres -- \
  env PGOPTIONS='-c default_transaction_read_only=on' psql -U kloudia -d kloudia -v ON_ERROR_STOP=1 -At; }

checks() { git ls-tree --name-only "$1:deploy/rollback-checks" 2>/dev/null | grep '\.sql$' | sort || true; }

# What the running commit has in the database that main does not know: tables with rows, and rollback checks
# that return any.
unknown_to_main() {
  local running table check rows
  running=$(k -n kloudia-system get deploy kloudia-api -o 'jsonpath={.spec.template.spec.containers[0].image}')
  running=${running##*:}
  git cat-file -e "$running^{commit}" 2>/dev/null || fail "cannot tell which tables $running has; it is not a commit here"
  for table in $(comm -23 <(./scripts/db-tables.sh "$running") <(./scripts/db-tables.sh "$1")); do
    [ "$(sql <<<"SELECT count(*) FROM $table")" = 0 ] || echo "$table"
  done
  for check in $(comm -23 <(checks "$running") <(checks "$1")); do
    rows=$(git show "$running:deploy/rollback-checks/$check" | sql) || rows="the query failed"
    [ -z "$rows" ] || echo "$check: $rows"
  done
}

finish() {
  local branch held resume left
  held=$(holder)
  [ -n "$held" ] || fail "nobody holds the cluster"
  branch=$(git symbolic-ref --short HEAD || true)
  [ "$held" = "$branch" ] || [ "${1:-}" = --force ] || fail "$held holds the cluster, not $branch"
  git fetch -q origin
  if [ "${1:-}" != --force ]; then
    left=$(unknown_to_main "$(git show origin/deploy:COMMIT)")
    [ -z "$left" ] || fail "delete what is in these first, main does not know them:" "$left"
  fi
  git show origin/deploy:kvirt/kloudia.yaml | k apply -f -
  rollout
  resume=$(flux get -o 'jsonpath={.metadata.annotations.kloudia\.io/trial-resume}')
  if [ "$resume" = true ]; then
    flux patch --type=merge -p '{"spec":{"suspend":false}}' >/dev/null
  fi
  flux annotate kloudia.io/trial- kloudia.io/trial-resume- >/dev/null
  echo "back on main, $(git show origin/deploy:COMMIT); objects and tables only $held adds are still there"
}

case "${1:-}" in
  status) status ;;
  try) try ;;
  done) finish "${2:-}" ;;
  *) sed -n '2,11s/^# \{0,1\}//p' "$0"; exit 1 ;;
esac
