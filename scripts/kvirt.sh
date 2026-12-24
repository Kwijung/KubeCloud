#!/usr/bin/env bash
# Tries a branch on the kvirt cluster (http://192.168.140.99), one branch at a time.
#
#   ./scripts/kvirt.sh status   what runs there, and which branch holds the cluster
#   ./scripts/kvirt.sh try      stop Flux and deploy the pushed commit of the current branch
#   ./scripts/kvirt.sh done     go back to main and give the cluster free again
#
# try may be repeated after another push. "done --force" frees a cluster another branch left behind.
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

finish() {
  local branch held resume
  held=$(holder)
  [ -n "$held" ] || fail "nobody holds the cluster"
  branch=$(git symbolic-ref --short HEAD || true)
  [ "$held" = "$branch" ] || [ "${1:-}" = --force ] || fail "$held holds the cluster, not $branch"
  git fetch -q origin deploy
  git show FETCH_HEAD:kvirt/kloudia.yaml | k apply -f -
  rollout
  resume=$(flux get -o 'jsonpath={.metadata.annotations.kloudia\.io/trial-resume}')
  if [ "$resume" = true ]; then
    flux patch --type=merge -p '{"spec":{"suspend":false}}' >/dev/null
  fi
  flux annotate kloudia.io/trial- kloudia.io/trial-resume- >/dev/null
  echo "back on main, $(git show FETCH_HEAD:COMMIT); objects and tables only $held adds are still there"
}

case "${1:-}" in
  status) status ;;
  try) try ;;
  done) finish "${2:-}" ;;
  *) sed -n '2,10s/^# \{0,1\}//p' "$0"; exit 1 ;;
esac
