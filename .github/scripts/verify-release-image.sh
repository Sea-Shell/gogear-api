#!/usr/bin/env bash
# Prove that the image this run pushed is the release the tag names, before
# anything deploys it (BR-022 AC-9, BR-039, ARD-002). The image is fetched from
# the registry by the digest the build reported, started as a disposable
# container, and asked for GET /health. Reports every check as PASS, FAIL or
# NOT AVAILABLE and exits 1 if any check fails. Only a run in which every check
# passed writes the digest to GITHUB_OUTPUT; that output is the only digest the
# deploy job receives.
#
# Inputs (environment):
#   IMAGE_REPO       registry path without tag, docker.io/bateau/gogear-api
#   RELEASE_TAG      vMAJOR.MINOR.PATCH, the tag the release created
#   BUILD_DIGEST     sha256:<64 hex>, the digest the build step pushed
#   EXPECTED_COMMIT  full SHA of the tagged commit (verify-release-source.sh)
#   DOCKER           container CLI (default docker); needs `buildx imagetools`
#   HEALTH_WAIT_SECONDS  seconds to wait for each container (default 60)
#   GITHUB_OUTPUT    receives digest=<digest> after a full pass
#   GITHUB_STEP_SUMMARY  receives the evidence table when set
#
# Checks:
#   I-1  the registry tag resolves to the pushed digest
#   I-2  the digest is fetched from the registry and its labels name the tag
#        and the tagged commit
#   H-1  a container started from that exact digest serves /health with
#        status ok, the existing fields and version == the release tag
#   H-2  the same holds when launch-time version settings conflict
#   H-3  the container runs the image fetched in I-2
#   P-1  supplemental: BuildKit's provenance names the tagged commit as the
#        revision it built. A different revision fails; missing provenance is
#        NOT AVAILABLE and does not decide (see ARD-002).

set -uo pipefail

DOCKER=${DOCKER:-docker}
IMAGE_REPO=${IMAGE_REPO:-}
RELEASE_TAG=${RELEASE_TAG:-}
BUILD_DIGEST=${BUILD_DIGEST:-}
EXPECTED_COMMIT=${EXPECTED_COMMIT:-}
wait_seconds=${HEALTH_WAIT_SECONDS:-60}

die() {
  echo "::error::$1"
  exit 1
}

