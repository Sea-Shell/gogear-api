---
type: Architecture Decision
title: ADR-007 Progress ordering fence - per target and per browser client sequence on tick and close
description: How gogear-api realizes the BR-025 AC-7 amendment. A tick or close request may carry client_id and client_seq; the API keeps, per target and per client_id, the highest client_seq applied and its value, checks and records it in the same write transaction as the change, refuses an older request with 409 superseded, answers an exact repeat 200 without writing, and advertises the capability as progress_fence 1 on the loadout /full read. Requests without the fields and other clients keep last-decided-wins. Addendum of 2026-12-15 adds fenced body format 2, a body with value, client_id and client_seq instead of ticked or closed, which is ordered by the same fence rows, is refused with 400 by every build without it, and is advertised as progress_fence_formats 1 and 2.
tags: [architecture, api, packing, ordering, fence, idempotency, sqlite, migration, loadout-planning]
timestamp: 2026-12-15T00:00:00Z
---

# ADR-007 — Progress ordering fence: per target and per browser client sequence on tick and close

**Status:** Accepted by the architect for downstream work (frontend ADR-003 and ARS-002, 2026-12-02). **Implemented in code** on branch `feat/pack-progress-fence` (2026-12-02, written against `main` at `e9ee371` = `v4.14.0`); local only: not pushed, not merged, not released, not deployed, not accepted. Independent review is pending. Exact contract: [ARS-001](/docs/architecture/spec/ars-001-loadout-loop-schema-and-api.md) section 2.4a and section 4 "Progress ordering fence". Requirement: [BR-025](/docs/requirements/requirements/br-025-packing-progress-saved-per-loadout.md) AC-7, amended the same day. Origin: Loom Action `9a613aec-08be-4ca0-90f8-047c96d9c78e` node T4.1, architect handoff `2829901c-25a3-4569-a0d1-5d106ba7a4d7`; the frontend's decision record is its `docs/architecture/decisions/adr-003-pack-progress-per-browser-ordering-fence.md` and its wire specification `docs/architecture/spec/ars-002-pack-progress-fence-wire-contract.md`. This document and ARS-001 are the API-side authority; they must say what those say, and a difference is a defect to reconcile.

**Addendum 2026-12-15 (fenced body format 2).** Accepted by the architect for downstream work as the API part of the frontend's ADR-006 and ARS-002 section 7 (Loom Action `9a613aec-08be-4ca0-90f8-047c96d9c78e`, architect result `ddb3cb25-b20d-4643-b1a1-89ebddb04695`). **Implemented in code** on branch `feat/pack-progress-fence-format-2`, written against `origin/main` = `v4.15.3` = `b41bd512338346685457594a3f87936b3e01f54e` (verified 2026-12-15, no drift); local only: not pushed, not merged, not released, not deployed, not independently reviewed. See "Addendum: fenced body format 2" below.

## In brief

**What changes.** `POST /loadout/:loadout/item/:item/tick` and `POST /loadout/:loadout/place/:place/close` accept two optional fields, `client_id` (a random id the browser keeps) and `client_seq` (a number that grows with every send from that browser for that loadout). Per target and per `client_id` the API stores the highest `client_seq` it applied and the value it set. In the same `BEGIN IMMEDIATE` transaction as the change it:

- applies a request whose sequence is higher than the stored one (or when none is stored), and records it;
- refuses a request whose sequence is lower, or equal with another value, with `409` and a `superseded` body, changing nothing;
- answers an exact repeat with `200` and changes nothing.

A request without the fields behaves and answers exactly as before. Another browser or device is another `client_id`, so it is never refused because of this one. `GET /loadout/:loadout/full` carries `"progress_fence": 1` so a client can tell that this build enforces the fence.

**Why.** Without it a request whose answer was lost can still be applied later, after a newer value from the same browser, and the browser cannot know. With it, once a newer request of that browser has been applied, an older one that arrives afterwards is refused. This lets the offline Pack client send the newest value instead of holding it indefinitely.

**Normal example.** The owner closes "Lid" (send 41, `closed: true`); the answer is lost. They open it again (send 42, `closed: false`): `200` with `client_seq: 42`. If send 41 now reaches the API: `409 {"error":"superseded","place_id":3,"client_seq":41,"applied_client_seq":42}`; "Lid" stays open.

