#!/usr/bin/env bash
# Local, no-publish rehearsal of the release build path (BR-022 AC-9, BR-039,
# ARD-002) with the real scripts, the repository's Dockerfile, a real BuildKit
# build and a disposable registry on localhost. It writes nothing outside this
# machine. It is not run by CI.
#
# It repeats what the build job of release.yaml does, in the same order:
#   verify source -> build and push -> verify source again -> verify image
# and treats "the digest in the verifier's GITHUB_OUTPUT" as the deploy input.
# Cases show which deploy input each wrong or right situation produces:
#   good            tag checkout, version embedded: a deploy input exists
#   wrong-ref       checkout is the triggering ref, not the tag: no build
#   dirty           workspace differs from the tag: no build
#   wrong-source    the image is built from another commit but carries the
#                   release tag as its version and label: only P-1 notices
#   wrong-version   built from the tag without the version: H-1 and H-2 fail
#   wrong-digest    pushed digest is not what the tag names (tag moved): I-1
#   missing-digest  digest absent from the registry, a local image that serves
#                   the right version does not stand in: I-2 and H-*
#
# Requirements: a docker CLI with buildx talking to a daemon that can run
# privileged moby/buildkit and registry containers (Docker, or Podman's API
# socket), git, jq, curl. The daemon must allow plain HTTP to
# localhost:$REHEARSAL_PORT. Images are pulled from docker.io (read only).
#
# Environment:
#   DOCKER            container CLI (default docker)
#   REHEARSAL_PORT    registry port on 127.0.0.1 (default 5055)
#   REHEARSAL_COMMIT  commit of this repository to rehearse (default HEAD)
#   REHEARSAL_KEEP    set to 1 to keep the temporary directory
# Exit code 0 only if every case behaved as expected.

set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(git -C "$here" rev-parse --show-toplevel) || exit 2
DOCKER=${DOCKER:-docker}
PORT=${REHEARSAL_PORT:-5055}
COMMIT=${REHEARSAL_COMMIT:-HEAD}
REG=localhost:$PORT
REPO=$REG/gogear-api
TAG=v99.0.0
suffix=$$

for tool in "$DOCKER" git jq curl; do command -v "$tool" >/dev/null || { echo "$tool is required" >&2; exit 2; }; done

work=$(mktemp -d /tmp/rehearse-release.XXXXXX) || exit 2
registry=rehearsal-registry-$suffix
builder=rehearsal-builder-$suffix
cleanup() {
  "$DOCKER" rm -f "$registry" >/dev/null 2>&1
  "$DOCKER" buildx rm "$builder" >/dev/null 2>&1
  if [ "${REHEARSAL_KEEP:-}" = 1 ]; then echo "kept $work"; else rm -rf "$work"; fi
}
trap cleanup EXIT

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=rehearsal GIT_AUTHOR_EMAIL=r@localhost GIT_COMMITTER_NAME=rehearsal GIT_COMMITTER_EMAIL=r@localhost

echo "== environment"
echo "docker: $("$DOCKER" version --format '{{.Client.Version}} client, {{.Server.Version}} server ({{.Server.Os}})' 2>&1 | head -n 1)"
echo "buildx: $("$DOCKER" buildx version 2>&1 | head -n 1)"
echo "rehearsed commit: $(git -C "$repo_root" rev-parse "$COMMIT")"
echo "registry: $REG (disposable container $registry)"

"$DOCKER" run -d --rm --name "$registry" -p "127.0.0.1:$PORT:5000" docker.io/library/registry:3 >/dev/null || { echo "registry did not start" >&2; exit 2; }
for _ in $(seq 1 30); do curl -fsS -o /dev/null "http://$REG/v2/" 2>/dev/null && break; sleep 1; done
curl -fsS -o /dev/null "http://$REG/v2/" || { echo "registry not reachable" >&2; exit 2; }
"$DOCKER" buildx create --name "$builder" --driver docker-container --driver-opt network=host >/dev/null || exit 2
"$DOCKER" buildx inspect --builder "$builder" --bootstrap >/dev/null 2>&1 || { echo "buildkit did not start" >&2; exit 2; }
echo "buildkit: $("$DOCKER" buildx inspect --builder "$builder" 2>/dev/null | grep -m1 'BuildKit version' | sed 's/  */ /g')"

