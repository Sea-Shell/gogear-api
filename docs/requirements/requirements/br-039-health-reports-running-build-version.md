---
type: Behavioral Requirement
title: BR-039 Health reports the running build's version
description: The existing health response adds the running build's embedded release version or a development default, without changing health behavior or Swagger's API contract version.
tags: [release, build-version, health, compatibility]
timestamp: 2026-12-02T00:00:00Z
---

# BR-039 — Health reports the running build's version

**Status:** Accepted.

**Implementation:** implemented and merged as PR #504 (`1d1042e`, 2026-12-01), released as `v4.13.0` ([run 46764208607](https://github.com/Sea-Shell/gogear-api/actions/runs/46764208607) at that commit completed successfully, including its `build` and `deploy` jobs; status corrected 2026-12-02 from the pre-merge wording): `GET /health` adds `version`, taken from the existing `main.appVersion` that the Dockerfile embeds with `-X` (`dev` by default, and for an empty value); the router fixes it when built, so launch settings cannot change it; Swagger is regenerated and `info.version` stays `1.0`. Tests through the real router are in `health_test.go`. The release path proves the version of the pushed image before deploy ([ARD-002](/docs/architecture/design/ard-002-release-build-identity.md)). A local rehearsal showed a real release image reporting its tag, with and without conflicting launch settings, and a build without the tag reporting `dev`. The production check of this requirement is the first release run after merge, which is the run above; the pre-merge wording of this paragraph (local rehearsal only, review pending) is superseded by it.

**Priority:** Required for the version-and-image-identity change.

**Statement:** `GET /health` shall report the running GoGear build's version without changing the existing health response except to add that version.

**Acceptance criteria:**

- AC-1 (release): The JSON response includes a string `version` equal to the release's exact tag, including the `v` prefix when present. The value comes from the running build and is embedded in the release image. Starting the same image without supplying a version at launch, or changing launch-time version settings, does not change the reported version.
- AC-2 (development): A development build made without an assigned release version reports `"version":"dev"` rather than omitting the field or reporting an empty or released version. `dev` is the specified default.
- AC-3 (compatibility): The health response still returns HTTP `200` with `status`, `name`, `updated` and `documentation` unchanged in meaning and format. Swagger `info.version` continues to describe the API contract version; building a different release does not change it to that release's tag.

**Basis:** The release value in `/health` and its embedding in the image come from RD4. If launch settings could replace it, the value would no longer identify the running build. Reusing the exact tag is the specified comparison rule; it avoids a second version notation. The coordinating brief calls for a development fallback and preserves health and Swagger behavior.

**Verification semantics:** Run a development build without an assigned version and a release image with a known tag. Request `GET /health` from each and compare `version` with `dev` and the exact tag respectively. Start that same release image without a launch-time version and with a conflicting value where the launch surface accepts one; the image's `/health` version must not change. Compare HTTP status and existing fields with the baseline under equivalent conditions, and inspect the served Swagger `info.version` to confirm that it remains the contract version. Apply BR-022 AC-9 to identify the actual image tested and carried into deploy.

## Derived from

- [Release and deployment decisions — RD4](/docs/anchors/release-and-deployment.md)

## Related

- [BR-022 AC-9](/docs/requirements/requirements/br-022-merge-to-main-releases-and-deploys.md) owns the release's source, image and deployment checks.
