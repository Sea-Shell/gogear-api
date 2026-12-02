---
type: Architecture Design
title: ARD-002 Release build identity - /health version and pre-deploy image verification
description: How gogear-api realizes BR-039 and BR-022 AC-9 - /health reports the version embedded through main.appVersion, the release build uses the verified tag checkout as an explicit path context, the pushed digest is fetched from the registry and run as a disposable container, and only a digest that passed reaches the deploy job. Records the checks, the supplemental provenance check and its unverified limits, and the evidence.
tags: [architecture, release, deployment, ci-cd, health, build-version, github-actions, docker]
timestamp: 2026-12-02T00:00:00Z
---

# ARD-002 — Release build identity: `/health` version and pre-deploy image verification

**Status:** Implemented, merged as PR #504 (`1d1042e`, 2026-12-01) and released as `v4.13.0`; [run 46764208607](https://github.com/Sea-Shell/gogear-api/actions/runs/46764208607) at that commit ran it on a GitHub runner and completed successfully (corrected 2026-12-02 from the pre-merge wording). The architect decided the two points the first draft left open on 2026-12-01 (Loom session `ses_dccc3ce15ffebtQa2JbBB1i4Ry`): P-1 stays supplemental, and the baseline `latest` push is kept; both are recorded under "Decisions taken". Independent review is pending. This document does not change [BR-039](/docs/requirements/requirements/br-039-health-reports-running-build-version.md), [BR-022](/docs/requirements/requirements/br-022-merge-to-main-releases-and-deploys.md) AC-9 or [ADR-002](/docs/architecture/decisions/adr-002-zero-touch-release-deploy-and-seeding.md). It adds no signing, SBOM, readiness check or Kubernetes access.

## In brief

**What the system does:** `GET /health` gains a string `version` taken from the existing `main.appVersion` (the release tag the Dockerfile embeds with `-X`), `dev` when none was assigned. In a release run the build job proves, before and after the build, that its workspace is exactly the commit the release tag names; builds that workspace as an explicit path context; fetches the digest it pushed back from the registry; runs that exact digest as a throwaway container; and requires `/health` to report the release tag. The digest that passes is the build job's only output, so it is the only digest the deploy job can use.

**Why this design:** The release workflow checked out the tag but left the build action's default context, which is the Git ref that triggered the run, and the deploy used whatever digest the build step reported. A wrong source or a wrong version was therefore deployable, and a post-deploy check could only notice afterwards. Proving the identity before the deploy needs only the registry and a container runtime, both already on the runner.

**Normal example:** A merge releases `v4.13.0` on commit `a1b2…`. `verify-release-source.sh` finds HEAD = `a1b2…`, a clean workspace and no stored credentials. The image is built and pushed as `docker.io/bateau/gogear-api:v4.13.0` with digest `sha256:5b44…`. The registry still names `5b44…` for the tag; that digest carries labels for `v4.13.0` and `a1b2…`; a container started from `…@sha256:5b44…` answers `/health` with `"version":"v4.13.0"`, also when started with a conflicting `VERSION`. The step writes `digest=sha256:5b44…`, and the deploy job applies `…:v4.13.0@sha256:5b44…`.

**Most important limits:** What a passing run shows is stated exactly in "The claim" below, and it is not an independently attested statement of the image's source. The BuildKit provenance check is supplemental and was only exercised on a local Buildx, not on a GitHub runner. `/health` reports the build, not readiness.

## Derived from

