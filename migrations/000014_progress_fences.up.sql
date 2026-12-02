-- Pack progress ordering fence (ADR-007, ARS-001 section 2.4).
-- One row per (target, browser client): the highest client_seq applied to the
-- target and the value it set. A target's rows go with it (ON DELETE CASCADE;
-- foreign keys are on through utils.SQLiteDSN). No existing table changes and
-- no row is needed: every target starts with no fence.
CREATE TABLE loadout_item_tick_fences (
    loadoutItemId INTEGER NOT NULL REFERENCES loadout_items(loadoutItemId) ON DELETE CASCADE,
    clientId      TEXT    NOT NULL CHECK (length(clientId) BETWEEN 16 AND 64),
    lastSeq       INTEGER NOT NULL CHECK (lastSeq > 0),
    lastValue     INTEGER NOT NULL CHECK (lastValue IN (0,1)),
    PRIMARY KEY (loadoutItemId, clientId)
) WITHOUT ROWID;

CREATE TABLE loadout_place_close_fences (
    placeId   INTEGER NOT NULL REFERENCES loadout_places(placeId) ON DELETE CASCADE,
    clientId  TEXT    NOT NULL CHECK (length(clientId) BETWEEN 16 AND 64),
    lastSeq   INTEGER NOT NULL CHECK (lastSeq > 0),
    lastValue INTEGER NOT NULL CHECK (lastValue IN (0,1)),
    PRIMARY KEY (placeId, clientId)
) WITHOUT ROWID;
