#!/usr/bin/env bash
# Prove that the workspace the release image is built from is exactly the
# commit the release tag names (BR-022 AC-9, ARD-002). The build job runs it
# twice, once before the image build and once after it, so the same workspace
# is shown to be the tagged commit, clean and credential-free, on both sides
# of the build. The build then uses this workspace as an explicit path context.
# It reports every check as PASS or FAIL and exits 1 if any check fails.
#
# Inputs (environment):
#   RELEASE_TAG      vMAJOR.MINOR.PATCH, the tag the release created
#   EXPECTED_COMMIT  optional full commit SHA; when set, HEAD must also equal it
#                    (the post-build run passes the commit the pre-build run
#                    verified)
#   GITHUB_OUTPUT   when set, receives commit=<sha> and tree=<sha> after a pass
#
# Run from the root of the checkout.

set -uo pipefail

RELEASE_TAG=${RELEASE_TAG:-}
EXPECTED_COMMIT=${EXPECTED_COMMIT:-}

failed=0
pass() { echo "$1 PASS: $2"; }
fail() {
  echo "$1 FAIL: $2"
  failed=1
}

# S-1: only a plain release tag is accepted.
if [[ "$RELEASE_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  pass S-1 "release tag $RELEASE_TAG has the vMAJOR.MINOR.PATCH form"
else
  fail S-1 "release tag '$RELEASE_TAG' is not vMAJOR.MINOR.PATCH"
fi

# S-2: the tag exists in this checkout and names a commit.
tag_commit=
if [ -n "$RELEASE_TAG" ] && tag_commit=$(git rev-parse --verify --quiet "refs/tags/${RELEASE_TAG}^{commit}"); then
  pass S-2 "tag $RELEASE_TAG names commit $tag_commit"
else
  tag_commit=
  fail S-2 "tag '$RELEASE_TAG' does not exist as a tag naming a commit in this checkout"
fi

# S-3: the checked-out commit is that commit, not the triggering ref.
head_commit=$(git rev-parse --verify --quiet 'HEAD^{commit}') || head_commit=
if [ -z "$head_commit" ]; then
  fail S-3 "HEAD does not name a commit"
elif [ -z "$tag_commit" ]; then
  fail S-3 "HEAD is $head_commit but the tag commit is unknown"
elif [ "$head_commit" = "$tag_commit" ]; then
  pass S-3 "HEAD $head_commit is the tagged commit"
else
  fail S-3 "HEAD $head_commit is not the commit $tag_commit that tag $RELEASE_TAG names"
fi

# S-4: nothing besides the tagged commit is in the workspace. Untracked and
# ignored files count: a context sent to the build must be exactly the commit.
if status=$(git status --porcelain --untracked-files=all --ignored 2>&1); then
  if [ -z "$status" ]; then
    pass S-4 "workspace is clean (no modified, untracked or ignored files)"
  else
    fail S-4 "workspace is not clean: $(printf '%s\n' "$status" | head -n 5 | tr '\n' ';')"
  fi
else
  fail S-4 "git status failed: $(printf '%s' "$status" | head -n 1)"
fi

# S-5: the checkout left no Git credentials in the workspace.
# extraheader and credential.* are what checkout persists in .git/config; an
# includeIf entry points at a credentials file kept elsewhere.
creds=$(git config --local --get-regexp '^(http\..*\.extraheader|credential\..*|includeif\..*)$' 2>/dev/null | cut -d' ' -f1 | tr '\n' ' ')
remote_urls=$(git config --local --get-regexp '^remote\..*\.(url|pushurl)$' 2>/dev/null | cut -d' ' -f2-)
if [ -n "$creds" ]; then
  fail S-5 "git config persists credentials: $creds"
elif grep -Eq '://[^/]*@' <<<"$remote_urls"; then
  fail S-5 "a remote URL embeds credentials"
else
  pass S-5 "no persisted Git credentials"
fi

# S-6: the commit equals the one an earlier run of this script verified.
if [ -n "$EXPECTED_COMMIT" ]; then
  if [ -n "$head_commit" ] && [ "$head_commit" = "$EXPECTED_COMMIT" ]; then
    pass S-6 "HEAD still equals the commit verified before the build ($EXPECTED_COMMIT)"
  else
    fail S-6 "HEAD '${head_commit}' differs from the commit verified before the build ($EXPECTED_COMMIT)"
  fi
fi

if [ "$failed" -ne 0 ]; then
  echo "::error::Release source verification failed; the release is not built or deployed"
  exit 1
fi

tree=$(git rev-parse --verify 'HEAD^{tree}')
echo "Release source verified: tag $RELEASE_TAG, commit $head_commit, tree $tree"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  {
    echo "commit=$head_commit"
    echo "tree=$tree"
  } >>"$GITHUB_OUTPUT"
fi
