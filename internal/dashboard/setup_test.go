package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSetupBundleKeepsStageCountsPrivateAndRejectsForgedObservations(t *testing.T) {
	s := testServer(t)
	var authCalls, workCalls atomic.Int64
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCalls.Add(1)
		fmt.Fprint(w, `{"access_token":"runtime-secret-fixture"}`)
	}))
	defer auth.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { workCalls.Add(1); fmt.Fprint(w, "ok") }))
	defer app.Close()
	body := fmt.Sprintf(`{"url":%q,"vus":2,"iterations":2,"setup":{"url":%q,"steps":[{"name":"Token","url":"/token","extract":{"token":{"json_pointer":"/access_token"}}}],"exports":{"accessToken":"token"}},"scenarios":[{"name":"Main","steps":[{"name":"Read","url":"/","headers":{"Authorization":"Bearer {{accessToken}}"}}]}]}`, app.URL, auth.URL)
	if w := request(s, "POST", "/api/validate", body); w.Code != 200 || authCalls.Load() != 0 {
		t.Fatal("validation sent traffic or rejected setup", w.Code, w.Body)
	}
	run := awaitRun(t, s, startRun(t, s, body))
	bundle, _ := json.Marshal(run)
	if run.Status != "passed" || run.Result.SchemaVersion != 12 || run.Result.Completed != 4 || authCalls.Load() != 1 || workCalls.Load() != 4 || strings.Contains(string(bundle), "runtime-secret-fixture") {
		t.Fatal("setup stage leaked or changed workload counts")
	}
	if w := request(s, "POST", "/api/runs/import", string(bundle)); w.Code != 201 {
		t.Fatalf("setup bundle roundtrip: %d %s", w.Code, w.Body)
	}
	for _, mutate := range []func(*Run){
		func(r *Run) { r.Result.Setup = nil },
		func(r *Run) { r.Result.Setup.ExportNames = []string{"undeclared"} },
		func(r *Run) { r.Result.Setup.Seconds = r.Result.TotalSeconds + 1 },
		func(r *Run) { r.Result.Setup.Requests.Completed = 10 },
		func(r *Run) { r.Result.Setup.Passed = false },
		func(r *Run) { r.Samples[len(r.Samples)-1].Setup.State = "running" },
	} {
		var invalid Run
		json.Unmarshal(bundle, &invalid)
		mutate(&invalid)
		data, _ := json.Marshal(invalid)
		if w := request(s, "POST", "/api/runs/import", string(data)); w.Code != 400 {
			t.Fatalf("forged setup accepted: %d %s", w.Code, w.Body)
		}
	}
	if authCalls.Load() != 1 || workCalls.Load() != 4 {
		t.Fatal("bundle import executed workload")
	}
}
