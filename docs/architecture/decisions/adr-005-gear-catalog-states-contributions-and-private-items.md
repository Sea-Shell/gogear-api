---
type: Architecture Decision
title: ADR-005 Gear catalog states for contributions and private items, one visibility rule, and a merge that only repoints
description: How gogear-api realizes catalog contributions (BR-032 to BR-034), private items (BR-037) and OC-002 - a catalog state and creator on the gear row itself, one visibility predicate used by every catalog read and reference, and a merge or replace that changes only which gear the user's registrations point to, so everything the user provided is kept.
tags: [architecture, catalog, catalog-contributions, private-items, visibility, authorization, loadout-planning]
timestamp: 2026-11-25T00:00:00Z
---

# ADR-005 — Gear catalog states for contributions and private items, one visibility rule, and a merge that only repoints

**Status:** Accepted (architect, 2026-11-22). Not implemented. **Amended 2026-11-22:** the private-item parts are reconciled with [BR-037](/docs/requirements/requirements/br-037-private-items.md), the amended OC-002 and BR-033 AC-8 and AC-9. Changes: a private item cannot be replaced (BR-037 defines no replace, so it is 409); sending is one way; private items are not in the contributor's contribution list; BR-033 AC-8's refusal has no reachable case in this design (D-4). Exact schema and endpoints are in [ARS-001](/docs/architecture/spec/ars-001-loadout-loop-schema-and-api.md). **Amended 2026-11-25 (milestone D design follow-up; critic QA `0177479c`, concern `a7ef05cd`; specifier results `cf1512d5`, `e84970cf`):** the merge history row becomes a *closure* row written for every merge and every replace and keyed by the deleted gear's ID (D-4 step 5); each entry into `waiting` starts a new *review round* (D-1, new D-7); a review decision binds to the round it observed before taking the write lock, so a decision that lost its round is 409 even after a resubmission (D-7); approved contributions stay distinct from direct admin gear after the creator's account is deleted (D-6). Two cases stay open for the product owner and are not decided here: a fresh admin decision on a declined, merged or withdrawn contribution (Loom question `26789a61`), and deleting a maker, category or top category that only hidden gear uses (Loom question `8b62ea71`). Still not implemented.

## In brief

**What the system will do:** Every gear row gets a *catalog state*: `approved` (ordinary catalog gear, as all gear is today), `private` (visible only to its creator), `waiting` (a contribution awaiting an admin), or `not_approved` (declined, with a reason). It also records who created it. One rule decides visibility everywhere: gear is visible to a user if it is approved, or if that user created it and it is not approved. Makers get the same treatment with `approved` / `pending`. An admin merge, or a user's replace, changes the `gearId` of the user's registrations to the target gear and deletes the old gear row. Nothing else of the user's data is written.

**Why this design:** The user must be able to register and use their unapproved or private gear like any other gear (BR-002 AC-3, BR-037 AC-3), so it has to be a real gear row that registrations can reference. Putting the state on that row needs no second table for the main flow and makes the visibility rule one SQL predicate. Because loadout items and bags point at registrations (ADR-003 D-2), changing a registration's gear moves every item, bag, tick, note and role with it without touching them, which is what the owner made a condition of accepting DC-2.

**Normal example:** Ada adds "Home-made trail mix" as a private item with 300 g "I weighed it": one gear row (`private`, creator Ada) and one registration (measured 300 g weighed). She uses it in two loadouts. Bob's catalog list, search and code lookup never show it. Later Ada sends it to the catalog: it becomes `waiting` and appears in the admins' review list. An admin finds it duplicates approved gear G and merges: Ada's registration now points to G, still with 300 g weighed, count 1, its own code, its container links; both loadouts keep every place, tick, note and consumable role. The trail-mix gear row is deleted and Ada's contribution list shows "merged into G".

**Most important limits:** Merged and withdrawn gear is deleted, not kept with a state. Each merge and each replace leaves one closure row under the deleted gear's ID, read only by the contribution and review routes; the contributor's list shows merged closures only (BR-034 AC-1 does not require listing withdrawn ones). A review decision is judged against the review round it observed, not only against the current state. Admins do not see private or unapproved gear outside the review operations, even through admin catalog endpoints.

## Derived from