# --- the repository under test: tag v99.0.0 on commit A, one more commit B -
src=$work/src
git clone --quiet --no-hardlinks "$repo_root" "$src" || exit 2
git -C "$src" checkout --quiet --detach "$(git -C "$repo_root" rev-parse "$COMMIT")" || exit 2
commit_a=$(git -C "$src" rev-parse HEAD)
git -C "$src" tag -a "$TAG" -m "$TAG" "$commit_a"
git -C "$src" checkout --quiet -b rehearsal-main
echo "later commit B" >"$src/docs/rehearsal-marker.txt"
git -C "$src" add docs/rehearsal-marker.txt
git -C "$src" commit --quiet -m "B: a later commit on main"
commit_b=$(git -C "$src" rev-parse HEAD)
echo "tag $TAG -> commit A $commit_a; main -> commit B $commit_b"

results=()
bad=0
ok_case() { results+=("PASS  $1"); echo "CASE PASS: $1"; }
bad_case() { results+=("FAIL  $1"); echo "CASE FAIL: $1"; bad=1; }

# checkout <dir> <ref>: a fresh workspace like the build job's checkout.
checkout() {
  rm -rf "$1"
  git clone --quiet --no-hardlinks --no-checkout "$src" "$1" &&
    git -C "$1" fetch --quiet --tags origin &&
    git -C "$1" checkout --quiet --detach "$2"
}

# source_check <dir> [EXPECTED_COMMIT]: verify-release-source.sh; prints output; sets $source_out (the file).
source_check() {
  local dir=$1 expected=${2:-}
  : >"$work/source_output"
  (cd "$dir" && RELEASE_TAG=$TAG EXPECTED_COMMIT=$expected GITHUB_OUTPUT="$work/source_output" bash "$here/verify-release-source.sh") 2>&1 | tee "$work/source_log" | sed 's/^/  [source] /'
  return "${PIPESTATUS[0]}"
}

# build <dir> <version build arg> <revision label> <tag>: pushes <tag> and latest
# in one build, as the workflow's build step does; sets $pushed_digest.
build() {
  local dir=$1 version=$2 revision=$3 tag=$4
  pushed_digest=
  "$DOCKER" buildx build --builder "$builder" --push --build-arg "VERSION=$version" \
    --label "org.opencontainers.image.version=$TAG" --label "org.opencontainers.image.revision=$revision" \
    -t "$REPO:$tag" -t "$REPO:latest" --metadata-file "$work/meta.json" -f "$dir/Dockerfile" "$dir" >"$work/build.log" 2>&1 || {
    echo "  [build] FAILED"; tail -n 20 "$work/build.log"; return 1
  }
  pushed_digest=$(jq -r '."containerimage.digest"' "$work/meta.json")
  echo "  [build] pushed $REPO:$tag -> $pushed_digest"
}

# A docker wrapper that records every subcommand the image verifier runs, so a
# case can show that no container was created or started.
cat >"$work/docker-logged" <<WRAP
#!/usr/bin/env bash
echo "\$*" >>"$work/docker_calls"
exec "$DOCKER" "\$@"
WRAP
chmod +x "$work/docker-logged"

# failed_ids <log>: the sorted check ids reported FAIL, space separated.
failed_ids() { grep -Eo '(^|\] )[A-Z]-[0-9]+ FAIL' "$1" | grep -Eo '[A-Z]-[0-9]+' | sort -u | tr '\n' ' ' | sed 's/ $//'; }
# status_of <log> <id>: PASS, FAIL, "NOT AVAILABLE" or "" for a check id.
status_of() { grep -Eo "(^|\] )$2 (PASS|FAIL|NOT AVAILABLE)" "$1" | head -n 1 | sed -E "s/.*$2 //"; }
container_calls() { grep -Ec '^(create|start|run) ' "$work/docker_calls"; }

# image_check <digest> <expected commit>: verify-release-image.sh; $deploy_input is its output digest or empty.
image_check() {
  : >"$work/image_output"
  : >"$work/docker_calls"
  IMAGE_REPO=$REPO RELEASE_TAG=$TAG BUILD_DIGEST=$1 EXPECTED_COMMIT=$2 DOCKER=$work/docker-logged HEALTH_WAIT_SECONDS=60 \
    GITHUB_OUTPUT="$work/image_output" bash "$here/verify-release-image.sh" 2>&1 | tee "$work/image_log" | sed 's/^/  [image] /'
  local rc=${PIPESTATUS[0]}
  deploy_input=$(sed -n 's/^digest=//p' "$work/image_output")
  return "$rc"
}