- [BR-039](/docs/requirements/requirements/br-039-health-reports-running-build-version.md), [BR-022 AC-9](/docs/requirements/requirements/br-022-merge-to-main-releases-and-deploys.md), anchor [RD4](/docs/anchors/release-and-deployment.md)
- [ADR-002](/docs/architecture/decisions/adr-002-zero-touch-release-deploy-and-seeding.md) D-5 (deploy only the run's own image), D-6, D-11 (kept unchanged)
- Architect's binding summary (2026-12-01): additive `/health` version from `main.appVersion`; `dev` default; Swagger `info.version` stays `1.0`; explicit workspace build context from a verified clean tag checkout, no persisted Git credentials; registry tag → pushed digest verified, that digest run in a disposable container; only the checked digest reaches deploy; existing pinning, permissions, branch triggers, D-11 verifier, backups and attestations preserved; provenance only as a supplemental regression check.
- Code read: `.github/workflows/release.yaml` at `6ffa07e`, `Dockerfile`, `main.go`, `pkg/api/health.go`, `.github/scripts/verify-deployed-pod.sh`

## Design

### 1. `/health` version (BR-039)

`endpoints.ReturnHealth(version)` returns a handler that serves the existing fields plus `version`. `newRouter` passes `appVersion`, the variable the linker sets from the Dockerfile's `ARG VERSION` (default `dev`). The value is fixed when the router is built; nothing reads the environment at request time, so launch settings cannot replace it. An empty embedded value reports `dev`. `models.Health` gets `Version`, and Swagger is regenerated with swag v1.16.6 (the version CI's drift check uses); `info.version` stays `1.0`.

### The claim

A release run that passes shows these facts, and only these:

1. Before and after the build, the workspace was the commit the release tag names, with no modified, untracked or ignored file and no stored Git credentials (S-1 to S-6).
2. The pinned build action was given that workspace as an explicit path context (`context: .`, pinned by the workflow test), not its default Git-ref context.
3. The registry's tag named the digest the build reported (I-1), and a container started from exactly that digest served `/health` with HTTP 200, the existing fields and `version` equal to the tag, with and without conflicting launch settings (H-1 to H-3).
4. That same digest, and no other, is what the deploy job received and deployed. The deploy job's first step checks that the digest and the tag it received are present and well formed, before any checkout, secret, Tailscale or Kubernetes step.

It does **not** show, as an independent fact, that the image's contents were built from the tagged commit. Facts 1 and 2 establish the build input by construction and rely on the pinned action behaving as documented. The OCI labels are written by the workflow from the verified checkout, so they repeat fact 1 and are not proof. P-1 (BuildKit's recorded revision) is the only post-build evidence about the source; it is supplemental: a missing revision is `NOT AVAILABLE` and does not decide, a present different or `-dirty` revision fails the run.

**Residual risk and revisit triggers.** A defect in the pinned build action, Buildx or BuildKit that built something other than the given context would pass all checks except, possibly, P-1. Revisit this design when `docker/build-push-action`, `docker/setup-buildx-action`, the BuildKit image or the Dockerfile base pins change, and whenever P-1 reports a mismatch (treat it as a possible source defect, not as noise). The first production run is the first evidence from a GitHub runner.

### 2. Build input

The `build` job's checkout of `refs/tags/<tag>` sets `persist-credentials: false`. `verify-release-source.sh` runs right after it (before any registry login) and again after the build. Its checks:

| Check | Fails when |
|---|---|
| S-1 | the tag is not `vMAJOR.MINOR.PATCH` |
| S-2 | `refs/tags/<tag>` does not name a commit in the checkout |
| S-3 | `HEAD` is not that commit (the triggering ref, for instance) |
| S-4 | `git status --porcelain --untracked-files=all --ignored` is not empty |
| S-5 | the local Git config holds `http.*.extraheader` or `credential.*` entries, or a remote URL embeds credentials |
| S-6 (second run) | `HEAD` is not the commit the first run verified |

`docker/build-push-action` gets `context: .` and `file: ./Dockerfile`: the verified workspace, not the action's default Git-ref context. The image is labelled `org.opencontainers.image.version=<tag>` and `org.opencontainers.image.revision=<commit>` (a record, not proof; see "The claim"). `provenance`, `sbom` and the build cache settings are untouched, so attestations stay as before. The tags are the baseline ones, pushed by this one step: the release tag and `latest`. A failed verification therefore leaves both in the registry; nothing deploys either.

### 3. Image verification

`verify-release-image.sh` runs after the second source check, still in the build job, with the job's registry login:

