package jmx_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"gometer/internal/engine"
	"gometer/internal/jmx"
)

func TestAuthenticatedCSVImportRunsSetupOnceAcrossOrigins(t *testing.T) {
	data, err := os.ReadFile("../../examples/jmx/authenticated-csv.jmx")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	src = strings.Replace(src, `<collectionProp name="Arguments.arguments" />`, `<collectionProp name="Arguments.arguments"><elementProp name="setupAuth" elementType="Argument"><stringProp name="Argument.name">setupAuth</stringProp><stringProp name="Argument.value">Basic ZGVtbzpkZW1v</stringProp><stringProp name="Argument.metadata">=</stringProp></elementProp></collectionProp>`, 1)
	src = strings.Replace(src, `<stringProp name="Header.value">Basic ZGVtbzpkZW1v</stringProp>`, `<stringProp name="Header.value">${setupAuth}</stringProp>`, 1)
	var login, requests atomic.Int64
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic ZGVtbzpkZW1v" {
			t.Error("wrong setup credentials")
		}
		login.Add(1)
		fmt.Fprint(w, `{"access_token":"fixture-token"}`)
	}))
	defer auth.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if login.Load() != 1 || r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("X-Fixture-Value") == "" {
			t.Error("setup token or data not preserved")
		}
		requests.Add(1)
		fmt.Fprint(w, "ok")
	}))
	defer app.Close()
	a, _ := url.Parse(auth.URL)
	b, _ := url.Parse(app.URL)
	options := jmx.Options{AcceptRuntime: true, Properties: map[string]string{"auth_port": a.Port(), "app_port": b.Port(), "users": "3", "iterations": "2", "duration": "30"}}
	r := analyze(t, src, options)
	if len(r.Files) != 1 {
		t.Fatalf("missing CSV input: %+v", r)
	}
	options.Attachments = map[string]jmx.Attachment{r.Files[0].ID: {Name: "rows.csv", Content: "alpha\nbeta\ngamma\n", Encoding: "UTF-8"}}
	r = analyze(t, src, options)
	if !r.Ready || r.Config == nil {
		t.Fatalf("setup-token plan is still blocked: %+v", r)
	}
	result, err := engine.Run(context.Background(), *r.Config, engine.Options{})
	if err != nil || !result.Passed || login.Load() != 1 || requests.Load() != 6 || result.Completed != 6 {
		t.Fatalf("cross-origin setup flow: %v login=%d requests=%d", err, login.Load(), requests.Load())
	}
}

func TestSetupImportRejectsVariablesWithUnmappedStageScope(t *testing.T) {
	data, err := os.ReadFile("../../examples/jmx/authenticated-csv.jmx")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), "</SetupThreadGroup>\n      <hashTree>", `</SetupThreadGroup>
      <hashTree><Arguments testname="Setup variables" enabled="true"><collectionProp name="Arguments.arguments"><elementProp name="local" elementType="Argument"><stringProp name="Argument.name">local</stringProp><stringProp name="Argument.value">setup-only</stringProp><stringProp name="Argument.metadata">=</stringProp></elementProp></collectionProp></Arguments><hashTree/>`, 1)
	if src == string(data) {
		t.Fatal("fixture setup scope was not changed")
	}
	r := analyze(t, src, jmx.Options{AcceptRuntime: true})
	if r.Blockers == 0 {
		t.Fatal("scoped variables must not silently become shared across setup and workload")
	}
}
