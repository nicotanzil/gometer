package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresSubmissionFreezesRevisionAndSurvivesReconnect(t *testing.T) {
	db := fixture(t)
	ctx := context.Background()
	wid, admin, operator, viewer := setupMembers(t, db)
	ref, err := db.CreateSecretReference(ctx, wid, admin, "Credential", "PRIVATE_SOURCE")
	if err != nil {
		t.Fatal(err)
	}
	original := strings.Replace(string(sharedJSON(ref)), `"headers":`, `"mode":"rate","rate":1,"duration":"1s","workers":["https://worker-b.example:8801","https://worker-a.example:8801"],"headers":`, 1)
	saved, err := db.CreateSharedDefinition(ctx, wid, operator, []byte(original))
	if err != nil {
		t.Fatal(err)
	}
	submitted, created, err := db.SubmitTest(ctx, wid, operator, SubmissionRequest{TestID: saved.ID, Revision: 1, IdempotencyKey: "first-submission"}, 2)
	if err != nil || !created {
		t.Fatalf("submit: created=%v err=%v", created, err)
	}
	if submitted.ID == saved.ID || submitted.Sequence != 1 || submitted.Status != "queued" || submitted.Submitter.ID != operator || submitted.TestRevision != 1 || submitted.ClaimedAt != nil {
		t.Fatalf("submission identity: %+v", submitted.SubmissionMetadata)
	}
	updated := strings.Replace(original, "Shared checkout", "Changed after submission", 1)
	updated = strings.Replace(updated, "worker-b.example", "replacement-worker.example", 1)
	if _, err = db.UpdateSharedDefinition(ctx, wid, admin, saved.ID, 1, []byte(updated)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.UpdateSecretReference(ctx, wid, admin, ref.ID, 1, ref.Name, "NEW_PRIVATE_SOURCE", true); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, os.Getenv("GOMETER_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Submission(ctx, wid, viewer, submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	var public struct {
		Name    string   `json:"name"`
		Workers []string `json:"workers"`
	}
	if json.Unmarshal(got.Document.PublicConfig, &public) != nil || public.Name != "Shared checkout" || len(public.Workers) != 2 || public.Workers[0] != "https://worker-b.example:8801" || public.Workers[1] != "https://worker-a.example:8801" {
		t.Fatal("later definition edit changed frozen submission or worker order")
	}
	if len(got.Document.SecretBindings) != 1 || got.Document.SecretBindings[0].Revision != 1 {
		t.Fatal("reference edit retargeted a submission")
	}
	list, err := reopened.ListSubmissions(ctx, wid, viewer, 0)
	if err != nil || len(list) != 1 || list[0].ID != submitted.ID {
		t.Fatalf("durable list: %v", err)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), "worker-b.example") || strings.Contains(string(raw), "public_config") {
		t.Fatal("queue metadata selected a workload document")
	}
	raw, _ = json.Marshal(got)
	for _, private := range []string{"PRIVATE_SOURCE", "NEW_PRIVATE_SOURCE", "first-submission"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("submission disclosed private source or idempotency key")
		}
	}
}

