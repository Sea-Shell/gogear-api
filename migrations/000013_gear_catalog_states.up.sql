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
-- Not idempotent: a replay on a migrated database fails on the first
-- statement and changes nothing.
--
-- Deliberately not here (ARS-001 section 2.3, "Not in 000013"): any outcome
-- or schema for a fresh admin decision on another user's declined, merged or
-- withdrawn contribution (Loom 26789a61), and any change to the references
-- from gear to manufacture, gear_category or gear_top_category or to the
-- delete behavior of those tables (Loom 8b62ea71). This migration is not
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

-- 2. Makers: a contribution's or private item's new maker is 'pending'.
ALTER TABLE manufacture ADD COLUMN manufactureCreatorUserId INTEGER REFERENCES users(userId) ON DELETE SET NULL;
ALTER TABLE manufacture ADD COLUMN manufactureState TEXT NOT NULL DEFAULT 'approved'
    CHECK (manufactureState IN ('approved','pending')
           AND (manufactureState = 'approved' OR manufactureCreatorUserId IS NOT NULL));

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
