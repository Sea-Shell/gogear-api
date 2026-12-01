#!/usr/bin/env bash
# Tests verify-release-source.sh against real throwaway Git repositories
# (BR-022 AC-9, ARD-002): the checkout must be the tagged commit, clean, with
# no persisted credentials, and unchanged between the pre-build and post-build
# runs. Needs bash and git. Run from anywhere:
#   bash .github/scripts/verify-release-source_test.sh

set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$here/verify-release-source.sh
command -v git >/dev/null || { echo "git is required" >&2; exit 2; }

root=$(mktemp -d) || exit 2
trap 'rm -rf "$root"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t

pass=0
failures=0
check() { # <description> <condition result: 0 = ok>
  if [ "$2" -eq 0 ]; then
    pass=$((pass + 1))
  else
    echo "FAIL: $1"
    failures=$((failures + 1))
  fi
}

# new_repo <name>: a repository with two commits, A (tagged v1.2.3, annotated)
# and B (HEAD of main, one commit later). Prints the path.
new_repo() {
  local d=$root/$1
  git init -q -b main "$d"
  (
    cd "$d" || exit 1
    echo ignored.txt >.gitignore
    echo one >file
    git add -A && git commit -qm A
    git tag -a v1.2.3 -m v1.2.3
    echo two >file
    git commit -qam B
  )
  echo "$d"
}

# run <repo> [VAR=value...]: runs the script in the repo, output in $out, code in $rc.
run() {
  local d=$1
  shift
  : >"$root/gh_output"
  out=$(cd "$d" && env GITHUB_OUTPUT="$root/gh_output" RELEASE_TAG=v1.2.3 "$@" bash "$script" 2>&1)
  rc=$?
}
has() { grep -qF -- "$1" <<<"$out"; }
wrote_output() { [ -s "$root/gh_output" ]; }

commit_a() { git -C "$1" rev-parse 'v1.2.3^{commit}'; }

# --- the good case ---------------------------------------------------------
r=$(new_repo ok)
git -C "$r" checkout -q "v1.2.3"
a=$(commit_a "$r")
run "$r"
check "tag checkout: exits 0 (rc=$rc)" "$rc"
check "tag checkout: S-3 PASS" "$(has 'S-3 PASS' && echo 0 || echo 1)"
check "tag checkout: writes commit=$a" "$(grep -qx "commit=$a" "$root/gh_output" && echo 0 || echo 1)"
check "tag checkout: writes the tree" "$(grep -Eqx 'tree=[0-9a-f]{40}' "$root/gh_output" && echo 0 || echo 1)"
run "$r" EXPECTED_COMMIT="$a"
check "post-build run with the verified commit: exits 0 (rc=$rc)" "$rc"
check "post-build run: S-6 PASS" "$(has 'S-6 PASS' && echo 0 || echo 1)"

# A lightweight tag works too.
git -C "$r" tag v1.2.5 "$a"
run "$r" RELEASE_TAG=v1.2.5
check "lightweight tag at HEAD: exits 0 (rc=$rc)" "$rc"

# --- wrong source: the triggering ref, not the tag -----------------------
r=$(new_repo wrongref)
git -C "$r" checkout -q main # HEAD is B; the tag names A
run "$r"
check "HEAD is not the tagged commit: exits 1" "$([ "$rc" -eq 1 ] && echo 0 || echo 1)"
check "HEAD is not the tagged commit: S-3 FAIL" "$(has 'S-3 FAIL' && echo 0 || echo 1)"
check "HEAD is not the tagged commit: no outputs" "$(wrote_output && echo 1 || echo 0)"
check "HEAD is not the tagged commit: error line" "$(has '::error::Release source verification failed' && echo 0 || echo 1)"

# --- missing or malformed tag ---------------------------------------------
r=$(new_repo notag)
git -C "$r" checkout -q "v1.2.3"
git -C "$r" tag -d v1.2.3 >/dev/null
run "$r"
check "tag missing: exits 1" "$([ "$rc" -eq 1 ] && echo 0 || echo 1)"
check "tag missing: S-2 FAIL" "$(has 'S-2 FAIL' && echo 0 || echo 1)"
check "tag missing: no outputs" "$(wrote_output && echo 1 || echo 0)"

r=$(new_repo badtag)
run "$r" RELEASE_TAG=v1.2
check "malformed tag: S-1 FAIL, exits 1" "$([ "$rc" -eq 1 ] && has 'S-1 FAIL' && echo 0 || echo 1)"
run "$r" RELEASE_TAG=
check "empty tag: S-1 FAIL, exits 1" "$([ "$rc" -eq 1 ] && has 'S-1 FAIL' && echo 0 || echo 1)"
# A branch of the same name is not a tag.
git -C "$r" branch v1.2.4
git -C "$r" checkout -q v1.2.4
run "$r" RELEASE_TAG=v1.2.4
check "branch named like a release tag: S-2 FAIL" "$(has 'S-2 FAIL' && echo 0 || echo 1)"