func TestPostgresSubmissionRetriesAreScopedAndCapacityBounded(t *testing.T) {
	db := fixture(t)
	ctx := context.Background()
	wid, admin, operator, _ := setupMembers(t, db)
	saved, err := db.CreateSharedDefinition(ctx, wid, operator, []byte(`{"schema_version":1,"public_config":{"name":"Queued test","url":"https://target.example"},"secret_bindings":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	input := SubmissionRequest{TestID: saved.ID, Revision: 1, IdempotencyKey: "retry-key"}
	first, _, err := db.SubmitTest(ctx, wid, operator, input, 2)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, os.Getenv("GOMETER_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	retry, created, err := other.SubmitTest(ctx, wid, operator, input, 2)
	if err != nil || created || retry.ID != first.ID {
		t.Fatalf("idempotent retry: created=%v err=%v", created, err)
	}
	second, created, err := other.SubmitTest(ctx, wid, admin, input, 2)
	if err != nil || !created || second.ID == first.ID || second.Sequence != 2 {
		t.Fatalf("actor scope: %v", err)
	}
	if _, _, err = db.SubmitTest(ctx, wid, operator, SubmissionRequest{TestID: saved.ID, Revision: 1, IdempotencyKey: "over-capacity"}, 2); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("full queue: %v", err)
	}
	retry, created, err = other.SubmitTest(ctx, wid, operator, input, 0)
	if err != nil || created || retry.ID != first.ID {
		t.Fatalf("retry of admitted work while new admissions disabled: %v", err)
	}
	input.Revision = 2
	if _, _, err = db.SubmitTest(ctx, wid, operator, input, 2); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("key reused for different revision: %v", err)
	}
	input.Revision = 1
	if _, err = db.SetMember(ctx, wid, admin, Identity{"https://keycloak.example/realms/gometer", "operator-subject", "Operator"}, "viewer", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.SubmitTest(ctx, wid, operator, input, 2); !errors.Is(err, ErrForbidden) {
		t.Fatalf("downgraded actor retried write: %v", err)
	}
}

func TestPostgresSubmissionClaimsAreFIFOExclusiveAndDurable(t *testing.T) {
	db := fixture(t)
	ctx := context.Background()
	wid, admin, operator, viewer := setupMembers(t, db)
	saved, err := db.CreateSharedDefinition(ctx, wid, operator, []byte(`{"schema_version":1,"public_config":{"name":"FIFO test","url":"https://target.example"},"secret_bindings":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := db.SubmitTest(ctx, wid, operator, SubmissionRequest{saved.ID, 1, "first"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := db.SubmitTest(ctx, wid, admin, SubmissionRequest{saved.ID, 1, "second"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, os.Getenv("GOMETER_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	type outcome struct {
		value Submission
		err   error
	}
	outcomes := make(chan outcome, 2)
	for _, connection := range []*Database{db, other} {
		go func(d *Database) {
			result, err := d.ClaimNextSubmission(ctx, wid, admin)
			outcomes <- outcome{result, err}
		}(connection)
	}
	successes, busy := 0, 0
	for range 2 {
		result := <-outcomes
		if result.err == nil {
			successes++
			if result.value.ID != first.ID || result.value.Sequence != 1 || result.value.Status != "preparing" || result.value.ClaimedAt == nil || result.value.ClaimedAt.Before(result.value.SubmittedAt) {
				t.Fatal("claim did not take the FIFO head or preserve separate queue timestamps")
			}
		} else if errors.Is(result.err, ErrQueueBusy) {
			busy++
		} else {
			t.Fatal(result.err)
		}
	}
	if successes != 1 || busy != 1 {
		t.Fatalf("claims: success=%d busy=%d", successes, busy)
	}
	reopened, err := Open(ctx, os.Getenv("GOMETER_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err = reopened.ClaimNextSubmission(ctx, wid, admin); !errors.Is(err, ErrQueueBusy) {
		t.Fatalf("persisted slot was replayed/released on reconnect: %v", err)
	}
	list, err := reopened.ListSubmissions(ctx, wid, viewer, first.Sequence)
	if err != nil || len(list) != 1 || list[0].ID != second.ID || list[0].Status != "queued" {
		t.Fatal("later work was claimed or FIFO cursor changed")
	}
	if _, err = reopened.ClaimNextSubmission(ctx, wid, viewer); !errors.Is(err, ErrForbidden) {
		t.Fatal("viewer claimed execution slot")
	}
	// A busy workspace cannot block or reuse idempotency state in another one.
	otherWid, _ := NewID()
	sameAdmin, err := db.Bootstrap(ctx, otherWid, "Independent workspace", Identity{"https://keycloak.example/realms/gometer", "admin-subject", "Administrator"})
	if err != nil || sameAdmin != admin {
		t.Fatal("shared-actor fixture failed")
	}
	otherTest, err := db.CreateSharedDefinition(ctx, otherWid, admin, []byte(`{"schema_version":1,"public_config":{"name":"Independent","url":"https://target.example"},"secret_bindings":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	otherSubmission, _, err := db.SubmitTest(ctx, otherWid, admin, SubmissionRequest{otherTest.ID, 1, "second"}, 1)
	if err != nil || otherSubmission.Sequence != 1 {
		t.Fatal("idempotency/FIFO state crossed workspaces")
	}
	if _, err = db.ClaimNextSubmission(ctx, otherWid, admin); err != nil {
		t.Fatal("one workspace occupied another workspace's slot:", err)
	}
}

func TestPostgresSubmissionAdmissionRacesEnqueueOnce(t *testing.T) {
	db := fixture(t)
	ctx := context.Background()
	wid, admin, operator, viewer := setupMembers(t, db)
	saved, err := db.CreateSharedDefinition(ctx, wid, operator, []byte(`{"schema_version":1,"public_config":{"name":"Race test","url":"https://target.example"},"secret_bindings":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, os.Getenv("GOMETER_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	input := SubmissionRequest{saved.ID, 1, "concurrent-retry"}
	type outcome struct {
		value   Submission
		created bool
		err     error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for _, connection := range []*Database{db, other} {
		go func(d *Database) {
			<-start
			v, c, e := d.SubmitTest(ctx, wid, operator, input, 1)
			results <- outcome{v, c, e}
		}(connection)
	}
	close(start)
	created := 0
	id := ""
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.created {
			created++
		}
		if id != "" && id != r.value.ID {
			t.Fatal("retry race created two submissions")
		}
		id = r.value.ID
	}
	if created != 1 {
		t.Fatalf("new records=%d", created)
	}
	// A second race at a different idempotency key cannot exceed capacity.
	for _, connection := range []*Database{db, other} {
		go func(d *Database) {
			_, _, err := d.SubmitTest(ctx, wid, admin, SubmissionRequest{saved.ID, 1, "different"}, 1)
			results <- outcome{err: err}
		}(connection)
	}
	for range 2 {
		if !errors.Is((<-results).err, ErrQueueFull) {
			t.Fatal("queue admission exceeded its configured bound")
		}
	}
	legacy, err := db.CreateDefinition(ctx, wid, admin, definitionJSON)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.SubmitTest(ctx, wid, admin, SubmissionRequest{legacy.ID, 1, "legacy"}, 2); !errors.Is(err, ErrNotFound) {
		t.Fatal("private legacy configuration was submitted")
	}
	otherWid, _ := NewID()
	otherAdmin, err := db.Bootstrap(ctx, otherWid, "Other", Identity{"https://keycloak.example/realms/gometer", "other-admin", "Other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Submission(ctx, otherWid, otherAdmin, id); !errors.Is(err, ErrNotFound) {
		t.Fatal("foreign submission was readable")
	}
	if _, err = db.ListSubmissions(ctx, otherWid, viewer, 0); !errors.Is(err, ErrForbidden) {
		t.Fatal("nonmember listed queue")
	}
}

func TestPostgresSubmissionAuditFailureRollsBackAdmissionAndSlot(t *testing.T) {
	db := fixture(t)
	ctx := context.Background()
	wid, admin, _, _ := setupMembers(t, db)
	saved, err := db.CreateSharedDefinition(ctx, wid, admin, []byte(`{"schema_version":1,"public_config":{"name":"Audit test","url":"https://target.example"},"secret_bindings":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.pool.Exec(ctx, `CREATE FUNCTION gometer.reject_submission_audit() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'PRIVATE_DATABASE_ERROR';END$$; CREATE TRIGGER reject_submission_audit BEFORE INSERT ON gometer.audit_events FOR EACH ROW WHEN (NEW.action='submission.create') EXECUTE FUNCTION gometer.reject_submission_audit()`); err != nil {
		t.Fatal(err)
	}
	input := SubmissionRequest{saved.ID, 1, "audit-retry"}
	if _, _, err = db.SubmitTest(ctx, wid, admin, input, 1); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "PRIVATE_DATABASE_ERROR") {
		t.Fatalf("failed audit: %v", err)
	}
	list, err := db.ListSubmissions(ctx, wid, admin, 0)
	if err != nil || len(list) != 0 {
		t.Fatal("failed admission published a record")
	}
	if _, err = db.pool.Exec(ctx, `DROP TRIGGER reject_submission_audit ON gometer.audit_events`); err != nil {
		t.Fatal(err)
	}
	savedSubmission, created, err := db.SubmitTest(ctx, wid, admin, input, 1)
	if err != nil || !created || savedSubmission.Sequence != 1 {
		t.Fatal("failed admission consumed FIFO/idempotency state")
	}
	if _, err = db.pool.Exec(ctx, `CREATE TRIGGER reject_submission_audit BEFORE INSERT ON gometer.audit_events FOR EACH ROW WHEN (NEW.action='submission.claim') EXECUTE FUNCTION gometer.reject_submission_audit()`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ClaimNextSubmission(ctx, wid, admin); !errors.Is(err, ErrUnavailable) {
		t.Fatal("slot claimed without audit")
	}
	got, err := db.Submission(ctx, wid, admin, savedSubmission.ID)
	if err != nil || got.Status != "queued" || got.ClaimedAt != nil {
		t.Fatal("failed claim consumed a slot")
	}
	if _, err = db.pool.Exec(ctx, `DROP TRIGGER reject_submission_audit ON gometer.audit_events`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ClaimNextSubmission(ctx, wid, admin); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresSubmissionClaimRechecksCurrentPermissionAndReference(t *testing.T) {
	for _, scenario := range []string{"submitter-demoted", "reference-disabled", "reference-changed"} {
		t.Run(scenario, func(t *testing.T) {
			db := fixture(t)
			ctx := context.Background()
			wid, admin, operator, viewer := setupMembers(t, db)
			ref, err := db.CreateSecretReference(ctx, wid, admin, "Credential", "PRIVATE_SOURCE")
			if err != nil {
				t.Fatal(err)
			}
			saved, err := db.CreateSharedDefinition(ctx, wid, operator, sharedJSON(ref))
			if err != nil {
				t.Fatal(err)
			}
			first, _, err := db.SubmitTest(ctx, wid, operator, SubmissionRequest{saved.ID, 1, "head"}, 2)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = db.SubmitTest(ctx, wid, admin, SubmissionRequest{saved.ID, 1, "tail"}, 2); err != nil {
				t.Fatal(err)
			}
			want := ErrForbidden
			switch scenario {
			case "submitter-demoted":
				_, err = db.SetMember(ctx, wid, admin, Identity{"https://keycloak.example/realms/gometer", "operator-subject", "Operator"}, "viewer", true)
			case "reference-disabled":
				_, err = db.UpdateSecretReference(ctx, wid, admin, ref.ID, 1, ref.Name, "", false)
			case "reference-changed":
				_, err = db.UpdateSecretReference(ctx, wid, admin, ref.ID, 1, ref.Name, "REPLACEMENT_SOURCE", true)
				want = ErrConflict
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.ClaimNextSubmission(ctx, wid, admin); !errors.Is(err, want) {
				t.Fatalf("claim ignored current policy: %v", err)
			}
			list, err := db.ListSubmissions(ctx, wid, viewer, 0)
			if err != nil || len(list) != 2 || list[0].ID != first.ID || list[0].Status != "queued" || list[1].Status != "queued" {
				t.Fatal("ineligible FIFO head was skipped or silently claimed")
			}
		})
	}
}

// Restore a pre-submission schema only inside a guarded test database. Migration
// behavior is observed through Check/Migrate and the normal repository methods.
func removeSubmissionMigration(t *testing.T, db *Database) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `DROP TABLE gometer.test_submissions; ALTER TABLE gometer.workspaces DROP COLUMN submission_sequence; DELETE FROM gometer.schema_migrations WHERE version=6`); err != nil {
		t.Fatal(err)
	}
}
func TestPostgresSubmissionMigrationPreservesAuthoringAndRollsBack(t *testing.T) {
	db := fixture(t)
	ctx := context.Background()
	wid, admin, operator, _ := setupMembers(t, db)
	ref, err := db.CreateSecretReference(ctx, wid, admin, "Credential", "PRIVATE_SOURCE")
	if err != nil {
		t.Fatal(err)
	}
	raw := sharedJSON(ref)
	saved, err := db.CreateSharedDefinition(ctx, wid, operator, raw)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := db.SaveDraft(ctx, wid, operator, "", 0, &DefinitionSource{saved.ID, 1}, raw)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := db.NewSession(ctx, wid, "https://keycloak.example/realms/gometer", "admin-subject", time.Now().Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	removeSubmissionMigration(t, db)
	if err = db.Check(ctx); !errors.Is(err, ErrSchema) {
		t.Fatal("old schema accepted without migration")
	}
	// Force a failure after the migration starts; it must not partially advance.
	if _, err = db.pool.Exec(ctx, `CREATE TABLE gometer.test_submissions(fixture integer)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Migrate(ctx); err == nil {
		t.Fatal("broken migration committed")
	}
	if _, err = db.pool.Exec(ctx, `DROP TABLE gometer.test_submissions`); err != nil {
		t.Fatal(err)
	}
	if err = db.Migrate(ctx); err != nil {
		t.Fatal("failed migration left partial schema:", err)
	}
	if err = db.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = db.SharedDefinition(ctx, wid, operator, saved.ID); err != nil {
		t.Fatal("migration lost shared test")
	}
	if _, err = db.Draft(ctx, wid, operator, draft.ID); err != nil {
		t.Fatal("migration lost private draft")
	}
	if _, err = db.ResolveSession(ctx, wid, token); err != nil {
		t.Fatal("migration lost durable session")
	}
	if _, _, err = db.SubmitTest(ctx, wid, operator, SubmissionRequest{saved.ID, 1, "after-upgrade"}, 1); err != nil {
		t.Fatal(err)
	}
}