| Check | Establishes |
|---|---|
| I-1 | `docker buildx imagetools inspect <repo>:<tag>` names exactly the digest the build pushed |
| I-2 | that digest is fetched from the registry (`docker pull <repo>@<digest>`); its labels name the tag and the tagged commit |
| H-1 | a container created from `<repo>@<digest>` answers `/health` with HTTP 200, `status` `ok`, non-empty `name`, `updated`, `documentation`, and `version` equal to the tag |
| H-2 | the same with `VERSION`, `APP_VERSION` and `GOGEAR_VERSION` set to a conflicting value |
| H-3 | every container ran `<repo>@<digest>` and the image ID fetched in I-2 |
| P-1 | supplemental: BuildKit's provenance names the tagged commit as the built revision |

A container is never started unless I-2 fetched the digest, so a local image under the same name cannot stand in. Every check is reported; the script exits 1 if any is not PASS, and writes `digest=<digest>` to `GITHUB_OUTPUT` only when none failed. P-1 is `NOT AVAILABLE` (not a failure) when the provenance has no revision; it fails when a revision is present and is not the tagged commit, or carries a `-dirty` suffix.

The `build` job's single output is `digest: ${{ steps.verify_image.outputs.digest }}`. A failed verification fails the job; the deploy job `needs: build` with a condition that has no status function, so GitHub's implicit `success()` skips it. The deploy job never resolves a tag itself.

**Deploy input check.** A job output that was never set reaches a consuming job as an empty string, and the producing job still succeeds, so "the build job succeeded" does not prove that it delivered a digest. The deploy job's first step (`Validate release inputs and compose image reference`, id `image`) requires the release tag to match `^v[0-9]+\.[0-9]+\.[0-9]+$` and the digest to match `^sha256:[0-9a-f]{64}$`, prints a clear `::error::` and exits 1 otherwise, and only then composes `<repo>:<tag>@<digest>` as before. It is a plain script with no action, secret or cluster access, and it is first, so a failure ends the job before the checkout, kubeconfig, Tailscale, kubectl, k8s-deploy and pod-verification steps; no deploy step has an `if` that could bypass a failure. The run fails; the job is not merely skipped. The exact verified digest is passed through unchanged.

### Release decision on main

The pinned release workflow (nrkno v5.1.6, `a68fb147`) runs its `release` job only when `inputs.release-enabled` is true and `github.ref` is `refs/heads/main` or `refs/heads/master`; otherwise that job is skipped and the calling job still succeeds with empty outputs. On those refs the action sets `released` to `'true'` or `'false'`. An empty or other value there means the release step broke, but build and deploy, guarded by `released == 'true'`, would be skipped and the run would end green, looking like "nothing to release". The `release-decision` job (`needs: release`, `if: github.ref == 'refs/heads/main' || github.ref == 'refs/heads/master'`, the same refs as the upstream condition, `permissions: {}`) fails the run unless `released` is exactly `true` or `false`, and, for `true`, the tag is well formed. An explicit `false` is still a successful no-release run (BR-022 AC-3); build and deploy still skip on it.

**The decision gates build and deploy.** GitHub compares strings in expressions case-insensitively, so the build and deploy conditions `released == 'true'` also accept `True` or `TRUE`, which the decision job's exact Bash comparison rejects. A failed decision job that build does not depend on would therefore leave a red run that still built and deployed. `build` now has `needs: [release, release-decision]`; `if` conditions without a status function require every needed job to have succeeded, and a skipped job does not count, so a failed or skipped decision stops the build, and the deploy, which needs the build, with it. On any other ref the decision job is skipped, so build and deploy are skipped as they were (the upstream release job is skipped there and reports no `released`). Assessment: this closes the part of the reviewer's concern that is inside this change, a missing or invalid decision on the refs where the pinned job runs. It does not change the release rules, the trigger or what counts as releasable; whether a dispatch from a non-release branch should be an error is a policy choice left as it was.

The build job has no registry push after the build step, and the deploy job does not use `latest`.

The deploy job's checkout also sets `persist-credentials: false`; it only reads the manifests and the verifier script.

### 4. What is deliberately unchanged

Full-SHA pinning of every action, the permissions of the existing jobs, the `push` to `main` trigger, `released == 'true'` guards, the concurrency group, the nrkno release job, `verify-deployed-pod.sh` (D-11), attestations, the build cache, the registry tags and the single build-step push, and migration backups. The Dockerfile is unchanged.

