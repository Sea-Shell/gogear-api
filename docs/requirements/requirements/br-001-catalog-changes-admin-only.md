---
type: Behavioral Requirement
title: BR-001 Catalog changes are admin-only
description: Only admins may change the shared catalog. Milestone D replaces deletion of shared manufacturers, categories and top categories with archiving that preserves existing references. Contributions still require approval.
tags: [catalog, authorization, admin, security-remediation]
timestamp: 2026-12-01T20:01:41Z
---

# BR-001 — Catalog changes are admin-only

**Amendment of 2026-11-22 (anchor decisions [LP2](/docs/anchors/loadout-planning-and-packing.md), LP5):** AC-3 now points to the one non-admin addition path, new AC-7 (contributions) and AC-8 (product codes are catalog data). Not implemented.

**Amendment of 2026-12-01 (owner decision [LP10](/docs/anchors/loadout-planning-and-packing.md); milestone D):** AC-9 supersedes the wave 6 deletion behavior for shared manufacturers (makers), categories and top categories only. It does not change gear deletion. This amendment records required behavior, not implementation.

**Implementation:** implemented in wave 4. Gear, manufacturer, top category and category create, update and delete are registered behind one admin-only route middleware (`RequireAdmin`, `RegisterCatalogRoutes`); a non-admin gets 403 and nothing changes, a missing or invalid token gets 401. List, search and get stay open to every authenticated user. Updates change only the fields sent, by the path ID (a JSON `null` counts as not sent); a body ID that differs from the path is 400 (P-2, BR-017); an unknown ID is 404 (BR-018). Delete works on gear with NULL dimensions and names the ID in its message. Since wave 6 a delete of a row that is still referenced (gear in registrations or loadout items, a category, manufacturer or top category used by gear) is 409 and changes nothing, and a create or update naming a missing top category, category or manufacturer is 400. AC-6 (added 2026-11-22, anchor decision D11) is implemented: `top_category_is_container` (bool) on top categories and `category_container` (`container`, `not_container` or `inherit`; `inherit` removes the explicit setting) on categories are written through the same admin-only update and insert routes, so a non-admin gets 403 (401 without a valid token) and nothing changes, and every authenticated user reads the settings (and the read-only effective value `category_is_container`) on get and list. A JSON `null` still means not sent, so a client that echoes a read response back removes nothing; any other `category_container` value is 400 and, as a malformed body, is decided before the 404 for an unknown ID. Tests: `TestCategoryContainerSettings_AdminOnlyWrites` and `TestCategoryContainerSettings_RepresentationRules` in `pkg/api/category_container_api_test.go`, and E2E-001 (`TestE2E001_CategoryDrivenContainersThroughTheAPI`). **Status:** Accepted. **Priority:** P1 (review SEC-10). **Basis:** sourced from anchor decision D1 (interim rule); AC-6 from D11.

**Statement:**
When an authenticated user asks to create, update, delete or archive a shared catalog record, the API shall perform the change only if that user is an admin. The catalog is gear, manufacturers, categories and top categories. AC-9 defines what archiving replaces.

**Acceptance criteria:**

