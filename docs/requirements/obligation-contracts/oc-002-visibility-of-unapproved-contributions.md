---
type: Obligation Contract
title: OC-002 Visibility of gear outside the shared catalog (unapproved contributions and private items)
description: Shared visibility rule for gear outside the catalog, including non-disclosure through catalog reads and references, contribution review, and retirement of shared makers and categories.
tags: [catalog, catalog-contributions, private-items, visibility, authorization, loadout-planning]
timestamp: 2026-12-01T20:01:41Z
---

# OC-002 — Visibility of gear outside the shared catalog (unapproved contributions and private items)

**Amendment of 2026-11-22 (anchor decision [LP8](/docs/anchors/loadout-planning-and-packing.md)):** private items exist ([BR-037](/docs/requirements/requirements/br-037-private-items.md)). G-1, G-3 to G-5, the failure semantics, the invariant and the verification now cover them under the same rule. The title is broader; the file name and ID are kept. Implemented in code on the milestone D branch (see Implementation; not merged, released, deployed or accepted).

**Amendment of 2026-12-01 (owner decisions [LP9 and LP10](/docs/anchors/loadout-planning-and-packing.md)):** contribution-review refusals follow BR-033 AC-2. New G-6 covers non-disclosure when an admin archives a shared maker, category or top category. This amendment records required behavior, not implementation.

**Implementation:** implemented in code on the milestone D branch (2026-12-01, written against `main` at `6ffa07e`; local only: not pushed, not merged to `main`, not released, not deployed, not accepted; it ships only together with migration `000013` and all milestone D code, in one merge): the predicate of ADR-005 D-2 on every catalog, maker, public and reference route (route-table test `TestRouteTable_*` in `pkg/api/catalog_visibility_test.go`), the review rule (LP9) and the archive outcome that never reads gear (G-6, `catalog_archive_test.go` T-D34); the sequence in `pkg/api/milestone_d_composed_test.go` exercises approved, private, waiting and declined visibility, archive, merge and account deletion on one database. **Status:** Accepted. **Priority:** P2 (milestone D; it must hold from the first contribution). **Basis:** the visibility rule is sourced from anchor decision [LP2](/docs/anchors/loadout-planning-and-packing.md) ("others see it only after approval") and D1 / [BR-002](/docs/requirements/requirements/br-002-catalog-contributions-require-admin-approval.md) AC-1. G-2 to G-5 are derived from it. Private items are covered by LP8 ("drop private items when its shared") and BR-037.

**Why a contract:** Many independently written operations read or reference catalog gear: catalog list, search and get, maker and category lists, code lookup ([BR-035](/docs/requirements/requirements/br-035-codes-and-scanning.md)), registration create, merge and replace targets, loadout reads and the public loadout view. Each one must apply the same meaning of "visible". One operation that forgets it publishes a contribution before approval, or a private item at all.

**Participants (by responsibility):**
- *Authenticated identity*: who is asking (as in [OC-001](/docs/requirements/obligation-contracts/oc-001-owner-scoped-data-operations.md) G-1).
- *Catalog read or reference*: any operation that returns gear or makers, or accepts a gear or maker identifier.
- *Contribution lifecycle*: submission, approval, merge, decline, resubmission and replace ([BR-032](/docs/requirements/requirements/br-032-users-contribute-new-gear-to-the-catalog.md) to [BR-034](/docs/requirements/requirements/br-034-contributors-follow-up-their-contributions.md)), and sending a private item to the catalog ([BR-037](/docs/requirements/requirements/br-037-private-items.md) AC-5).
- *Shared catalog administration*: archives shared makers, categories and top categories under [BR-001 AC-9](/docs/requirements/requirements/br-001-catalog-changes-admin-only.md).