# --- a workspace that is not exactly the commit -------------------------
r=$(new_repo dirty)
git -C "$r" checkout -q "v1.2.3"
echo changed >"$r/file"
run "$r"
check "modified tracked file: S-4 FAIL, exits 1" "$([ "$rc" -eq 1 ] && has 'S-4 FAIL' && echo 0 || echo 1)"
git -C "$r" checkout -q -- file
echo stray >"$r/stray.txt"
run "$r"
check "untracked file: S-4 FAIL" "$(has 'S-4 FAIL' && echo 0 || echo 1)"
rm "$r/stray.txt"
echo secret >"$r/ignored.txt"
run "$r"
check "ignored file: S-4 FAIL" "$(has 'S-4 FAIL' && has 'ignored.txt' && echo 0 || echo 1)"
rm "$r/ignored.txt"
mkdir "$r/sub" && : >"$r/sub/empty-dir-file"
run "$r"
check "untracked file in a new directory: S-4 FAIL" "$(has 'S-4 FAIL' && echo 0 || echo 1)"
rm -r "$r/sub"
run "$r"
check "after cleaning, the same checkout passes (rc=$rc)" "$rc"

# --- persisted credentials ---------------------------------------------------
r=$(new_repo creds)
git -C "$r" checkout -q "v1.2.3"
git -C "$r" config --local http.https://github.com/.extraheader "AUTHORIZATION: basic eC1hY2Nlc3MtdG9rZW46c2VjcmV0"
run "$r"
check "persisted extraheader token: S-5 FAIL, exits 1" "$([ "$rc" -eq 1 ] && has 'S-5 FAIL' && echo 0 || echo 1)"
check "the token is not echoed" "$(has 'eC1hY2Nlc3Mt' && echo 1 || echo 0)"
git -C "$r" config --local --unset-all http.https://github.com/.extraheader
git -C "$r" remote add origin 'https://x-access-token:ghs_SECRET@github.com/o/r.git'
run "$r"
check "credentials in the remote URL: S-5 FAIL" "$(has 'S-5 FAIL' && echo 0 || echo 1)"
check "the remote URL secret is not echoed" "$(has 'ghs_SECRET' && echo 1 || echo 0)"
git -C "$r" remote set-url origin 'https://github.com/o/r.git'
git -C "$r" config --local credential.helper store
run "$r"
check "credential helper configured: S-5 FAIL" "$(has 'S-5 FAIL' && echo 0 || echo 1)"
git -C "$r" config --local --unset credential.helper
git -C "$r" config --local "includeIf.gitdir:$r/.git.path" "$root/creds-file"
run "$r"
check "includeIf pointing at a credentials file: S-5 FAIL" "$(has 'S-5 FAIL' && echo 0 || echo 1)"
git -C "$r" config --local --unset "includeIf.gitdir:$r/.git.path"
run "$r"
check "a plain remote URL passes (rc=$rc)" "$rc"

# --- the post-build run notices a changed workspace ----------------------
r=$(new_repo moved)
git -C "$r" checkout -q "v1.2.3"
a=$(commit_a "$r")
run "$r" EXPECTED_COMMIT="$a"
check "unchanged before and after: exits 0" "$rc"
git -C "$r" checkout -q main
git -C "$r" tag -d v1.2.3 >/dev/null
git -C "$r" tag -a v1.2.3 -m moved main
run "$r" EXPECTED_COMMIT="$a"
check "tag moved to the newer commit after the build: exits 1" "$([ "$rc" -eq 1 ] && echo 0 || echo 1)"
check "tag moved: S-6 FAIL" "$(has 'S-6 FAIL' && echo 0 || echo 1)"
run "$r" EXPECTED_COMMIT="0000000000000000000000000000000000000000"
check "HEAD differs from the pre-build commit: S-6 FAIL" "$(has 'S-6 FAIL' && echo 0 || echo 1)"

# --- not a repository ----------------------------------------------------
mkdir "$root/plain"
run "$root/plain"
check "not a Git repository: exits 1 without outputs" "$([ "$rc" -eq 1 ] && ! wrote_output && echo 0 || echo 1)"

if [ "$failures" -ne 0 ]; then
  echo "$failures check(s) failed, $pass passed"
  exit 1
fi
echo "all $pass checks passed"
