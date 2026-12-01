-- Reverses 000013. Lossy: creators, review rounds, decline reasons, contributed
-- names, weight sources and every closure row are discarded. Not on the release path; the
-- supported rollback is the pre-migration backup (ADR-006).
--
-- Refuses while any gear is not approved or any maker is pending. Dropping the
-- state columns would turn that gear into ordinary catalog gear for every
-- user, which publishes private items and unapproved contributions (OC-002).
-- The refusal raises through a throw-away trigger so that the message says
-- what to do: restore the pre-migration backup (ADR-006). It never tells the
-- operator to approve, delete or otherwise change the hidden data. The schema
-- and data are left exactly as they were; as after any failed step,
-- golang-migrate leaves its version marked dirty (version 12). Two ways out:
-- `force 13` marks version 13 clean again and loses nothing, or the backup
-- restore, which also drops every write made since 000013 was applied.
CREATE TEMP TABLE m13_down_guard (x INTEGER);
CREATE TEMP TRIGGER m13_down_guard_refuse BEFORE INSERT ON m13_down_guard
BEGIN
    SELECT RAISE(ABORT, 'cannot roll back 000013: private, waiting or declined gear or pending makers still exist, and dropping the state columns would expose them; to return to the older release, restore the documented pre-migration backup');
END;
INSERT INTO m13_down_guard
SELECT 1 WHERE EXISTS (SELECT 1 FROM gear WHERE gearCatalogState <> 'approved')
            OR EXISTS (SELECT 1 FROM manufacture WHERE manufactureState <> 'approved');
DROP TRIGGER m13_down_guard_refuse;
DROP TABLE m13_down_guard;

-- DROP COLUMN refuses a column that an index, trigger or table still names,
-- and a column that another column's CHECK reads must go after that column.
DROP TRIGGER trg_category_archive_update;
DROP TRIGGER trg_category_archive_insert;
DROP TRIGGER trg_gear_archive_update;
DROP TRIGGER trg_gear_archive_insert;
DROP TRIGGER trg_gear_review_round;
DROP TRIGGER trg_gear_contributed_name_frozen;
DROP TRIGGER trg_registration_gear_visible_update;
DROP TRIGGER trg_registration_gear_visible_insert;
DROP TABLE gear_contribution_closures;
DROP INDEX idx_gear_creator;
DROP INDEX idx_gear_catalog_state;

-- manufactureArchived first: its CHECK reads manufactureState. Archive flags
-- are discarded without a refusal: an archived entry exposes nothing.
ALTER TABLE manufacture DROP COLUMN manufactureArchived;
ALTER TABLE gear_category DROP COLUMN categoryArchived;
ALTER TABLE gear_top_category DROP COLUMN topCategoryArchived;
ALTER TABLE manufacture DROP COLUMN manufactureState;
ALTER TABLE manufacture DROP COLUMN manufactureCreatorUserId;

-- gearContributedName first: its CHECK reads the state and the round.
ALTER TABLE gear DROP COLUMN gearContributedName;
ALTER TABLE gear DROP COLUMN gearWeightSource;
ALTER TABLE gear DROP COLUMN gearCreatedAt;
ALTER TABLE gear DROP COLUMN gearStateChangedAt;
ALTER TABLE gear DROP COLUMN gearStateReason;
ALTER TABLE gear DROP COLUMN gearReviewRound;
ALTER TABLE gear DROP COLUMN gearCatalogState;
ALTER TABLE gear DROP COLUMN gearCreatorUserId;