- AC-1: A non-admin request to make a catalog change covered by this requirement, including archiving, is refused with the "admin role required" outcome of [BR-018](/docs/requirements/requirements/br-018-denial-outcomes.md). The stored catalog is unchanged afterwards.
- AC-2: An admin keeps the existing create, update and delete behavior except where AC-9 replaces deletion with archiving.
- AC-3: The rule applies identically to all four catalog resource types. There is no catalog type that a non-admin can change. The only exception is AC-7.
- AC-4: Reading the catalog (list, search, get) remains available to every authenticated user. This requirement does not restrict reads.
- AC-5: "Admin" means a token that authorizes admin operations under [BR-006](/docs/requirements/requirements/br-006-issued-roles-reflect-current-state.md). A non-admin cannot become an admin for this purpose by any request body content.
- AC-6: The container settings of top categories and sub-categories ([BR-021](/docs/requirements/requirements/br-021-container-capability-from-category.md)) are catalog data. Setting, changing or removing them, including when a category is created, is a catalog change under AC-1 and AC-2; reading them is a catalog read under AC-4.
- AC-7 (added 2026-11-22, LP2): A non-admin may add new gear, with a new maker if needed, only as a contribution under [BR-002](/docs/requirements/requirements/br-002-catalog-contributions-require-admin-approval.md) and [BR-032](/docs/requirements/requirements/br-032-users-contribute-new-gear-to-the-catalog.md). Until an admin approves it, it is not catalog data that other users read ([OC-002](/docs/requirements/obligation-contracts/oc-002-visibility-of-unapproved-contributions.md)). A non-admin still cannot create categories or top categories, and cannot update or delete any approved catalog record. This AC applies only once BR-002 is implemented (BR-002 AC-2). A private item ([BR-037](/docs/requirements/requirements/br-037-private-items.md), LP8) is not catalog data. Adding or changing it is not a catalog change, and it becomes a contribution only when its owner sends it to the catalog.
- AC-8 (added 2026-11-22, LP5): A gear record's product code ([BR-035](/docs/requirements/requirements/br-035-codes-and-scanning.md)) is catalog data. On approved gear, setting, changing or removing it is a catalog change under AC-1 and AC-2; reading it is a catalog read under AC-4. A catalog user's own measured weight never changes the catalog weight ([BR-026](/docs/requirements/requirements/br-026-measured-weight-on-a-registration.md) AC-3).
- AC-9 (added 2026-12-01, LP10): Starting in milestone D, admins can archive an existing shared maker, category or top category; they can no longer delete those shared entries. Gear that already refers to an entry keeps the same reference; archiving does not delete or reassign that gear. The archived entry is no longer offered or accepted for a new assignment, including an assignment that would select an archived top category through its sub-category. Keeping a reference already in use is not a new selection. An otherwise valid archive succeeds whether or not gear refers to the entry. [OC-002 G-6](/docs/requirements/obligation-contracts/oc-002-visibility-of-unapproved-contributions.md) applies to the archive outcome. Restoring archived entries is not specified.

**Verification semantics:**
For each catalog type and supported change (create and update; delete before milestone D, then gear delete and archive as applicable), use real non-admin and admin tokens. A non-admin's request for a catalog change returning success or changing any catalog record falsifies the requirement. For archive, also check 401 without a valid token.

For each of maker, category and top category, archive a shared entry with no gear references, then an equivalent one already referenced by gear. Check that both archive successfully, that neither entry can be deleted through admin catalog operations, that the referenced gear and its link survive, and that the archived entry is neither offered nor accepted for a new assignment. Try a new assignment by ID as well as a selection from the available choices. When choosing a sub-category would also assign its archived top category, verify the top category cannot be newly assigned that way. Check that a pre-existing assignment still refers to the same entry. In particular, if an admin approves a waiting contribution without changing its maker or category, that approval keeps its existing assignment; it is not a new selection. Use the paired hidden-gear scenarios in OC-002 to check that hidden references do not change the outcome.

## Derived from

- [Access control and identity decisions — D1, D11](/docs/anchors/access-control-and-identity.md)
- [Loadout planning and packing decisions — LP2, LP5](/docs/anchors/loadout-planning-and-packing.md) (AC-7, AC-8)
- [Loadout planning and packing decisions — LP10](/docs/anchors/loadout-planning-and-packing.md) (AC-9; the archiving exception in the statement and AC-2)

## Related

- [BR-021 The catalog category decides whether gear can be a container](/docs/requirements/requirements/br-021-container-capability-from-category.md) — defines the container settings covered by AC-6.
- [BR-002 Catalog contributions require admin approval, and the contributor can use them at once](/docs/requirements/requirements/br-002-catalog-contributions-require-admin-approval.md) — the exception of AC-7 once implemented.
