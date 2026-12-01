#!/usr/bin/env bash
# Tests verify-release-image.sh with a stub docker and curl (BR-022 AC-9,
# BR-039, ARD-002): the digest the build pushed must be what the registry tag
# names, must carry the tag and commit labels, and a container started from
# exactly that digest must serve /health with the release version. Any other
# outcome fails and writes no digest for the deploy. The stubs prove the
# script's decisions; the real registry, BuildKit and container behavior are
# rehearsed by rehearse-release-path.sh. Needs bash and jq.
# Run from anywhere: bash .github/scripts/verify-release-image_test.sh

set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$here/verify-release-image.sh
command -v jq >/dev/null || { echo "jq is required" >&2; exit 2; }

root=$(mktemp -d) || exit 2
trap 'rm -rf "$root"' EXIT

# --- stubs ----------------------------------------------------------------
# docker serves fixtures from $FIXTURES and records every call in
# $FIXTURES/calls. The container's name ends in the check id; the published
# port is 40001 for H-1 and 40002 for H-2, which the curl stub maps back.
mkdir "$root/bin"
cat >"$root/bin/docker" <<'STUB'
#!/usr/bin/env bash
echo "$*" >>"$FIXTURES/calls"
case "$1" in
buildx)
  if [[ "$*" == *'{{json .Manifest}}'* ]]; then
    if [ -f "$FIXTURES/tag.err" ]; then cat "$FIXTURES/tag.err" >&2; exit 1; fi
    cat "$FIXTURES/manifest.json"
  elif [[ "$*" == *'{{json .Provenance}}'* ]]; then
    if [ -f "$FIXTURES/prov.err" ]; then cat "$FIXTURES/prov.err" >&2; exit 1; fi
    cat "$FIXTURES/prov.json"
  else
    echo "stub docker: unexpected buildx call: $*" >&2; exit 98
  fi ;;
pull)
  if [ -f "$FIXTURES/pull.err" ]; then cat "$FIXTURES/pull.err" >&2; exit 1; fi ;;
image)
  if [ -f "$FIXTURES/image.err" ]; then cat "$FIXTURES/image.err" >&2; exit 1; fi
  cat "$FIXTURES/image.json" ;;
create)
  name=
  prev=
  image=
  for a in "$@"; do
    [ "$prev" = --name ] && name=$a
    [ "$a" = --config ] && image=$prev
    prev=$a
  done
  [ -f "$FIXTURES/create.err" ] && { cat "$FIXTURES/create.err" >&2; exit 1; }
  echo "$name" >>"$FIXTURES/created"
  # Config.Image is what the container was asked to run unless a fixture says
  # the container resolved another reference.
  echo "${RAN_REF_OVERRIDE:-$image}" >"$FIXTURES/ctr-$name.ref"
  echo "${RAN_IMAGE_OVERRIDE:-$(jq -r '.[0].Id' "$FIXTURES/image.json")}" >"$FIXTURES/ctr-$name.image"
  echo "$name" ;;
start)
  [ -f "$FIXTURES/start.err" ] && { cat "$FIXTURES/start.err" >&2; exit 1; }
  exit 0 ;;
port)
  case "$2" in *H-1) echo "127.0.0.1:40001" ;; *H-2) echo "127.0.0.1:40002" ;; esac ;;
inspect)
  name=${*: -1}
  case "$*" in
  *'{{.Config.Image}}'*) cat "$FIXTURES/ctr-$name.ref" ;;
  *'{{.Image}}'*) cat "$FIXTURES/ctr-$name.image" ;;
  *'{{.State.Running}}'*) echo "${CONTAINER_RUNNING:-true}" ;;
  esac ;;