# --- case: good ----------------------------------------------------------
echo; echo "== case good: tag checkout, version embedded"
checkout "$work/ws-good" "refs/tags/$TAG^{commit}"
if source_check "$work/ws-good" && build "$work/ws-good" "$TAG" "$commit_a" "$TAG" && source_check "$work/ws-good" "$commit_a" && image_check "$pushed_digest" "$commit_a"; then
  good_digest=$pushed_digest
  good_status=
  for id in I-1 I-2 H-1 H-2 H-3; do [ "$(status_of "$work/image_log" "$id")" = PASS ] || good_status="$good_status $id"; done
  if [ "$deploy_input" = "$good_digest" ] && [ -z "$(failed_ids "$work/image_log")" ] && [ -z "$good_status" ]; then
    ok_case "good: I-1, I-2, H-1, H-2, H-3 PASS (P-1: $(status_of "$work/image_log" P-1)); deploy input is the pushed and verified digest $deploy_input"
  else
    bad_case "good: deploy input '$deploy_input' (pushed $good_digest); not PASS:${good_status:- none}; FAIL: $(failed_ids "$work/image_log")"
  fi
else
  bad_case "good: the correct release did not pass (the other cases need it)"
  good_digest=
fi
if [ -n "${good_digest:-}" ]; then
  # The single baseline push names the digest under both tags. The rehearsal
  # does not decide anything about latest; the deploy input is the digest.
  tag_digest=$("$DOCKER" buildx imagetools inspect "$REPO:$TAG" --format '{{json .Manifest}}' 2>/dev/null | jq -r .digest)
  latest=$("$DOCKER" buildx imagetools inspect "$REPO:latest" --format '{{json .Manifest}}' 2>/dev/null | jq -r .digest)
  if [ "$tag_digest" = "$good_digest" ] && [ "$latest" = "$good_digest" ]; then ok_case "good: the one build push named the digest under $TAG and latest"; else bad_case "good: $TAG is '$tag_digest', latest is '$latest'"; fi
fi

# --- case: wrong-ref -----------------------------------------------------
echo; echo "== case wrong-ref: workspace is the triggering ref (main), the tag names another commit"
checkout "$work/ws-ref" "$commit_b"
if source_check "$work/ws-ref"; then
  bad_case "wrong-ref: source check passed on the wrong commit"
elif [ "$(failed_ids "$work/source_log")" = "S-3" ] && [ ! -s "$work/source_output" ]; then
  ok_case "wrong-ref: blocked by S-3 alone, before the build; no output for later steps"
else
  bad_case "wrong-ref: failed, but with '$(failed_ids "$work/source_log")' instead of S-3 alone"
fi

# --- case: dirty ---------------------------------------------------------
echo; echo "== case dirty: tag checkout with a modified tracked file"
checkout "$work/ws-dirty" "refs/tags/$TAG^{commit}"
echo "// changed after checkout" >>"$work/ws-dirty/main.go"
if source_check "$work/ws-dirty"; then
  bad_case "dirty: source check passed on a modified workspace"
elif [ "$(failed_ids "$work/source_log")" = "S-4" ] && [ ! -s "$work/source_output" ]; then
  ok_case "dirty: blocked by S-4 alone, before the build; no output for later steps"
else
  bad_case "dirty: failed, but with '$(failed_ids "$work/source_log")' instead of S-4 alone"
fi

# --- case: wrong-source --------------------------------------------------
echo; echo "== case wrong-source: image built from commit B but identified as $TAG (the original defect)"
checkout "$work/ws-b" "$commit_b"
if build "$work/ws-b" "$TAG" "$commit_a" "$TAG-wrongsource"; then
  wrong_source_digest=$pushed_digest
  # The tag the verifier reads must point at this image for I-1 to pass.
  "$DOCKER" buildx imagetools create --tag "$REPO:$TAG" "$REPO@$wrong_source_digest" >/dev/null 2>&1
  if image_check "$wrong_source_digest" "$commit_a"; then
    bad_case "wrong-source: verification passed an image built from another commit (deploy input $deploy_input)"
  elif [ -z "$deploy_input" ] && [ "$(failed_ids "$work/image_log")" = "P-1" ] && [ "$(container_calls)" -ge 2 ]; then
    ok_case "wrong-source: blocked only by P-1 (provenance revision); tag, labels, version and /health could not tell"
  else
    bad_case "wrong-source: blocked, but not by P-1 (see output)"
  fi
