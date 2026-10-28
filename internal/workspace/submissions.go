package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"gometer/internal/sharedtest"
)

var (
	ErrQueueBusy           = errors.New("workspace execution slot is occupied")
	ErrQueueEmpty          = errors.New("submission queue is empty")
	ErrIdempotencyConflict = errors.New("idempotency key already identifies a different submission")
	ErrSubmissionInvalid   = errors.New("invalid submission; supply a saved test revision and an idempotency key")
	ErrQueueDisabled       = errors.New("new submissions are disabled until queue capacity is configured")
	ErrQueueFull           = errors.New("submission queue is full")
)

// SubmissionRequest identifies saved public input, never a browser-supplied actor
// or replacement workload. Its idempotency key is stored only as a scoped hash.
type SubmissionRequest struct {
	TestID         string
	Revision       int64
	IdempotencyKey string
}
type SubmissionMetadata struct {
	ID           string      `json:"id"`
	Sequence     int64       `json:"sequence"`
	TestID       string      `json:"test_id"`
	TestRevision int64       `json:"test_revision"`
	Name         string      `json:"name"`
	Submitter    Attribution `json:"submitter"`
	Status       string      `json:"status"`
	SubmittedAt  time.Time   `json:"submitted_at"`
	ClaimedAt    *time.Time  `json:"claimed_at,omitempty"`
}
type Submission struct {
	SubmissionMetadata
	Document sharedtest.Document `json:"document"`
}

const submissionColumns = `s.id,s.sequence,s.test_id,s.test_revision,s.name,s.submitted_by,a.display_name,s.status,s.submitted_at,s.claimed_at`
const submissionFrom = ` FROM gometer.test_submissions s JOIN gometer.actors a ON a.id=s.submitted_by `

