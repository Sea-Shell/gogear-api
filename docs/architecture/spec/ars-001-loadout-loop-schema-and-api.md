---
type: Architecture Specification
title: ARS-001 Loadout loop schema, migrations and API contract
description: Exact database changes (migrations 000011 to 000014 and the cutover), the weight views, response shapes and every new or changed endpoint for the loadout planning and packing work (BR-023 to BR-037, OC-002), grouped by milestone A to E. Milestone D includes the archive of shared makers and categories.
tags: [architecture, api, schema, migration, sqlite, loadouts, catalog, archive, loadout-planning]
timestamp: 2026-12-01T00:00:00Z
---

# ARS-001 — Loadout loop schema, migrations and API contract

**Status:** Accepted (architect, 2026-11-22). **Milestone A implemented** (2026-11-22, branch `loadout-loop-support` at `2d236d2`): migration 000011 and every milestone A endpoint and response field of section 4, including the legacy `gear_id` insert path; Swagger regenerated. **Milestone B implemented in code** (2026-11-24, written against `main` at `c1cf137`): migration 000012 and every milestone B endpoint and response field of section 4; Swagger regenerated; `total_weight` is the exact on-your-back total (section 2.6). This status line states what the code does; no release, deployment or acceptance is claimed here. Milestone B and migration 000012 ship only together, in a single merge (ARD-001 merge rule). **Milestone C implemented in code** (2026-11-25, written against `main` at `ba3b4f7`): `POST /loadout/:loadout/copy`, no migration; Swagger regenerated; no release, deployment or acceptance is claimed here. **Milestone D implemented in code** (2026-12-01, on its own branch, written against `main` at `6ffa07e`): migration 000013 and every milestone D endpoint and response field of sections 3 and 4, including the review routes with the LP9 cells and the archive routes, assignment rule and filters of LP10; tests T-D1 to T-D40 and the 000013 migration tests, plus one sequence on one database (`pkg/api/milestone_d_composed_test.go`); Swagger regenerated. Local only: not pushed, not merged, not released, not deployed, not accepted; milestone D and migration 000013 ship only together, in a single merge. *Contract fixes of 2026-12-01 are in code on the branch (`a57d6c4`, `1095603`, `e007799`) and described below. Regenerating Swagger for them is separate work that this documentation change does not do or claim: the Swagger committed at `e007799` was last generated at `a5c553a`, before the fixes.* The product code of the contribution routes is not implemented (milestone E). **Not implemented:** milestone E (migration 000014 and its endpoints) and the cutover (section 2.5), so BR-023 AC-1 and AC-7 are still pending. Realizes [ADR-003](/docs/architecture/decisions/adr-003-loadout-places-registration-items-and-computed-weight.md), [ADR-004](/docs/architecture/decisions/adr-004-expand-contract-release-of-the-loadout-item-contract.md) and [ADR-005](/docs/architecture/decisions/adr-005-gear-catalog-states-contributions-and-private-items.md) within [ARD-001](/docs/architecture/design/ard-001-loadout-planning-and-packing.md). **Amended 2026-11-22:** reconciled with [BR-037](/docs/requirements/requirements/br-037-private-items.md) (private items), the amended OC-002, BR-033 AC-8 and AC-9, and the updated frontend design (F8 to F10, N9, N11, N12): no replace for private items, contribution list without private items, own-code conflict response names the other registration. No open markers remain. **Amended after the critic review (Loom qa `279ad7b0`):** 000011 keeps the `loadout_items` ID sequence (F2), `detachedGearId` has no `ON DELETE` action (F3), legacy items have no snapshot and read their gear live (F4), the closet default parent is skipped when it lost capability (F5), new trigger `trg_registration_owner_fixed`, down-migration drop order, and the public-items filter in milestone A. Each migration merges to `main` together with the code that depends on it (ARD-001 merge rule). **Amended 2026-11-25 (milestone D design follow-up, ADR-005 D-7; critic QA `0177479c`, concern `a7ef05cd`):** section 1 names the one read a review decision makes before its transaction; section 2.3 adds `gear.gearReviewRound`, trigger `trg_gear_review_round` and `gear_contribution_closures` (replacing `gear_contribution_merges`); section 4, milestone D, states the exact decision order and the required deterministic race tests. Not decided here and left open for the product owner: the fresh admin decision on a declined, merged or withdrawn contribution (Loom `26789a61`) and deleting a maker, category or top category used only by hidden gear (Loom `8b62ea71`). This amendment did not freeze migration 000013 (section 2.3); milestone D is now implemented in code, see the status above. **Second amendment of 2026-11-25 (critic QA `8c97baee`, concern `1a6df88f`, architect proposal `0c2ad64d`):** section 1 states the operating-model scope and the merge refusal-order exception. Section 4, milestone D, adds in-flight erasure evidence (held in memory for one request, no schema). It deletes closures explicitly on account deletion, reconciles the replace and merge refusal orders, narrows the open cells to another user's contribution, and adds tests T-D15 to T-D25. **Third amendment of 2026-11-25 (architect review of Loom result `5c76a446`, the 000013 groundwork at `e6364c2`):** section 2.3 states three points the first text left open, as the groundwork implements them: `trg_gear_review_round` refuses every entry into `waiting` from a state other than `private` or `not_approved`; `trg_registration_gear_visible` refuses existing hidden gear and leaves missing gear to the foreign key; and a new "Down migration" paragraph says the down refuses while hidden gear or pending makers exist and is not a recovery path (ADR-006 restore is). No requirement, guarantee, endpoint or schema change; 000013 is still not frozen. **Amended 2026-12-01 (owner decisions LP9 and LP10; [BR-033 AC-2](/docs/requirements/requirements/br-033-admins-decide-catalog-contributions.md), [BR-001 AC-9](/docs/requirements/requirements/br-001-catalog-changes-admin-only.md), [OC-002 G-6](/docs/requirements/obligation-contracts/oc-002-visibility-of-unapproved-contributions.md); [ADR-005](/docs/architecture/decisions/adr-005-gear-catalog-states-contributions-and-private-items.md) D-7 step 7 and D-8):** the two open review cells become the unknown-ID 404; section 2.3 adds the archive columns, the archive triggers and their down steps to 000013; section 3 adds read-only archive fields; section 4, milestone D, adds the archive routes, the fixed refusal of the old taxonomy deletes, the assignment rule on every write path, the selector filters, and tests T-D28 to T-D40. No open marker remains in milestone D. 000013 is still not frozen until milestone D merges.

## In brief

This document is what a coder implements. Each section says which milestone it belongs to. Names of tables and columns follow the existing camelCase style; JSON fields follow the existing snake_case style. Migration numbers assume the milestones merge in order A, B, D, E; the cutover takes the next free number when it lands, and if milestones merge in another order, numbers follow merge order with the same content.

## Satisfies

See ARD-001 for the full requirement map. This document fixes the contract each row there relies on.

## 1. Conventions (all milestones)

- **Paths** are under `/api/v1`, behind the JWT middleware unless marked *public*. Path style follows today's routes (`/loadout/:loadout/...`, verbs in the path).
- **Refusal order** (BR-018, BR-024 AC-11): unknown, foreign or wrong-parent target → **404** (identical body for all three); then malformed or invalid request → **400**; then a state conflict → **409**. A refused request changes nothing. **Milestone D exception, from BR-033 AC-4 and its verification:** a merge naming its own source as target is 400, decided before the target's 404 (section 4, milestone D). **Shared catalog references, milestone D** *(Clarified 2026-12-01, Loom specifier brief `fd0322e6`; implemented in `1095603`)*: the 404 is for a *hidden* target, and a maker the caller may not see (another user's pending maker) answers exactly as an unknown maker does. A reference to shared catalog data that every user may read, such as the sub-category named by `gear_category_id`, that names no row is invalid input: **400**, nothing stored (BR-032 AC-1 and its verification, BR-034 AC-2, BR-037 AC-1), not a 404. On `PUT /usergear/new-gear` and `POST /contribution/:gear/update` the order is: hidden or unknown maker 404, then the 400s (a missing sub-category among them), then the state 409 where the route has one, then the archive 409. The missing-maker 404 is unchanged, and so are the admin catalog routes' own 400 and 404 answers.
- **Body IDs** that differ from the path or caller → 400 after the 404 check (P-2, as today).
- **Absent vs `null`:** for the new nullable fields listed as *clearable* below, an absent field keeps the stored value and an explicit `null` clears it (the `max_container_weight` precedent, wave 3). All other fields keep today's rule: `null` is treated as absent. The implementation detects presence with `json.RawMessage` or an equivalent.
- **Transactions:** every write runs in one transaction (`BEGIN IMMEDIATE`, already forced by `utils.SQLiteDSN`), with all checks inside it. Concurrent writers queue, which realizes BR-024 AC-10, BR-031 AC-7, BR-033 AC-2 and BR-034 AC-6. `GET /loadout/:loadout/full` reads its three parts inside one transaction so they describe one state. **One exception (milestone D, ADR-005 D-7):** a review decision (`/contribution/review/:gear/approve`, `…/merge`, `…/decline`) reads the source gear's state and review round once, after the 401 and 403 checks and before `BEGIN IMMEDIATE`, as an autocommit read of committed data. This *observation* never lets a request succeed; every check that does runs inside the transaction. It only decides whether a request that finds the round ended is a 409 race loser (section 4, milestone D). Before this read the handler registers an in-memory evidence slot for the source gear ID (section 4, milestone D, "In-flight erasure evidence"). No other write may read outside its transaction.
- **Operating-model scope (milestone D):** the race guarantees of section 4, milestone D, are specified for the accepted deployment: one API process is the only writer of the SQLite file (`kubernetes-manifests/deployment.yaml`: `replicas: 1`, `Recreate`, one hostPath file). This contract does not add support for multiple writers.
- **Hidden and conflict bodies (milestone D):** every 404 of the contribution and review routes has the same status and body as an unknown gear ID. Every 409 of the review routes has one fixed body that does not say how the round ended; every 409 of the contributor routes for an approved or merged contribution has one fixed body. The archive and taxonomy-delete routes answer with fixed bodies that never depend on gear references (OC-002 G-6), and an archived reference is 409 with one fixed body for all three types (section 4, milestone D).
- **Database messages:** triggers raise fixed messages (listed per trigger). The API checks every rule before writing, so a trigger message reaching a handler means a missed check; the handler maps it to the status of the rule and logs it, as ADR-001 D-9 does.
- **Swagger** is regenerated in every milestone (BR-023 AC-8).

## 2. Schema

### 2.1 Migration `000011_loadout_places_and_registration_items` (milestone A)

Runs in golang-migrate's transaction with foreign keys on. Statements in this order:

1. **`loadout_places`** (new):

   ```sql
   CREATE TABLE loadout_places (
     placeId        INTEGER PRIMARY KEY AUTOINCREMENT,
     loadoutId      INTEGER NOT NULL REFERENCES loadouts(loadoutId) ON DELETE CASCADE,
     placeKind      TEXT    NOT NULL CHECK (placeKind IN ('worn','last_minute','bag')),
     registrationId INTEGER REFERENCES user_gear_registrations(userGearRegistrationId) ON DELETE CASCADE,
     parentPlaceId  INTEGER REFERENCES loadout_places(placeId) ON DELETE SET NULL,
     position       INTEGER,
     closed         INTEGER NOT NULL DEFAULT 0 CHECK (closed IN (0,1)),
     CHECK ((placeKind = 'bag') = (registrationId IS NOT NULL)),
     CHECK (placeKind = 'bag' OR (parentPlaceId IS NULL AND position IS NULL)),
     CHECK (placeKind <> 'bag' OR position IS NOT NULL)
   );
   CREATE UNIQUE INDEX idx_loadout_places_worn        ON loadout_places(loadoutId) WHERE placeKind = 'worn';
   CREATE UNIQUE INDEX idx_loadout_places_last_minute ON loadout_places(loadoutId) WHERE placeKind = 'last_minute';
   CREATE UNIQUE INDEX idx_loadout_places_bag         ON loadout_places(loadoutId, registrationId) WHERE placeKind = 'bag';
   CREATE INDEX idx_loadout_places_registration ON loadout_places(registrationId);
   CREATE INDEX idx_loadout_places_parent       ON loadout_places(parentPlaceId);
   ```

