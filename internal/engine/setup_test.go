package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gometer/internal/config"
	"gometer/internal/engine"
)

func TestSetupRunsOnceBeforeUsersAndKeepsExportsOutOfResults(t *testing.T) {
	var setupCalls, workCalls atomic.Int64
	const secret = "runtime-token-not-a-saved-value"
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setupCalls.Add(1)
		time.Sleep(100 * time.Millisecond)
		if r.Header.Get("Authorization") != "Basic fixture" {
			t.Error("setup header missing")
		}
		fmt.Fprintf(w, `{"access_token":%q}`, secret)
	}))
	defer auth.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if setupCalls.Load() != 1 || r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("workload started without one shared setup token")
		}
		workCalls.Add(1)
		fmt.Fprint(w, "ok")
	}))
	defer app.Close()
	pointer := "/access_token"
	c := config.Defaults()
	c.URL = app.URL
	c.Duration = ""
	c.Iterations = 2
	c.VUs = 3
	c.Setup = &config.Setup{URL: auth.URL, Timeout: "1s", Exports: map[string]string{"accessToken": "token"}, Steps: []config.Step{{Name: "Authenticate", URL: "/token", Method: "POST", Headers: map[string]string{"Authorization": "Basic fixture"}, Extract: map[string]config.Extraction{"token": {JSONPointer: &pointer}}}}}
	c.Scenarios = []config.Scenario{{Name: "Main users", Steps: []config.Step{{Name: "Read", URL: "/work", Headers: map[string]string{"Authorization": "Bearer {{accessToken}}"}}}}}
	r, err := engine.Run(context.Background(), c, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed || setupCalls.Load() != 1 || workCalls.Load() != 6 || r.Completed != 6 || r.Journeys.Completed != 6 {
		t.Fatalf("setup/workload accounting: setup=%d work=%d result=%+v", setupCalls.Load(), workCalls.Load(), r)
	}
	if r.Setup == nil || !r.Setup.Passed || r.Setup.Requests.Completed != 1 || r.Setup.Seconds < .1 || r.TotalSeconds < r.Setup.Seconds+r.LoadSeconds {
		t.Fatalf("missing separate setup result: %+v", r.Setup)
	}
	encoded, _ := json.Marshal(r)
	if strings.Contains(string(encoded), secret) {
		t.Fatal("runtime token leaked into saved results")
	}
	if summary := r.Summary(); !strings.Contains(summary, "Setup: completed") || !strings.Contains(summary, "excluded from workload metrics") || strings.Contains(summary, secret) {
		t.Fatal("CLI summary lost the setup measurement/privacy boundary")
	}
	p, err := c.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ValidateIterations(p); err != nil {
		t.Fatal("new setup result failed its import contract:", err)
	}
}

func TestFailedSetupPreventsWorkloadAndCancellationKeepsPartialSetup(t *testing.T) {
	for _, cancelSetup := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelSetup), func(t *testing.T) {
			var calls atomic.Int64
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if cancelSetup {
					cancel()
					<-r.Context().Done()
					return
				}
				fmt.Fprint(w, `{}`)
			}))
			defer auth.Close()
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
			defer app.Close()
			pointer := "/access_token"
			c := config.Defaults()
			c.URL = app.URL
			c.VUs = 2
			c.Duration = "100ms"
			c.Setup = &config.Setup{URL: auth.URL, Exports: map[string]string{"accessToken": "token"}, Steps: []config.Step{{Name: "Token", URL: "/token", Extract: map[string]config.Extraction{"token": {JSONPointer: &pointer}}}}}
			c.Scenarios = []config.Scenario{{Name: "Users", Steps: []config.Step{{Name: "Read", URL: "/work", Headers: map[string]string{"Authorization": "Bearer {{accessToken}}"}}}}}
			r, err := engine.Run(ctx, c, engine.Options{})
			if err != nil || r.Passed || calls.Load() != 0 || r.Started != 0 || r.LoadSeconds != 0 || r.Setup == nil || r.Setup.Passed || len(r.Setup.ExportNames) != 0 || r.Interrupted != cancelSetup {
				t.Fatalf("setup admission/cancel failure: %v calls=%d result=%+v", err, calls.Load(), r)
			}
			p, _ := c.Validate()
			if err = r.ValidateIterations(p); err != nil {
				t.Fatal(err)
			}
			forged := r
			forged.Iterations++
			if forged.ValidateIterations(p) == nil {
				t.Fatal("failed setup bypassed configuration matching")
			}
		})
	}
}

func TestSlowSetupDoesNotConsumeTheWorkloadDuration(t *testing.T) {
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		fmt.Fprint(w, `{"access_token":"fixture-token"}`)
	}))
	defer auth.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10 * time.Millisecond)
		fmt.Fprint(w, "ok")
	}))
	defer app.Close()
	pointer := "/access_token"
	c := config.Defaults()
	c.URL = app.URL
	c.VUs = 2
	c.Duration = "250ms"
	c.Setup = &config.Setup{URL: auth.URL, Exports: map[string]string{"accessToken": "token"}, Steps: []config.Step{{Name: "Token", URL: "/token", Extract: map[string]config.Extraction{"token": {JSONPointer: &pointer}}}}}
	r, err := engine.Run(context.Background(), c, engine.Options{})
	if err != nil || !r.Passed || r.LoadSeconds != .25 || r.Setup == nil || r.Setup.Seconds < .15 || r.TotalSeconds < .4 || r.Completed == 0 {
		t.Fatalf("setup shortened the workload clock: %v %+v", err, r)
	}
}