- [BR-037](/docs/requirements/requirements/br-037-private-items.md) (private items), [BR-002](/docs/requirements/requirements/br-002-catalog-contributions-require-admin-approval.md) AC-1 to AC-6, [BR-032](/docs/requirements/requirements/br-032-users-contribute-new-gear-to-the-catalog.md), [BR-033](/docs/requirements/requirements/br-033-admins-decide-catalog-contributions.md), [BR-034](/docs/requirements/requirements/br-034-contributors-follow-up-their-contributions.md), [OC-002](/docs/requirements/obligation-contracts/oc-002-visibility-of-unapproved-contributions.md), [BR-009](/docs/requirements/requirements/br-009-self-only-account-deletion.md) AC-8, [BR-016](/docs/requirements/requirements/br-016-public-loadouts-by-slug.md) AC-6, [BR-035](/docs/requirements/requirements/br-035-codes-and-scanning.md) AC-4 and AC-6, [OC-001](/docs/requirements/obligation-contracts/oc-001-owner-scoped-data-operations.md) invariant (the merge exception)
- [Loadout planning and packing decisions — LP2, LP8, DC-1, DC-2](/docs/anchors/loadout-planning-and-packing.md) (LP8: private items for everyone; DC-2 accepted by the owner on the condition that everything the user provided is kept), [BR-033](/docs/requirements/requirements/br-033-admins-decide-catalog-contributions.md) AC-8 and AC-9, provisional defaults P-35 and P-36
- Current code: catalog list and search queries build their own `SELECT` and `COUNT(*)` strings (`pkg/api/gear.go`, `manufacture.go`); catalog writes are behind `RequireAdmin` in `RegisterCatalogRoutes` (`pkg/api/catalog.go`)

## Satisfies

