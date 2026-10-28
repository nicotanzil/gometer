package team

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gometer/internal/workspace"
)

func TestPostgresTeamSubmissionsAuthenticatePersistAndDoNotExecute(t *testing.T) {
	e := environment(t, 2)
	admin := e.signIn(t)
	operator, operatorID := e.memberSession(t, "operator", "Operator", "operator")
	viewer, _ := e.memberSession(t, "viewer", "Viewer", "viewer")
	var traffic atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { traffic.Add(1); w.WriteHeader(200) }))
	defer target.Close()
	response, data := e.apiRequest(t, "POST", "/api/tests", fmt.Sprintf(`{"schema_version":1,"public_config":{"name":"Submission API","url":%q},"secret_bindings":[]}`, target.URL), operator, nil)
	if response.StatusCode != 201 {
		t.Fatalf("saved test: %d %s", response.StatusCode, data)
	}
	var test workspace.SharedDefinition
	if json.Unmarshal(data, &test) != nil {
		t.Fatal("saved test response invalid")
	}
	input := fmt.Sprintf(`{"test_id":%q,"revision":1}`, test.ID)
	headers := map[string]string{"Idempotency-Key": "request-one"}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", input, nil, headers)
	if response.StatusCode != 401 {
		t.Fatal("anonymous submission accepted")
	}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", input, viewer, headers)
	if response.StatusCode != 403 {
		t.Fatal("viewer submitted workload")
	}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", input, operator, map[string]string{"Idempotency-Key": "request-one", "X-Gometer-CSRF": ""})
	if response.StatusCode != 403 {
		t.Fatal("unverified submission accepted")
	}
	response, data = e.apiRequest(t, "POST", "/api/submissions", input, operator, headers)
	if response.StatusCode != 201 {
		t.Fatalf("submit: %d %s", response.StatusCode, data)
	}
	var saved workspace.Submission
	if json.Unmarshal(data, &saved) != nil || saved.Submitter.ID != operatorID || saved.Status != "queued" {
		t.Fatal("submission lost actor/status")
	}
	location := response.Header.Get("Location")
	if location != "/api/submissions/"+saved.ID {
		t.Fatal("missing submission location")
	}
	response, data = e.apiRequest(t, "POST", "/api/submissions", input, operator, headers)
	var replay workspace.Submission
	if response.StatusCode != 200 || json.Unmarshal(data, &replay) != nil || replay.ID != saved.ID {
		t.Fatal("retry enqueued twice")
	}
	e.restart(t)
	response, data = e.apiRequest(t, "GET", location, "", viewer, nil)
	if response.StatusCode != 200 || !strings.Contains(string(data), saved.ID) {
		t.Fatal("submission/session did not survive HTTP service restart")
	}
	response, data = e.apiRequest(t, "GET", "/api/submissions", "", admin, nil)
	if response.StatusCode != 200 || strings.Contains(string(data), "public_config") || strings.Contains(string(data), target.URL) {
		t.Fatal("queue metadata leaked frozen workload")
	}
	response, _ = e.apiRequest(t, "POST", location+"/claim", "", operator, nil)
	if response.StatusCode != 404 {
		t.Fatal("browser claim endpoint was exposed")
	}
	if traffic.Load() != 0 {
		t.Fatal("submission API sent workload traffic")
	}
}

func TestPostgresTeamSubmissionCapacityAndInputBoundaries(t *testing.T) {
	e := environment(t)
	admin := e.signIn(t)
	response, data := e.apiRequest(t, "POST", "/api/tests", `{"schema_version":1,"public_config":{"name":"Capacity","url":"https://target.example"},"secret_bindings":[]}`, admin, nil)
	if response.StatusCode != 201 {
		t.Fatal("create fixture failed")
	}
	var saved workspace.SharedDefinition
	if json.Unmarshal(data, &saved) != nil {
		t.Fatal("invalid fixture response")
	}
	body := fmt.Sprintf(`{"test_id":%q,"revision":1}`, saved.ID)
	response, _ = e.apiRequest(t, "POST", "/api/submissions", body, admin, map[string]string{"Idempotency-Key": "first"})
	if response.StatusCode != 503 {
		t.Fatal("new admissions enabled without explicit capacity")
	}
	e.queueCapacity = 1
	e.restart(t)
	for _, test := range []struct {
		body    string
		headers map[string]string
		status  int
	}{
		{body, nil, 400},
		{body, map[string]string{"Idempotency-Key": "PRIVATE BAD KEY"}, 400},
		{body, map[string]string{"Idempotency-Key": "first", "Content-Type": "text/plain"}, 415},
		{body, map[string]string{"Idempotency-Key": "first", "Origin": "https://attacker.example"}, 403},
		{strings.Replace(body, `"revision":1`, `"revision":0`, 1), map[string]string{"Idempotency-Key": "first"}, 400},
		{strings.Replace(body, `"revision":1`, `"revision":1,"REVISION":2`, 1), map[string]string{"Idempotency-Key": "first"}, 400},
		{strings.TrimSuffix(body, "}") + `,"actor_id":"PRIVATE_INPUT"}`, map[string]string{"Idempotency-Key": "first"}, 400},
		{strings.TrimSuffix(body, "}") + `,"public_config":{"url":"PRIVATE_INPUT"}}`, map[string]string{"Idempotency-Key": "first"}, 400},
		{body + ` {}`, map[string]string{"Idempotency-Key": "first"}, 400},
		{strings.Repeat("PRIVATE_INPUT", 400), map[string]string{"Idempotency-Key": "first"}, 400},
	} {
		response, data = e.apiRequest(t, "POST", "/api/submissions", test.body, admin, test.headers)
		if response.StatusCode != test.status {
			t.Fatalf("invalid submission: got=%d want=%d", response.StatusCode, test.status)
		}
		assertPrivateAbsent(t, data, "PRIVATE_INPUT", "PRIVATE BAD KEY")
	}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", body, admin, map[string]string{"Idempotency-Key": "first"})
	if response.StatusCode != 201 {
		t.Fatal("configured capacity did not admit work")
	}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", body, admin, map[string]string{"Idempotency-Key": "second"})
	if response.StatusCode != 409 {
		t.Fatal("HTTP admission exceeded capacity")
	}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", body, admin, map[string]string{"Idempotency-Key": "first"})
	if response.StatusCode != 200 {
		t.Fatal("full queue rejected an already-admitted retry")
	}
	response, _ = e.apiRequest(t, "POST", "/api/submissions", strings.Replace(body, `"revision":1`, `"revision":2`, 1), admin, map[string]string{"Idempotency-Key": "first"})
	if response.StatusCode != 409 {
		t.Fatal("idempotency reuse silently replaced frozen intent")
	}
	for _, query := range []string{"after=-1", "after=01", "after=", "after=0&after=1", "actor_id=PRIVATE_INPUT", "workspace=PRIVATE_INPUT"} {
		response, data = e.apiRequest(t, "GET", "/api/submissions?"+query, "", admin, nil)
		if response.StatusCode != 400 {
			t.Fatalf("invalid cursor accepted: %d", response.StatusCode)
		}
		assertPrivateAbsent(t, data, "PRIVATE_INPUT")
	}
}