# Pre-checks: nothing else can be checked without them.
[ -n "$IMAGE_REPO" ] || die "IMAGE_REPO is empty"
[[ "$RELEASE_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "Release tag '$RELEASE_TAG' is not vMAJOR.MINOR.PATCH"
[[ "$BUILD_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] || die "Build digest '$BUILD_DIGEST' is malformed"
[[ "$EXPECTED_COMMIT" =~ ^[0-9a-f]{40}$ ]] || die "Expected commit '$EXPECTED_COMMIT' is not a full SHA"
[[ "$wait_seconds" =~ ^[0-9]+$ ]] || die "HEALTH_WAIT_SECONDS '$wait_seconds' is not a number"
for tool in "$DOCKER" jq curl; do
  command -v "$tool" >/dev/null || die "$tool is required"
done

by_digest="$IMAGE_REPO@$BUILD_DIGEST"
by_tag="$IMAGE_REPO:$RELEASE_TAG"

tmp=$(mktemp -d) || die "mktemp failed"
containers=()
ran_refs=()
ran_images=()
cleanup() {
  local c
  for c in "${containers[@]}"; do "$DOCKER" rm -f "$c" >/dev/null 2>&1 || true; done
  rm -rf "$tmp"
}
trap cleanup EXIT

failed=0
rows=()
record() { rows+=("| $1 | $2 | $3 |"); }
pass() {
  echo "$1 PASS: $2"
  record "$1" PASS "$2"
}
fail() {
  echo "$1 FAIL: $2"
  record "$1" FAIL "$2"
  failed=1
}
not_available() {
  echo "$1 NOT AVAILABLE: $2"
  record "$1" "NOT AVAILABLE" "$2"
}

first_line() { head -n 1 "$1" 2>/dev/null | cut -c1-200; }

# I-1: ask the registry, not the local cache, what the release tag names now.
tag_digest=
if "$DOCKER" buildx imagetools inspect "$by_tag" --format '{{json .Manifest}}' >"$tmp/tag.json" 2>"$tmp/tag.err" &&
  tag_digest=$(jq -r '.digest // empty' "$tmp/tag.json" 2>/dev/null) && [ -n "$tag_digest" ]; then
  if [ "$tag_digest" = "$BUILD_DIGEST" ]; then
    pass I-1 "registry tag $RELEASE_TAG resolves to the pushed digest $BUILD_DIGEST"
  else
    fail I-1 "registry tag $RELEASE_TAG resolves to $tag_digest, not the pushed digest $BUILD_DIGEST"
  fi
else
  fail I-1 "registry tag $by_tag could not be resolved: $(first_line "$tmp/tag.err")"
fi

# I-2: fetch exactly the pushed digest and read the identity it carries.
image_id=
if "$DOCKER" pull --quiet "$by_digest" >"$tmp/pull.out" 2>"$tmp/pull.err" &&
  "$DOCKER" image inspect "$by_digest" >"$tmp/image.json" 2>"$tmp/inspect.err" &&
  image_id=$(jq -r '.[0].Id // empty' "$tmp/image.json") && [ -n "$image_id" ]; then
  label_version=$(jq -r '.[0].Config.Labels["org.opencontainers.image.version"] // ""' "$tmp/image.json")
  label_revision=$(jq -r '.[0].Config.Labels["org.opencontainers.image.revision"] // ""' "$tmp/image.json")
  if [ "$label_version" = "$RELEASE_TAG" ] && [ "$label_revision" = "$EXPECTED_COMMIT" ]; then
    pass I-2 "digest fetched from the registry; labels name tag $label_version and commit $label_revision"
  else
    fail I-2 "labels of $BUILD_DIGEST name version '$label_version' and revision '$label_revision', expected $RELEASE_TAG and $EXPECTED_COMMIT"
  fi
else
  fail I-2 "digest $BUILD_DIGEST could not be fetched from the registry: $(first_line "$tmp/pull.err")$(first_line "$tmp/inspect.err")"
fi

# Config for the disposable container: nothing real, throwaway secrets, a
# database in the container's own /tmp (the image's user cannot write /app). The image listens on listen-port.
mkdir -p "$tmp/config"
chmod 755 "$tmp/config"
cat >"$tmp/config/config.yaml" <<EOF
database:
  file: /tmp/verify.db
general:
  hostname: verify.invalid
  schemes: [http]
  listen-port: "8080"
  log-level: info
auth:
  jwt-secret: "$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  jwt-audience: verify-client
  jwt-admin-audience: verify-admin
  google-client-id: verify.invalid
  google-client-secret: verify
  google-redirect-url: http://localhost/verify
EOF
chmod 644 "$tmp/config/config.yaml"

# run_health <check id> <description> [docker create args...]
# Starts the digest as a container, waits for /health and checks the body.
run_health() {
  local id=$1 what=$2
  shift 2
  local name="gogear-verify-$$-$id" port code body_ok=0 i
  # Never start a container from whatever the local daemon may hold under
  # this reference: only an image fetched in I-2 counts.
  if [ -z "$image_id" ]; then
    fail "$id" "$what: not run, the digest was not fetched from the registry"
    return
  fi
  if ! "$DOCKER" create --name "$name" -p 127.0.0.1::8080 \
    -v "$tmp/config:/config:ro" "$@" "$by_digest" --config /config/config.yaml \
    >"$tmp/create.out" 2>"$tmp/create.err"; then
    fail "$id" "$what: container could not be created: $(first_line "$tmp/create.err")"
    return
  fi
  containers+=("$name")
  # H-3 evidence, read from the created container: what it was asked to run
  # and which image that resolved to.
  ran_refs+=("$("$DOCKER" inspect --format '{{.Config.Image}}' "$name" 2>/dev/null)")
  ran_images+=("$("$DOCKER" inspect --format '{{.Image}}' "$name" 2>/dev/null)")
  if ! "$DOCKER" start "$name" >"$tmp/start.out" 2>"$tmp/start.err"; then
    fail "$id" "$what: container could not be started: $(first_line "$tmp/start.err")"
    return
  fi
  port=$("$DOCKER" port "$name" 8080/tcp 2>/dev/null | head -n 1 | sed 's/.*://')
  if ! [[ "$port" =~ ^[0-9]+$ ]]; then
    fail "$id" "$what: no published port for the container"
    return
  fi
  code=000
  for ((i = 0; i < wait_seconds; i++)); do
    code=$(curl -sS --max-time 3 -o "$tmp/health.json" -w '%{http_code}' "http://127.0.0.1:$port/health" 2>/dev/null) || code=000
    [ "$code" = 200 ] && break
    if [ "$("$DOCKER" inspect --format '{{.State.Running}}' "$name" 2>/dev/null)" != true ]; then break; fi
    sleep 1
  done
  if [ "$code" != 200 ]; then
    fail "$id" "$what: GET /health answered HTTP $code, not 200"
    "$DOCKER" logs --tail 15 "$name" 2>&1 | cut -c1-300 | sed 's/^/    container log: /'
    return
  fi
  if jq -e --arg v "$RELEASE_TAG" '
      type == "object" and .status == "ok"
      and (.name | type == "string" and length > 0)
      and (.updated | type == "string" and length > 0)
      and (.documentation | type == "string" and length > 0)
      and .version == $v' "$tmp/health.json" >/dev/null 2>&1; then
    body_ok=1
  fi
  if [ "$body_ok" = 1 ]; then
    pass "$id" "$what: HTTP 200, status ok, version $RELEASE_TAG"
  else
    fail "$id" "$what: HTTP 200 but body is not status ok with version $RELEASE_TAG: $(jq -c '{status, version}' "$tmp/health.json" 2>/dev/null | cut -c1-120)"
  fi
}

run_health H-1 "launched without any version setting"
run_health H-2 "launched with conflicting version settings" \
  -e VERSION=v0.0.0-conflict -e APP_VERSION=v0.0.0-conflict -e GOGEAR_VERSION=v0.0.0-conflict

# H-3: what ran is the digest fetched from the registry, not another image.
h3_bad=
for i in "${!ran_refs[@]}"; do
  if [ "${ran_refs[$i]}" != "$by_digest" ] || [ "${ran_images[$i]#sha256:}" != "${image_id#sha256:}" ]; then
    h3_bad="container ran '${ran_refs[$i]}' (image '${ran_images[$i]}')"
  fi
done
if [ -z "$image_id" ] || [ "${#ran_refs[@]}" -eq 0 ]; then
  fail H-3 "no container was created from the fetched image"
elif [ -n "$h3_bad" ]; then
  fail H-3 "$h3_bad, expected $by_digest (image '$image_id')"
else
  pass H-3 "${#ran_refs[@]} container(s) ran $by_digest (image ID $image_id)"
fi

# P-1: supplemental. BuildKit records the revision of the context it built.
if "$DOCKER" buildx imagetools inspect "$by_digest" --format '{{json .Provenance}}' >"$tmp/prov.json" 2>"$tmp/prov.err" &&
  revisions=$(jq -r '[.. | objects | (.vcs? | objects | .revision?), ."vcs:revision"? | strings] | unique | .[]' "$tmp/prov.json" 2>/dev/null) &&
  [ -n "$revisions" ]; then
  if [ "$revisions" = "$EXPECTED_COMMIT" ]; then
    pass P-1 "provenance records revision $EXPECTED_COMMIT"
  else
    fail P-1 "provenance records revision(s) $(tr '\n' ' ' <<<"$revisions")instead of $EXPECTED_COMMIT"
  fi
else
  not_available P-1 "no VCS revision in the image's provenance; this supplemental check did not decide"
fi

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    echo "### Release image verification"
    echo
    echo "| tag | commit | digest |"
    echo "|---|---|---|"
    echo "| \`$RELEASE_TAG\` | \`$EXPECTED_COMMIT\` | \`$BUILD_DIGEST\` |"
    echo
    echo "| check | result | detail |"
    echo "|---|---|---|"
    printf '%s\n' "${rows[@]}"
  } >>"$GITHUB_STEP_SUMMARY"
fi

if [ "$failed" -ne 0 ]; then
  echo "::error::Release image verification failed; the release is not deployed"
  exit 1
fi

echo "Release image verified: $RELEASE_TAG, commit $EXPECTED_COMMIT, digest $BUILD_DIGEST"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "digest=$BUILD_DIGEST" >>"$GITHUB_OUTPUT"
fi