func scanSubmission(row pgx.Row) (Submission, error) {
	var result Submission
	var raw []byte
	err := row.Scan(&result.ID, &result.Sequence, &result.TestID, &result.TestRevision, &result.Name, &result.Submitter.ID, &result.Submitter.Name, &result.Status, &result.SubmittedAt, &result.ClaimedAt, &raw)
	if err == pgx.ErrNoRows {
		return Submission{}, ErrNotFound
	}
	if err != nil {
		return Submission{}, ErrUnavailable
	}
	if raw != nil {
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil {
			return Submission{}, ErrUnavailable
		}
		document, _, err := sharedtest.Parse(compact.Bytes())
		if err != nil {
			return Submission{}, ErrUnavailable
		}
		result.Document = document
	}
	return result, nil
}
func getSubmission(ctx context.Context, tx pgx.Tx, wid, id string) (Submission, error) {
	return scanSubmission(tx.QueryRow(ctx, `SELECT `+submissionColumns+`,s.document`+submissionFrom+` WHERE s.workspace_id=$1 AND s.id=$2`, wid, id))
}
func validSubmissionRequest(input SubmissionRequest) bool {
	if !ValidID(input.TestID) || input.Revision < 1 || len(input.IdempotencyKey) < 1 || len(input.IdempotencyKey) > 128 {
		return false
	}
	for _, c := range input.IdempotencyKey {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// SubmitTest freezes a saved document and its worker order. maxQueued is trusted
// service configuration, not request input. Zero disables new admissions.
func (d *Database) SubmitTest(ctx context.Context, wid, actorID string, input SubmissionRequest, maxQueued int) (Submission, bool, error) {
	if !validSubmissionRequest(input) || maxQueued < 0 || int64(maxQueued) > 2147483647 {
		return Submission{}, false, ErrSubmissionInvalid
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return Submission{}, false, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if _, err = require(ctx, tx, wid, actorID, true); err != nil {
		return Submission{}, false, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(input.IdempotencyKey)))
	existing, lookupErr := scanSubmission(tx.QueryRow(ctx, `SELECT `+submissionColumns+`,s.document`+submissionFrom+` WHERE s.workspace_id=$1 AND s.submitted_by=$2 AND s.idempotency_hash=$3`, wid, actorID, hash))
	if lookupErr == nil {
		if existing.TestID != input.TestID || existing.TestRevision != input.Revision {
			return Submission{}, false, ErrIdempotencyConflict
		}
		if tx.Commit(ctx) != nil {
			return Submission{}, false, ErrUnavailable
		}
		return existing, false, nil
	}
	if !errors.Is(lookupErr, ErrNotFound) {
		return Submission{}, false, lookupErr
	}
	if maxQueued == 0 {
		return Submission{}, false, ErrQueueDisabled
	}
	saved, err := getSharedDefinition(ctx, tx, wid, input.TestID)
	if err != nil {
		return Submission{}, false, err
	}
	if saved.Revision != input.Revision {
		return Submission{}, false, ErrConflict
	}
	if err = validateBindings(ctx, tx, wid, saved.Document); err != nil {
		return Submission{}, false, err
	}
	var count int
	if tx.QueryRow(ctx, `SELECT count(*) FROM gometer.test_submissions WHERE workspace_id=$1 AND status='queued'`, wid).Scan(&count) != nil {
		return Submission{}, false, ErrUnavailable
	}
	if count >= maxQueued {
		return Submission{}, false, ErrQueueFull
	}
	id, err := NewID()
	if err != nil {
		return Submission{}, false, ErrUnavailable
	}
	var sequence int64
	if tx.QueryRow(ctx, `UPDATE gometer.workspaces SET submission_sequence=submission_sequence+1 WHERE id=$1 RETURNING submission_sequence`, wid).Scan(&sequence) != nil {
		return Submission{}, false, ErrUnavailable
	}
	document, err := json.Marshal(saved.Document)
	if err != nil {
		return Submission{}, false, ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO gometer.test_submissions(workspace_id,id,sequence,test_id,test_revision,name,document,submitted_by,idempotency_hash) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, wid, id, sequence, saved.ID, saved.Revision, saved.Name, json.RawMessage(document), actorID, hash)
	if err != nil {
		return Submission{}, false, ErrUnavailable
	}
	result, err := getSubmission(ctx, tx, wid, id)
	if err != nil {
		return Submission{}, false, err
	}
	if audit(ctx, tx, wid, actorID, "submission.create", id, saved.Revision) != nil || tx.Commit(ctx) != nil {
		return Submission{}, false, ErrUnavailable
	}
	return result, true, nil
}
func (d *Database) Submission(ctx context.Context, wid, actorID, id string) (Submission, error) {
	if !ValidID(id) {
		return Submission{}, ErrNotFound
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return Submission{}, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if _, err = require(ctx, tx, wid, actorID, false); err != nil {
		return Submission{}, err
	}
	result, err := getSubmission(ctx, tx, wid, id)
	if err != nil {
		return Submission{}, err
	}
	if tx.Commit(ctx) != nil {
		return Submission{}, ErrUnavailable
	}
	return result, nil
}

// ListSubmissions is a bounded metadata page in FIFO order. The caller uses the
// last returned sequence as after; documents are selected only by Submission.
func (d *Database) ListSubmissions(ctx context.Context, wid, actorID string, after int64) ([]SubmissionMetadata, error) {
	if after < 0 {
		return nil, ErrSubmissionInvalid
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if _, err = require(ctx, tx, wid, actorID, false); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT `+submissionColumns+`,NULL::jsonb`+submissionFrom+` WHERE s.workspace_id=$1 AND s.sequence>$2 ORDER BY s.sequence LIMIT 100`, wid, after)
	if err != nil {
		return nil, ErrUnavailable
	}
	result := []SubmissionMetadata{}
	for rows.Next() {
		submission, err := scanSubmission(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		result = append(result, submission.SubmissionMetadata)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || tx.Commit(ctx) != nil {
		return nil, ErrUnavailable
	}
	return result, nil
}

// ClaimNextSubmission reserves the FIFO head without executing it. Both the
// claimant and submitter must still be operators/admins, and references must
// remain current. An ineligible head is not silently skipped. A persisted claim
// never expires or replays automatically; recovery/release belongs to executor
// integration, not a browser endpoint.
func (d *Database) ClaimNextSubmission(ctx context.Context, wid, actorID string) (Submission, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return Submission{}, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if _, err = require(ctx, tx, wid, actorID, true); err != nil {
		return Submission{}, err
	}
	var occupied bool
	if tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gometer.test_submissions WHERE workspace_id=$1 AND status='preparing')`, wid).Scan(&occupied) != nil {
		return Submission{}, ErrUnavailable
	}
	if occupied {
		return Submission{}, ErrQueueBusy
	}
	next, err := scanSubmission(tx.QueryRow(ctx, `SELECT `+submissionColumns+`,s.document`+submissionFrom+` WHERE s.workspace_id=$1 AND s.status='queued' ORDER BY s.sequence LIMIT 1`, wid))
	if errors.Is(err, ErrNotFound) {
		return Submission{}, ErrQueueEmpty
	}
	if err != nil {
		return Submission{}, err
	}
	if _, err = require(ctx, tx, wid, next.Submitter.ID, true); err != nil {
		return Submission{}, err
	}
	if err = validateBindings(ctx, tx, wid, next.Document); err != nil {
		return Submission{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE gometer.test_submissions SET status='preparing',claimed_at=clock_timestamp(),claimed_by=$3 WHERE workspace_id=$1 AND id=$2 AND status='queued'`, wid, next.ID, actorID); err != nil {
		return Submission{}, ErrUnavailable
	}
	claimed, err := getSubmission(ctx, tx, wid, next.ID)
	if err != nil {
		return Submission{}, err
	}
	if audit(ctx, tx, wid, actorID, "submission.claim", next.ID, next.TestRevision) != nil || tx.Commit(ctx) != nil {
		return Submission{}, ErrUnavailable
	}
	return claimed, nil
}