else
  bad_case "wrong-source: could not build the case image"
fi

# --- case: wrong-version -------------------------------------------------
echo; echo "== case wrong-version: built from the tag, but without the release version"
if [ -n "${good_digest:-}" ]; then
  "$DOCKER" buildx imagetools create --tag "$REPO:$TAG" "$REPO@$good_digest" >/dev/null 2>&1
fi
if build "$work/ws-good" dev "$commit_a" "$TAG-wrongversion"; then
  wrong_version_digest=$pushed_digest
  "$DOCKER" buildx imagetools create --tag "$REPO:$TAG" "$REPO@$wrong_version_digest" >/dev/null 2>&1
  if image_check "$wrong_version_digest" "$commit_a"; then
    bad_case "wrong-version: verification passed an image reporting dev"
  elif [ -z "$deploy_input" ] && [ "$(failed_ids "$work/image_log")" = "H-1 H-2" ] && [ "$(container_calls)" -ge 2 ] &&
    grep -Fq '"version":"dev"' "$work/image_log"; then
    ok_case "wrong-version: containers started and /health reported dev; blocked by H-1 and H-2 alone; no deploy input"
  else
    bad_case "wrong-version: expected H-1 and H-2 alone with /health 'dev', got FAIL '$(failed_ids "$work/image_log")', deploy input '$deploy_input'"
  fi
else
  bad_case "wrong-version: could not build the case image"
fi

# --- case: wrong-digest --------------------------------------------------
echo; echo "== case wrong-digest: a correct image, but the tag now names another digest"
if [ -n "${good_digest:-}" ] && [ -n "${wrong_version_digest:-}" ]; then
  # The digest handed on is the good image (right version, labels, revision);
  # only the registry tag has moved to another image. I-1 alone must stop it.
  "$DOCKER" buildx imagetools create --tag "$REPO:$TAG" "$REPO@$wrong_version_digest" >/dev/null 2>&1
  if image_check "$good_digest" "$commit_a"; then
    bad_case "wrong-digest: verification passed a digest the tag does not name"
  elif [ -z "$deploy_input" ] && [ "$(failed_ids "$work/image_log")" = "I-1" ] && [ "$(container_calls)" -ge 2 ]; then
    ok_case "wrong-digest: blocked only by I-1 (the tag names another digest, though this image is correct); no deploy input"
  else
    bad_case "wrong-digest: not blocked solely by I-1, or a deploy input was written"
  fi
  "$DOCKER" buildx imagetools create --tag "$REPO:$TAG" "$REPO@$good_digest" >/dev/null 2>&1
fi

# --- case: missing-digest, with a matching local image -------------------
echo; echo "== case missing-digest: digest not in the registry; a local image under the tag serves the right version"
if [ -n "${good_digest:-}" ]; then
  "$DOCKER" pull --quiet "$REPO:$TAG" >/dev/null 2>&1 # a local copy of the good image exists
  absent=sha256:$(printf '0%.0s' {1..64})
  if image_check "$absent" "$commit_a"; then
    bad_case "missing-digest: verification passed a digest absent from the registry"
  elif [ -z "$deploy_input" ] && [ "$(failed_ids "$work/image_log")" = "H-1 H-2 H-3 I-1 I-2" ] &&
    [ "$(status_of "$work/image_log" P-1)" = "NOT AVAILABLE" ] &&
    [ "$(container_calls)" -eq 0 ] && grep -q '^pull ' "$work/docker_calls" &&
    [ "$(grep -c 'not run, the digest was not fetched' "$work/image_log")" -eq 2 ]; then
    ok_case "missing-digest: I-1 and I-2 failed, H-1 and H-2 not run, H-3 failed, no container created or started (docker calls: $(cut -d' ' -f1 "$work/docker_calls" | sort | uniq -c | tr -s ' ' | tr '\n' ',')); the local image's matching /health did not count"
  else
    bad_case "missing-digest: expected I-1, I-2, H-1, H-2, H-3 failing with no container started, got FAIL '$(failed_ids "$work/image_log")', container calls $(container_calls), deploy input '$deploy_input'"
  fi
fi

echo; echo "== summary"
printf '%s\n' "${results[@]}"
exit "$bad"
