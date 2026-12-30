package endpoints

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/Sea-Shell/gogear-api/pkg/models"
)

// The progress ordering fence of the tick and close routes (ADR-007, ARS-001
// section 4 "Progress ordering fence"). A request may carry client_id and
// client_seq. Per target (item or place) and per client_id the API keeps the
// highest client_seq it applied and the value it set, and decides in the same
// write transaction as the change:
//
//   - no row, or a higher client_seq: apply and record;
//   - the same client_seq and value: change nothing, answer as applied;
//   - a lower client_seq, or the same one with another value: change nothing
//     and refuse with 409 (supersededError).
//
// A request without the pair never reads or writes a fence row, so every other
// client, device and request keeps last-decided-wins (BR-025 AC-7). An
// unexpected failure of a fenced request is 500 (see fenceFailure).

// Fenced body format 2 (ADR-007 addendum, ARS-001 section 4). A body with a
// "value" key carries the target value there instead of under "ticked" /
// "closed", and must carry the fence pair: {"value": true, "client_id": ...,
// "client_seq": ...}. Every build without format 2 requires "ticked" / "closed"
// and answers 400 before it writes, so a format 2 request is either ordered by
// the fence or not applied at all. It uses the same fence tables, row,
// comparison and upsert as format 1, so no migration, and a format 1 and a
// format 2 request of one client_id are ordered together by client_seq.
// A format 2 request is never applied without the fence: if the fence cannot
// run (for example its tables are missing) it fails with 500 and writes nothing.

// progressFenceVersion is the value of "progress_fence" in the /full read: this
// build enforces the fence described above on both routes. It keeps this
// meaning (format 1); format 2 is advertised by progressFenceFormats.
const progressFenceVersion = 1

// progressFenceFormats returns the value of "progress_fence_formats" in the
// /full read: the fenced body formats this build accepts, ascending. A fresh
// slice is returned each time so that no response shares memory with another.
func progressFenceFormats() []int { return []int{1, 2} }

// maxClientSeq is 2^53-1, the largest integer a browser number holds exactly.
const maxClientSeq = 1<<53 - 1

var (
	clientIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	clientSeqPattern = regexp.MustCompile(`^[1-9][0-9]{0,15}$`)
)

// progressFence is a validated client_id and client_seq pair.
type progressFence struct {
	clientID string
	seq      int64
}

// progressFenceFields are the optional fence fields of a tick or close body.
// They are kept raw so that an absent field and a JSON null are told apart.
type progressFenceFields struct {
	ClientID  json.RawMessage `json:"client_id"`
	ClientSeq json.RawMessage `json:"client_seq"`
	// Value is the target value of a format 2 body. Like the route's own key it
	// is matched case-insensitively by encoding/json, and a JSON null is kept
	// (not nil) so that a present key is told from an absent one.
	Value json.RawMessage `json:"value"`
}

// tickedKeyPresent and closedKeyPresent report whether the body has a key that
// encoding/json matches to the route's own field (Ticked / Closed): any case,
// and a JSON null counts as present. This is exactly the set of keys an older
// build reads as the value, so format 2 refuses all of them (a body that older
// builds could apply must never reach the fence-free path). A body that cannot
// be decoded is reported as present, which refuses it.
func tickedKeyPresent(data []byte) bool {
	var p struct {
		Key json.RawMessage `json:"ticked"`
	}
	return json.Unmarshal(data, &p) != nil || p.Key != nil
}

func closedKeyPresent(data []byte) bool {
	var p struct {
		Key json.RawMessage `json:"closed"`
	}
	return json.Unmarshal(data, &p) != nil || p.Key != nil
}

// resolve returns the value and fence of a tick or close body. key is the
// route's own key ("ticked" or "closed"), legacy its decoded value (nil when
// absent), and legacyKeyPresent whether any case variant of it, null included,
// is in the body (only read when f.Value is present).
//
// Without "value" (unfenced, or format 1) the order and the messages are those
// of v4.15.3. With "value" (format 2) the body is refused with 400 unless it
// has no case variant of key, a boolean value and a valid fence pair; it never
// returns a nil fence, so a format 2 request is always applied through the fence.
func (f progressFenceFields) resolve(key string, legacy *bool, legacyKeyPresent bool) (bool, *progressFence, error) {
	if f.Value == nil {
		if legacy == nil {
			return false, nil, badRequest(key + " (true or false) is required")
		}
		fence, err := f.parse()
		return *legacy, fence, err
	}
	if legacyKeyPresent {
		return false, nil, badRequest("value replaces " + key + ": send one of them, not both")
	}
	var value *bool
	if err := json.Unmarshal(f.Value, &value); err != nil || value == nil {
		return false, nil, badRequest("value must be true or false")
	}
	fence, err := f.parse()
	if err != nil {
		return false, nil, err
	}
	if fence == nil {
		return false, nil, badRequest("value requires client_id and client_seq")
	}
	return *value, fence, nil
}

