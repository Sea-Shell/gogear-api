-- ARS-001 section 2.3 / ADR-005 D-1, D-4 step 5, D-5, D-7 (milestone D):
-- the catalog state, creator and review round on gear, the pending state of a
-- maker, the closure row that a merge or a replace leaves under the deleted
-- gear's ID, and the two database guards. Requirements: BR-032 to BR-034,
-- BR-037, OC-002.
--
-- ADD COLUMN only for the existing tables: SQLite checks each new CHECK and
-- NOT NULL constraint against the existing rows, so every existing gear row
-- becomes 'approved' with review round 0 and no creator, and every existing
-- maker 'approved'. Nothing is rebuilt: the gear table keeps its
-- sqlite_sequence entry, so a deleted gear ID is never issued again and a
-- closure row keyed by it cannot be confused with a live row (ADR-005 D-4).
-- Section 5b raises the gear and maker sequences above every ID that a legacy
-- row already names, so a later insert cannot take an ID that an old orphan
-- reference points at.
-- Not idempotent: a replay on a migrated database fails on the first
-- statement and changes nothing.
--
-- Deliberately not here (ARS-001 section 2.3, "Not in 000013"): any schema
-- for a fresh admin decision on another user's declined, merged or withdrawn
-- contribution (ADR-005 D-7 step 7 uses the existing rows), any change to the
-- references from gear to manufacture, gear_category or gear_top_category,
-- and any restore, cascade or reference count for archived entries (D-8
-- adds only the archive flags and triggers below). This migration is not
-- frozen until milestone D merges.

-- 1. Gear. gearCreatorUserId first: gearCatalogState's CHECK reads it, and
--    gearReviewRound's CHECK reads gearCatalogState. A non-approved row
--    without a creator is impossible, so deleting a user who still has such
--    gear fails (ON DELETE SET NULL then violates the CHECK) instead of
--    publishing the row (ADR-005 D-6).
ALTER TABLE gear ADD COLUMN gearCreatorUserId INTEGER REFERENCES users(userId) ON DELETE SET NULL;

ALTER TABLE gear ADD COLUMN gearCatalogState TEXT NOT NULL DEFAULT 'approved'
    CHECK (gearCatalogState IN ('approved','private','waiting','not_approved')
           AND (gearCatalogState = 'approved' OR gearCreatorUserId IS NOT NULL));

-- 0 until the row first becomes 'waiting'; +1 on each entry into 'waiting'
-- (trg_gear_review_round below); >= 1 means "this gear was a contribution".
ALTER TABLE gear ADD COLUMN gearReviewRound INTEGER NOT NULL DEFAULT 0
    CHECK (typeof(gearReviewRound) = 'integer' AND gearReviewRound >= 0
           AND (gearCatalogState NOT IN ('waiting','not_approved') OR gearReviewRound >= 1)
           AND (gearCatalogState <> 'private' OR gearReviewRound = 0));

ALTER TABLE gear ADD COLUMN gearStateReason TEXT;      -- decline reason; cleared on resubmit
ALTER TABLE gear ADD COLUMN gearStateChangedAt TEXT;
ALTER TABLE gear ADD COLUMN gearCreatedAt TEXT;        -- NULL for the gear that existed before this migration
ALTER TABLE gear ADD COLUMN gearWeightSource TEXT
    CHECK (gearWeightSource IN ('maker','weighed'));   -- as given by the creator

-- The name a contribution had when an admin approved it, so the contributor's
-- list (BR-034 AC-1) keeps showing the name as contributed after an admin
-- renames the approved gear. NULL until approval and for all gear that existed
-- before this migration (none of it was a contribution). Only an approved
-- contribution (round >= 1) can hold one; trg_gear_contributed_name_frozen
-- below stops any later change.
ALTER TABLE gear ADD COLUMN gearContributedName TEXT
    CHECK (gearContributedName IS NULL
           OR (gearCatalogState = 'approved' AND gearReviewRound >= 1));

