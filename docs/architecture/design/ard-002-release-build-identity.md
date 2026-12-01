---
type: Architecture Design
title: ARD-002 Release build identity - /health version and pre-deploy image verification
description: How gogear-api realizes BR-039 and BR-022 AC-9 - /health reports the version embedded through main.appVersion, the release build uses the verified tag checkout as an explicit path context, the pushed digest is fetched from the registry and run as a disposable container, and only a digest that passed reaches the deploy job. Records the checks, the supplemental provenance check and its unverified limits, and the evidence.
tags: [architecture, release, deployment, ci-cd, health, build-version, github-actions, docker]
timestamp: 2026-12-01T00:00:00Z
---

# ARD-002 — Release build identity: `/health` version and pre-deploy image verification

**Status:** Implemented on branch `feat/release-build-identity`; not merged, not released, not run on a GitHub runner. Written by the implementer from the architect's binding summary of 2026-12-01 (the architect's session transcript was not readable from the implementing session); the architect is asked to confirm it, in particular the two points under "Open points". Independent review is pending. This document does not change [BR-039](/docs/requirements/requirements/br-039-health-reports-running-build-version.md), [BR-022](/docs/requirements/requirements/br-022-merge-to-main-releases-and-deploys.md) AC-9 or [ADR-002](/docs/architecture/decisions/adr-002-zero-touch-release-deploy-and-seeding.md). It adds no signing, SBOM, readiness check or Kubernetes access.

## In brief

**What the system does:** `GET /health` gains a string `version` taken from the existing `main.appVersion` (the release tag the Dockerfile embeds with `-X`), `dev` when none was assigned. In a release run the build job proves, before and after the build, that its workspace is exactly the commit the release tag names; builds that workspace as an explicit path context; fetches the digest it pushed back from the registry; runs that exact digest as a throwaway container; and requires `/health` to report the release tag. The digest that passes is the build job's only output, so it is the only digest the deploy job can use.

**Why this design:** The release workflow checked out the tag but left the build action's default context, which is the Git ref that triggered the run, and the deploy used whatever digest the build step reported. A wrong source or a wrong version was therefore deployable, and a post-deploy check could only notice afterwards. Proving the identity before the deploy needs only the registry and a container runtime, both already on the runner.

**Normal example:** A merge releases `v4.13.0` on commit `a1b2…`. `verify-release-source.sh` finds HEAD = `a1b2…`, a clean workspace and no stored credentials. The image is built and pushed as `docker.io/bateau/gogear-api:v4.13.0` with digest `sha256:5b44…`. The registry still names `5b44…` for the tag; that digest carries labels for `v4.13.0` and `a1b2…`; a container started from `…@sha256:5b44…` answers `/health` with `"version":"v4.13.0"`, also when started with a conflicting `VERSION`. The step writes `digest=sha256:5b44…`, `latest` is moved to it, and the deploy job applies `…:v4.13.0@sha256:5b44…`.

**Most important limits:** Source identity before the build is proven by the checked-out workspace plus an explicit context, not by inspecting the image's contents. The BuildKit provenance check is supplemental and was only exercised on a local Buildx, not on a GitHub runner (see "Open points"). `/health` reports the build, not readiness.

## Derived from

- [BR-039](/docs/requirements/requirements/br-039-health-reports-running-build-version.md), [BR-022 AC-9](/docs/requirements/requirements/br-022-merge-to-main-releases-and-deploys.md), anchor [RD4](/docs/anchors/release-and-deployment.md)
- [ADR-002](/docs/architecture/decisions/adr-002-zero-touch-release-deploy-and-seeding.md) D-5 (deploy only the run's own image), D-6, D-11 (kept unchanged)
- Architect's binding summary (2026-12-01): additive `/health` version from `main.appVersion`; `dev` default; Swagger `info.version` stays `1.0`; explicit workspace build context from a verified clean tag checkout, no persisted Git credentials; registry tag → pushed digest verified, that digest run in a disposable container; only the checked digest reaches deploy; existing pinning, permissions, branch triggers, D-11 verifier, backups and attestations preserved; provenance only as a supplemental regression check.
- Code read: `.github/workflows/release.yaml` at `6ffa07e`, `Dockerfile`, `main.go`, `pkg/api/health.go`, `.github/scripts/verify-deployed-pod.sh`

## Design

### 1. `/health` version (BR-039)

`endpoints.ReturnHealth(version)` returns a handler that serves the existing fields plus `version`. `newRouter` passes `appVersion`, the variable the linker sets from the Dockerfile's `ARG VERSION` (default `dev`). The value is fixed when the router is built; nothing reads the environment at request time, so launch settings cannot replace it. An empty embedded value reports `dev`. `models.Health` gets `Version`, and Swagger is regenerated with swag v1.16.6 (the version CI's drift check uses); `info.version` stays `1.0`.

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