| Requirement | Satisfied by |
|---|---|
| OC-002 G-1, G-2, G-3 | D-2 (one predicate, applied to rows and counts); D-5 (database trigger on registrations) |
| OC-002 G-4 | immediate transactions: a decision and a read never interleave within one statement or transaction; closure rows are never read by ordinary reads (D-7) |
| BR-033 AC-2 (exactly one of two concurrent decisions takes effect, the other 409; a resubmitted contribution can be decided again) | D-7: per-round identity, observation before the lock, comparison under the lock; closures for merge and replace (D-4 step 5) |
| BR-033 AC-2 and BR-034 AC-4 for an approved contribution, also after the creator's account is deleted | D-1 review round ≥ 1 on the gear row; D-6 keeps it |
| BR-034 AC-4 after a merge, BR-034 AC-6 | D-4 step 5 closure; D-7 contributor-route order |
| OC-002 G-5, BR-016 AC-6, private items in public loadouts | D-2 public-view filter (approved only) |
| BR-002 AC-3, BR-032 AC-2, AC-3, AC-7 | D-1, D-3 (one transaction creates gear, optional new maker and registration) |
| BR-033 AC-2 to AC-6, BR-034 AC-2 to AC-6 | D-1 state machine; D-4 merge and replace; state checked inside the deciding transaction |
| BR-033 AC-8 (keep everything the user provided; 409 if anything would be lost), BR-034 AC-3 | D-4 (only `user_gear_registrations.gearId` and detached items' `detachedGearId` are written; no loss path exists) |
| BR-033 AC-9, BR-037 AC-2 (never in the admin list) | D-1 (review list reads `waiting` only); D-2 |
| BR-009 AC-8, BR-037 AC-9 | D-6 |
| BR-037 AC-1, AC-3 | D-1 state `private`; D-3 `catalog_state = "private"` on creation, for any user |
| BR-037 AC-4, AC-5, AC-7, BR-002 AC-6 | D-1 transitions: edit while `private`; `private → waiting` only; no transition into `private` |
| BR-037 AC-6, BR-016 AC-6 | D-2 public-view filter |
| BR-037 AC-8 | D-1: creating, editing and sending a private item go through owner routes, never through admin catalog routes |

## Decision question

Where do contribution and private-item states live, how is "visible to the caller" applied consistently, and how does a merge keep all of the user's data?

## Options considered

**S-A — State on the gear row (chosen).** Columns `gearCatalogState`, `gearCreatorUserId`, `gearStateReason`, `gearReviewRound`, timestamps and the contributed weight source. Merge and replace delete the gear row and write a small closure row (D-4 step 5).
- Benefits: registrations reference the gear row directly, as for approved gear; one predicate on the `gear` table; no join for the common case.
- Costs: every catalog query must apply the predicate, including counts. Mitigated by one helper and a route-table test (D-2).
- Failure mode: a new catalog query that skips the helper leaks a private or waiting item. The test enumerates every registered route that returns gear or makers.

**S-B — Separate `gear_contributions` table, gear row created on approval.**
- Rejected: an unapproved contribution must already be registrable and usable in loadouts (BR-002 AC-3), so it needs a gear row before approval; a second table would duplicate the gear fields or still need a state on the gear row.

**S-C — Keep merged gear as a row with state `merged`.**
- Rejected: the merged row would keep its maker referenced (`gearManufactureId NOT NULL`), so the new maker could not be removed (BR-033 AC-4), and every query would need to exclude another state. A closure row is cheaper. (Re-checked 2026-11-25: a kept row would also fall inside the D-2 creator branch `gearCatalogState <> 'approved'`, so the predicate itself would have to change.)

**Visibility realization V-A — SQL view per caller** is not possible in SQLite (no session parameters). **V-B — one Go predicate builder plus a route-table test (chosen).** **V-C — row-level filtering in each handler by hand** is today's pattern and is what OC-002 warns against.

**Deciding which review decision lost (added 2026-11-25).** BR-033 AC-2 needs two things at once: of two decisions that run at the same time, exactly one takes effect and the other is 409; and a contribution that was declined and sent again can be decided again.
- **R-A — compare the state under the lock only.** Rejected: confirmed counterexample (concern `a7ef05cd`). Admins A and B see the same waiting contribution; A declines; the contributor sends it again; B takes the lock, sees `waiting` and approves. Two decisions on one round both take effect. An "ever contributed" marker does not help, because it is the same before and after the resubmission.
- **R-B — a review round number on the gear row, observed before the lock and compared under it (chosen, D-7).** Each entry into `waiting` gets a new number; a decision applies only to the round it observed.
- **R-C — the client sends the round it saw (a version token).** Rejected: it adds API surface, a request without the token falls back to R-A, and a stale token replayed later would turn a fresh request into a "race loser", which widens 409 beyond requests that ran at the same time.
- **R-D — a time window after each decision.** Rejected: arbitrary, depends on clocks, and is wrong at both edges.
- **R-E — answer every decision on a former contribution with 409, or every one with 404.** Rejected: 409 for all decides Loom question `26789a61` for the owner; 404 for all breaks BR-033 AC-2 for the actual losing request.

## Decision

- **D-1 — States and transitions.**
  - Gear: `approved` | `private` | `waiting` | `not_approved`. Existing gear and gear created by an admin through the catalog endpoints is `approved`.
  - Creating new gear through `PUT /usergear/new-gear` (ARS-001): `catalog_state = "catalog"` gives `waiting` for a non-admin and `approved` for an admin (BR-032 AC-4); `catalog_state = "private"` gives `private` for any user, admins included (BR-037 AC-1).
  - Creator transitions:
    - edit fields while `private`, `waiting` or `not_approved` (BR-037 AC-4, BR-034 AC-2); `not_approved` stays `not_approved` until sent;
    - send: `private → waiting` (BR-037 AC-5) and `not_approved → waiting` (BR-034 AC-2); the reason is cleared. An admin's private item also becomes `waiting` when sent, as BR-037 AC-5 states; the admin can then approve it in the review list;
    - replace with approved gear G while `waiting` or `not_approved` (BR-034 AC-3). Replacing a `private` item is 409: BR-037 defines no replace, and its "send to the catalog" is the only way out of `private`;
    - there is no transition into `private` (BR-037 AC-7) and no delete of a private item (P-36; a private item with no registrations stays).
  - Admin transitions, only from `waiting`: `approve → approved`; `decline (reason) → not_approved`; `merge (G) →` gear deleted. A private item is never in the review list and no decision applies to it (BR-033 AC-9); to an admin's review routes it is "not found" like an unknown ID (OC-002 G-1).
  - Any request that does not match its allowed source state is 409 (BR-033 AC-2, BR-034 AC-4), subject to the 404 cases and the exact decision order of D-7.
  - **Review round (added 2026-11-25).** Every gear row has a review round number, `0` until the row first becomes `waiting`. Each entry into `waiting` adds exactly one: creation as a contribution gives round 1, sending a private item gives 1, sending a `not_approved` contribution again gives the next number. Nothing else changes it: editing fields (in any state), approve, decline, account deletion and admin catalog edits keep it. So a round number names one waiting period of one gear row, and a round ≥ 1 means "this gear was a contribution". Gear an admin adds is approved with round 0 and is not a contribution (BR-032 AC-4); a private item that was never sent has round 0.
  - Makers: `approved` | `pending`. A new maker of a contribution or private item (BR-037's "private maker") is `pending` with the creator recorded; sending a private item to the catalog keeps the same maker row, so it becomes the contribution's new maker (BR-037 AC-5). It becomes `approved` when gear that uses it is approved. It is deleted when the last gear using it is removed by merge, replace or account deletion while it is still `pending`.
- **D-2 — One visibility rule.** In Go, one function returns the SQL predicate and its arguments for a gear alias and a caller:
  `(g.gearCatalogState = 'approved' OR (g.gearCreatorUserId = :caller AND g.gearCatalogState <> 'approved'))`. The maker predicate is analogous. It is used by every catalog list, search, count, single read, code lookup, maker list and gear reference in a write (registration create, merge and replace target: approved only). Category and top-category reads that count or join gear use it too. The public view (no caller) uses `approved` only, in the item list; the weights of hidden items still count in its total (OC-002 G-5). Admin catalog update and delete by ID use the same rule with the admin as caller, so a non-approved row is 404 to them (OC-002 G-1). The only exception is the review list and review decisions, which read `waiting` rows directly; review decisions also read the source's state, review round and closure, only to choose between proceeding, 404 and 409 (D-7), never to return gear data.
- **D-3 — Creating new gear and its registration is one transaction.** Optional new maker, gear row, and one registration of the caller (with measured weight `weighed` when the weight source is "I weighed it", BR-032 AC-2). Any failure rolls back all three.
- **D-4 — Merge and replace only repoint.** In one immediate transaction:
  1. check the source (404 or 409, in the D-7 order) and the target G (approved, not the source; 404 or 400);
  2. `UPDATE user_gear_registrations SET gearId = G WHERE gearId = X`;
  3. `UPDATE loadout_items SET detachedGearId = G WHERE detachedGearId = X` (registration-deleted items keep their snapshot name and weight; a legacy item, if the cutover has not happened yet, then reads G live). This step must run before step 6, because `detachedGearId` has no `ON DELETE` action and would otherwise block deleting X;
  4. product code: copy X's code to G if G has none (BR-035 AC-6, milestone E);
  5. insert one `gear_contribution_closures` row keyed by X's gear ID, with the contributor and the time: for a merge, outcome `merged` with the contributed name, G and G's name; for a replace, outcome `withdrawn` with no names (amended 2026-11-25; it was a merge-only history row without X's ID). Gear IDs are `AUTOINCREMENT` (migration 000001), so X's ID is never given to new gear and the closure cannot be confused with a live row. The closure is what lets D-7 answer a creator after a merge with 409 and a losing admin decision with 409 instead of the unknown-ID 404;
  6. delete gear X; delete X's maker if it is `pending` and unused.
  **Kept unchanged, by construction:** registration ID, measured weight and source, closet count, maximum container weight, own code and container links (all columns or rows of the registration, not of the gear); every loadout item's place, quantity, notes, tick and consumable role, and every bag row with its parent, order and closed state (they reference the registration ID). Only steps 2 and 3 write user-owned data. This is the OC-001 admin exception, and it is narrower than "changes which gear the registrations refer to" only by step 3, which applies the same repointing to detached items. Container links are not re-checked (the link triggers fire only on link insert and update), and a bag whose new gear is not container-capable keeps its contents (BR-024 AC-6).
  **BR-033 AC-8's 409:** no value listed in AC-8 is stored on or keyed by the gear row, and no uniqueness rule involves a registration's gear, so no merge or replace can lose one. The API therefore has no refusal branch for it; the row-diff test (Confirmation) is the proof. Revisit trigger: any later rule keyed by gear on user-owned data (for example "one registration per gear per user", or a bag rule keyed by gear) creates a loss path, and the merge must then check it and answer 409 before writing.
- **D-5 — Database guard.** A trigger on `user_gear_registrations` insert and `UPDATE OF gearId` refuses gear that is not visible to the registration's owner (approved, or created by that owner). It backs OC-002 G-3 for the one write that references gear across ownership.
- **D-6 — Account deletion.** In the existing deletion transaction, after loadouts and registrations: delete the user's gear in any non-approved state, then the user's `pending` makers that are now unused. Approved gear keeps its row; `gearCreatorUserId` becomes `NULL` through `ON DELETE SET NULL`. A CHECK makes a non-approved gear row without a creator impossible, so a missed delete fails the account deletion instead of publishing the row. Approved gear keeps its review round, so an approved contribution stays distinct from gear an admin added after its creator is gone (D-7 still answers 409 on the review routes; the contributor routes answer 404 to everyone, because nobody is its creator). The user's closure rows are removed by `ON DELETE CASCADE` (they are the user's contribution history, BR-009 AC-8); afterwards those gear IDs are unknown on every route. *(Amended 2026-11-25.)*
- **D-7 — Review rounds, closures and the decision order (added 2026-11-25).**
  - **What a review decision observes.** An approve, merge or decline request reads the source gear once, after the 401 and 403 checks and before it takes the write lock. The read sees the last committed state (WAL, autocommit), and records the *observation*: "waiting in round r", or "not waiting". It then runs the decision in its `BEGIN IMMEDIATE` transaction and reads the source again there. The observation never makes a request succeed; it only decides whether a request that finds a decided contribution under the lock is the losing side of a concurrent pair. All checks that let a decision take effect run under the lock (ARS-001 section 1).
  - **Same-round rule.** A request that observed "waiting in round r" takes effect only if, under the lock, the source is still `waiting` in round r. If round r has ended in any way (the source is `approved`, `not_approved`, `waiting` in a later round, or gone with a closure row), the request lost the race for round r and is refused with 409, and nothing changes. A closure is terminal and is only written from `waiting` or `not_approved` while the round number only grows, so a closure always means that the observed round has ended; the closure therefore needs no round number of its own. A field edit by the contributor keeps the round, so a decision that observed the round before the edit still applies to it (BR-034 AC-2 lets the contributor edit while waiting).
  - **A request that observed "not waiting"** is judged only by the state under the lock: if the source is `waiting` there (for example the contributor sent it again in between), the decision applies to that round (BR-033 AC-2: a resubmitted contribution can be decided; BR-034 AC-6: judged against the result).
  - **Review routes, decision order under the lock** (after 401 and 403):
    1. Source `waiting`: if the request observed "waiting in round r", the same-round rule above; if it observed "not waiting", the decision applies to the current round.
    2. Source is an approved contribution (`approved`, round ≥ 1), with or without a creator: 409.
    3. Request observed "waiting in round r" and the source is `not_approved` or has a closure: 409.
    4. Source is unknown, `private`, approved with round 0, or gone without a closure (deleted with its creator's account, or an approved contribution later deleted through the admin catalog routes): 404, with the same status and body as an unknown ID.
    5. Request observed "not waiting" and the source is `not_approved` or has a closure (a fresh decision on a declined, merged or withdrawn contribution): **open, not decided here (Loom question `26789a61`, product owner).** No outcome, response body or schema for this case is part of this decision.
    Every 409 of the review routes uses one fixed body that does not say which outcome ended the round.
  - **Contributor routes** (edit, send, replace), judged against the state under the lock (BR-034 AC-6), with no observation:
    1. No live row created by the caller and no closure of the caller exists for that ID, or the row is approved with round 0 (gear the caller added as an admin, which is not a contribution): 404, same body as an unknown ID, for admins too (BR-034 AC-5).
    2. The caller's own approved contribution (round ≥ 1) or the caller's own `merged` closure: 409 (BR-034 AC-4).
    3. The caller's own `withdrawn` closure: 404 (the caller withdrew it; BR-034 AC-4 does not cover it, and the gear no longer exists).
    4. The caller's own live non-approved row: the D-1 transitions and their 409s.
  - **Where closures and rounds are read.** Only the contribution routes, the review routes and the contributor's contribution list (merged closures only) read closure rows. No catalog read, lookup, count, registration write, loadout read, public view or admin catalog route reads them or the round number; D-2 is unchanged, so a merged or withdrawn contribution stays invisible to everyone there (OC-002 G-2, G-4).

## Consequences

- Every catalog query in `gear.go`, `manufacture.go`, `category.go` and `topCategory.go` changes to use the predicate; the review list and decisions are new admin routes.
- BR-034 AC-1's "merged, with the gear it was merged into" survives G's later deletion through the stored target name. The closure's target reference is `ON DELETE SET NULL`, so a closure never blocks deleting G.
- The contributor's list derives "approved" from round ≥ 1, so gear an admin added directly never appears in that admin's contribution list (BR-032 AC-4).
- A review decision makes one extra point read before its transaction (D-7). It is the only planned exception to "all reads of a write inside its transaction" (ARS-001 section 1), and it can only turn a would-be success into 409.
- "At the same time" is judged at the server: two decisions are concurrent when the losing one made its observation before the winner committed. Two requests a client sends together that the server happens to run one after the other are not concurrent; the second is a fresh request (D-7 step 5 while that case is open). Race tests therefore force the overlap with a test seam instead of relying on timing.
- Private items reuse the whole contribution machinery; the only additions are one state, one creation choice and one transition.
- The contributor's list (`GET /contribution/list`) shows contributions only (BR-034 AC-1). Private items are not contributions (BR-002 AC-6) and are seen in the owner's closet and catalog reads, marked `private`.

**Revisit trigger:** a requirement to keep withdrawn contributions in the contributor's list, or to let admins edit a waiting contribution before deciding; a second process or replica writing the same database (the observation still works, because it reads committed database state, but the race tests then need a multi-process seam); any rebuild of the `gear` table (it must carry the `gear` entry of `sqlite_sequence`, as 000011 does for `loadout_items`, or closure IDs could be reused); the owner's answers to Loom questions `26789a61` and `8b62ea71`.

## Open, not decided here

- **Fresh admin decision on a declined, merged or withdrawn contribution** (D-7 review step 5; Loom question `26789a61`). BR-033 AC-2's literal 409 and OC-002 G-1 and G-4 ("behaves exactly as if it did not exist") pull in different directions for an admin whose request did not observe the waiting round. The product owner decides. Neither candidate outcome, nor any schema that only one of them would need, is part of this ADR. The same-round 409 (D-7 step 3) and the approved-contribution 409 (step 2) do not depend on the answer.
- **Deleting an approved maker, category or top category that only hidden gear (private or unapproved) uses** (Loom question `8b62ea71`). This ADR does not change the references from `gear` to `manufacture`, `gear_category` or `gear_top_category`, adds no archive or hidden-only state to them, and does not change their delete routes. The D-4 step 6 removal of an unused `pending` maker is unaffected.

## Confirmation

- The OC-002 verification run, extended with a private item: as another user and as an admin outside the review list, no route shows the item or its new maker; counts unchanged; single reads equal to unknown IDs; the public view leaves the item out but counts its weight.
- A route-table test: for every route registered by `main` that returns gear or makers, a private and a waiting gear of user A never appear for user B.
- OC-002 run with closed IDs: the gear IDs of a merged and of a withdrawn contribution give, on every ordinary route and to every caller (the contributor included), the same response as an unknown ID.
- Merge test seeded with a registration that has measured weight, count 3, own code, a container link, an item in a bag with a tick, a note and the consumable role, a second item in Worn, and a bag row: after the merge, a byte-for-byte comparison of every user-owned row shows changes only in `user_gear_registrations.gearId` (and `detachedGearId` of detached items).
- Race tests (amended 2026-11-25; the earlier "an approval and a replace, many times" loop is withdrawn, because a timing loop does not prove that the losing request overlapped the winner). The deterministic race and regression tests of ARS-001 section 4, milestone D ("Required tests for D-7") replace it. They pause each losing request at a test seam after its real observation read and before it takes the write lock, commit the competing operations, then release it. The decisive case (concern `a7ef05cd`): A and B observe round 1; A declines; the contributor sends again (round 2); B approves → 409, and the gear is still `waiting` in round 2; a new admin request then approves round 2 → 200. This test must fail against an implementation that compares only the state under the lock (R-A).
