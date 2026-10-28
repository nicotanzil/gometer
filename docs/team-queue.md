# Durable team submissions

[Documentation](README.md) · [Team setup](team-workspace.md) · [Shared tests](shared-tests.md)

Status: current source after v0.9.0; not included in the published v0.9.0 downloads.
This milestone stores immutable submissions and provides a transactional execution
slot for the future executor. It does not run workloads, resolve secrets or add a
Queue screen. Personal dashboard and CLI execution remain independent.

## Enable admission explicitly

Apply migration 006 with the new binary before starting the team service:

```sh
./bin/gometer workspace migrate
./bin/gometer workspace check
```

Supply the existing PostgreSQL, workspace and OIDC settings, plus an explicit
capacity if you want to store submissions:

```sh
GOMETER_TEAM_QUEUE_CAPACITY=20 ./bin/gometer workspace serve
```

The value is an operator choice, not a recommended workload limit. Omission or
`0` disables new admissions. `-queue-capacity` overrides the environment value.
Negative, empty, non-integer and out-of-range values are rejected without echoing
the supplied value. A positive value may be at most 2147483647.

Capacity counts waiting (`queued`) submissions, excluding the single claimed
slot. Configure the same value on every instance serving a workspace and restart
after changing it. Browsers cannot supply or change capacity. Lowering it does
not delete existing work. Retries of an already accepted submission remain
available to authorized operators even when capacity is full or disabled.

There is no executor or cancellation API in this milestone, so admitted work will
remain queued. Admission stays disabled by default for that reason.

## Submit a saved revision

Operators and administrators may submit an explicitly shared saved test. Viewers
may read public submissions but cannot create them. Raw legacy definitions,
private drafts and setup-enabled configurations cannot be submitted. The shared
document parser rejects non-null `setup` until team credential paths and executor
support are implemented. Saving a test does not submit it.

| Route | Contract |
| --- | --- |
| `POST /api/submissions` | JSON `test_id` and `revision`, plus one `Idempotency-Key` header; creates a frozen submission |
| `GET /api/submissions` | Up to 100 metadata records in ascending workspace sequence; no workload documents |
| `GET /api/submissions?after=42` | The next metadata page after sequence 42; use the last returned sequence for the next page |
| `GET /api/submissions/{id}` | Metadata and the frozen public document, including reference IDs and revisions |

Use the signed-in service's secure cookie, exact origin and `X-Gometer-CSRF` for
POST, as with the [shared Tests API](shared-tests.md). The actor and workspace
come from the session and configured service; JSON actor/workspace overrides and
unknown query parameters are rejected. These routes are not mounted on `gometer ui`.

Example request body, using an actual saved test ID and its revision:

```json
{"test_id":"0123456789abcdef0123456789abcdef","revision":1}
```

Choose a fresh idempotency key for each intended new submission and retain it
while retrying that same request. Keys accept 1–128 ASCII letters, digits,
underscores or hyphens; a UUID is suitable. The database retains only the hash,
scoped to actor and workspace, and never returns the key.

- A new submission returns **201** and `Location: /api/submissions/{id}`.
- A retry with the same actor, workspace, key, test ID and revision returns the
  original submission with **200**. It does not enqueue again, reread a newer
  definition or silently refresh references.
- Reusing a key for another test/revision returns **409**. A new key with a stale
  saved revision also fails; reload and explicitly review the changed test.
- A full queue returns **409** for new submissions. Disabled admission returns
  **503**. Neither case alters existing records.
- Invalid or oversized input returns **400**; unsupported media returns **415**.
  Missing sign-in returns **401**; role and request-verification failures return
  **403**. Database failures return a generic **503**, without private SQL details.

The frozen document includes public configuration, its ordered worker origins,
managed-reference IDs/revisions, saved test identity/revision and submitting actor.
Later library or worker-selection edits cannot rewrite it. Source file keys and
resolved credentials are never selected. Public fields remain visible to enabled
workspace members under the approved [classification policy](shared-tests.md).

## The execution slot

The repository's `ClaimNextSubmission` operation is for trusted future executor
integration. It has no browser, HTTP or CLI claim endpoint. It:

1. Locks the workspace transactionally and checks the current claimant's role.
2. Refuses to claim if a persisted `preparing` submission already occupies the slot.
3. Selects the lowest queued sequence, then rechecks the submitter's current role
   and every pinned reference's current enabled state and revision.
4. Moves that submission to `preparing`, records a separate claim timestamp, and
   commits its metadata-only audit event atomically.

A database uniqueness constraint also prevents two occupied slots in one
workspace. Different workspaces have independent sequences, idempotency scope
and slots. A claim reserves intent only; it does not start the HTTP engine.
`submitted_at` and `claimed_at` describe queue time, not workload latency or duration.

A revoked submitter or changed/disabled reference at the FIFO head blocks the
claim. The operation does not skip ahead, retarget a reference or change the
snapshot. A persisted claim remains occupied after reconnection/restart; there
is no timeout, automatic replay, slot reset or recovery override. Executor state
transitions, cancellation, result persistence and recovery decisions belong to
the following milestones. Do not edit database rows as a recovery procedure.

## Verification and limits

`make check build` runs source checks, race-enabled Go tests and executable builds.
`make test-workspace` uses a disposable PostgreSQL fixture and real authenticated
HTTP requests. Queue coverage includes frozen revisions/worker order, concurrent
idempotent admission, configured capacity, independent workspace slots, FIFO
claim races, reconnects, role/reference changes, audit rollback, migration failure
rollback and preservation of shared tests, private drafts and sessions. A counted
local target confirms that the submission API sends no workload traffic.

These checks do not establish an executor, execution-time secret concealment,
company Keycloak/LDAP acceptance or Kubernetes deployment. See the
[delivery plan](plans/team-workspace.md) for the remaining work.