// parse returns nil for an unfenced request (both fields absent) and a 400
// refusal for exactly one field, a null, or an invalid value. client_seq must
// be written as a plain integer: a fraction, an exponent, a string, zero, a
// negative number or one above 2^53-1 is invalid.
func (f progressFenceFields) parse() (*progressFence, error) {
	if f.ClientID == nil && f.ClientSeq == nil {
		return nil, nil
	}
	if f.ClientID == nil || f.ClientSeq == nil {
		return nil, badRequest("client_id and client_seq must be sent together")
	}
	var id string
	if err := json.Unmarshal(f.ClientID, &id); err != nil || !clientIDPattern.MatchString(id) {
		return nil, badRequest("client_id must be a string of 16 to 64 letters, digits, '-' or '_'")
	}
	seq, err := strconv.ParseInt(string(f.ClientSeq), 10, 64)
	if err != nil || !clientSeqPattern.Match(f.ClientSeq) || seq > maxClientSeq {
		return nil, badRequest("client_seq must be an integer from 1 to 9007199254740991")
	}
	return &progressFence{clientID: id, seq: seq}, nil
}

// echo is the client_seq of a response: nil for an unfenced request, so its
// response bytes stay as they were before the fence.
func (f *progressFence) echo() *int64 {
	if f == nil {
		return nil
	}
	return &f.seq
}

// supersededError is the refusal of a fenced request by the fence. It travels
// out of the transaction like any refusal (so the transaction rolls back) and
// is answered with the 409 body of models.LoadoutProgressSuperseded. It is the
// only way a fenced request is answered 409: ordering, nothing else.
type supersededError struct{ appliedSeq int64 }

func (e *supersededError) Error() string { return "superseded by a newer request of the same client" }

// fenceFailure wraps an unexpected failure of a fenced request (the fence read,
// the target write, the fence upsert). The routes' own mapping of database
// errors (a trigger refusal or a unique violation is 409) is for the unfenced
// path; for a fenced request every such failure is 500 with both writes rolled
// back, so that 409 keeps one meaning for the client (ARS-002 section 2).
type fenceFailure struct{ err error }

func (e *fenceFailure) Error() string { return "fenced progress write failed: " + e.err.Error() }
func (e *fenceFailure) Unwrap() error { return e.err }

// unexpected wraps err as a fenceFailure unless it is nil or a deterministic
// refusal decided inside the transaction (*opError: 404, 400).
func unexpected(err error) error {
	var oe *opError
	if err == nil || errors.As(err, &oe) {
		return err
	}
	return &fenceFailure{err}
}

// fenceTable names one fence table and the column that references its target.
// Both are constants of this package, never request input.
type fenceTable struct{ table, targetColumn string }

var (
	itemTickFence   = fenceTable{"loadout_item_tick_fences", "loadoutItemId"}
	placeCloseFence = fenceTable{"loadout_place_close_fences", "placeId"}
)

// apply runs write (the change of the target) when the fence allows it and
// records the fence, all on tx, the caller's write transaction. A nil fence
// runs write and touches no fence row. A refusal returns *supersededError
// before write runs; an exact repeat returns nil without running write. Any
// error rolls the whole transaction back, so the fence row and the target
// change commit together or not at all.
func (t fenceTable) apply(ctx context.Context, tx *sql.Tx, targetID int64, f *progressFence, value bool, write func() error) error {
	if f == nil {
		return write()
	}
	var lastSeq int64
	var lastValue bool
	err := tx.QueryRowContext(ctx,
		`SELECT lastSeq, lastValue FROM `+t.table+` WHERE `+t.targetColumn+` = ? AND clientId = ?`,
		targetID, f.clientID).Scan(&lastSeq, &lastValue)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// First fenced request of this client for this target.
	case err != nil:
		return unexpected(err)
	case f.seq < lastSeq || (f.seq == lastSeq && value != lastValue):
		return &supersededError{appliedSeq: lastSeq}
	case f.seq == lastSeq:
		return nil // exact repeat: already applied, write nothing
	}
	if err := write(); err != nil {
		return unexpected(err)
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO `+t.table+` (`+t.targetColumn+`, clientId, lastSeq, lastValue) VALUES (?, ?, ?, ?)
		 ON CONFLICT(`+t.targetColumn+`, clientId) DO UPDATE SET lastSeq = excluded.lastSeq, lastValue = excluded.lastValue`,
		targetID, f.clientID, f.seq, value)
	return unexpected(err)
}

// respondFenced answers the two outcomes only a fenced request has: *supersededError
// with a compact 409 body (ARS-001 section 4) whose AppliedClientSeq it fills
// in, and *fenceFailure with a logged 500 and the generic body. It reports
// whether it answered; anything else is left to the route's own mapping.
func respondFenced(c *gin.Context, log interface{ Errorf(string, ...any) }, err error, body models.LoadoutProgressSuperseded) bool {
	var sup *supersededError
	var ff *fenceFailure
	switch {
	case errors.As(err, &sup):
		body.Error = "superseded"
		body.AppliedClientSeq = sup.appliedSeq
		c.JSON(http.StatusConflict, body)
	case errors.As(err, &ff):
		log.Errorf("fenced progress write failed: %v", ff.err)
		c.IndentedJSON(http.StatusInternalServerError, models.Error{Error: "internal error"})
	default:
		return false
	}
	return true
}