**Guarantees:**
- G-1: Gear is *visible* to user U if and only if it is approved, or U added it and it is an unapproved contribution or a private item. A maker is visible to U if and only if it is approved (an existing maker, or a new maker of an approved contribution), or it is the new maker of U's own unapproved contribution or private item. The admin role adds visibility only for waiting contributions in the review operations of [BR-033](/docs/requirements/requirements/br-033-admins-decide-catalog-contributions.md). No private item is visible through review, and an admin has no access to another user's private item. **[That the contributor also sees their unapproved contribution in catalog lists, searches and lookups, not only in their closet and loadouts: provisional default P-30 — open to product-owner change]**
- G-2: Gear or a maker that is not visible to the caller behaves exactly as if it did not exist. A single read gives the same "not found" status and body as an unknown ID. Lists, searches, lookups, filters and counts leave it out. Example: B's catalog list for sub-category "Insulation" has the same entries and count before and after A contributes "Nano Puff Hoody" to it.
- G-3: A write that names gear or a maker not visible to the caller treats it as unknown. Examples: B registering A's waiting contribution or A's private item gets the same outcome as for an unknown gear ID, and no registration is created; a merge or replace target must be approved gear. For the source of a review decision, apply the refusal rules in BR-033 AC-2.
- G-4: Visibility is decided within the operation that reads or uses the gear. An overlapping operation sees the visibility effects of an approval, merge, decline, replace or send to the catalog either in full or not at all. A merged or withdrawn contribution is visible to nobody as gear afterwards. The review refusal rule in BR-033 AC-2 does not make the source visible as gear.
- G-5: The public loadout view ([BR-016](/docs/requirements/requirements/br-016-public-loadouts-by-slug.md)) is read by anyone, so it shows only approved gear. An item whose gear is an unapproved contribution or a private item is left out of its item list. Its weight may still count in the reported total, which reveals no gear detail.
- G-6: For an archive under BR-001 AC-9, adding or removing references from gear not visible to the caller does not change the observed outcome, including whether it succeeds, its status, or the information returned. Neither a refusal nor a success may reveal the presence, identity or count of hidden references. If a legacy delete request is still handled for this entry, its outcome must also be independent of hidden references. Archiving a shared entry does not make its hidden gear visible.

**Semantic input/output:**
- Input: the caller (or no caller, for the public view), the operation, and the gear, maker or category identifiers involved.
- Output: visible gear or maker results, "not found" / "unknown" where access is denied, the review outcomes defined by BR-033, or the archive outcome under BR-001 AC-9 and G-6.

**Failure semantics:**
- A not-visible contribution or private item is not distinguishable from a nonexistent one by status, body, list position or count, except for the review outcomes allowed by [BR-033 AC-2](/docs/requirements/requirements/br-033-admins-decide-catalog-contributions.md). That exception applies only to the decision request; it does not expose past contributions on ordinary reads or references and never applies to a private item.
- A failed visibility check never falls back to showing the gear.

**Invariant:**
- No response to anyone other than the contributor contains the name, maker, product code, weight, category, size or existence of an unapproved contribution, or the name of its new maker, except within the admin review scope of BR-033. A race-loser response under BR-033 AC-2 conveys a conflict for that request, not the contributor's data or which outcome ended the round.
- No response to anyone other than its owner contains any of these values, or the existence, of a private item or its private maker.

**Verification semantics:**
Exercise the real request handling and stored data. As A, contribute X with new maker M and product code R. As B (and as admin C using ordinary catalog operations), call every catalog list, search, get, maker list, category list, code lookup, registration create with X, and the public view of A's public loadout that uses X: X and M never appear, counts are unchanged, single reads of X and M return the same response as unknown IDs, and registering X gives the unknown-gear outcome. As A, the same reads show X and M, marked as waiting. Approve X: B now sees X and M. Merge another contribution Y: nobody can read Y as gear afterwards. Race approvals with B's reads: each read shows X either fully or not at all. Repeat with a private item P of A, and also check the admin review list: P never appears to B or C. Send P to the catalog: C sees it in the review list, B still does not. Any appearance of an unapproved contribution outside the visibility allowed by BR-033 and this contract, or of a private item to someone other than its owner, falsifies the contract.

Use the fresh and genuinely overlapping decisions in BR-033 AC-2's verification to check that only an eligible losing request can observe the conflict for another user's round. On the same merged and withdrawn source IDs, verify that ordinary catalog reads and references still behave as if the IDs were unknown. Review decisions on another user's private item must also match decisions on unknown IDs.

For each of a shared maker, category and top category, compare an otherwise identical admin archive with no gear references and one whose only gear reference is another user's private item. Repeat for an unapproved contribution and check an entry with an approved gear reference both with and without an additional hidden one. Compare success or refusal, status and response information. If a legacy delete request is still handled, compare its outcomes across those fixtures too. Verify through the owner's authorized view that the hidden gear and its existing reference survive, and through the ordinary admin and non-owner views that the archive exposes no hidden gear. A generic failure only when a hidden reference exists falsifies G-6 even if its message names no gear.

## Derived from

- [Loadout planning and packing decisions — LP2, LP8, LP9, LP10](/docs/anchors/loadout-planning-and-packing.md)
- [Access control and identity decisions — D1](/docs/anchors/access-control-and-identity.md)

## Related

- [BR-037 Users can add private items that only they see, and send them to the catalog later](/docs/requirements/requirements/br-037-private-items.md)
- [BR-002 Catalog contributions require admin approval](/docs/requirements/requirements/br-002-catalog-contributions-require-admin-approval.md)
- [BR-001 Catalog changes are admin-only](/docs/requirements/requirements/br-001-catalog-changes-admin-only.md) — archive behavior for shared makers and categories.
- [OC-001 Owner-scoped data operations](/docs/requirements/obligation-contracts/oc-001-owner-scoped-data-operations.md)
