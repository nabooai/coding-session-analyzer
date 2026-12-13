#!/usr/bin/env bash
# Documented quickstart (docs/quickstart.md) against a local image, then install.sh.
# CSA_SERVER_IMAGE selects the image. docker-compose.trial.yml is not edited.
# install.sh reads CSA_INSTALL_DIR, CSA_INSTALL_SOURCE_DIR, and CSA_INSTALL_INPUT.
#   bash server/quickstart-smoke.sh <image>
set -euo pipefail

IMAGE=${1:?usage: server/quickstart-smoke.sh <image>}
ROOT=$(cd "$(dirname "$0")/.." && pwd)
QUICK=$(mktemp -d)
INSTALL=$(mktemp -d)

cleanup() {
  status=$?
  set +e
  if [ -f "$QUICK/docker-compose.trial.yml" ]; then
    docker compose --project-directory "$QUICK" --project-name csa-quickstart \
      -f "$QUICK/docker-compose.trial.yml" down -v --remove-orphans
  fi
  if [ -f "$INSTALL/compose.yaml" ]; then
    docker compose --project-directory "$INSTALL" --project-name csa-install \
      -f "$INSTALL/compose.yaml" down -v --remove-orphans
  fi
  # migrate chowns ./data to uid 10001, which the runner cannot unlink.
  rm -rf "$QUICK" "$INSTALL" 2>/dev/null || true
  if [ -d "$QUICK" ] || [ -d "$INSTALL" ]; then
    sudo -n rm -rf "$QUICK" "$INSTALL" || true
  fi
  exit "$status"
}
trap cleanup EXIT

fail() {
  echo "quickstart-smoke: $*" >&2
  echo "----- quickstart ps -----" >&2
  docker compose --project-directory "$QUICK" --project-name csa-quickstart \
    -f "$QUICK/docker-compose.trial.yml" ps -a >&2 || true
  echo "----- quickstart logs -----" >&2
  docker compose --project-directory "$QUICK" --project-name csa-quickstart \
    -f "$QUICK/docker-compose.trial.yml" logs --no-color --tail 200 >&2 || true
  if [ -f "$INSTALL/compose.yaml" ]; then
    echo "----- install ps -----" >&2
    docker compose --project-directory "$INSTALL" --project-name csa-install \
      -f "$INSTALL/compose.yaml" ps -a >&2 || true
    echo "----- install logs -----" >&2
    docker compose --project-directory "$INSTALL" --project-name csa-install \
      -f "$INSTALL/compose.yaml" logs --no-color --tail 200 >&2 || true
  fi
  exit 1
}

wait_http() {
  url=$1
  i=0
  while [ "$i" -lt 60 ]; do
    if curl -fsS -o /dev/null "$url"; then
      return 0
    fi
    i=$((i + 1))
    sleep 2
  done
  return 1
}

assert_image() {
  cid=$(docker compose ps -q api)
  [ -n "$cid" ] || fail "api container is not running"
  actual=$(docker inspect --format '{{.Config.Image}}' "$cid")
  [ "$actual" = "$IMAGE" ] || fail "api image is '$actual', want '$IMAGE'"
}

assert_http() {
  label=$1
  if ! wait_http http://127.0.0.1:8766/api/health; then
    fail "$label: /api/health did not succeed"
  fi
  curl -fsS http://127.0.0.1:8766/api/health | python3 -c 'import json,sys; body=json.load(sys.stdin); raise SystemExit(0 if body.get("ok") is True else "health body is not ok: %r" % (body,))'
  body=$(mktemp)
  code=$(curl -sS -o "$body" -w '%{http_code}' http://127.0.0.1:8766/)
  if [ "$code" != "200" ] || ! grep -q 'id="app"' "$body"; then
    echo "GET / returned $code" >&2
    rm -f "$body"
    fail "$label: / did not return 200 with the web UI"
  fi
  rm -f "$body"
}

command -v docker >/dev/null 2>&1 || fail "docker is required"
docker image inspect "$IMAGE" >/dev/null || fail "image '$IMAGE' is not loaded locally"
command -v curl >/dev/null 2>&1 || fail "curl is required"

# Shell values must not override the .env the quickstart writes, except the image.
unset CSA_PUBLIC_URL CSA_MCP_URL CSA_AUTH CSA_AUTH_TOKEN \
  ANTHROPIC_API_KEY ANTHROPIC_BASE_URL \
  OPENAI_API_KEY OPENAI_BASE_URL OPENAI_MAIN_MODEL OPENAI_SMALL_MODEL \
  CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_USE_VERTEX
export CSA_SERVER_IMAGE="$IMAGE"

cp "$ROOT/server/docker-compose.trial.yml" "$QUICK/"
mkdir -p "$QUICK/config" "$QUICK/data"
cat > "$QUICK/.env" <<EOF
CSA_PUBLIC_URL=http://localhost:8766
CSA_MCP_URL=http://localhost:58768/mcp
CSA_SERVER_IMAGE=${IMAGE}
EOF
cat > "$QUICK/config/config.json" <<'EOF'
{"workspace": {"name": "Acme", "adminEmail": "you@acme.com"}}
EOF

cd "$QUICK"
export COMPOSE_FILE=docker-compose.trial.yml
export COMPOSE_PROJECT_NAME=csa-quickstart
resolved=$(docker compose config --format json | python3 -c 'import json,sys; print(json.load(sys.stdin)["services"]["api"]["image"])')
[ "$resolved" = "$IMAGE" ] || fail "compose resolved api image '$resolved', want '$IMAGE'"
docker compose up --pull never -d
assert_image
assert_http "quickstart"
docker compose logs migrate > "$QUICK/migrate.log"
grep -q "admin sign-in link" "$QUICK/migrate.log" || fail "migrate did not print an admin sign-in link"
docker compose down -v --remove-orphans

# install.sh has no --yes flag. Its tests feed CSA_INSTALL_INPUT=/dev/stdin.
# A regular file reopens at the first line on every read, so the answers go through a pipe.
unset COMPOSE_FILE
export COMPOSE_PROJECT_NAME=csa-install
export CSA_INSTALL_DIR="$INSTALL"
export CSA_INSTALL_SOURCE_DIR="$ROOT/server"
export CSA_INSTALL_INPUT=/dev/stdin
if ! printf '%s\n' Acme you@acme.com http://localhost:8766 3 | sh "$ROOT/install.sh"; then
  fail "install.sh failed"
fi
cd "$INSTALL"
unset COMPOSE_FILE
export COMPOSE_PROJECT_NAME=csa-install
assert_image
assert_http "install.sh"
echo "quickstart-smoke OK: $IMAGE"