## Requirement map

| Requirement | Satisfied by | Evidence |
|---|---|---|
| BR-039 AC-1 | §1; H-1, H-2 | `health_test.go` (embedded tag, launch settings); rehearsal good case |
| BR-039 AC-2 | §1 | `health_test.go` (`dev`, empty value) |
| BR-039 AC-3 | §1 | `health_test.go` (field set and values, Swagger `info.version` `1.0`); Swagger drift check |
| BR-022 AC-9 source | §2 S-1 to S-6, explicit context | `verify-release-source_test.sh`; `release_workflow_test.go`; rehearsal wrong-ref and dirty |
| BR-022 AC-9 digest and version | §3 I-1, I-2, H-1 to H-3, single verified output | `verify-release-image_test.sh`; `release_workflow_test.go`; rehearsal wrong-version, wrong-digest, missing-digest |
| BR-022 AC-9 blocks deploy | job output and `needs`; the deploy job's first-step input check | `release_workflow_test.go` (runs the workflow's real validation script on missing and malformed outputs); rehearsal "no deploy input" per failing case |
| BR-022 AC-3, AC-4 on main and master | `release-decision` job; `build` needs it | `release_workflow_test.go` (runs its script on missing, unrecognised, wrong-case, `true` and `false` values, and plays the job graph: an invalid decision with otherwise valid tag and outputs leaves build and deploy skipped; removing the dependency fails the test) |
| BR-022 AC-6 | unchanged pins | `release_workflow_test.go` pin test |

## Evidence

Tests that run in CI: `go test ./...` (`health_test.go`; `release_workflow_test.go`, which also executes the deploy job's validation step and the release-decision step from the real `release.yaml` with Actions' missing-output semantics and models the step order), `verify-release-source_test.sh` (real Git repositories), `verify-release-image_test.sh` (stub `docker` and `curl`). Each was shown to fail when the check it covers was removed.

Rehearsal: `.github/scripts/rehearse-release-path.sh` ran the real scripts with a docker CLI 29.10.1 and Buildx v0.39.1 against Podman 5.7.0's Docker-compatible API, BuildKit v0.35.1 (`moby/buildkit:buildx-stable-1`, the image `docker/setup-buildx-action` uses) and a throwaway `registry:3` on `127.0.0.1:5055`. Nothing was pushed outside the machine. Results, with the exact commit, are in the implementation handback and the review request; the rehearsal is not part of CI.

What the rehearsal showed about the original defect: an image built from another commit, given the release tag as `VERSION` and the tagged commit as its label, passed the tag, label, `/health` and image-ID checks; only P-1 (the provenance revision) distinguished it. Prevention (S-1 to S-6 and the explicit context) therefore carries the guarantee, and P-1 is the only post-build evidence about the source.

## Decisions taken (architect, 2026-12-01)

1. **P-1 stays supplemental.** It fails the run only on a present revision that differs from the tagged commit or carries `-dirty`; a missing revision is `NOT AVAILABLE` and does not decide. No gate depends on provenance being present. It was observed on Buildx v0.39.1 with `--provenance=mode=min` (`buildkit_metadata.vcs.revision`, `request.args["vcs:revision"]`) and has not been observed on a GitHub runner.
2. **The baseline `latest` push is kept.** The build step pushes the release tag and `latest` together, as before this change; there is no promotion step. The first draft of this document moved `latest` after verification; that was withdrawn.
3. **The exact claim and its residual risk** are the ones in "The claim". No source attestation, signing or SBOM is added.

## Consequences

- A failing verification names its check (`S-n`, `I-n`, `H-n`, `P-n`) in the step log and the job summary; the server keeps its version.
- The build job runs a container: it needs a Docker daemon (present on `ubuntu-latest`) and about a minute for the two starts.
- A post-build S-4 failure would also come from a step that writes into the workspace; none of the pinned actions is known to.
- Two additional label keys exist on the image.
- The deploy job's first step and the release-decision job add one short runner each (about seconds); neither needs a secret.
- A failed verification can leave the release tag and `latest` in the registry, exactly as a failed run could before; the deploy never reads them.