**Limits.** Ordering is guaranteed only among fenced requests of one `client_id` for one target. Across devices and against older clients the request decided last still wins. It does not change what a `200` means, Plan edits, or any other endpoint.

## Derived from

- The frontend ADR-003 and ARS-002 named above, and the owner's direction they record: durable newest intent in the same browser; tick and close only; ordered per target and per browser; older clients and cross-device semantics unaffected. (The frontend ADR reports that it found no separate Loom record of that approval; the dispatch is the source recorded in the BR-025 amendment.)
- [BR-025](/docs/requirements/requirements/br-025-packing-progress-saved-per-loadout.md) AC-2, AC-6, AC-7, AC-9; [OC-001](/docs/requirements/obligation-contracts/oc-001-owner-scoped-data-operations.md) (owner only); [BR-031](/docs/requirements/requirements/br-031-copy-a-loadout.md) (copy starts clean); [BR-038](/docs/requirements/requirements/br-038-backup-before-schema-migration.md) and [ADR-006](/docs/architecture/decisions/adr-006-pre-migration-backup-and-restore.md) (backup before 000014); [BR-022](/docs/requirements/requirements/br-022-merge-to-main-releases-and-deploys.md) (a feat commit releases a minor version).
- Code read this session at `e9ee371`: `pkg/api/loadout_items.go` `TickLoadoutItem`, `pkg/api/loadout_places.go` `CloseLoadoutPlace`, `pkg/api/loadouts.go` `GetLoadoutFull`, `pkg/api/loadout_helpers.go` (`inTx`, `opError`), `pkg/utils/main.go` `SQLiteDSN` (`_txlock=immediate`, WAL, foreign keys on), `pkg/api/replay_deployed_frontend_test.go`.

## Satisfies

| Requirement | How | Evidence |
|---|---|---|
| BR-025 AC-2 (set, not toggle; a repeat succeeds) | Unfenced path unchanged; a fenced exact repeat answers `200` without writing | F3, F6 |
| BR-025 AC-6 (an answered change is visible to every later read) | Fence row and target value commit together before `200` | F1, F8 |
| BR-025 AC-7 (404 for a gone target; last decided wins) | 404 and 400 are decided before the fence; last decided wins across clients and for unfenced requests. **Amended** for fenced requests of one browser | F2 to F7 |
| BR-025 AC-9, OC-001 (owner only) | The fence is read only after the owned-target check; a foreign request is 404 and touches no fence row | F7 |
| Older clients unaffected (owner direction) | No fields: the old statement alone, the old response bytes, no fence row read or written | F6, F13 |
| BR-031 (a copy starts clean) | The copy handler inserts no fence row | F10 |

## Options considered

1. **No fence.** Keeps last-decided-wins for everyone but leaves a browser unable to order its own sends after a lost answer. This is the problem.
2. **Loadout-wide sequence per client.** A newer value for item 1 would be refused because a later sequence for item 2 landed first, so a 409 would be ambiguous. Rejected.
3. **Compare-and-set on the previous value.** Every write from another device would make the pending send conflict, and it changes AC-7 for everyone. Rejected.
4. **Client timestamps.** AC-7 refuses ordering by client time. Rejected.
5. **Idempotency keys only.** Replays one answer but does not order different requests of one browser. Rejected.
6. **Per-target, per-client sequence fence with exact-repeat replay (chosen).** One row per (target, client); compare and record inside the existing write transaction; additive request fields, additive response field.

## Decision

1. **Key.** Per target (`loadout_items.loadoutItemId` for ticks, `loadout_places.placeId` for closes) and per `client_id`: two tables with `ON DELETE CASCADE` to their target, holding `lastSeq` and `lastValue` (migration 000014).
2. **Rule**, inside the existing `inTx` after the 404 and 400 checks: no row or a higher `client_seq` → apply and upsert; same `client_seq` and value → no write, `200`; lower, or same with another value → no write, `409` `superseded` with `applied_client_seq`.
3. **Opt-in per request.** Both fields or neither; exactly one, a `null`, or an invalid value is `400`. No fields: today's behavior and bytes.
4. **Capability** `progress_fence: 1` on `/full`, always present in a build that enforces this.
5. **One shared helper**, `pkg/api/progress_fence.go`, owns parsing, the rule and the 409 body; the two handlers call it, so the rule has one implementation. Table names are package constants, never request input.

### Transactional guarantees

