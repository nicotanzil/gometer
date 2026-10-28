ALTER TABLE gometer.workspaces ADD COLUMN submission_sequence bigint NOT NULL DEFAULT 0 CHECK (submission_sequence >= 0);
CREATE TABLE gometer.test_submissions (
 workspace_id text NOT NULL REFERENCES gometer.workspaces(id),
 id text NOT NULL CHECK (id ~ '^[a-f0-9]{32}$'),
 sequence bigint NOT NULL CHECK (sequence > 0),
 test_id text NOT NULL CHECK (test_id ~ '^[a-f0-9]{32}$'),
 test_revision bigint NOT NULL CHECK (test_revision > 0),
 name text NOT NULL,
 document jsonb NOT NULL CHECK (jsonb_typeof(document)='object'),
 submitted_by text NOT NULL REFERENCES gometer.actors(id),
 idempotency_hash text NOT NULL CHECK (idempotency_hash ~ '^[a-f0-9]{64}$'),
 status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','preparing')),
 submitted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 claimed_at timestamptz,
 claimed_by text REFERENCES gometer.actors(id),
 PRIMARY KEY(workspace_id,id),
 UNIQUE(workspace_id,sequence),
 UNIQUE(workspace_id,submitted_by,idempotency_hash),
 CHECK ((status='queued' AND claimed_at IS NULL AND claimed_by IS NULL) OR
        (status='preparing' AND claimed_at IS NOT NULL AND claimed_by IS NOT NULL))
);
CREATE INDEX test_submissions_fifo ON gometer.test_submissions(workspace_id,sequence) WHERE status='queued';
-- A persisted claim is the workspace slot. It has no automatic expiry or replay.
CREATE UNIQUE INDEX test_submissions_workspace_slot ON gometer.test_submissions(workspace_id) WHERE status='preparing';