-- 2. Makers: a contribution's or private item's new maker is 'pending'.
ALTER TABLE manufacture ADD COLUMN manufactureCreatorUserId INTEGER REFERENCES users(userId) ON DELETE SET NULL;
ALTER TABLE manufacture ADD COLUMN manufactureState TEXT NOT NULL DEFAULT 'approved'
    CHECK (manufactureState IN ('approved','pending')
           AND (manufactureState = 'approved' OR manufactureCreatorUserId IS NOT NULL));

-- 2b. ADR-005 D-8 (BR-001 AC-9): shared makers, sub-categories and top
--    categories are archived instead of deleted. 0 for every existing row;
--    nothing in the schema or the API clears the flag. manufactureArchived
--    comes after manufactureState because its CHECK reads it: only an approved
--    maker can be archived.
ALTER TABLE manufacture ADD COLUMN manufactureArchived INTEGER NOT NULL DEFAULT 0
    CHECK (manufactureArchived IN (0,1)
           AND (manufactureArchived = 0 OR manufactureState = 'approved'));
ALTER TABLE gear_category ADD COLUMN categoryArchived INTEGER NOT NULL DEFAULT 0
    CHECK (categoryArchived IN (0,1));
ALTER TABLE gear_top_category ADD COLUMN topCategoryArchived INTEGER NOT NULL DEFAULT 0
    CHECK (topCategoryArchived IN (0,1));

-- 3. The closure row of a merged or replaced contribution (ADR-005 D-4 step 5).
--    sourceGearId is the deleted gear.gearId; it has no foreign key because
--    the row it names is gone. targetGearId is SET NULL when the target is
--    deleted later, so a closure never blocks a gear delete; targetGearName
--    keeps BR-034 AC-1's "merged into" text. contributorUserId cascades only
--    as a backstop: account deletion deletes the closures explicitly (D-6).
CREATE TABLE gear_contribution_closures (
    sourceGearId        INTEGER PRIMARY KEY,
    contributorUserId   INTEGER NOT NULL REFERENCES users(userId) ON DELETE CASCADE,
    outcome             TEXT NOT NULL CHECK (outcome IN ('merged','withdrawn')),
    contributedGearName TEXT,
    targetGearId        INTEGER REFERENCES gear(gearId) ON DELETE SET NULL,
    targetGearName      TEXT,
    closedAt            TEXT NOT NULL,
    CHECK ((outcome = 'merged'    AND contributedGearName IS NOT NULL AND targetGearName IS NOT NULL)
        OR (outcome = 'withdrawn' AND contributedGearName IS NULL AND targetGearId IS NULL AND targetGearName IS NULL))
);

CREATE INDEX idx_gear_catalog_state ON gear(gearCatalogState);
CREATE INDEX idx_gear_creator       ON gear(gearCreatorUserId);
CREATE INDEX idx_gear_contribution_closures_contributor ON gear_contribution_closures(contributorUserId);

-- 4. OC-002 G-3 in the database (ADR-005 D-5): a registration can only name
--    gear that is approved or that its own owner created. The API checks first
--    and answers as for an unknown ID; a message reaching a handler means a
--    missed check. Gear that does not exist is left to the foreign key, whose
--    failure the handlers already map to "unknown gear"; this guard only
--    refuses gear that exists and is hidden from the owner. The update trigger
--    lists userId because the visible set depends on the owner.
CREATE TRIGGER trg_registration_gear_visible_insert
BEFORE INSERT ON user_gear_registrations
WHEN EXISTS (SELECT 1 FROM gear g
             WHERE g.gearId = NEW.gearId
               AND g.gearCatalogState <> 'approved'
               AND g.gearCreatorUserId IS NOT NEW.userId)
BEGIN
    SELECT RAISE(ABORT, 'gear is not visible to the registration owner');
END;

CREATE TRIGGER trg_registration_gear_visible_update
BEFORE UPDATE OF gearId, userId ON user_gear_registrations
WHEN EXISTS (SELECT 1 FROM gear g
             WHERE g.gearId = NEW.gearId
               AND g.gearCatalogState <> 'approved'
               AND g.gearCreatorUserId IS NOT NEW.userId)
