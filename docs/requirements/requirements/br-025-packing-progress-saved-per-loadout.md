---
type: Behavioral Requirement
title: BR-025 Packing progress is saved per loadout and shared across devices
description: The API stores, per loadout, whether each item is ticked and whether each bag, Worn and Last minute is closed; ticks and closing are set to a stated value, never block, survive moves, are never copied, and a tick for an item that is gone is refused without side effects.
tags: [loadouts, packing, progress, sync, loadout-planning]
timestamp: 2026-12-15T00:00:00Z
---

# BR-025 — Packing progress is saved per loadout and shared across devices

**Implementation history:** Milestone A (2026-11-22) introduced saved ticks and closed places (migration `000011`, tests in `pkg/api`; contract in Swagger and [ARS-001](/docs/architecture/spec/ars-001-loadout-loop-schema-and-api.md) milestone A). Before that, the frontend kept ticks in browser session storage only. Milestone B (2026-11-24) implemented the stage part of AC-8 (tests in `pkg/api/loadout_stage_test.go`). This requirement is not evidence of format-2 release, deployment or conformance.

**Status:** Accepted. **Priority:** P1 (milestone A; the design does not release Pack until this exists). **Basis:** the statement, AC-1 to AC-3 and AC-6 are sourced from capability need N3 of the accepted design ("ticked per item, closed per place … same on phone and laptop"; owner's yes, [LP1](/docs/anchors/loadout-planning-and-packing.md)) and its Pack flow F5 (closing with items left is allowed after a confirmation; "Open bag again" keeps ticks). AC-7 is derived from the design's offline rule ("sent when the connection returns, oldest first … if a tick is refused, drop it"); the owner-approved exception and its 2026-12-15 clarification are sourced below. The "never copied" part of AC-1 is sourced from [LP4](/docs/anchors/loadout-planning-and-packing.md). AC-2's "set, not toggle" rule, AC-3's list of closable places, AC-4, AC-5 and AC-8 are provisional defaults P-23 and P-24, marked where they apply.

**Terms:**
- *Tick*: an item is ticked when the owner has marked it as packed. A ticked item that has no place means "packed somewhere".
- *Closable place*: a bag, Worn, or Last minute. "No place" cannot be closed.
- *Closed*: the owner has marked a closable place as packed.
- *Browser ordering identity*: the identity the browser uses to order its own protected packing changes, not the owner's account identity.

**Statement:**
The API shall store, per loadout, whether each item is ticked and whether each closable place is closed, so that every device and session of the owner sees the same packing progress.

## Acceptance criteria

- AC-1: A new item is not ticked. A new bag or Last minute place, and Worn of a new loadout, are open. A copied loadout starts with nothing ticked and nothing closed ([BR-031](/docs/requirements/requirements/br-031-copy-a-loadout.md)).
- AC-2: The owner can set an item to ticked or to not ticked, in any place, including no place. A request states the value it wants; it does not toggle. Repeating a request gives the same stored state and succeeds. **[Set-to-value: provisional default P-23]**
- AC-3: The owner can set a closable place to closed or to open, whatever the ticks of its items. Closing a place with items that are not ticked is allowed. Closing or opening never changes any tick, and never changes the closed state of any other place, including bags inside it or around it. A request to close "no place" is refused with 400. **[Closable places and independence of closed states: provisional default P-23]**
- AC-4: Moving an item, or changing its quantity, notes or consumable role, never changes its tick or any closed state. Moving an item into a closed bag is allowed and leaves the bag closed. **[Provisional default P-23]**
- AC-5: Removing an item removes its tick. Removing a bag or Last minute removes its closed state. An item or place added again later starts as in AC-1.
- AC-6: After a progress change has been answered with success, every later read of the loadout, from any device or session of the owner, returns it. Example (SC-002): on the phone the owner closes "Lid" and ticks three items in "Exos 58"; the phone dies; on the laptop "Lid" is closed and the three items are ticked.
- AC-7: A tick request for an item that is no longer in the loadout, or for a loadout that is gone, is refused with the "not found" outcome of [BR-018](/docs/requirements/requirements/br-018-denial-outcomes.md) and changes nothing. Because each request names one item, the client can tell which tick failed and name the item to the user.

  The API decides requests in the order they arrive; when two requests set the same item or place, the one decided last determines the stored state, with this exception: **for requests using the same browser ordering identity for the same item or place, both fenced formats share one sequence order.** Once the API applies a request in that order, a lower sequence, or the same sequence with a different value, is refused with 409 and changes nothing. An exact repeat of the highest applied sequence and its value succeeds without writing, even if another client has since changed the value. The API does not reorder requests by any time the client reports. Requests without ordering protection and requests from different browser ordering identities keep last-decided-wins (provisional default P-24). For example, a tick sent late from another device or from an older unfenced client can still override an earlier tick on another device.

  A format-2 request is either handled under that shared ordering rule or does not write at all. For an owned, existing target, releases v4.11.0 through v4.15.3 refuse a well-formed format-2 request with 400; an API that accepts format 2 must fail without writing if it cannot enforce the order. Unfenced and format-1 requests that do not use the newly reserved key keep their prior behavior. The [API progress-ordering contract (ARS-001 §4)](/docs/architecture/spec/ars-001-loadout-loop-schema-and-api.md#fenced-body-format-2-adr-007-addendum-2026-12-15-frontend-adr-006-and-ars-002-section-7) defines the request formats, responses and capability reporting. This does not promise ordering across an operator rollback and re-upgrade that erase ordering history; see the [rollback limit (ADR-007)](/docs/architecture/decisions/adr-007-progress-ordering-fence.md#rollout-and-rollback).
- AC-8: Ticking and closing are allowed whatever the loadout's stage, and never change the stage ([BR-028](/docs/requirements/requirements/br-028-loadout-stage-dates-and-goal.md)). **[Provisional default P-24]**
- AC-9: Progress is part of the loadout. Only the loadout's owner can read or change it ([BR-015](/docs/requirements/requirements/br-015-loadout-items-scoped-to-owned-parent.md)); anyone else gets the "not found" outcome and nothing changes. Admins get no exception (P-3).

**Out of scope:** storing unsent ticks on the device. That is the client's job, and the design allows it only while labelled as waiting to sync.

## Verification semantics
Use real request handling and stored data and two separate sessions of the owner. In session 1, tick three items, close a bag that still has unticked items, and close Worn; in session 2, read the loadout: exactly those ticks and closed states. Send the same tick twice: same state, both succeed. Open the bag again: the ticks are unchanged. Move a ticked item into another bag and into no place, change its quantity: still ticked, closed states unchanged. Close a parent bag: the bag inside it stays open. Close "no place": 400. Remove an item in session 2, then send a tick for it from session 1: 404, and nothing else changed. Set an item ticked in session 1, then not ticked in session 2: the stored state is not ticked. Tick as another user: 404. Copy the loadout: the copy has no ticks and no closed places. Any tick or closed state lost, changed by an unrelated request, or not shown to a second session falsifies the requirement.

For AC-7, use both item ticks and place closes. After the API accepts a newer request, send an older one for the same target and browser identity in the other fenced format. In either direction the older request gets 409 and changes nothing. The same sequence with a different value is also refused; an exact repeat succeeds without restoring an earlier value over an intervening unfenced write or a write from another browser identity. The same ordering identity on another target, and another browser identity on the same target, must not inherit the restriction. On real v4.15.3 and v4.14.0 binaries, a well-formed format-2 request for an owned target must return 400 without changing progress or ordering history. On a build that accepts format 2 but cannot enforce the order, confirm refusal and no write. Check legacy request and response compatibility and capability reporting against [ARS-001 §4, required tests F25–F30](/docs/architecture/spec/ars-001-loadout-loop-schema-and-api.md#4-endpoints).

## Derived from

- [Loadout planning and packing decisions — LP1, LP4](/docs/anchors/loadout-planning-and-packing.md)
- [Access control and identity decisions — D4](/docs/anchors/access-control-and-identity.md)
- Accepted frontend design "Loadout planning and packing", capability need N3, flow F5, "Failure, recovery and interruption", scenario SC-002 (frontend repository, `docs/design/`)
- Owner direction of 2026-12-02: "durable newest intent in the same browser, tick and close only, ordered per target and per browser; older clients and cross-device semantics unaffected". Source: frontend dispatch for Loom Action `9a613aec-08be-4ca0-90f8-047c96d9c78e`, as recorded in frontend ADR-003 and ARS-002. The [format-2 decision (API ADR-007 addendum)](/docs/architecture/decisions/adr-007-progress-ordering-fence.md#addendum-fenced-body-format-2) adopts frontend ADR-006 and ARS-002 §7 to preserve that direction, not broaden it (architect handoff `ddb3cb25-b20d-4643-b1a1-89ebddb04695` on the same Action).

## Related

- [BR-024 Every loadout item is in exactly one place, and bags nest for the trip](/docs/requirements/requirements/br-024-every-loadout-item-has-one-place.md)
- [BR-031 Copy a loadout in one all-or-nothing operation](/docs/requirements/requirements/br-031-copy-a-loadout.md)