| # | Guarantee | Enforced by |
|---|---|---|
| G1 | After (T, C, s) is applied, a later-arriving (T, C, s' < s) changes nothing, and (T, C, s) again changes nothing | Compare and upsert in the same `BEGIN IMMEDIATE` transaction as the `UPDATE`; SQLite's write lock serializes all writers |
| G2 | Fence row and target value commit together or neither does; the answer is written after commit | `inTx` rolls back on any error |
| G3 | A 409, 400, 404 or 500 fenced request writes nothing, including no fence row | Order: 404, 400, fence, write; an unexpected failure rolls the transaction back and is answered 500 |
| G4 | An unfenced request reads and writes no fence row and keeps today's bytes | Separate code path; `client_seq` is omitted from the response when absent |
| G5 | A fenced request is never refused because of another `client_id` or an unfenced request | The key includes `client_id`; unfenced writes never touch rows |
| G6 | Rows disappear with their target, loadout or user; a copy has none | `ON DELETE CASCADE` with foreign keys on; the copy inserts none |

G1 does not depend on the single replica or the `Recreate` strategy; it depends on SQLite's write lock on one database file. Those two only mean no request is in flight across a deploy.

## Readings and local deviations from the frontend ARS-002

These were decided while implementing, are listed so the contract owner can confirm or change them, and change no accepted behavior:

1. `client_seq` must be a plain integer token. `3.0` and `1e2` are `400` (the specification says "a fraction … is invalid" and "JSON integer"; a browser number serializes `3`).
2. Body keys are matched by Go's `encoding/json`, as for every other body of the API.
3. The `409` body is compact JSON.

There is no deviation on failures: an unexpected failure of a fenced request (the fence read, the target `UPDATE` or the fence upsert, including a trigger or constraint refusal) is `500` with the generic body and both writes rolled back, as ARS-002 section 2 and F8 say. The routes' existing mapping of a trigger or unique refusal to `409` is kept for unfenced requests only, so `409` on a fenced request always means `superseded`. (The first implementation, commit `8b0188c`, let a trigger refusal of the target write reach that mapping and answered a generic `409`; this was an unapproved exception and is corrected.)

## Addendum: fenced body format 2

**Why.** The frontend's durable engine must never have a fenced request applied by an API that does not know the fence. Format 1 carries `ticked` / `closed`, so v4.14.0 applies it as an ordinary request. Format 2 carries the value under `value` instead. Every released tick and close handler from v4.11.0 to v4.15.3 requires `ticked` / `closed` and answers `400` before its `UPDATE`, so a format 2 request is either ordered by the fence or not applied at all (frontend ADR-006; the source reading is theirs, the runtime check of v4.15.3 and v4.14.0 is under "Confirmation").

**Contract** (exact text: [ARS-001](/docs/architecture/spec/ars-001-loadout-loop-schema-and-api.md) section 4, "Fenced body format 2"):

1. A body with a `value` key is format 2. `value` must be a boolean, `client_id` and `client_seq` must both be present and valid, and the body must have no key that `encoding/json` matches to `ticked` (tick) or `closed` (close), in any letter case, `null` included. Anything else is `400` and writes nothing.
2. Format 2 uses the same fence tables, the same row per target and `client_id`, the same comparison and the same upsert as format 1, in the same transaction and order (404, 400, fence, write). Formats 1 and 2 of one `client_id` share one sequence order. **No migration.**
3. Responses are those of a fenced format 1 request: `200` with the route's own value key and `client_seq`, the `409` `superseded` body, `404`, `400`, `500`.
4. A format 2 request never runs without the fence. If the fence cannot run (for example its tables are missing, the operator error described under "Rollout and rollback"), it is `500` and nothing is written.
5. `/full` adds `progress_fence_formats: [1, 2]`. `progress_fence: 1` keeps its meaning. Unfenced and format 1 requests and responses are unchanged.

**Readings and limits** (decided while implementing; for the contract owner to confirm):
- `value` is matched like every other key, by `encoding/json` (`VALUE` counts). A `null` `ticked` / `closed` next to `value` is refused; the frontend ARS-002 section 7.1 literally says "the field stays nil after decoding", which would accept `"ticked": null`. The stricter reading was chosen so no body with the legacy key reaches the fence-free path under any build. A build that does not know format 2 refuses `"ticked": null` with `400` as well, so the strictness costs a client nothing.
- A request that is not format 2 but carries a `value` key (an unknown key before) is now read as format 2. If it has `ticked` / `closed` it is `400`. Released frontends send no `value`; other clients are not known.
- The format 2 guarantee depends on the older build's handlers being the ones read at the tags; a build older than v4.11.0 was not inspected.

## Rollout and rollback

- Merge and deploy like any migration (BR-022): the pod starts, the pre-migration backup is taken (ADR-006), then 000014 runs. Old frontends are unaffected (G4); the deployed frontend's replay suite passes unchanged (F13). A durable frontend in front of a build without the fence sees no `progress_fence` and keeps its hold rule; this build in front of an old frontend changes nothing for it.
- **Image-only rollback to v4.15.x (same schema 14; added 2026-12-15).** Use this to stop accepting format 2 while keeping the fence. Deploy an image of v4.15.0 to v4.15.3. Their `migrations/` end at `000014_progress_fences` and are byte-identical to this build's (`git diff v4.15.3 <this build> -- migrations` is empty), and v4.15.0, v4.15.1 and v4.15.2 differ from v4.15.3 only in dependency and CI files. Do **not** run a down step, do **not** restore a backup and do not touch the database file: the schema does not change, and the fence tables and every row in them stay. The older image finds nothing pending, so it makes no backup and runs no migration.
  - Effect: a format 2 request answers `400` and writes nothing. Unfenced and format 1 requests keep working, and format 1 is still ordered by the rows that format 2 requests of this build wrote (one table, one order). `/full` keeps `progress_fence: 1` and no longer lists `progress_fence_formats`, so a frontend that follows frontend ADR-006 sends unfenced under its hold rule from its next board read. A format 2 request already on its way when the image is swapped is refused, not applied.
  - This is **not** way 1 or way 2 below. They are for going to an image whose migrations end below `000014`; way 1 discards the fence tables and way 2 discards data. Removing format 2 support never needs either of them.
  - Evidence (local, standalone executables on a disposable file-backed SQLite database, dummy identity, loopback only; ARS-001 section 4, F29): the candidate executable wrote format 2 fence rows for a tick and a close; the v4.15.3 executable then started on that same file with schema `14`, not dirty, no migration, no backup and the database dump hash unchanged at start; it refused format 2 with `400` and no write, refused format 1 with a lower sequence than a format 2 row with `409`, and applied a higher one. The F29 case-variant control (a format 2 body that also carries a non-lower-case variant of `ticked`, which must make the check fail by writing) is **not** part of this evidence and is still UNPROVEN at the executable boundary (ARS-001 section 4). Limits: only v4.15.3 was started (the others by source diff); nothing was run in production or in the container image; the frontend's behavior across the swap is the frontend's composition check (F34), not this document's; and this does not close the residual below (a down step erases the fence rows).
- **Going below schema 14 is an operator procedure; nothing runs it by itself.** Deploying an older image does not run a down migration, and nothing in the application runs `000014`'s down. For an image whose migrations end below `000014` (v4.14.0 and older) there are two ways back with different effects. This section is documentation only; no step of it was run against production.
  - **Way 1, one down step (keeps every later write).** Run exactly one down migration, from a verified clean schema 14, with the service stopped:
    1. Stop the service (scale the Deployment to 0 and wait for the pod to end, README "Stop the service, then copy"), so no request, the current build's startup or the pre-migration backup logic can touch the file. Copy the `.db` file with its `-wal` and `-shm` files as a safety copy.
    2. Verify `SELECT version, dirty FROM schema_migrations` reads exactly `14` and `0`. If it reads anything else, stop: do not run the step.
    3. Run **one** step: `migrate ... down 1` with the golang-migrate CLI, or `Migrate.Steps(-1)` in the library (the CLI is not in the image and needs a build with the `sqlite3` tag; the operator supplies it). **Never a bare `down`**: in the pinned golang-migrate v4.20.1 a bare `down` means *all* down migrations (it asks `[y/N]`, and `down -all` does not ask), which would run the down migrations of 000013 and earlier and can destroy data. `Steps` refuses a dirty database (`ErrDirty`, library source) and applies one version otherwise.
    4. Verify the result before anything serves: `schema_migrations` reads `13` and `0`, `loadout_item_tick_fences` and `loadout_place_close_fences` do not exist, `PRAGMA integrity_check` is `ok`. If not, stop and restore the safety copy or the pre-migration backup (way 2).
    5. Only then deploy an older image whose `migrations/` ends at `000013` (for this base, `v4.14.0` = `e9ee371`; check with `git ls-tree --name-only <tag> migrations/ | tail -1`; several releases can end at the same migration, so do not infer it from the version number). **Do not start the current build, or any build that contains `000014`, on that database**: it finds `000014` pending, takes a schema-13 backup and migrates up again. A build with the fence code also reports `"progress_fence": 1` unconditionally (it does not check the tables), so one served on a database without the tables would advertise a capability it cannot honor and answer fenced requests `500`. Never run the down step while the current build is serving.
    - Effect: only the two fence tables are dropped. Every tick, closed state and other row written since the upgrade is preserved. Ticks and closes are last-decided-wins again, and `/full` of the older image lacks `progress_fence`, so a frontend falls back to its hold rule.
    - Evidence: `TestMigration14DownDropsOnlyTheFenceTablesAndUpRunsAgain` migrates a populated database to a clean 14, changes a tick, calls `Steps(-1)`, and finds version 13 and not dirty, the version-13 schema exactly, the tick unchanged and every other table equal; then up runs again. It is the same `Steps(-1)` call as the procedure. The refusal on a dirty database is the library's (source read, not tested here), and the CLI `down 1` mapping to `Steps(-1)` is source-read too (`internal/cli`), not run.
  - **Way 2, restore the pre-migration backup (loses data).** The schema-13 backup taken before `000014` ran (ADR-006) returns the database to its state at backup time: **every write made after the backup is lost**, including ticks and closes and any other user's changes. Use it when way 1 cannot be used or its verification fails. Restore it with the README instructions, which also name the older release to deploy (the one whose newest migration is the backup's schema). The same warning applies: if the current build starts on the restored schema-13 file it migrates to 14 again and advertises `progress_fence: 1` again; that is a re-upgrade, not a rollback.
  - What an image whose migrations end below `000014` (v4.14.0 and older) does when it starts on a database that is still at version 14 is not changed or tested by this decision; do not rely on it. (An image of v4.15.x is a different case: see the image-only rollback above.)