logs) echo "stub log line" ;;
rm) echo "$3" >>"$FIXTURES/removed" ;;
*) echo "stub docker: unexpected call: $*" >&2; exit 99 ;;
esac
STUB
cat >"$root/bin/curl" <<'STUB'
#!/usr/bin/env bash
# curl -sS --max-time N -o FILE -w '%{http_code}' URL
out=
url=${*: -1}
while [ $# -gt 0 ]; do
  [ "$1" = -o ] && out=$2
  shift
done
port=${url#http://127.0.0.1:}
port=${port%%/*}
[ -f "$FIXTURES/code-$port" ] || { echo 000; exit 7; }
cp "$FIXTURES/health-$port.json" "$out"
cat "$FIXTURES/code-$port"
STUB
chmod +x "$root/bin/docker" "$root/bin/curl"

# --- fixtures ---------------------------------------------------------------
hex() { printf '%s%0*d' "$1" $((64 - ${#1})) 0; }
REPO=registry.test/bateau/gogear-api
TAG=v4.13.0
DIGEST=sha256:$(hex 5b444c61)
OTHER=sha256:$(hex deadbeef)
COMMIT=$(printf 'a1%.0s' {1..20})
OTHER_COMMIT=$(printf 'b2%.0s' {1..20})

# fresh <dir>: a known-good fixture set; each test then breaks one thing.
fresh() {
  FIXTURES=$root/fx-$1
  rm -rf "$FIXTURES"
  mkdir -p "$FIXTURES"
  jq -n --arg d "$DIGEST" '{mediaType: "application/vnd.oci.image.index.v1+json", digest: $d}' >"$FIXTURES/manifest.json"
  jq -n --arg t "$TAG" --arg c "$COMMIT" '[{Id: "sha256:imageid0001", Config: {Labels: {"org.opencontainers.image.version": $t, "org.opencontainers.image.revision": $c}}}]' >"$FIXTURES/image.json"
  jq -n --arg c "$COMMIT" '{SLSA: {runDetails: {metadata: {buildkit_metadata: {vcs: {revision: $c}}}}}}' >"$FIXTURES/prov.json"
  health 40001 200 "$TAG"
  health 40002 200 "$TAG"
  export FIXTURES
}
# health <port> <http code> <version> [status]
health() {
  jq -n --arg v "$3" --arg s "${4:-ok}" '{status: $s, name: "GoGear-api", updated: "01.12.2026 12:00:00", documentation: "https://example.test", version: $v}' >"$FIXTURES/health-$1.json"
  echo "$2" >"$FIXTURES/code-$1"
}

pass=0
failures=0
check() {
  if [ "$2" -eq 0 ]; then
    pass=$((pass + 1))
  else
    echo "FAIL: $1"
    failures=$((failures + 1))
  fi
}
run() {
  : >"$root/gh_output"
  out=$(env PATH="$root/bin:$PATH" DOCKER=docker IMAGE_REPO=$REPO RELEASE_TAG=$TAG BUILD_DIGEST=$DIGEST EXPECTED_COMMIT=$COMMIT \
    HEALTH_WAIT_SECONDS=1 GITHUB_OUTPUT="$root/gh_output" "$@" bash "$script" 2>&1)
  rc=$?
}
has() { grep -qF -- "$1" <<<"$out"; }
calls() { cat "$FIXTURES/calls" 2>/dev/null; }
# verdict <description> <expected exit 0|1> [<line fragment that must appear>]
verdict() {
  local want=$2
  check "$1: exit $want (got $rc)" "$([ "$rc" -eq "$want" ] && echo 0 || echo 1)"
  if [ "$want" -eq 0 ]; then
    check "$1: digest written for the deploy" "$(grep -qx "digest=$DIGEST" "$root/gh_output" && echo 0 || echo 1)"
  else
    check "$1: no digest written for the deploy" "$([ -s "$root/gh_output" ] && echo 1 || echo 0)"
  fi
  [ -z "${3:-}" ] || check "$1: reports '$3'" "$(has "$3" && echo 0 || echo 1)"
}
removed_all() { # every created container was removed
  local c ok=0
  for c in $(cat "$FIXTURES/created" 2>/dev/null); do
    grep -qx "$c" "$FIXTURES/removed" 2>/dev/null || ok=1
  done
  echo $ok
}

# 1. Everything matches.
fresh ok
run
verdict "matching tag, digest, labels and /health" 0
check "ok: I-1, I-2, H-1, H-2, H-3, P-1 all PASS" "$(for c in I-1 I-2 H-1 H-2 H-3 P-1; do has "$c PASS" || exit 1; done; echo $?)"
check "ok: the tag was resolved in the registry" "$(calls | grep -q "buildx imagetools inspect $REPO:$TAG " && echo 0 || echo 1)"
check "ok: the digest was pulled" "$(calls | grep -qx "pull --quiet $REPO@$DIGEST" && echo 0 || echo 1)"
check "ok: containers were created from the digest only" "$(calls | grep '^create ' | grep -v " $REPO@$DIGEST --config " | grep -q . && echo 1 || echo 0)"
check "ok: both containers were created" "$([ "$(wc -l <"$FIXTURES/created")" -eq 2 ] && echo 0 || echo 1)"
check "ok: the conflicting launch settings reached the second container" "$(calls | grep '^create ' | grep -c 'VERSION=v0.0.0-conflict' | grep -qx 1 && echo 0 || echo 1)"
check "ok: the first container had no version setting" "$(calls | grep '^create .*-H-1 ' | grep -q 'VERSION' && echo 1 || echo 0)"
check "ok: containers removed" "$(removed_all)"

# 2. The registry tag names a different digest (a mutable tag moved).
fresh tagmoved
jq -n --arg d "$OTHER" '{digest: $d}' >"$FIXTURES/manifest.json"
run
verdict "tag resolves to another digest" 1 "I-1 FAIL"

# 3. The tag cannot be resolved.
fresh notag
echo "ERROR: $REPO:$TAG: not found" >"$FIXTURES/tag.err"
run
verdict "tag unavailable in the registry" 1 "I-1 FAIL"

# 4. The pushed digest cannot be fetched: nothing runs, and a local image does not stand in.
fresh nopull
echo "manifest unknown" >"$FIXTURES/pull.err"
run
verdict "digest cannot be pulled" 1 "I-2 FAIL"
check "nopull: nothing was run from a local image" "$(calls | grep -q '^start' && echo 1 || echo 0)"

# 5. The image labels name another tag or another commit.
fresh labeltag
jq '.[0].Config.Labels["org.opencontainers.image.version"] = "v4.12.0"' "$FIXTURES/image.json" >"$FIXTURES/x" && mv "$FIXTURES/x" "$FIXTURES/image.json"
run
verdict "label names another version" 1 "I-2 FAIL"
fresh labelrev
jq --arg c "$OTHER_COMMIT" '.[0].Config.Labels["org.opencontainers.image.revision"] = $c' "$FIXTURES/image.json" >"$FIXTURES/x" && mv "$FIXTURES/x" "$FIXTURES/image.json"
run
verdict "label names another commit" 1 "I-2 FAIL"
fresh nolabels
jq '.[0].Config.Labels = null' "$FIXTURES/image.json" >"$FIXTURES/x" && mv "$FIXTURES/x" "$FIXTURES/image.json"
run
verdict "no labels" 1 "I-2 FAIL"

# 6. The image serves the wrong version.
fresh dev
health 40001 200 dev
health 40002 200 dev
run
verdict "image reports dev" 1 "H-1 FAIL"
check "dev: the failing check names the versions" "$(has 'version' && echo 0 || echo 1)"
check "dev: containers removed" "$(removed_all)"
fresh oldtag
health 40001 200 v4.12.0
health 40002 200 v4.12.0
run
verdict "image reports an older release" 1 "H-1 FAIL"
fresh noversion
jq 'del(.version)' "$FIXTURES/health-40001.json" >"$FIXTURES/x" && mv "$FIXTURES/x" "$FIXTURES/health-40001.json"
run
verdict "/health has no version field" 1 "H-1 FAIL"
fresh emptyversion
health 40001 200 ""
run
verdict "/health reports an empty version" 1 "H-1 FAIL"

# 7. A launch-time setting replaces the version.
fresh launchenv
health 40002 200 v0.0.0-conflict
run
verdict "launch settings change the reported version" 1 "H-2 FAIL"
check "launchenv: H-1 still passed" "$(has 'H-1 PASS' && echo 0 || echo 1)"

# 8. /health is not healthy, or changed shape.
fresh e500
health 40001 500 "$TAG"
run
verdict "/health answers 500" 1 "H-1 FAIL"
fresh unreachable
rm "$FIXTURES/code-40001"
run
verdict "/health unreachable" 1 "H-1 FAIL"
check "unreachable: the container log is shown" "$(has 'container log: stub log line' && echo 0 || echo 1)"
fresh degraded
health 40001 200 "$TAG" degraded
run
verdict "/health status is not ok" 1 "H-1 FAIL"
fresh nofield
jq 'del(.documentation)' "$FIXTURES/health-40001.json" >"$FIXTURES/x" && mv "$FIXTURES/x" "$FIXTURES/health-40001.json"
run
verdict "an existing /health field is missing" 1 "H-1 FAIL"

# 9. The container did not run the fetched digest (a local image or another digest).
fresh otherref
run RAN_REF_OVERRIDE="$REPO:$TAG"
verdict "container ran the tag, not the digest" 1 "H-3 FAIL"
fresh otherimage
run RAN_IMAGE_OVERRIDE="sha256:localimage9999"
verdict "container ran another image" 1 "H-3 FAIL"
fresh nostart
echo "no such image" >"$FIXTURES/create.err"
run
verdict "container cannot be created" 1 "H-1 FAIL"
check "nostart: H-3 fails when nothing ran" "$(has 'H-3 FAIL' && echo 0 || echo 1)"

# 10. Supplemental provenance: a different revision fails; absence does not decide.
fresh provwrong
jq -n --arg c "$OTHER_COMMIT" '{SLSA: {runDetails: {metadata: {buildkit_metadata: {vcs: {revision: $c}}}}}}' >"$FIXTURES/prov.json"
run
verdict "provenance names another revision" 1 "P-1 FAIL"
fresh provdirty
jq -n --arg c "$COMMIT-dirty" '{SLSA: {runDetails: {metadata: {buildkit_metadata: {vcs: {revision: $c}}}}}}' >"$FIXTURES/prov.json"
run
verdict "provenance names a dirty revision" 1 "P-1 FAIL"
fresh provmulti
jq -n --arg c "$COMMIT" --arg o "$OTHER_COMMIT" '{"linux/amd64": {SLSA: {runDetails: {metadata: {buildkit_metadata: {vcs: {revision: $c}}}}}}, "linux/arm64": {SLSA: {runDetails: {metadata: {buildkit_metadata: {vcs: {revision: $o}}}}}}}' >"$FIXTURES/prov.json"
run
verdict "a platform's provenance names another revision" 1 "P-1 FAIL"
fresh provargs
jq -n --arg c "$COMMIT" '{SLSA: {buildDefinition: {externalParameters: {request: {args: {"vcs:revision": $c}}}}}}' >"$FIXTURES/prov.json"
run
verdict "revision found in the request args" 0 "P-1 PASS"
fresh provnull
echo null >"$FIXTURES/prov.json"
run
verdict "no provenance (null)" 0 "P-1 NOT AVAILABLE"
fresh provmissing
echo "no provenance" >"$FIXTURES/prov.err"
run
verdict "provenance cannot be read" 0 "P-1 NOT AVAILABLE"
fresh provempty
echo '{"SLSA":{"runDetails":{"metadata":{}}}}' >"$FIXTURES/prov.json"
run
verdict "provenance without a revision" 0 "P-1 NOT AVAILABLE"

# 11. Inputs: a malformed value stops before anything is fetched.
fresh badinput
run BUILD_DIGEST="v4.13.0"
verdict "tag instead of a digest" 1 "::error::Build digest"
check "badinput: nothing was called" "$([ -s "$FIXTURES/calls" ] && echo 1 || echo 0)"
run BUILD_DIGEST="sha256:abc"
verdict "short digest" 1 "::error::Build digest"
run RELEASE_TAG="latest"
verdict "non-release tag" 1 "::error::Release tag"
run EXPECTED_COMMIT="main"
verdict "branch name instead of a commit" 1 "::error::Expected commit"
run IMAGE_REPO=
verdict "empty repository" 1 "::error::IMAGE_REPO"
run DOCKER=no-such-docker
verdict "missing docker" 1 "::error::no-such-docker is required"

# 12. Step summary lists the evidence.
fresh summary
run GITHUB_STEP_SUMMARY="$root/summary"
check "summary: names tag, commit and digest" "$(grep -q "$TAG" "$root/summary" && grep -q "$COMMIT" "$root/summary" && grep -q "$DIGEST" "$root/summary" && echo 0 || echo 1)"

if [ "$failures" -ne 0 ]; then
  echo "$failures check(s) failed, $pass passed"
  exit 1
fi
echo "all $pass checks passed"
