#!/usr/bin/env bash
# Test the exact images built for this CPU before publishing any tags.
set -euo pipefail
umask 077

root=$(cd "$(dirname "$0")/../.." && pwd)
# Docker VMs may only share the checkout, not the system temp directory.
work=$(mktemp -d "$root/.acceptance.XXXXXXXX")
project="ik-accept-$(basename "$work" | tr -cd '[:alnum:]' | tr '[:upper:]' '[:lower:]')"
started=false
compose() {
  docker compose -p "$project" -f docker-compose.yml -f acceptance.yml "$@"
}
finish() {
  local status=$?
  set +e
  if [[ "$started" == true ]]; then
    if (( status != 0 )); then
      compose ps -a
      compose logs --no-color --tail 18 api db redis rustfs caddy frontend
    fi
    compose down --volumes --remove-orphans --timeout 10 >/dev/null || status=1
  fi
  rm -rf -- "$work"
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT TERM

# Neither Compose interpolation nor the application's optional env_file
# should see a developer's .env, service keys or local overrides.
unset COMPOSE_FILE COMPOSE_PROFILES COMPOSE_ENV_FILES DOCKER_DEFAULT_PLATFORM
export APP_DOMAIN=gateway.test TLS_EMAIL=internal BASIC_AUTH_USER=acceptance
export BASIC_AUTH_PASSWORD ENCRYPTION_KEYS
BASIC_AUTH_PASSWORD=$(openssl rand -hex 20)
ENCRYPTION_KEYS="test:$(openssl rand -base64 32)"
cp "$root"/deployment/{docker-compose.yml,caddy-entrypoint.sh} "$work/"
test -x "$work/caddy-entrypoint.sh"
cp "$root/.github/scripts/acceptance.yml" "$work/"
cd "$work"
mkdir checks
cp "$root/.github/scripts/acceptance.mjs" checks/

[[ "$GITHUB_REPOSITORY" =~ ^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$ ]]
[[ "$SERVER_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]
[[ "$GITHUB_SHA" =~ ^[0-9a-f]{40}$ ]]
[[ "$RELEASE_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][[:alnum:].-]+)?$ ]]
[[ "$ARCH" == arm64 || "$ARCH" == amd64 ]]
export SERVER_IMAGE="ghcr.io/$GITHUB_REPOSITORY-server@$SERVER_DIGEST"
unset FRONTEND_IMAGE
services=(api)
images=("$SERVER_IMAGE")
probe_options=(-e "STACK=$GITHUB_REPOSITORY")
expected_services=4
if [[ "$GITHUB_REPOSITORY" == crestalnetwork/intentkit ]]; then
  [[ "$FRONTEND_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]
  export FRONTEND_IMAGE="ghcr.io/$GITHUB_REPOSITORY-frontend@$FRONTEND_DIGEST"
  services+=(caddy)
  expected_services=6
  images+=("$FRONTEND_IMAGE")
  probe_options+=(-e NODE_EXTRA_CA_CERTS=/checks/gateway.crt)
fi

compose config --format json | jq -e '
  .networks.default.internal and
  ([.services[].ports[]?] | length == 0) and
  ([.services.db, .services.redis, .services.rustfs, .services.caddy, .services.probe]
    | all(.image | test("@sha256:[a-f0-9]{64}$"))) and
  .services.api.image == env.SERVER_IMAGE and
  (.services.frontend.image == (env.FRONTEND_IMAGE // "unused"))' >/dev/null
if [[ "${1:-}" == --check ]]; then
  echo "Validated Compose isolation and pins for $GITHUB_REPOSITORY"
  exit 0
fi

for image in "${images[@]}"; do
  docker image inspect "$image" >/dev/null 2>&1 || docker pull --quiet "$image"
  actual=$(docker image inspect "$image" --format '{{.Os}}/{{.Architecture}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "org.opencontainers.image.version"}}')
  [[ "$actual" == "linux/$ARCH $GITHUB_SHA ${RELEASE_TAG#v}" ]] || {
    echo "Unexpected architecture, revision or version: $actual" >&2
    exit 1
  }
done
started=true
compose up -d --wait --wait-timeout 180 --quiet-pull "${services[@]}"
[[ "$(compose exec -T api printenv RELEASE)" == "$RELEASE_TAG" ]]
# Check the running service after Compose has applied its overrides.
compose exec -T api sh -ec '
  test "$(readlink /proc/1/exe)" = /intentkit
  for name in python python3 pip pip3; do
    if command -v "$name" >/dev/null 2>&1; then
      echo "Unexpected server runtime component: $name" >&2
      exit 1
    fi
  done
'
echo "Go server entrypoint and runtime verified"
if [[ -n "${FRONTEND_IMAGE:-}" ]]; then
  compose exec -T frontend grep -rqF "$RELEASE_TAG" .next/static/chunks
  for _ in {1..30}; do
    if compose exec -T caddy cat /data/caddy/pki/authorities/local/root.crt >checks/gateway.crt 2>/dev/null; then break; fi
    sleep 1
  done
  test -s checks/gateway.crt
fi
compose run --rm --no-deps --use-aliases -T "${probe_options[@]}" probe
compose exec -T api /intentkit migrate
compose exec -T api /intentkit check
ids=$(compose ps -q)
[[ "$(wc -w <<<"$ids")" -eq "$expected_services" ]]
for id in $ids; do
  [[ "$(docker inspect -f '{{.State.Running}} {{.RestartCount}}' "$id")" == "true 0" ]]
done
echo "Verified $RELEASE_TAG linux/$ARCH with ${services[*]}"