BEGIN
    SELECT RAISE(ABORT, 'gear is not visible to the registration owner');
END;

-- 5. ADR-005 D-7: the review round advances by exactly one when gear enters
--    'waiting' and never otherwise. A round number that repeated or moved back
--    would let a stale review decision apply to a later round. Entering means
--    NEW is 'waiting' and OLD is not; the only sources are 'private' (send a
--    private item) and 'not_approved' (send a declined contribution again),
--    so an entry from any other state is refused as well, rather than allowed
--    with an unchanged round. On insert the API writes round 1 for a new
--    contribution and 0 otherwise; the column CHECK refuses 'waiting' with
--    round 0 and 'private' with round >= 1.
CREATE TRIGGER trg_gear_review_round
BEFORE UPDATE OF gearCatalogState, gearReviewRound ON gear
WHEN NOT (
        (NEW.gearCatalogState = 'waiting' AND OLD.gearCatalogState <> 'waiting'
         AND OLD.gearCatalogState IN ('private','not_approved')
         AND NEW.gearReviewRound = OLD.gearReviewRound + 1)
     OR (NOT (NEW.gearCatalogState = 'waiting' AND OLD.gearCatalogState <> 'waiting')
         AND NEW.gearReviewRound = OLD.gearReviewRound))
BEGIN
    SELECT RAISE(ABORT, 'gear review round must advance by one exactly when gear enters waiting');
END;

-- 5a. gearContributedName is written once, when the contribution is approved,
--    and never changed or cleared afterwards, so no later rename of the gear
--    (or any other write) can change what the contributor is shown.
CREATE TRIGGER trg_gear_contributed_name_frozen
BEFORE UPDATE OF gearContributedName ON gear
WHEN OLD.gearContributedName IS NOT NULL AND NEW.gearContributedName IS NOT OLD.gearContributedName
BEGIN
    SELECT RAISE(ABORT, 'the contributed name of approved gear cannot change');
END;

-- 5b. Legacy references to rows that do not exist (a registration or detached
--    loadout item naming a gear ID, or a gear row naming a maker ID, from
--    before foreign keys were enforced) must never meet a row created later:
--    the new gear or maker would be read through that old reference by a user
--    who is not its creator, before anyone approves it. The ID sequences are
--    raised to cover every stored reference, so such an ID is never issued.
--    Nothing is deleted or rewritten: the orphan rows stay as they are, and
--    foreign_key_check still reports them. Only integer-typed values are
--    counted (a text value in these columns matches no gear or maker ID, and
--    would sort above every integer). A sequence is only raised, never
--    lowered. sqlite_sequence has no row for a table that never issued an ID,
--    so the second statement adds the missing row. A reference at the
--    largest 64-bit integer leaves no ID to issue: the next insert into that
--    table then fails loudly (SQLITE_FULL) instead of binding the reference.
UPDATE sqlite_sequence
   SET seq = MAX(seq, (SELECT COALESCE(MAX(id), 0)
                       FROM (SELECT gearId AS id FROM user_gear_registrations WHERE typeof(gearId) = 'integer'
                             UNION ALL
                             SELECT detachedGearId FROM loadout_items WHERE typeof(detachedGearId) = 'integer')))
 WHERE name = 'gear';
INSERT INTO sqlite_sequence (name, seq)
SELECT 'gear', floor
FROM (SELECT COALESCE(MAX(id), 0) AS floor
      FROM (SELECT gearId AS id FROM user_gear_registrations WHERE typeof(gearId) = 'integer'
            UNION ALL
            SELECT detachedGearId FROM loadout_items WHERE typeof(detachedGearId) = 'integer'))
WHERE floor > 0 AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'gear');

UPDATE sqlite_sequence
   SET seq = MAX(seq, (SELECT COALESCE(MAX(gearManufactureId), 0) FROM gear WHERE typeof(gearManufactureId) = 'integer'))
 WHERE name = 'manufacture';