2. **Worn for every loadout:** `INSERT INTO loadout_places(loadoutId, placeKind) SELECT loadoutId, 'worn' FROM loadouts;` and trigger `trg_loadouts_create_worn AFTER INSERT ON loadouts` inserting the Worn row for `NEW.loadoutId`. Every create path (insert, copy) gets Worn from it.

3. **Place triggers** (`BEFORE INSERT` and `BEFORE UPDATE OF` the named columns):
   - `trg_loadout_places_owner` (`registrationId`, `loadoutId`): when `registrationId` is not null, the registration's `userId` must equal the loadout's `userId`. Message: `bag registration must belong to the loadout owner`.
   - `trg_loadout_places_parent` (`parentPlaceId`, `loadoutId`): when not null, the parent must be a row with `placeKind = 'bag'` and the same `loadoutId`, and not the row itself. Message: `parent must be another bag of the same loadout`.
   - `trg_loadout_places_no_cycle` (`parentPlaceId`, update only; on insert a new row cannot be anyone's parent): walking `parentPlaceId` up from `NEW.parentPlaceId` (recursive CTE with `UNION`, as in 000008) must not reach `NEW.placeId`. Message: `a bag cannot be inside one of its own contents`.
   - `trg_registration_owner_fixed` (`BEFORE UPDATE OF userId ON user_gear_registrations`, when `NEW.userId IS NOT OLD.userId`): refuses the update. Message: `a registration cannot change owner`. No API path changes `userId` (the registration update writes only its own fields), but without this guard a direct update would leave the owner triggers' rule (I-4) broken for existing bags and items, because those triggers fire only on writes to places and items. It costs one trigger.

4. **Rebuild `loadout_items`.** `loadout_items` is referenced by no table, so it is rebuilt safely with foreign keys on:

   ```sql
   CREATE TABLE loadout_items_v11 (
     loadoutItemId        INTEGER PRIMARY KEY AUTOINCREMENT,
     loadoutId            INTEGER NOT NULL REFERENCES loadouts(loadoutId) ON DELETE CASCADE,
     registrationId       INTEGER REFERENCES user_gear_registrations(userGearRegistrationId) ON DELETE SET NULL,
     placeId              INTEGER REFERENCES loadout_places(placeId) ON DELETE SET NULL,
     quantity             INTEGER NOT NULL DEFAULT 1 CHECK (typeof(quantity) = 'integer' AND quantity > 0),
     notes                TEXT    NOT NULL DEFAULT '',
     ticked               INTEGER NOT NULL DEFAULT 0 CHECK (ticked IN (0,1)),
     detachedReason       TEXT    CHECK (detachedReason IN ('legacy','registration_deleted')),
     detachedGearId       INTEGER REFERENCES gear(gearId),   -- no ON DELETE action: see "Gear referenced by detached items" below
     detachedGearName     TEXT,
     detachedUnitWeight   INTEGER,
     detachedWeightSource TEXT    CHECK (detachedWeightSource IN ('weighed','guess','catalog')),
     CHECK (registrationId IS NOT NULL OR detachedReason IS NOT NULL)
   );
   ```

   The last CHECK is one-directional on purpose: the delete trigger of step 6 sets `detachedReason` while `registrationId` is still set, and the foreign-key action clears `registrationId` afterwards. A row with a live `registrationId` is a normal item whatever its detached columns say.

   Copy every old row whose loadout exists, keeping `loadoutItemId`, `loadoutId`, `quantity`, `notes`:
   - `registrationId` = the lowest `userGearRegistrationId` with the same `gearId` and the loadout's `userId` (*binding rule*, used again by the legacy insert and the cutover);
   - when no registration matches and the gear exists: `detachedReason = 'legacy'`, `detachedGearId = gearId`; `detachedGearName`, `detachedUnitWeight` and `detachedWeightSource` stay `NULL`. A legacy item's name, maker, category and weight are always read **live** from `detachedGearId` (ADR-004 D-2), like today's items;
   - when no registration matches and the gear does not exist: the row is not copied (orphan test data, BR-023 AC-7 allows removal).

   **Keep the ID sequence (BR-025 AC-7).** Rebuilding resets `AUTOINCREMENT`, so IDs of items deleted before the migration would be issued again, and a stale or offline request for an old ID could hit a new item. Before the drop, capture the old value: `CREATE TEMP TABLE m11_seq AS SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'loadout_items'), 0) AS seq;`. After the rename, set the new table's sequence to the larger of that value and the highest copied ID: delete any `sqlite_sequence` row named `loadout_items` and insert `('loadout_items', MAX(m11_seq.seq, COALESCE(MAX(loadoutItemId), 0)))`; then `DROP TABLE m11_seq`. **Required test:** seed items with IDs up to 50, delete the last 43, migrate; the next inserted item gets an ID above 50, and a tick or update for a deleted old ID is 404.

   Then `DROP TABLE loadout_items; ALTER TABLE loadout_items_v11 RENAME TO loadout_items;` (the sequence step above runs around these two statements) and indexes `idx_loadout_items_loadout(loadoutId)`, `idx_loadout_items_registration(registrationId)`, `idx_loadout_items_place(placeId)`, `idx_loadout_items_detached_gear(detachedGearId)`. The 000005 quantity triggers are dropped with the old table; the CHECK replaces them.

   **Gear referenced by detached items.** `detachedGearId` has no `ON DELETE` action, so deleting gear that a legacy or registration-deleted item still references is refused by the foreign key. The admin catalog delete already maps that refusal to **409** (wave 6 policy, `catalog.go`), as it does today for gear used by loadout items. This keeps a legacy item's live name and weight, and its `gear_id` for the deployed frontend. Snapshot-on-delete was rejected: it needs a second trigger and would hide the fact that the gear is still in use. Merge and replace repoint `detachedGearId` before deleting the old gear (ADR-005 D-4), and account deletion removes the user's loadouts before their own gear, so neither hits the refusal.

5. **Item triggers** (`BEFORE INSERT` and `BEFORE UPDATE OF` the named columns):
   - `trg_loadout_items_owner` (`registrationId`, `loadoutId`): a non-null registration belongs to the loadout's owner. Message: `item registration must belong to the loadout owner`.
   - `trg_loadout_items_place` (`placeId`, `loadoutId`): a non-null place has the same `loadoutId`. Message: `item place must belong to the same loadout`.

6. **Registration delete snapshot:** `trg_registration_delete_detach BEFORE DELETE ON user_gear_registrations` updates every `loadout_items` row with `registrationId = OLD.userGearRegistrationId`: `detachedReason = 'registration_deleted'`, `detachedGearId = OLD.gearId` if that gear row exists, else `NULL` (registrations stored before foreign keys were enforced may point at missing gear), `detachedGearName` from `gear` (`'Unknown gear'` when it is missing), `detachedUnitWeight` and `detachedWeightSource` from `registration_effective_weight` (`NULL` source when it is `none`). The foreign-key actions then set the items' `registrationId` to `NULL`, delete the registration's bag rows, and through them set contained items' `placeId` and child bags' `parentPlaceId` to `NULL` (BR-030 AC-1, AC-3, AC-4).

7. **Views** (section 2.6), then `ALTER TABLE loadouts DROP COLUMN totalWeight;`.

**Down migration:** recreates `loadouts.totalWeight` (recomputed from catalog weights), rebuilds `loadout_items` with `gearId NOT NULL` (from the registration's gear or `detachedGearId`; rows with neither are dropped) and the 000005 quantity triggers, and drops the places table, triggers and views. **Order:** first drop every trigger and view that names `loadout_items` or `loadout_places` (`trg_registration_delete_detach`, `trg_registration_owner_fixed`, `trg_loadouts_create_worn`, the item and place triggers, the three views), then rebuild `loadout_items` (carrying `sqlite_sequence` as in step 4), then drop `loadout_places`; otherwise the schema check during `RENAME` can fail on objects that refer to the old table. Lossy: places, ticks and detached snapshots are discarded. Not on the release path.

### 2.2 Migration `000012_weights_roles_stage` (milestone B)

`ALTER TABLE … ADD COLUMN` only (SQLite 3.53.2 checks new CHECK and NOT NULL constraints against existing rows):

| Table | Column | Definition |
|---|---|---|
| `user_gear_registrations` | `measuredWeight` | `INTEGER CHECK (measuredWeight IS NULL OR (typeof(measuredWeight) = 'integer' AND measuredWeight >= 1))` |
| `user_gear_registrations` | `measuredWeightSource` | `TEXT CHECK ((measuredWeight IS NULL AND measuredWeightSource IS NULL) OR (measuredWeight IS NOT NULL AND measuredWeightSource IS NOT NULL AND measuredWeightSource IN ('weighed','guess')))` |
| `user_gear_registrations` | `closetCount` | `INTEGER NOT NULL DEFAULT 1 CHECK (typeof(closetCount) = 'integer' AND closetCount >= 1)` (BR-036 AC-1: existing rows get 1) |
| `loadout_items` | `consumable` | `INTEGER NOT NULL DEFAULT 0 CHECK (consumable IN (0,1))` |
| `loadouts` | `stage` | `TEXT NOT NULL DEFAULT 'planning' CHECK (stage IN ('planning','packing','done'))` |
| `loadouts` | `doneAt` | `TEXT` (UTC timestamp, same format as `updatedAt`) |
| `loadouts` | `startDate` | `TEXT CHECK (startDate IS NULL OR date(startDate) IS startDate)` |
| `loadouts` | `endDate` | `TEXT CHECK (endDate IS NULL OR (date(endDate) IS endDate AND (startDate IS NULL OR endDate >= startDate)))` |
| `loadouts` | `weightGoal` | `INTEGER CHECK (weightGoal IS NULL OR (typeof(weightGoal) = 'integer' AND weightGoal >= 1))` |

The first draft of the `measuredWeightSource` CHECK (`src IN (...) AND weight IS NOT NULL OR src IS NULL AND weight IS NULL`) evaluates to NULL, which a CHECK accepts, when a weight has a NULL source, so it admitted a weight without a source (BR-026 AC-1 refuses it). The table shows the corrected form, which tests `IS NOT NULL` explicitly; migration test `TestMigration12ColumnRules` fails on the first draft. *(Amended 2026-11-24, found by coder B1.)*

Then replace `registration_effective_weight` with the measured-weight version (section 2.6) by `DROP VIEW` and `CREATE VIEW` in the same migration. The migration test must confirm that `loadout_item_weight` and the delete trigger still work after the replacement. They do, on a version 11 database with data: SQLite resolves view names when a statement runs, so the dependent views and the trigger are not recreated (`TestMigration12KeepsExistingDataAndDependentViews`). The same migration replaces `loadout_on_back_weight` by two views that list the terms of the on-your-back total (section 2.6), so the total is added exactly in Go (BR-029 AC-3; Loom concern `826e995e`, architect result `5b06e7a0`). The down migration drops the new views and recreates the milestone A ones before it drops the columns, because `DROP COLUMN` refuses a column a view still names, and drops `endDate` before `startDate` and `measuredWeightSource` before `measuredWeight` because their CHECKs read them.

### 2.3 Migration `000013_gear_catalog_states` (milestone D)

| Table | Column | Definition |
|---|---|---|
| `gear` | `gearCreatorUserId` | `INTEGER REFERENCES users(userId) ON DELETE SET NULL` |
| `gear` | `gearCatalogState` | `TEXT NOT NULL DEFAULT 'approved' CHECK (gearCatalogState IN ('approved','private','waiting','not_approved') AND (gearCatalogState = 'approved' OR gearCreatorUserId IS NOT NULL))` |
| `gear` | `gearReviewRound` | `INTEGER NOT NULL DEFAULT 0 CHECK (typeof(gearReviewRound) = 'integer' AND gearReviewRound >= 0 AND (gearCatalogState NOT IN ('waiting','not_approved') OR gearReviewRound >= 1) AND (gearCatalogState <> 'private' OR gearReviewRound = 0))` (added 2026-11-25, ADR-005 D-1 and D-7: `0` until the row first becomes `waiting`; +1 on each entry into `waiting`; round ≥ 1 means "was a contribution"; existing rows get 0). Added after `gearCatalogState`, whose value its CHECK reads |
| `gear` | `gearStateReason` | `TEXT` (decline reason; cleared on resubmit) |
| `gear` | `gearStateChangedAt` | `TEXT` |
| `gear` | `gearCreatedAt` | `TEXT` |
| `gear` | `gearWeightSource` | `TEXT CHECK (gearWeightSource IN ('maker','weighed'))` (as given by the creator) |
| `gear` | `gearContributedName` | `TEXT CHECK (gearContributedName IS NULL OR (gearCatalogState = 'approved' AND gearReviewRound >= 1))` (added 2026-12-01 with Loom results `fd0322e6` and `41ec3648`; implemented in `e007799`). The name a contribution had when an admin approved it. `NULL` until approval, for gear an admin added directly (round 0) and for all gear that existed before 000013; only an approved contribution can hold one. Written once by the approval (`gearContributedName = gearName` in the approve statement's transaction, only while it is `NULL`) and never changed or cleared afterwards: trigger `trg_gear_contributed_name_frozen` (`BEFORE UPDATE OF gearContributedName ON gear`, refuses when the old value is not `NULL` and the new one differs; message `the contributed name of approved gear cannot change`). Added after `gearCatalogState` and `gearReviewRound`, whose values its CHECK reads |
| `manufacture` | `manufactureCreatorUserId` | `INTEGER REFERENCES users(userId) ON DELETE SET NULL` |
| `manufacture` | `manufactureState` | `TEXT NOT NULL DEFAULT 'approved' CHECK (manufactureState IN ('approved','pending') AND (manufactureState = 'approved' OR manufactureCreatorUserId IS NOT NULL))` |
| `manufacture` | `manufactureArchived` | `INTEGER NOT NULL DEFAULT 0 CHECK (manufactureArchived IN (0,1) AND (manufactureArchived = 0 OR manufactureState = 'approved'))` (added 2026-12-01, ADR-005 D-8; only a shared, approved maker can be archived). Added after `manufactureState`, whose value its CHECK reads |
| `gear_category` | `categoryArchived` | `INTEGER NOT NULL DEFAULT 0 CHECK (categoryArchived IN (0,1))` (added 2026-12-01, D-8) |
| `gear_top_category` | `topCategoryArchived` | `INTEGER NOT NULL DEFAULT 0 CHECK (topCategoryArchived IN (0,1))` (added 2026-12-01, D-8) |

New table (amended 2026-11-25; replaces the earlier `gear_contribution_merges`, which had no source gear ID and no withdrawals; ADR-005 D-4 step 5):

```sql
CREATE TABLE gear_contribution_closures (
    sourceGearId        INTEGER PRIMARY KEY,   -- the deleted gear.gearId; no foreign key (the row is gone); gear IDs are AUTOINCREMENT and never reused
    contributorUserId   INTEGER NOT NULL REFERENCES users(userId) ON DELETE CASCADE,
    outcome             TEXT NOT NULL CHECK (outcome IN ('merged','withdrawn')),
    contributedGearName TEXT,
    targetGearId        INTEGER REFERENCES gear(gearId) ON DELETE SET NULL,
    targetGearName      TEXT,
    closedAt            TEXT NOT NULL,
    CHECK ((outcome = 'merged'    AND contributedGearName IS NOT NULL AND targetGearName IS NOT NULL)
        OR (outcome = 'withdrawn' AND contributedGearName IS NULL AND targetGearId IS NULL AND targetGearName IS NULL))
);
```

A merge writes `merged` with the contributed name, G and G's name; a replace writes `withdrawn` with no names. Both are written in the D-4 transaction before the gear row is deleted. `targetGearId` is `SET NULL` when G is deleted later, so a closure never blocks a gear delete; the stored `targetGearName` keeps BR-034 AC-1's "merged into" text.

Indexes: `gear(gearCatalogState)`, `gear(gearCreatorUserId)`, `gear_contribution_closures(contributorUserId)`.

Trigger `trg_registration_gear_visible` (`BEFORE INSERT`, `BEFORE UPDATE OF gearId, userId` on `user_gear_registrations`; in SQL two triggers, `trg_registration_gear_visible_insert` and `_update`): refuses when the named gear row exists, is not `approved`, and has a `gearCreatorUserId` other than `NEW.userId`. Message: `gear is not visible to the registration owner`. *(Clarified 2026-11-25, Loom result `5c76a446`.)* Gear that does not exist is not this trigger's case: the existing foreign key `user_gear_registrations.gearId → gear(gearId)` (000001, enforced on every connection by `utils.SQLiteDSN`) refuses it, and the handlers already map that foreign-key failure to the unknown-gear 404. A trigger that also refused missing gear would fire first (it is `BEFORE`) and turn that 404 into a 500. Together the two give OC-002 G-3's guarantee: no registration is written that names gear its owner cannot see.

Trigger `trg_gear_review_round` (added 2026-11-25; `BEFORE UPDATE OF gearCatalogState, gearReviewRound ON gear`): refuses the update unless either the row enters `waiting` (`OLD.gearCatalogState IN ('private','not_approved') AND NEW.gearCatalogState = 'waiting'`) and `NEW.gearReviewRound = OLD.gearReviewRound + 1`, or the row does not enter `waiting` and `NEW.gearReviewRound = OLD.gearReviewRound`. Message: `gear review round must advance by one exactly when gear enters waiting`. *(Clarified 2026-11-25, Loom result `5c76a446`.)* "Enters `waiting`" means `NEW.gearCatalogState = 'waiting' AND OLD.gearCatalogState <> 'waiting'`, whatever the old state. An entry from any state other than `private` or `not_approved` (for example `approved → waiting`) is refused, with any round. Read the other way, the text above would let `approved → waiting` keep its round, which repeats a round and reopens terminal approval (ADR-005 D-1 allows admin decisions only from `waiting`; D-7 relies on approval being terminal). It backs ADR-005 D-7: a round number that repeated or moved back would let a stale decision apply to a later round. On insert, the API writes round 1 for a new contribution and 0 otherwise; the column CHECK refuses a `waiting` row with round 0 and a `private` row with round ≥ 1.

**Archive triggers** (added 2026-12-01, ADR-005 D-8; four triggers, one message: `archived catalog entry cannot be newly assigned`). Each refuses exactly the D-8 assignment rule. "Archived maker *m*" means a `manufacture` row with that ID and `manufactureArchived = 1`; "archived top category *t*" likewise; "unassignable sub-category *c*" means a `gear_category` row with that ID whose `categoryArchived = 1`, or whose `categoryTopCategoryId` names an archived top category. A reference to a missing row is not these triggers' case; foreign keys and the API's existing checks keep answering it.
- `trg_gear_archive_insert` (`BEFORE INSERT ON gear`): refuses when `NEW.gearManufactureId` is an archived maker, `NEW.gearTopCategoryId` an archived top category, or `NEW.gearCategoryId` an unassignable sub-category.
- `trg_gear_archive_update` (`BEFORE UPDATE OF gearManufactureId, gearCategoryId, gearTopCategoryId ON gear`): refuses when `NEW.gearManufactureId IS NOT OLD.gearManufactureId` and it is an archived maker; or `NEW.gearTopCategoryId IS NOT OLD.gearTopCategoryId` and it is an archived top category; or `NEW.gearCategoryId IS NOT OLD.gearCategoryId` and it is an unassignable sub-category. An unchanged reference never fires it, so writing the stored value back passes.
- `trg_category_archive_insert` (`BEFORE INSERT ON gear_category`): refuses when `NEW.categoryTopCategoryId` is an archived top category.
- `trg_category_archive_update` (`BEFORE UPDATE OF categoryTopCategoryId ON gear_category`): refuses when the value changes and the new one is an archived top category.

No trigger fires on approve, decline, submit, merge or replace, because none of them writes these columns. Archiving itself updates only the archive column, which no trigger watches.

**Legacy references and ID sequences** (added 2026-12-01, Loom concerns `55a18b9b` and `d301ef7c`; section 5b of the migration). Registrations, detached items and gear written before foreign keys were enforced can name a gear ID or a maker ID that has no row (`PRAGMA foreign_key_check` lists them; the service starts anyway and deletes nothing). Left alone, a gear or maker row created later could be issued such an ID, and every read that joins by ID would then show that new, unapproved row through the old reference to a user who is not its creator. 000013 therefore raises the `sqlite_sequence` entries so that no stored reference can be issued again: `gear` to at least the largest integer in `user_gear_registrations.gearId` or `loadout_items.detachedGearId`, and `manufacture` to at least the largest integer in `gear.gearManufactureId`. A sequence is only raised, never lowered; an entry that does not exist yet is inserted; only integer-typed values count (a text value in such a column cannot equal any ID, and would otherwise sort above every integer). The legacy rows are not changed, deleted or repaired. A reference at 9223372036854775807 leaves no ID to issue, and the next insert into that table then fails with SQLite's "database or disk is full" error instead of binding the reference: new gear or makers cannot be created. *(Corrected 2026-12-01, Loom results `8bb0bcdd` and `39b7f355`.)* **The raise is permanent**: a sequence is never lowered, so removing or fixing the legacy row afterwards does not lower it, and creation stays unavailable (the earlier text, "until an operator removes that row", was wrong). Down does not lower the sequences either, and hand edits of `sqlite_sequence` are not supported.

- *JavaScript limit.* The next ID is the larger of the sequence before the upgrade and the floor, plus one. When that larger value is at or above 9007199254740991 (2^53 − 1), the next IDs are outside the range a JavaScript client reads exactly; the wire contract does not change, and this is the client limit already stated for `total_weight` in section 3. At most 9007199254740990, the next ID is 2^53 − 1 or lower and stays safe.
- *Qualification before the merge* (owner action, not code; the migration and the service are unchanged, and nothing in the migration refuses). Foreign keys have been enforced since v4.9.4, so the service cannot create new legacy references and the set can only shrink. The release owner runs the floor expressions of section 5b read-only against a copy of the production database (a backup or a `VACUUM INTO` copy, opened `-readonly`) and records only, for `gear` and for `manufacture`, the effective value `max(sqlite_sequence value or 0, floor)`, with no records. Both at most 9007199254740990: proceed. Either at or above 9007199254740991: stop; the owner decides per legacy row what to do with that user data before 000013 ships. The query is in the README, "Foreign-key warning at startup".
- *Recovery.* Because removal does not clear the sequence, the supported way back is ADR-006's restore of the automatic `premigration` backup (`schema12`) with the older release **that matches that schema**, then the decision about the legacy row, then the upgrade again; everything written after the upgrade is lost. The release is the one whose newest migration is the backup's `schema<N>`, taken from the deployment history and checked against its `migrations/`. It is **not** the release named by the backup's `app` suffix: that names the release that made the backup, which is the newer one. If the release cannot be established, the restore stops there.
- *Databases already at version 13.* 000013 is unreleased and edited in place (ARD-001 merge rule), and golang-migrate does not run it again on a database marked 13. A local or development database that an earlier revision marked 13 has no floors and none of what later revisions add. It is disposable: rebuild it from a version-12 copy. No repair migration is provided.

Gear-to-category and gear-to-top-category references are not part of this rule.

**Not in 000013:** any column recording what an admin has seen; any review token or version in a request; any restore, cascade or reference count for archived entries. LP9 needs no schema: ADR-005 D-7 step 7 uses the existing row, closure and observation. **Not frozen:** this section fixes what 000013 must contain for the settled flows. Until milestone D merges, 000013 may still change or grow.

**Down migration** (added 2026-11-25, Loom result `5c76a446`). The down migration is not a rollback or recovery path. The supported way back from 000013 is the one for every schema migration: restore the pre-migration backup and deploy the older release that matches the backup's schema, not the release named by its `app` suffix (ADR-006, README "Restore"; anchor RD3; see "Legacy references and ID sequences" above for the 000013 case). The down exists for tests and local development, like the earlier ones.
- While any gear is not `approved` or any maker is `pending`, the down refuses and changes no data and no schema. Dropping the state columns would turn private items and unapproved contributions into catalog gear that the version-12 code shows to everyone, against OC-002 G-1 and G-2. Deleting them instead would destroy users' data, so the down does neither.
- Otherwise it drops, in this order, the triggers (the four archive triggers and `trg_gear_contributed_name_frozen` included), `gear_contribution_closures`, the two gear indexes, then the maker columns with `manufactureArchived` before `manufactureState` (its CHECK reads it), then `categoryArchived` and `topCategoryArchived`, then the gear columns, `gearContributedName` first (its CHECK reads the state and the round) and `gearCreatorUserId` last (DROP COLUMN refuses a column that an index, trigger or another column's CHECK still names). The result is the version-12 schema, and up runs again. It is lossy: creators, rounds, reasons, contributed names, weight sources, closures and archive flags are gone.
- Archived entries do not make the down refuse. At that point no hidden gear exists (the refusal above), so the version-12 delete behavior cannot reveal a hidden reference, and no user data is lost; the only effect is that version-12 code offers and deletes those entries again. This is a test and development path; the release path back is the backup restore, which keeps nothing written after 000013.
- The refusal message starts with `cannot roll back 000013:` and names restoring the pre-migration backup as the way back. It must not tell an operator to approve or otherwise make hidden gear visible.
- What a refusal leaves behind (golang-migrate v4.19.1, whose `sqlite3` driver runs each migration file in one transaction): `schema_migrations` reads version 12 with `dirty = 1`, while the schema and data are still exactly version 13. The application then refuses to start (ADR-006 D-8). Two ways out: mark version 13 clean again with golang-migrate `force 13`, which loses nothing; or restore the backup named in the dirty line, as ADR-006 D-8 says, which also drops every write made since 000013 was applied.

**Migration test additions:** *(Added 2026-12-01, `TestMigration13ContributedName`.)* After 000013 no gear row has a contributed name; an approved row that was never a contribution, a private item, a waiting contribution and a declined contribution each refuse one (CHECK); a contribution written as approved with `gearContributedName = gearName` keeps it through an admin rename, writing the same value again passes, and changing it to another value, `NULL` or an empty string is refused with the trigger message; the down-migration shape test lists the column. *(Added 2026-12-01.)* On a version-12 database with a registration naming missing gear, a detached item naming missing gear, gear naming a missing maker and a text value in a gear column, the gear sequence ends at the largest of those integers and the maker sequence at the maker ID (inserted when the entry was absent); the next gear and maker IDs are above them and no legacy reference reaches a new row; the legacy rows are unchanged; a larger ID that was issued and deleted stays the sequence; a reference at the largest 64-bit integer makes the next gear insert fail. On a version-12 database with gear, every row is `approved` with round 0 and no closure rows exist; `trg_gear_review_round` refuses a round that stays the same on entry into `waiting`, a round that changes otherwise, a decrease, and an entry into `waiting` from `approved`; the closure CHECK refuses a `withdrawn` row with names and a `merged` row without them; after 000013, a new gear ID is greater than every ID ever deleted (insert, delete, insert); a registration naming another user's private, waiting or declined gear is refused with the trigger message, and one naming a missing gear ID with the foreign-key failure; down on data with no hidden gear restores the version-12 shape and up runs again; down with private, waiting or declined gear or a pending maker is refused and leaves data and schema unchanged. *(Added 2026-12-01, D-8.)* On a version-12 database every maker, sub-category and top category has archive flag 0. The archive CHECKs refuse a value other than 0 or 1 and an archived `pending` maker. Each archive trigger refuses on insert an archived maker, an archived top category, an archived sub-category, and a sub-category whose top category is archived. On update it refuses a changed reference to each of those. It accepts an update that writes the stored archived value back, an update of other columns of gear that refers to archived entries, and a state change (approve, decline, submit) of such gear. `gear_category` insert and top-category change under an archived top category are refused; a rename of a sub-category of an archived top category passes. Down with archived entries and no hidden gear succeeds and up runs again with all flags 0; down with an archived entry and hidden gear is refused as above.

### 2.4 Migration `000014_codes` (milestone E)

- `gear.gearProductCode TEXT CHECK (gearProductCode IS NULL OR gearProductCode <> '')`, index `idx_gear_product_code ON gear(gearProductCode) WHERE gearProductCode IS NOT NULL` (not unique, BR-035 AC-1).
- `user_gear_registrations.ownCode TEXT CHECK (ownCode IS NULL OR ownCode <> '')`, `CREATE UNIQUE INDEX idx_registration_own_code ON user_gear_registrations(userId, ownCode) WHERE ownCode IS NOT NULL` (BR-035 AC-2, also under concurrency; a unique violation is 409).
- The API trims leading and trailing whitespace (Go `strings.TrimSpace`) and stores a blank code as `NULL` (BR-035 AC-3). No other normalization.

### 2.5 Cutover migration `0000NN_bind_or_remove_legacy_items` (ADR-004 D-3)

For each item with `detachedReason = 'legacy'`: apply the binding rule with `detachedGearId`; when it binds, set `registrationId` and clear all `detached*` columns; delete the remaining legacy rows. No schema change (`'legacy'` stays allowed by the CHECK but is no longer produced). Down: no-op.

### 2.6 Views (the only definitions of these values)

```sql
-- milestone A version (catalog only); milestone B replaces it
CREATE VIEW registration_effective_weight AS
SELECT r.userGearRegistrationId AS registrationId,
       CASE WHEN g.gearWeight > 0 THEN g.gearWeight END            AS catalogWeight,
       CASE WHEN g.gearWeight > 0 THEN g.gearWeight END            AS unitWeight,
       CASE WHEN g.gearWeight > 0 THEN 'catalog' ELSE 'none' END   AS weightSource
FROM user_gear_registrations r LEFT JOIN gear g ON g.gearId = r.gearId;

-- milestone B version
--   unitWeight   = COALESCE(r.measuredWeight, catalog weight > 0)
--   weightSource = r.measuredWeightSource if set, else 'catalog' if catalog weight > 0, else 'none'

CREATE VIEW loadout_item_weight AS
SELECT li.loadoutItemId, li.loadoutId,
       CASE WHEN li.registrationId IS NOT NULL       THEN w.unitWeight
            WHEN li.detachedReason = 'legacy'        THEN (SELECT CASE WHEN g.gearWeight > 0 THEN g.gearWeight END FROM gear g WHERE g.gearId = li.detachedGearId)
            ELSE li.detachedUnitWeight END                               AS unitWeight,
       CASE WHEN li.registrationId IS NOT NULL       THEN w.weightSource
            WHEN li.detachedReason = 'legacy'        THEN CASE WHEN (SELECT g.gearWeight FROM gear g WHERE g.gearId = li.detachedGearId) > 0 THEN 'catalog' ELSE 'none' END
            ELSE COALESCE(li.detachedWeightSource, 'none') END           AS weightSource
FROM loadout_items li
LEFT JOIN registration_effective_weight w ON w.registrationId = li.registrationId;

CREATE VIEW loadout_on_back_weight AS          -- BR-029 AC-3
SELECT l.loadoutId,
       COALESCE((SELECT SUM(li.quantity * COALESCE(iw.unitWeight, 0))
                 FROM loadout_items li
                 JOIN loadout_item_weight iw ON iw.loadoutItemId = li.loadoutItemId
                 LEFT JOIN loadout_places p  ON p.placeId = li.placeId
                 WHERE li.loadoutId = l.loadoutId AND (p.placeKind IS NULL OR p.placeKind <> 'worn')), 0)
     + COALESCE((SELECT SUM(COALESCE(w.unitWeight, 0))
                 FROM loadout_places p
                 JOIN registration_effective_weight w ON w.registrationId = p.registrationId
                 WHERE p.loadoutId = l.loadoutId AND p.placeKind = 'bag'), 0) AS totalWeight
FROM loadouts l;
```

<a id="exact-total"></a>
**Milestone B replaces `loadout_on_back_weight` (exact total, BR-029 AC-3).** Every quantity and weight the API accepts is kept (BR-026 AC-1 sets no upper bound, the quantity has none, and no cap was approved), so a product or a sum can pass 2^63-1. SQLite cannot add such values exactly: an integer product past 2^63-1 becomes a REAL, `SUM` past it raises an error and `TOTAL` returns a float. So migration 000012 drops `loadout_on_back_weight` and creates two views that only list the terms, each an exact integer. The API adds them with `math/big`. The two views are the only definition of what counts, and replace the view above:

```sql
CREATE VIEW loadout_on_back_item_terms AS      -- an item that is not in Worn, no place counts
SELECT li.loadoutId AS loadoutId, li.quantity AS quantity, iw.unitWeight AS unitWeight
FROM loadout_items li
JOIN loadout_item_weight iw ON iw.loadoutItemId = li.loadoutItemId
LEFT JOIN loadout_places p  ON p.placeId = li.placeId
WHERE iw.unitWeight IS NOT NULL AND (p.placeKind IS NULL OR p.placeKind <> 'worn');

CREATE VIEW loadout_on_back_bag_terms AS       -- a bag's own weight, once
SELECT p.loadoutId AS loadoutId, 1 AS quantity, w.unitWeight AS unitWeight
FROM loadout_places p
JOIN registration_effective_weight w ON w.registrationId = p.registrationId
WHERE p.placeKind = 'bag' AND w.unitWeight IS NOT NULL;
```

The loadout read (`loadoutColumns`) returns both term lists as JSON arrays of `[quantity, unitWeight]` in the same statement as the rest of the loadout row, so the total, the counts and the closed places come from one snapshot, and the list needs no extra statement per loadout. `sumOnBackTerms` parses every value as an integer literal (anything else is an error, never rounded) and adds `quantity × unitWeight` exactly. It is one statement per loadout row for the list, get, insert response, `full.loadout` and the public loadout, and `full` already reads in one transaction. Two views, not one `UNION ALL` view: SQLite does not push the loadout filter into a compound view, which made each list scan every item of every loadout; each view alone uses `idx_loadout_items_loadout` and `idx_loadout_places_bag` as the milestone A view did (checked with `EXPLAIN QUERY PLAN`). The down migration drops the two views and recreates the milestone A view above, unchanged.

## 3. Response shapes

Fields added by a later milestone are marked (B), (D), (E). Every field listed exists from its milestone on. `weight_source` is one of `"weighed"`, `"guess"`, `"catalog"`, `"none"`.

**`Loadout`** (list, get and insert responses, `full.loadout`; update answers `{"status":"success"}`): today's fields (`loadout_id`, `user_id`, `loadout_name`, `loadout_description`, `loadout_is_public`, `loadout_slug`, `total_weight`, `created_at`, `updated_at`) plus:
- `total_weight`: on-your-back grams, the sum of quantity × effective unit weight of the items not in Worn plus each bag's own weight once (A). **From milestone B it is the exact total and a bare JSON integer** (`18446744073709551614`), never quoted, fractional or written with an exponent, on the owner routes and on the public loadout. It can be larger than 2^63-1: Swagger declares it `integer` with no `int64` format, and a typed client must not use a 64-bit integer for it. There is no cap, clamp or float anywhere. **Client limit, not an API guarantee:** a JSON parser that reads numbers as float64, such as JavaScript's `JSON.parse`, rounds an integer above 2^53 (9007199254740991) on reading it, as it already does for `measured_weight` and `unit_weight` up to 2^63-1 (BR-026 AC-1). The wire value is exact; what a client shows for a total that large is the client's decision (no frontend change is made here);
- `item_count`, `ticked_count`, `bag_count` (A). `item_count` and `ticked_count` count **item rows**, not quantities: a spork with quantity 3 is 1 item. This matches the frontend's Pack header "N of M items in", where each item row (card) has one tick, and BR-025, where a tick belongs to an item, not to each unit. Detached items (legacy or registration-deleted) are rows of the loadout and are counted. `bag_count` counts bag places only (not Worn or Last minute). *(Amended 2026-11-22, gap raised by coder A4, Loom `d6b0bf93`.)* `closed_places`: `[{place_id, place_kind, name}]` (A; `name` is the bag's gear name, `"Worn"` or `"Last minute"`);
- `stage`, `done_at` (`null` unless `stage = "done"`), `start_date`, `end_date` (`YYYY-MM-DD` or `null`), `weight_goal` (grams or `null`) (B). `done_at` is reported only while `stage = "done"`, whatever is stored. The public loadout (`GET /public/loadout/:slug`) carries none of these five fields (BR-028 AC-6). *(Clarified 2026-11-24, architect's confirmation recorded in the B2 handoff, Loom `86df3f20`.)*

This makes `/loadout/list` the home summary of BR-029 AC-4.

**`LoadoutItem`** (item list, `full.items`, item writes):
- today's `loadout_item_id`, `loadout_id`, `gear_id` (read-only: the registration's gear, else `detachedGearId`, may be `null`), `quantity`, `notes`;
- `usergear_registration_id` (`null` when detached), `registration_exists` (bool), `detached_reason` (`null`, `"legacy"`, `"registration_deleted"`) (A);
- `gear_name`, `manufacture_name`, `category_name`, `top_category_name`: for registration-backed and **legacy** items, live from the current gear (registration's gear, or `detachedGearId`); for registration-deleted items `gear_name` is the snapshot and the others are `null` (A);
- `place_id` (`null` = no place), `ticked` (A);
- `catalog_weight` (`null` = none), `unit_weight`, `weight_source` (A; from `loadout_item_weight`). `catalog_weight` follows the same source rule as the names: live from the current gear for registration-backed and legacy items, and **`null` for registration-deleted items**. A deleted-registration item reports only its snapshot (`unit_weight` and `weight_source` as they were at deletion, BR-030 AC-1); a live catalog value next to a frozen effective weight would invite clients to recompute a different weight. *(Amended 2026-11-22, spec gap raised by coder A2, Loom `3d2ff0d3`.)*
- `measured_weight`, `measured_weight_source`, `closet_count`, `consumable` (B). The first three are the registration's own values, read live; they are `null` for an item without a registration (legacy or registration-deleted), which reports only the effective `unit_weight` and `weight_source`, like `catalog_weight` (same reasoning: a live value next to a frozen one invites a recomputed weight). `closet_count` is therefore `null` for those items too. *(Clarified 2026-11-24, decision of coder B1; the spec was silent.)*
- `gear_catalog_state`, `gear_state_reason` (D; reason only when `not_approved`). *(Clarified 2026-12-01, Loom results `fd0322e6` and `41ec3648`; implemented in `e007799`.)* State and reason describe the gear the item names, read live, and are subject to one rule. **Registration-backed items** report them whenever the gear row exists: the trigger of 000013 guarantees the owner may see the registration's gear. **Detached items** (legacy, or registration-deleted) report them only while `detachedGearId` names a gear row that exists and is either `approved` or created by the loadout's owner. Otherwise the gear is gone or is someone else's hidden gear, the item is a historical snapshot (BR-030 AC-1), and `gear_catalog_state` and `gear_state_reason` are both `null`: a snapshot shows no lifecycle data of gear its owner cannot see. A registration-deleted item that still names such gear keeps its snapshot name and weights, and reports the live state and reason. The public items list carries neither field. Declined gear sent again clears the reason, here as everywhere.

**`LoadoutPlace`** (`full.places`, place writes): `place_id`, `loadout_id`, `place_kind` (`"worn"`, `"last_minute"`, `"bag"`), `closed`; for bags also `usergear_registration_id`, `gear_id`, `gear_name`, `gear_is_container`, `max_container_weight`, `catalog_weight`, `unit_weight`, `weight_source`, `parent_place_id`, `position` (A), `measured_weight`, `measured_weight_source` (B), `gear_catalog_state`, `gear_state_reason` (D; the reason only when the state is `not_approved`, otherwise `null`; *added 2026-12-01, `e007799`*). Non-bag places have these as `null`.

**`LoadoutFull`**: `{ "loadout": Loadout, "places": [LoadoutPlace], "items": [LoadoutItem] }`, places ordered Worn, Last minute, then bags by `position, place_id`; items by `loadout_item_id`.

**`UserGear`** (registration list and get; `PUT /usergear/insert` and `POST /usergear/registration/:usergear/update` keep answering `{"status":"success"}`; a write returns a `UserGear` only where section 4 says so, as `PUT /usergear/new-gear` does in D) *(Clarified 2026-11-24, from the architect's follow-up, Loom `d36b916f`, applied in the B2 handoff `86df3f20`.)*: today's fields plus `gear_weight` reported as `null` when none (A), `measured_weight`, `measured_weight_source`, `unit_weight`, `weight_source`, `closet_count` (B), `gear_catalog_state`, `gear_state_reason` (D), `own_code`, `gear_product_code` (E).

**`GearListItem`** (catalog list and search): today's fields plus `gear_weight` (`null` when none) (A, BR-029 AC-5), `gear_catalog_state` (D; always `"approved"` for other users' gear), `gear_state_reason` (D; the decline reason, `null` unless the state is `not_approved`, which only the creator's own declined gear can be; *added 2026-12-01, `e007799`, Loom `fd0322e6`: every owner projection of the caller's own hidden gear carries state and reason*), `gear_product_code` (E). `Gear` and `FullGear` single reads: `gear_weight` becomes `null` when none (A), plus the same D and E fields.

**Makers, sub-categories and top categories** (single reads and lists; added 2026-12-01, ADR-005 D-8): today's fields plus a read-only bool: `manufacture_is_archived` on `Manufacture`, `category_is_archived` on `GearCategory` and its list item, `top_category_is_archived` on `TopCategory` and on the top-category part of a `GearCategory`. On a list it is always `false`, because lists leave archived entries out (section 4). The field is ignored in insert and update bodies, like `gear_is_container`: no body field sets or clears it. Gear, registration, loadout and public responses are unchanged and keep reporting the names of archived entries.

**Public items** (`GET /public/loadout/:slug/items`): today's `loadout_item_id`, `loadout_id`, `gear_id`, `quantity`, `notes`, plus `gear_name` (A). An item is listed only if it has a current gear row: the registration's gear for a registration-backed item, or `detachedGearId` for a detached item. A detached item with `detachedGearId = NULL` (only possible after deleting a registration whose gear was already missing) is not listed. In milestone A every gear row is shared catalog gear, so this is the whole filter. From D the filter also requires `gearCatalogState = 'approved'`, so private and unapproved gear is left out (BR-016 AC-6, OC-002 G-5, BR-037 AC-6). *(Amended 2026-12-01, Loom concern `4df52631`.)* From D, `gear_name` is the name of that approved gear row, read in the same statement that tests its state. A detached item's snapshot name (`detachedGearName`) is the owner's record, shown on the owner's own reads (BR-030 AC-1) and never on the public list, because after a merge or replace it can still hold the name of a contribution that was never approved (OC-002 G-4, G-5). Nothing else in a public item comes from a snapshot: `quantity` and `notes` are the owner's own values. The public loadout's `total_weight` follows `loadout_on_back_weight` and so still counts hidden items.

## 4. Endpoints

Status codes not listed follow section 1. "Owner" means the caller owns the loadout or registration in the path; anything else is 404.

### Milestone A — items, places, progress, weights in reads

| Method and path | Change | Request | Success | Specific refusals |
|---|---|---|---|---|
| `GET /loadout/list` | changed | — | 200 `[Loadout]` | — |
| `GET /loadout/:loadout/get` | changed | — | 200 `Loadout` | 404 |
| `GET /loadout/:loadout/full` | **new** | — | 200 `LoadoutFull` | 404 |
| `PUT /loadout/insert` | changed (Worn created by trigger) | as today | 201 `Loadout` | as today |
| `POST /loadout/:loadout/import` | **removed** (ADR-004 D-1) | — | — | route no longer exists |
| `PUT /loadout/:loadout/item/insert` | changed | `usergear_registration_id` (required, unless legacy), `quantity` (≥1, default 1), `notes`, `place_id` (optional, default no place), `loadout_id` (optional, must match); legacy until cutover: `gear_id` instead of `usergear_registration_id` (ADR-004 D-2) | 201 `LoadoutItem` | 404 registration not owned or unknown; 404 `place_id` not a place of this loadout; 400 both `gear_id` and `usergear_registration_id`; 400 quantity; 409 `place_id` is a bag whose gear is not container-capable |
| `GET /loadout/:loadout/item/list` | changed | — | 200 `[LoadoutItem]` | 404 |
| `POST /loadout/:loadout/item/:item/update` | changed | `quantity`, `notes`, `place_id` (*clearable*: `null` = no place) | 200 `LoadoutItem` | 404 item or place; 400 quantity or no updatable field; 409 into a non-capable bag. Never changes `ticked` (BR-025 AC-4) |
| `DELETE /loadout/:loadout/item/:item/delete` | as today | — | 200 | 404 |
| `POST /loadout/:loadout/item/:item/tick` | **new** | `{"ticked": bool}` (required) | 200 `{loadout_item_id, ticked}` | 404 item or loadout gone (BR-025 AC-7); 400 missing or non-bool |
| `PUT /loadout/:loadout/place/insert` | **new** | `{"place_kind": "bag", "usergear_registration_id": n, "parent_place_id": n \| null (optional)}` or `{"place_kind": "last_minute"}` | 201 `LoadoutPlace` | 404 registration or parent; 400 `place_kind` not `bag`/`last_minute`, parent not a bag (Worn or Last minute: BR-024 AC-6); 409 already a bag of this loadout, gear not container-capable (message says the gear cannot hold items), second Last minute, parent bag not container-capable |
| `POST /loadout/:loadout/place/:place/update` | **new** (bags only) | `{"parent_place_id": n \| null}` (*clearable*: `null` = top level) | 200 `LoadoutPlace` | 404 place or parent; 400 not a bag, `parent_place_id` absent (it is the only updatable field, so a body without it has nothing to update, as for every other update with no fields), parent is the bag itself, parent not a bag; 409 parent is inside this bag (cycle), parent bag not container-capable. Setting the parent the bag already has is a 200 no-op, even if that parent has since lost capability: nothing new goes into it (BR-024 AC-6) |
| `POST /loadout/:loadout/place/order` | **new** | `{"place_ids": [n, …]}`: every bag of the loadout exactly once | 200 `[LoadoutPlace]` (bags in the new order) | 404 an ID that is not a place of this loadout; 400 a non-bag, a duplicate, or a bag missing |
| `POST /loadout/:loadout/place/:place/close` | **new** | `{"closed": bool}` (required) | 200 `{place_id, closed}` | 404 place; 400 missing or non-bool; `:place` = `0` or non-numeric is 400 ("no place" cannot be closed, BR-025 AC-3). Every place row can be closed and opened: bags, **Worn and Last minute** (BR-025 AC-3 "closable place", P-23) |
| `DELETE /loadout/:loadout/place/:place/delete` | **new** | — | 200 | 404; 400 the place is Worn |
| `GET /gear/list`, `GET /gear/search` | changed | — | `GearListItem` with `gear_weight` | — |
| `GET /usergear/:user/list`, `GET /usergear/registration/:usergear/get` | changed | — | `UserGear` | as today |
| `DELETE /usergear/registration/:usergear/delete` | behavior | — | 200 | as today; loadout effects by the delete trigger and FK actions (BR-030) |
| `GET /public/loadout/:slug`, `GET /public/loadout/:slug/items` | changed | — | `total_weight` per view; items with `gear_name` | as today |

Rules inside milestone A operations:

- **Adding a bag without `parent_place_id`** (field absent): if the registration's closet direct container (`user_container_registration` where it is the content) is a bag of this loadout **and that bag's gear is container-capable now**, that bag is the parent; otherwise the new bag is top level. A default parent that has lost capability is therefore skipped, never refused: BR-024 AC-6 forbids putting anything new into it, and refusing an add because of a parent the caller did not name would block for no reason the caller can see. An explicit `parent_place_id` naming such a bag is 409 (AC-6). An explicit `null` means top level. Nothing writes closet links (BR-024 AC-4).
- **New bag position:** `MAX(position) + 1` within the loadout (1 if none).
- **Container capability** (BR-024 AC-2, AC-6): read from `gear_container_capability` for the bag's registration inside the write transaction, on add bag, item insert and update into a bag, and bag parent change. Not checked by triggers and not checked by copy (ADR-003 limits).
- **Capacity and goal** are never checked (BR-024 AC-7).
- **Closing and ticking** never touch any other row; moving or editing an item never touches `ticked` or any `closed` (BR-025 AC-3, AC-4).

### Milestone B — measured weight, count, role, stage, dates, goal

| Method and path | Change | Request additions | Refusals |
|---|---|---|---|
| `PUT /usergear/insert` | changed | `closet_count` (optional, default 1); `measured_weight` and `measured_weight_source` (optional, both or neither) | 400 count not an integer ≥ 1; 400 measured rules (BR-026 AC-1) |
| `POST /usergear/registration/:usergear/update` | changed | `measured_weight` and `measured_weight_source` (*clearable* together: both `null` removes the measured weight; one without the other is 400); `closet_count` | 404; 400 as above. Use above the count is never refused (BR-036 AC-3) |
| `PUT /loadout/:loadout/item/insert`, `…/item/:item/update` | changed | `consumable` (bool, default false) | 400 non-bool |
| `PUT /loadout/insert` | changed | `start_date`, `end_date`, `weight_goal` (optional); `stage` is accepted only as absent, `null` or `"planning"` (a new loadout is always `planning`); any other `stage` value is 400 | 400 dates not `YYYY-MM-DD`, end before start, goal not an integer ≥ 1 |
| `POST /loadout/:loadout/update` | changed | `stage` (`planning`, `packing`, `done`); `start_date`, `end_date`, `weight_goal` (*clearable*) | 400 as above or unknown stage |

Stage rule: setting `stage` to `done` when it was not `done` sets `doneAt` to now; setting it to `done` when already `done` keeps `doneAt`; setting another stage clears `doneAt`. Nothing else ever changes `stage` (BR-028 AC-2). The end-before-start check uses the values after the update.

### Milestone C — copy

`POST /loadout/:loadout/copy` (**new**). Request: `{"loadout_name": string, "copy_places": bool, "copy_notes_and_goal": bool}`. All three are required; an absent option is 400 (BR-031 AC-8: the documented treatment of an unstated option). Name rules as for loadout insert.

Success: 201 `{"loadout": Loadout, "left_out": [{"loadout_item_id": n, "gear_name": string}]}`. Refusals: 404 source not owned (including another user's public loadout); 400 name or options.

One immediate transaction:
1. insert the new loadout (owner = caller, `stage = planning`, private, no slug, no dates; description and goal only with `copy_notes_and_goal`); the trigger creates its Worn;
2. with `copy_places`: create Last minute if the source has one; create every source bag with the same registration and `position`, then set parents through an old-to-new ID map; capability is not checked;
3. for each source item with a live `registrationId`: insert with the same registration, `quantity`, `consumable`; `notes` only with `copy_notes_and_goal`; `place_id`: **with `copy_places`** mapped through the old-to-new ID map (Worn → the copy's Worn; Last minute and bags → their new rows); **without `copy_places`** `null` for every item, an item that was in Worn included (BR-031 AC-3). The copy's own Worn always exists (step 1) and stays empty without `copy_places`; an item that was in Worn is then unassigned and counts in `total_weight` like any unassigned item (section 2.6); `ticked = 0`;
4. every source item without a live registration (detached, including legacy) is left out and named by `gear_name`;
5. all `closed` are 0. The source is only read.

**Clarifications (2026-11-25, coder C1, implemented as written here):**

- **Worn without `copy_places`.** The first draft of step 3 mapped Worn to the new Worn always. BR-031 AC-3 says that with the option off "every copied item has no place", and the dispatcher confirmed this reading (Loom answer `e1644684` to question `223df704`, 2026-11-25; an application of the explicit requirement, not a new product decision). Step 3 above is therefore the contract: place mapping is conditional on `copy_places`. Without it the copy has its built-in, empty Worn and every copied item is unassigned, including one that was in Worn.
- **Request.** `loadout_name` must be a string (any value, as for insert, which accepts ""); each option must be a JSON `true` or `false`. A missing, `null` or wrongly typed name or option is 400. A `loadout_id` or `user_id` in the body that differs from the path or the caller is 400 (section 1). The source is checked first: a foreign or unknown source is 404 whatever the body says.
- **Response.** `left_out` lists the source items without a registration in `loadout_item_id` order, named by `gear_name` (snapshot name for a deleted registration, live gear name for a legacy item), and is `[]` when none. A source item whose registration is also a bag of the source is an item like any other and is copied. Copied items are inserted in source item order, so their new IDs keep that order.
- **Failure.** Any failure after the first write rolls the whole transaction back and is a logged 500 with the generic body; no copy-specific refusal exists besides 404 and 400.

### Milestone D — new gear, private items, contributions, review

| Method and path | Who | Request | Success | Refusals |
|---|---|---|---|---|
| `PUT /usergear/new-gear` | any user | `gear_name` (required), `manufacture_id` or `new_manufacture_name` (exactly one), `gear_category_id` (required; top category taken from it), `gear_weight` (whole grams, 1 to 2147483647, optional; the shared Catalog bound, see "Catalog gear weight and measured weight" below), `gear_weight_source` (`maker` or `weighed`, required with a weight), `gear_size_definition`, `gear_product_code` (E), `catalog_state` (`"catalog"` = contribution, or `"private"` = private item, BR-037 AC-1; required, no default, so the client's default (frontend DD-9) is always explicit), `closet_count`, `max_container_weight`, `own_code` (E) | 201 `{"gear": Gear, "registration": UserGear}` | 404 unknown or invisible maker (one body for both); 400 field rules, including a `gear_category_id` that names no sub-category and a `gear_weight` above 2147483647 (BR-032 AC-1, BR-037 AC-1; section 1) |
| `GET /contribution/list` | any user | — | 200 `[{gear_id \| null, gear_name, gear_catalog_state \| "merged", gear_state_reason, state_changed_at, merged_into_gear_id, merged_into_gear_name}]`: the caller's contributions only: gear rows created by the caller with `gearReviewRound` ≥ 1 (`waiting`, `not_approved`, `approved`) and the caller's `merged` closures (`gear_id` `null`, `gear_name` from `contributedGearName`, `state_changed_at` from `closedAt`); private items (round 0), gear an admin added directly (approved, round 0) and `withdrawn` closures are not listed (BR-002 AC-6, BR-032 AC-4, BR-034 AC-1). *(Clarified 2026-12-01, Loom `fd0322e6`, `41ec3648`; `e007799`.)* `gear_name` of an approved contribution is `COALESCE(gearContributedName, gearName)`: the name as it was at approval, so an admin's later rename of the approved gear does not change what the contributor sees. For `waiting` and `not_approved` rows it is the current name, which only the creator can change. `state_changed_at` is the time the contribution entered its current state, `gear_state_reason` the decline reason only for `not_approved` (cleared when the contributor sends the gear again), and a merged entry keeps its `merged_into_gear_name` after the target is deleted. No private item, directly added admin gear or `withdrawn` closure appears. An approved entry is read from the gear row itself, so it is gone once an admin deletes that approved gear while the contributor's account survives. Whether the approved outcome must survive that deletion is an open product boundary (Loom `fd0322e6`); this text records the behavior and decides nothing about retention | — |
| `POST /contribution/:gear/update` | creator | gear fields as in `new-gear` (partial, without `catalog_state`) | 200 `Gear` | contributor-route order below: 404; 409 own approved contribution or own merged closure. Works for private items too (BR-037 AC-4) |
| `POST /contribution/:gear/submit` | creator | — | 200 `Gear` (`waiting`, reason cleared) | contributor-route order below: 404; 409 already `waiting`, own approved contribution or own merged closure. Increments `gearReviewRound` (`trg_gear_review_round`). From `private` this is BR-037 AC-5 "send to the catalog": registrations and loadouts are not written, the private maker stays the same row |
| `POST /contribution/:gear/replace` | creator | `{"gear_id": G}` | 200 `{"replaced_by": Gear, "registrations": n}` | contributor-route order below, in this order: 404 source; 404 G unknown, not visible or not approved (BR-034 AC-3), also when the source is the caller's own merged or approved contribution; 400 G is the source (reachable only for the caller's own approved contribution); 409 own approved contribution, own merged closure, or `private` source (BR-037 has no replace). Writes a `withdrawn` closure (ADR-005 D-4 step 5) |
| `GET /contribution/review/list` | admin | — | 200 `[{gear_id, gear_name, manufacture_name, manufacture_is_new, category_name, gear_weight, gear_weight_source, gear_size_definition, gear_product_code, contributor_username, submitted_at}]` (only `waiting`) | 401; 403 |
| `POST /contribution/review/:gear/approve` | admin | — | 200 `Gear` | 401; 403; then the review decision order below |
| `POST /contribution/review/:gear/merge` | admin | `{"gear_id": G}` | 200 `{"merged_into": Gear, "registrations": n}` | in this order: 401; 403; source 404 (order below); 400 G is the source; 404 G unknown, not visible or not approved; source 409 (order below). The self 400 precedes the target 404 because BR-033 AC-4's verification requires "into Y itself: 400" for a waiting Y. Writes a `merged` closure |
| `POST /contribution/review/:gear/decline` | admin | `{"reason": string}` (non-blank) | 200 `Gear` | 401; 403; source 404 (order below); 400 blank reason; then source 409 (order below) |

**Catalog gear weight and measured weight** *(Clarified 2026-12-01, Loom specifier brief `fd0322e6`; `1095603` leaves the code unchanged)*. `gear_weight` is a field of the shared Catalog gear row. It already has a 32-bit grams type in the Catalog code that existed before milestone D (`GearInput` and the admin gear update at `6ffa07e`, and every catalog reader), so its bound is **2147483647 g**. `new-gear` and `POST /contribution/:gear/update` apply the same bound and answer 400 above it, because the catalog readers scan the weight as 32 bits and a larger value would break every list that shows the gear. This is existing Catalog compatibility, not a new measured-weight cap. A user's own **measured weight** is a different field with its own, wider range (up to 2^63 − 1, BR-026 AC-1; section 3): owner writes of `measured_weight` keep that range and are not limited by the Catalog bound. Creating gear with `gear_weight_source = "weighed"` copies the validated catalog value into the registration's measured weight (ADR-005 D-3); the two values are independent from then on: editing one does not change the other (a changed catalog weight changes no measured weight).

Route groups: `/contribution/review/*` behind `RequireAdmin`; `/contribution/*` owner routes for every authenticated user. Merge and replace follow ADR-005 D-4 exactly; BR-033 AC-8's 409 has no reachable case (ADR-005 D-4), so it needs no branch. There is no operation to make gear private or to delete a private item (BR-037 AC-4, AC-7; P-36). Every catalog and maker read applies the ADR-005 D-2 predicate; admin `POST /gear/:id/update` and `DELETE /gear/:id/delete` treat non-approved gear as 404. No route outside this table reads `gear_contribution_closures` or `gearReviewRound`. Account deletion adds the ADR-005 D-6 steps: the evidence capture below, the user's non-approved gear and the user's closures deleted explicitly (the `ON DELETE CASCADE` stays as a backstop), and the user's unused `pending` makers. Approved gear keeps its round. *(Amended 2026-11-25: the two orders below replace the earlier summary, whose 404 and 409 rules contradicted each other for approved and decided contributions.)*

**Review decision order** (approve, merge, decline; ADR-005 D-7). After 401 and 403, the handler reads the source once outside the transaction (section 1) and records the observation: "waiting in round r" if the row is `waiting` with `gearReviewRound = r`, otherwise "not waiting". It then opens `BEGIN IMMEDIATE` and reads the source row, or its closure if there is no row:

| Under the lock | Observed "waiting in round r" | Observed "not waiting" |
|---|---|---|
| `waiting` | decision applies if its round is r; **409** if its round is not r (round r ended and a new one began) | decision applies to the current round |
| `approved`, round ≥ 1 (creator set or `NULL`) | **409** | **409** |
| `not_approved` | **409** | caller is the contributor: **409** (BR-033 AC-2); another user's: **404 (unknown-ID body)** (LP9) |
| no row, closure `merged` or `withdrawn` | **409** | caller is the contributor: **409** (BR-033 AC-2); another user's: **404 (unknown-ID body)** (LP9) |
| no row, no closure, and the slot's evidence shows round r ended (rule below) | **409** | — (slot not read) |
| no row, no closure, otherwise (no evidence, or deleted while still waiting in round r) | 404 (unknown-ID body) | 404 (unknown-ID body) |
| `private`; or `approved` with round 0 | 404 (unknown-ID body) | 404 (unknown-ID body) |

Source 404 comes first and source 409 last, so a merge's target checks (404, 400) and a decline's reason check (400) run between them (section 1). Every review 409 uses the same body. The two LP9 cells (amended 2026-12-01; formerly open under Loom `26789a61`) apply when the request observed "not waiting" and the contributor (`gearCreatorUserId` of the row, `contributorUserId` of the closure) is not the caller. They are source 404s: the handler classifies them in the same branch as an unknown ID and answers through the same code. So a merge naming the source itself or an unknown target, and a decline with a blank reason, get exactly what the same body gets on an unknown ID. No response of these cells carries gear data, the outcome or the round, and nothing is written.

**Contributor-route order** (update, submit, replace; BR-034 AC-3 to AC-6), judged only against the state under the lock, with no observation and no slot, in section 1's order:
1. Source 404 (unknown-ID body, for admins too) unless the ID is the caller's own live gear with round ≥ 1 or in state `private`, or the caller's own `merged` closure. So another user's gear, gear the caller added as an admin (approved, round 0), the caller's own `withdrawn` closure, and an unknown ID are all 404.
2. Replace only: G unknown, not visible or not approved: 404 (BR-034 AC-3), before every 409. A replace of the caller's own merged or approved contribution that names a missing G is therefore 404. BR-034 AC-3 and AC-4 state both refusals and do not order them; section 1's 404-before-409 does.
3. Replace only: G is the source: 400. Only the caller's own approved contribution reaches this step; any other source is not approved and step 2 answered.
4. 409 for the caller's own approved contribution or own `merged` closure; otherwise the ADR-005 D-1 transitions and the 409s listed in the table above.

**In-flight erasure evidence** (ADR-005 D-7). Its purpose is to keep the losing decision's 409 when the proof of how its round ended is deleted before that decision takes the lock. It adds no schema, stored value or response field.
- **Slot registry.** One registry per router (shared by the handlers, guarded by a mutex) holds a slot per in-flight review decision: `{gearId, observedRound (unset until the observation read), evidence (none | closure | {state, round})}`. A review handler registers its slot after 401 and 403 and before the observation read, sets `observedRound` from the read, and removes the slot when the request ends on any path (`defer`). Slots are never persisted, logged or returned.
- **Capture.** A transaction that deletes gear rows or closure rows captures after `BEGIN IMMEDIATE` and before its first write. It reads the committed closure, or the row's `gearCatalogState` and `gearReviewRound`, for each gear ID it will delete that has a registered slot, and writes that evidence into those slots before `COMMIT`. Later evidence replaces earlier evidence. Rolling back clears nothing. Capture points (the complete list):
  - `DELETE /users/:user/delete` (ADR-005 D-6): the user's non-`approved` gear rows and the user's closures. Both are captured first and then deleted explicitly, before `DELETE FROM users`.
  - `DELETE /gear/:gear/delete` (admin catalog, `deleteCatalogRow` in `pkg/api/catalog.go`): the gear row, which is approved under D-2.
  - Not a capture point: merge and replace (ADR-005 D-4), which write the closure in the transaction that deletes the source. Also not: the `users` → closures `ON DELETE CASCADE`, because D-6 has already deleted them. No other statement or cascade deletes `gear` rows (gear has no `ON DELETE` actions toward it, and the generic `utils` delete helper has no gear caller); migrations and restore run before the server listens.
- **Rule** (read only by a request that observed "waiting in round r" and finds no row and no closure under its own lock): 409 if the evidence is a closure, or `{state, round}` with `round > r`, or with `round = r` and `state` in (`not_approved`, `approved`). Otherwise (no evidence, `waiting` in round r, or `round < r`, which predates the request's own observation): 404 with the unknown-ID body.
- **Rollback safety.** Evidence is committed state, read under the write lock before the capturing transaction writes, so no rolled-back write can enter a slot. Committed contribution history does not go back: approval and closures are terminal, `trg_gear_review_round` stops rounds from moving back, and a decline is followed only by a new round. A slot left by a rolled-back deletion therefore holds a true fact. It is read only after a later committed deletion has removed row and closure, and that deletion captured again. A round below r is ignored.
- **Limits.** Outside the accepted operating model (section 1), a deletion by another writer captures nothing here, and the affected losing decision gets 404 instead of 409, never a false 409 and never a disclosure. SIGTERM or a crash ends every request holding a slot (no graceful shutdown in `main.go`), and a restart has no slots.

**Archive of shared makers, sub-categories and top categories** (added 2026-12-01; ADR-005 D-8; BR-001 AC-9, OC-002 G-6). Routes:

| Method and path | Who | Change | Success | Refusals |
|---|---|---|---|---|
| `POST /manufacture/:manufacture/archive`, `POST /category/:category/archive`, `POST /topCategory/:topCategory/archive` | admin | **new**; no body (a body is ignored) | 200 `{"status":"success"}`, also when already archived | 401; 403; 400 path ID not a positive integer (`catalogID`); 404 `{"error":"not found"}` for an unknown ID or a `pending` maker |
| `DELETE /manufacture/:manufacture/delete`, `DELETE /category/:category/delete`, `DELETE /topCategory/:topCategory/delete` | admin | **changed**: never deletes | — | 401; 403; 400 path ID; 404 `{"error":"not found"}` for an unknown ID or a `pending` maker; otherwise always 409 `{"error":"makers, categories and top categories cannot be deleted; archive them instead"}` and nothing changes |
| `GET /manufacture/list`, `GET /topCategory/list`, `GET /category/list` | any user | **changed** | archived entries left out; `/category/list` also leaves out a sub-category whose top category is archived; every count or total in the response uses the same filter | as today |
| `GET /manufacture/:manufacture/get`, `GET /category/:category/get`, `GET /topCategory/:topCategory/get` | any user | **changed** | archived entries still returned, with the archive field (section 3) | as today |

Rules for these routes:
- The archive handler reads and writes only the target row, in one `BEGIN IMMEDIATE` transaction. It checks that the row exists (for makers: and is `approved`); if not, 404. Then it runs `UPDATE <table> SET <archived> = 1 WHERE <id> = ?`; an entry that is already archived gets the same 200. It reads no `gear` row, no other `gear_category` row, no registration and no count. The delete handler for these three types does the same existence check and then answers the fixed 409; it calls neither `deleteCatalogRow` nor any `DELETE`. `deleteCatalogRow` stays for gear only. Together this realizes OC-002 G-6 by construction, and the test T-D34 proves it.
- Pending makers stay invisible to admins here, as on every admin catalog route (ADR-005 D-2): the admin's own pending maker is 404 too.

**Assignment rule on writes** (ADR-005 D-8). One helper decides, from the stored row (none on a create) and the values the write will store, which references are newly assigned, and refuses an archived one with **409 `{"error":"an archived maker or category cannot be newly assigned"}`**, one fixed body for all three types. Nothing is written. The helper runs after every 404 and 400 the route gives today, including the existence of each named reference, so a missing reference keeps its current status. The archive triggers (section 2.3) repeat the rule; a trigger message reaching a handler is answered with the same 409 and logged.

| Route | References checked when newly assigned | Order |
|---|---|---|
| `PUT /gear/insert` (admin) | `gear_manufacture_id`, `gear_category_id` (and its top category), `gear_top_category_id` | 403; 400 unknown or pending maker, missing sub-category or top category (checked explicitly before the archive check, so the result does not depend on whether the trigger or the foreign key fires first); 409 archived |
| `POST /gear/:gear/update` (admin) | each of the three the body sends with a value that differs from the stored one; a changed sub-category also by its top category | 403; 404 target; 400 body ID, no field, unknown or pending maker, missing sub-category or top category; 409 archived. *(Corrected 2026-12-01, consistency commit `a57d6c4`; the earlier text let the check and the write run outside one transaction.)* The target check, the reference checks, the read of the stored references that decides what is "newly assigned", and the write run in one `BEGIN IMMEDIATE` transaction (`catalogUpdate.apply`). An archive, reference change or delete therefore cannot commit between the check and the write: an unchanged reference is judged against the state it is written over, and a changed one against the archive flags it is written under. An archive that starts at that point waits for the update, which then succeeds as judged when it began, and the archive is applied afterwards (T-D40). The triggers stay as the second guard for writers outside this path; a trigger refusal that does reach a handler still answers with the same 409 and is logged |
| `PUT /usergear/new-gear` | `manufacture_id` (a `new_manufacture_name` creates a pending maker, which cannot be archived), `gear_category_id` and its top category | 404 unknown or invisible maker; 400 field rules, including a missing sub-category (section 1); 409 archived. Nothing is created: no gear, registration or maker |
| `POST /contribution/:gear/update` | `manufacture_id` and `gear_category_id` when they differ from the stored values; the derived top category when it differs from the stored one; a changed sub-category also by its top category | contributor-route order: 404; 400; 409 for the source state (closed contribution); then 409 archived |
| `PUT /category/insert` (admin) | `category_top_category_id` | 403; 400 missing top category (checked before the archive check); 409 archived |
| `POST /category/:category/update` (admin) | `category_top_category_id` when it differs from the stored value | 403; 404 target; 400 as today; 409 archived |

Not checked (not an assignment): approve, decline and merge (the review routes), submit and replace (the contributor routes), registration create and update, closet links, loadout writes, account deletion, the pending-maker removals of ADR-005 D-4 step 6 and D-6, and every read and filter. Renaming, re-iconing or changing the container setting of an archived entry is an ordinary admin update and stays allowed (BR-001 AC-2).

**Required tests for ADR-005 D-7 and D-8 (milestone D).** Each runs through `newRouter` on a file database opened with `utils.SQLiteDSN` (WAL, `BEGIN IMMEDIATE`). Races use a test seam in the review handler between the observation read and `BEGIN IMMEDIATE`: the losing request is paused there after its real read (its slot registered and its round set), the competing operations run and commit, then it is released. T-D22 and T-D23 also use a fault seam in the account-deletion handler after its evidence capture and before `COMMIT`, which forces a rollback. No test relies on timing loops. In every refused case the refused request itself changes nothing: the gear row, its registrations, the user's loadout rows and the closure table are byte-for-byte as they were just before it was released.

| # | Setup and interleaving | Expected |
|---|---|---|
| T-D1 | A and B observe round 1; A declines (commit); the contributor submits (round 2); release B's approve | B 409; gear `waiting`, round 2. **Regression for concern `a7ef05cd`: must fail if the handler compares only the state under the lock** |
| T-D2 | After T-D1, admin C makes a new approve request | 200; gear `approved`, round 2 |
| T-D3 | B observes round 1; A approves; release B's decline | B 409 |
| T-D4 | B observes round 1; A merges into G; release B's approve | B 409; `merged` closure present |
| T-D5 | B observes round 1; the contributor replaces with H; release B's merge | B 409; `withdrawn` closure present |
| T-D6 | B observes round 1; the contributor edits a field (still round 1); release B's approve | 200 |
| T-D7 | B observes round 1; the contributor deletes their account; release B's approve | B 404, same body as an unknown ID |
| T-D8 | B observes "not waiting" (declined); the contributor submits (round 2); release B's approve | 200 |
| T-D9 | Contributor edits, submits and replaces after a merge, and after an approval | 409; another user and an admin on the same IDs: 404, unknown-ID body |
| T-D10 | Approved contribution whose creator deleted their account | review routes 409; contributor routes 404 for everyone |
| T-D11 | Review routes on a private item, on gear an admin added (round 0), on an unknown ID | 404, identical bodies |
| T-D12 | Contributor replaces, then repeats the replace and an edit on the same ID | 404 |
| T-D13 | An admin approval commits, then the contributor's replace runs (contributor routes make no observation, so this sequence is the race outcome) | contributor 409 (BR-034 AC-6) |
| T-D14 | OC-002 sweep with a merged ID and a withdrawn ID on every catalog, maker, lookup, registration-create, loadout and public route, as the contributor, another user and an admin | same as an unknown ID |
| T-D15 | B observes round 1; A merges into G; the contributor deletes their account (assert no gear row and no closure for the ID); release B's approve | B 409 (fixed body); nothing changed by B. **Regression for concern `1a6df88f`** |
| T-D16 | B observes round 1; the contributor replaces with H, then deletes their account; release B's decline | B 409 |
| T-D17 | B observes round 1; A declines; the contributor deletes their account; release B's approve | B 409 |
| T-D18 | B observes round 1; A declines; the contributor submits (round 2), then deletes their account; release B's merge | B 409 |
| T-D19 | B observes round 1; A approves; the contributor deletes their registration (never used in a loadout, so no detached item blocks the delete, section 2.1); an admin deletes the gear (`DELETE /gear/:gear/delete`); release B's approve | B 409 |
| T-D20 | After T-D15 has ended: admin C makes a new approve request on the same ID | 404, unknown-ID body; C's slot holds no evidence; the registry is empty after C ends |
| T-D21 | B observes round 1; the contributor edits a field, then deletes their account; release B's approve (deletion alone; T-D7 without an edit) | B 404, unknown-ID body |
| T-D22 | B observes round 1; the contributor's account deletion fails at the fault seam (rollback, slot captured `waiting`, round 1); release B's approve | deletion answers 500 and the account and gear still exist; B 200; gear `approved`, round 1 (no false 409) |
| T-D23 | B observes round 1; a faulted account deletion rolls back as in T-D22; the same deletion then commits; release B's approve | B 404 (no false 409) |
| T-D24 | Slot rule on its own (unit): closure; `{waiting, r+1}`; `{not_approved, r}`; `{approved, r}`; `{waiting, r}`; `{not_approved, r-1}`; none | 409, 409, 409, 409, 404, 404, 404 |
| T-D25 | Structural: every statement in `pkg/api` that deletes from `gear` or `gear_contribution_closures` runs in a handler that calls the capture helper first; the test lists the call sites and fails on an unlisted one | passes only with the two capture points above and D-4 |
| T-D26 | Refusal order: own merged source and own approved source, each replaced with an unknown G; own approved source replaced with itself; merge of a waiting Y into itself; merge of Y into another waiting contribution | 404; 404; 400; 400; 404 |
| T-D27 | Admin's own sent private item: decline it, then (fresh) approve it; merge another own contribution, then (fresh) decline it | 409; 409 |
| T-D28 | LP9, fresh decisions (added 2026-12-01). A's contributions in three outcomes: declined by admin B, merged by B into G, withdrawn by A's replace. For each, admin C (not the contributor) sends approve; decline with a reason; decline with a blank reason; merge into approved G; merge into the source itself; merge into an unknown ID. Each request is repeated on an unknown gear ID with the same body | every pair has identical status and body (the unknown-ID 404); all tables byte-for-byte unchanged. **Must fail if any of these answers 409** |
| T-D29 | C reads the review list while A's X is waiting in round 1 (request ends); B declines X; C sends a fresh approve | 404, same as unknown ID (an earlier list read is not an observation). A resubmits (round 2); C approves → 200 |
| T-D30 | Loser and fresh on the same state: C observes round 1 and pauses at the seam; B declines (commit); admin D sends a fresh approve, then C is released. Repeat with B's merge and with A's replace | D 404 (unknown-ID body); C 409 (fixed body). Distinguishes the two by the observation, not by the stored state |
| T-D31 | Fresh decisions that keep 409: another user's approved contribution (creator present, and creator account deleted); the admin's own declined, merged and withdrawn contributions (T-D27 plus withdrawn) | 409, fixed body. Another user's private item and an admin-added gear (round 0): 404 as T-D11 |
| T-D32 | Archive routes, each type. No token; non-admin; admin; admin again on the same entry; unknown ID; another user's pending maker and the admin's own pending maker; path `abc` | 401; 403 (nothing changes); 200 `{"status":"success"}`; 200, same body; 404; 404, same body as unknown; 400 |
| T-D33 | References kept, each type: entry used by B's approved gear, A's private item and A's waiting contribution, each registered and in a loadout. Admin archives it | 200. Every `gear`, registration, place and item row byte-for-byte unchanged; A's and B's reads of their gear, closet and loadouts report the same maker, category and top-category names as before |
| T-D34 | **OC-002 G-6 paired fixtures**, each type, each on a fresh database: (a) no gear refers to the entry; (b) the only reference is A's private item; (c) the only reference is A's waiting contribution; (d) one approved gear refers to it; (e) as (d) plus A's private item. Admin C archives it; on a second fresh copy C deletes it | archive: identical status and body in (a) to (e); delete: identical 409 status and body in (a) to (e), nothing changes. After the archive, B's and C's ordinary reads, lists and counts show no hidden gear, and A still sees it. **Must fail against any implementation whose archive or delete reads gear references** |
| T-D35 | Delete routes never delete: an unused entry, an archived entry, each type. Gear delete for comparison | 409, row still present; gear delete unchanged (200 unused approved gear; 409 when referenced; 404 for hidden gear) |
| T-D36 | Selectors: archive maker M, top category T and sub-category K (in another top category). List, with paging and totals | lists omit M, T, K and every sub-category of T; totals match the items; single gets return M, T and K with the archive field `true`; `GET /gear/list` and the registration list filtered by M, K or T still return their gear |
| T-D37 | New assignment by ID is refused: admin gear insert naming M, K, T or a sub-category of T; admin gear update changing to each; `new-gear` (`catalog` and `private`) naming M, K or a sub-category of T; contribution update changing to each; category insert under T; category update moving into T | 409, fixed body; no row written or created (no gear, registration or pending maker) |
| T-D38 | Keeping is not a new assignment: admin gear update of gear already using M, K and T that sends the same three IDs plus a new name; contribution update with the unchanged archived maker and sub-category plus a new name; approve A's waiting contribution whose K was archived after submission; submit A's declined contribution that uses M; merge a contribution into G that uses M; registration create of gear that uses M; rename a sub-category of T | 200 or 201 each; the stored references are unchanged; approval keeps K |
| T-D39 | Refusal order: admin gear insert with a missing sub-category and archived M; `new-gear` with a hidden maker and archived K; contribution update of A's merged contribution naming M | 400; 404; the contributor-route state 409 body (not the archive body). *(Added 2026-12-01, `1095603`.)* The shared-sub-category rule of section 1 (a missing sub-category is 400, not 404, with nothing stored) is covered by `TestNewGear_UnknownMakerIs404AndUnknownSubCategoryIs400` (unknown, negative and zero sub-category, with a new maker, as a private item, with a blank name and with a bad state: 400; an unknown or hidden maker, also together with an unknown sub-category: the one maker 404 body) and by `TestContribution_RefusalOrderAndNotFoundForEveryoneElse` (an editable and a closed contribution with an unknown sub-category: 400, before the 409 and with stored data unchanged; an unknown maker with an unknown sub-category: 404) |
| T-D40 | *(Implemented 2026-12-01, `a57d6c4`; the earlier seam between check and write is replaced because the check and the write now share one transaction.)* Backstop and coverage. `TestArchive_AnArchiveCannotLandBetweenTheCheckAndTheAdminUpdate`: an archive of M started while an admin gear update that changes the maker to M is between its check and its write waits for that update. `TestArchive_DirectWritesAreRefusedByTheDatabase`: direct SQL insert and update of `gear` and `gear_category` naming archived entries. `TestArchive_EveryReferenceWriterAppliesTheAssignmentRule` (structural): every statement in `pkg/api` that writes `gearManufactureId`, `gearCategoryId`, `gearTopCategoryId` or `categoryTopCategoryId` sits in a function that applies the assignment helper first; the test lists the six call sites and fails on an unlisted one | the update answers 200 with the new reference stored (it was judged against the state when it began), then the archive succeeds (200, flag set) and a later assignment of M is 409 (T-D37); the database guard is not reached (its log line appears zero times), because the check and the write were one unit; direct SQL: the trigger message; structural test passes only with the six routes of the table above |

**Evidence added 2026-12-01 for the contract fixes** (Loom `41ec3648`, commits `e007799`, `1095603`, `a57d6c4`; not numbered T-D tests; the Go suite passed with `go test -count=1 -race ./...` at `e007799` according to that result, and was not re-run for this documentation change): `TestOwnerReads_CatalogListAndSearchReportStateAndReason` (list and search carry state and reason for the caller's own gear, other users see none), `TestOwnerReads_BagPlaceReportsReason` (bag gear), `TestOwnerDetachedItems_StateOnlyForTheSameVisibleGear` (detached items naming waiting, declined, private, approved, another user's hidden and no gear; the public items carry no lifecycle field), `TestContributorList_KeepsTheNameAtApprovalAfterAnAdminRename` (approve, rename, resubmit flow and the direct-write guard), `TestMigration13ContributedName`, and `TestListUserGear_CountAndPageComeFromOneSnapshot` (the registration list reads its total and its page in one read snapshot, so a merge or replace that commits between the two reads cannot give a total from one state and a page from another; BR-034, OC-002 G-4). The result also reports mutation checks: reverting the list `COALESCE`, the detached visibility rule or the bag reason each fails its test.

T-D28 to T-D31 use the D-7 seams above. T-D32 to T-D40 run through `newRouter` on a file database like the others. Together with T-D14 (closed IDs on every ordinary route), T-D28 and T-D34 are the OC-002 verification for LP9 and LP10.

### Milestone E — codes

| Method and path | Change | Notes |
|---|---|---|
| `GET /code/lookup?code=…` | **new** | 200 `{"code": string, "own": UserGear \| null, "gear": [GearListItem]}`; empty result is 200 with `own = null` and `gear = []`; blank code is 400. `own` only from the caller's registrations; `gear` only visible gear (OC-002) |
| `PUT /usergear/insert`, `POST /usergear/registration/:usergear/update`, `PUT /usergear/new-gear` | changed | `own_code` (*clearable*); 409 when the caller already uses it on another registration, with body `{"error": …, "conflicting_usergear_registration_id": n, "conflicting_gear_name": string}` so the client can say which item has it and link to it (frontend F10 step 2; it names only the caller's own registration) |
| `PUT /gear/insert`, `POST /gear/:id/update` (admin) | changed | `gear_product_code` (*clearable* on update) |
| `POST /contribution/:gear/update` | changed | `gear_product_code` |

The code travels in a query parameter so codes containing `/` work; the request log already records only the number of query parameters (wave 4).

### Cutover (ADR-004 D-3)

`PUT /loadout/:loadout/item/insert` without `usergear_registration_id` → 400 `an item needs usergear_registration_id`; `gear_id` in the body is then ignored as a read-only field. Migration 2.5.

## 5. Not in this contract

Batch moves (the board sends one move per item; revisit if the board's multi-move needs all-or-nothing), item order within a place, an operation to change an item's registration, deleting a private item (not required, P-36), removing all items of one registration in one request (the frontend's ✓ on a registration with several items, F2 step 3, sends one delete per item), and editing waiting contributions by admins (out of scope in BR-033).
