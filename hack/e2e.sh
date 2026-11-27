#!/usr/bin/env bash
# End-to-end test: build the images, install the Helm chart into a cluster,
# and run test/e2e against an in-cluster fake UniFi API.
#
#   hack/e2e.sh                      # ferry (default): a dedicated profile, deleted afterwards
#   E2E_CLUSTER=kind hack/e2e.sh     # kind, for Linux / CI
#   E2E_CLUSTER=current hack/e2e.sh  # the current kube context; images must already be pullable
#
# KEEP_CLUSTER=1 keeps the cluster (and the test's resources) for debugging.
# FERRY_E2E_PROFILE picks the ferry profile (default: unifi-e2e).
set -euo pipefail

cd "$(dirname "$0")/.."

cluster=${E2E_CLUSTER:-ferry}
keep=${KEEP_CLUSTER:-0}
tag="e2e-$(date +%s)"
operator_image=${E2E_OPERATOR_IMAGE:-unifi-operator:$tag}
fake_image=${E2E_FAKE_IMAGE:-fake-unifi:$tag}
created=0

# The fake UniFi API is cross-compiled here and packaged by a copy-only Dockerfile.
fake_ctx=$(mktemp -d)
build_fake() {
  log "compiling fake-unifi for linux/$(go env GOARCH)"
  CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -trimpath -o "$fake_ctx/fake-unifi" ./cmd/fake-unifi
  cp test/e2e/fake-unifi.Dockerfile "$fake_ctx/Dockerfile"
}

log() { printf '\033[1m==> %s\033[0m\n' "$*"; }

cleanup() {
  status=$?
  rm -rf "$fake_ctx"
  if [[ $keep == 1 ]]; then
    log "keeping cluster (KEEP_CLUSTER=1); context: $context"
  elif [[ $created == 1 ]]; then
    log "deleting $cluster cluster"
    case $cluster in
      ferry) ferry -p "$profile" down --purge || true ;;
      kind) kind delete cluster --name "$kind_name" || true ;;
    esac
  fi
  exit $status
}
trap cleanup EXIT

case $cluster in
  ferry)
    command -v ferry >/dev/null || { echo "ferry is not installed: https://get.ferry.kurpuis.com" >&2; exit 1; }
    profile=${FERRY_E2E_PROFILE:-unifi-e2e}
    context=ferry-$profile
    if ! ferry -p "$profile" status >/dev/null 2>&1 || ! kubectl --context "$context" get --raw /readyz >/dev/null 2>&1; then
      log "starting ferry profile $profile"
      ferry -p "$profile" up
      created=1
    fi
    log "building $operator_image"
    ferry -p "$profile" image build --quiet -t "$operator_image" .
    build_fake
    log "building $fake_image"
    ferry -p "$profile" image build --quiet -t "$fake_image" "$fake_ctx"
    ;;
  kind)
    kind_name=${KIND_CLUSTER:-unifi-e2e}
    context=kind-$kind_name
    if ! kind get clusters | grep -qx "$kind_name"; then
      log "creating kind cluster $kind_name"
      kind create cluster --name "$kind_name" --wait 2m
      created=1
    fi
    log "building images"
    docker build -t "$operator_image" .
    build_fake
    docker build -t "$fake_image" "$fake_ctx"
    kind load docker-image --name "$kind_name" "$operator_image" "$fake_image"
    ;;
  current)
    context=$(kubectl config current-context)
    ;;
  *)
    echo "unknown E2E_CLUSTER=$cluster (ferry, kind or current)" >&2
    exit 1
    ;;
esac

log "running e2e tests against $context"
E2E_CONTEXT=$context E2E_OPERATOR_IMAGE=$operator_image E2E_FAKE_IMAGE=$fake_image E2E_KEEP=$keep \
  go test -tags e2e ./test/e2e -count=1 -v -timeout 20m