INSERT INTO sqlite_sequence (name, seq)
SELECT 'manufacture', floor
FROM (SELECT COALESCE(MAX(gearManufactureId), 0) AS floor FROM gear WHERE typeof(gearManufactureId) = 'integer')
WHERE floor > 0 AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'manufacture');

-- 6. ADR-005 D-8: the database repeats the API's assignment rule. A write
--    "newly assigns" a reference when it creates the row or changes the stored
--    value; an archived maker, an archived top category, and a sub-category
--    that is archived or whose top category is archived, must not be newly
--    assigned. Comparing NEW with OLD (IS NOT: NULL-safe) lets an unchanged
--    reference pass, so renaming gear that keeps an archived entry works and
--    so does every state change (approve, decline, submit, merge, replace),
--    which writes none of these columns. A reference to a missing row is not
--    these triggers' case: foreign keys and the API's checks answer it. The
--    API checks first and answers 409; a message reaching a handler means a
--    path forgot the check or an archive committed in between.
CREATE TRIGGER trg_gear_archive_insert
BEFORE INSERT ON gear
WHEN EXISTS (SELECT 1 FROM manufacture WHERE manufactureId = NEW.gearManufactureId AND manufactureArchived = 1)
  OR EXISTS (SELECT 1 FROM gear_top_category WHERE topCategoryId = NEW.gearTopCategoryId AND topCategoryArchived = 1)
  OR EXISTS (SELECT 1 FROM gear_category c
             WHERE c.categoryId = NEW.gearCategoryId
               AND (c.categoryArchived = 1
                    OR EXISTS (SELECT 1 FROM gear_top_category t
                               WHERE t.topCategoryId = c.categoryTopCategoryId AND t.topCategoryArchived = 1)))
BEGIN
    SELECT RAISE(ABORT, 'archived catalog entry cannot be newly assigned');
END;

CREATE TRIGGER trg_gear_archive_update
BEFORE UPDATE OF gearManufactureId, gearCategoryId, gearTopCategoryId ON gear
WHEN (NEW.gearManufactureId IS NOT OLD.gearManufactureId
      AND EXISTS (SELECT 1 FROM manufacture WHERE manufactureId = NEW.gearManufactureId AND manufactureArchived = 1))
  OR (NEW.gearTopCategoryId IS NOT OLD.gearTopCategoryId
      AND EXISTS (SELECT 1 FROM gear_top_category WHERE topCategoryId = NEW.gearTopCategoryId AND topCategoryArchived = 1))
  OR (NEW.gearCategoryId IS NOT OLD.gearCategoryId
      AND EXISTS (SELECT 1 FROM gear_category c
                  WHERE c.categoryId = NEW.gearCategoryId
                    AND (c.categoryArchived = 1
                         OR EXISTS (SELECT 1 FROM gear_top_category t
                                    WHERE t.topCategoryId = c.categoryTopCategoryId AND t.topCategoryArchived = 1))))
BEGIN
    SELECT RAISE(ABORT, 'archived catalog entry cannot be newly assigned');
END;

CREATE TRIGGER trg_category_archive_insert
BEFORE INSERT ON gear_category
WHEN EXISTS (SELECT 1 FROM gear_top_category WHERE topCategoryId = NEW.categoryTopCategoryId AND topCategoryArchived = 1)
BEGIN
    SELECT RAISE(ABORT, 'archived catalog entry cannot be newly assigned');
END;

CREATE TRIGGER trg_category_archive_update
BEFORE UPDATE OF categoryTopCategoryId ON gear_category
WHEN NEW.categoryTopCategoryId IS NOT OLD.categoryTopCategoryId
 AND EXISTS (SELECT 1 FROM gear_top_category WHERE topCategoryId = NEW.categoryTopCategoryId AND topCategoryArchived = 1)
BEGIN
    SELECT RAISE(ABORT, 'archived catalog entry cannot be newly assigned');
END;
