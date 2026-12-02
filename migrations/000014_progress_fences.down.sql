-- Drops the ordering fence rows of ADR-007. Targets and their values are not
-- touched; after the down, ticks and closes are last-decided-wins again.
DROP TABLE IF EXISTS loadout_place_close_fences;
DROP TABLE IF EXISTS loadout_item_tick_fences;