`docker/build-push-action` gets `context: .` and `file: ./Dockerfile`: the verified workspace, not the action's default Git-ref context. The image is labelled `org.opencontainers.image.version=<tag>` and `org.opencontainers.image.revision=<commit>`. Only `<tag>` is pushed by the build step. `provenance`, `sbom` and the build cache settings are untouched, so attestations stay as before.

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

The `build` job's single output is `digest: ${{ steps.verify_image.outputs.digest }}`. A failed verification fails the job; the deploy job `needs: build` with a condition that has no status function, so GitHub's implicit `success()` skips it. The deploy job composes `<repo>:<tag>@<digest>` from that output exactly as before and never resolves a tag itself.

After verification, `docker buildx imagetools create --tag <repo>:latest <repo>@<digest>` moves `latest` to the verified digest. Before this change the build pushed `latest` together with the version tag, so a bad image would also have become `latest`. The deploy job does not use `latest`.

The deploy job's checkout also sets `persist-credentials: false`; it only reads the manifests and the verifier script.

### 4. What is deliberately unchanged

Full-SHA pinning of every action, job permissions, the `push` to `main` trigger, `released == 'true'` guards, the concurrency group, the nrkno release job, `verify-deployed-pod.sh` (D-11), attestations, the build cache and migration backups. The Dockerfile is unchanged.

## Requirement map

| Requirement | Satisfied by | Evidence |
|---|---|---|
| BR-039 AC-1 | §1; H-1, H-2 | `health_test.go` (embedded tag, launch settings); rehearsal good case |
| BR-039 AC-2 | §1 | `health_test.go` (`dev`, empty value) |
| BR-039 AC-3 | §1 | `health_test.go` (field set and values, Swagger `info.version` `1.0`); Swagger drift check |
| BR-022 AC-9 source | §2 S-1 to S-6, explicit context | `verify-release-source_test.sh`; `release_workflow_test.go`; rehearsal wrong-ref and dirty |
| BR-022 AC-9 digest and version | §3 I-1, I-2, H-1 to H-3, single verified output | `verify-release-image_test.sh`; `release_workflow_test.go`; rehearsal wrong-version, wrong-digest, missing-digest |
| BR-022 AC-9 blocks deploy | job output and `needs` | `release_workflow_test.go`; rehearsal "no deploy input" per failing case |
| BR-022 AC-6 | unchanged pins | `release_workflow_test.go` pin test |

## Evidence

Tests that run in CI: `go test ./...` (`health_test.go`, `release_workflow_test.go`), `verify-release-source_test.sh` (real Git repositories), `verify-release-image_test.sh` (stub `docker` and `curl`). Each was shown to fail when the check it covers was removed.

Rehearsal: `.github/scripts/rehearse-release-path.sh` ran the real scripts with a docker CLI 29.10.1 and Buildx v0.39.1 against Podman 5.7.0's Docker-compatible API, BuildKit v0.35.1 (`moby/buildkit:buildx-stable-1`, the image `docker/setup-buildx-action` uses) and a throwaway `registry:3` on `127.0.0.1:5055`. Nothing was pushed outside the machine. Results are in the implementation handback, with the exact commit.

What the rehearsal showed about the original defect: an image built from another commit, given the release tag as `VERSION` and the tagged commit as its label, passed the tag, label, `/health` and image-ID checks; only P-1 (the provenance revision) distinguished it. Prevention (S-1 to S-6 and the explicit context) therefore carries the guarantee, and P-1 is the only post-build evidence that the pushed image came from another commit.

## Open points for the architect

1. **P-1 on the production runner is unverified.** Path-context provenance recorded the checkout's revision at `buildkit_metadata.vcs.revision` and `request.args["vcs:revision"]` on Buildx v0.39.1 with `--provenance=mode=min`, the default for a push. The runner's Buildx version may differ. P-1 therefore fails only on a present, different revision and is `NOT AVAILABLE` otherwise; no gate depends on it being present. If the architect wants P-1 required, or removed, that is a decision for the architect, and the first production run is the first runner evidence.
2. **`latest` moves after verification (new behavior).** It keeps `latest` from pointing at an image that failed. The cost is one extra registry operation in the build job; a failure of it fails the release before the deploy.

## Consequences

- A failing verification names its check (`S-n`, `I-n`, `H-n`, `P-n`) in the step log and the job summary; the server keeps its version.
- The build job runs a container: it needs a Docker daemon (present on `ubuntu-latest`) and about a minute for the two starts.
- A post-build S-4 failure would also come from a step that writes into the workspace; none of the pinned actions is known to.
- Two additional label keys exist on the image.