- A later migration that rebuilds `loadout_items` or `loadout_places` must preserve the fence rows (ARS-001 section 2.4a).
- **Format 2 and rollback (addendum 2026-12-15).** Format 2 adds no migration, so the procedures above are unchanged and still operator-run; nothing here was run against production and no destructive rollback is claimed safe. What changes is what an older image does with a format 2 request: any image from v4.11.0 to v4.15.3, and v4.14.0 after way 1, answers `400` and writes nothing. That was read in source at all of those tags and run through standalone executables for v4.15.3 and v4.14.0 only (F29, local, ordinary well-formed requests for an owned target; the other tags are source-read, not run). A build with format 2 on a database without the fence tables (the way-1 mistake above) answers `500` and writes nothing, and its `/full` still lists format 2 because it does not check the tables. **Not closed:** the down step deletes the fence rows. A format 2 (or format 1) request still in transit across a down step and a later re-upgrade can be applied after a newer request that was applied before the down step. This rests on the existing premise that no request is in flight across a restart; whether it is accepted is the owner's decision, not this change's.

## Consequences

- **Positive:** a browser can send its newest intent after a lost answer; a browser re-send is harmless; `409 superseded` has one meaning; targets are independent; older clients and other devices are unchanged.
- **Negative:** two tables, and one extra read in the write transaction of a fenced request; a response field and a `/full` field to keep; no expiry of rows (revisit past 10x the `loadout_items` row count).
- **Neutral:** nothing changes for Plan edits or any other endpoint. Logging is unchanged and `client_id` is not logged.

## Confirmation

Tests are listed in ARS-001 section 4 ("Required tests for the progress ordering fence"): F1 to F12 and F14 in `pkg/api/progress_fence_test.go` and `migration14_test.go`, F13 by the unchanged deployed-frontend replay. Format 2 (addendum): F25 to F28 and F30 in `pkg/api/progress_fence_test.go` and F29 as the local check against the released v4.15.3 and v4.14.0 handlers (ARS-001 section 4, "Required tests for fenced body format 2"). The frontend claims F15 to F24 (real IndexedDB, a faulting proxy) are the frontend's and have not run against this build. Reconsider if request logs ever show one client's lower sequence applied after a higher one for the same target, if the API moves off a single SQLite file or adds a writer that bypasses `inTx`, if ordering across devices is requested, or if Plan edits are to be queued offline.
