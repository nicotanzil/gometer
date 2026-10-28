package jmx_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"gometer/internal/engine"
	"gometer/internal/jmx"
)

func TestCSVAttachmentPreservesHeaderlessFirstRowAndRecycle(t *testing.T) {
	source, err := os.ReadFile("../../examples/jmx/csv-headerless.jmx")
	if err != nil {
		t.Fatal(err)
	}
	report := analyze(t, string(source), jmx.Options{AcceptRuntime: true})
	if report.Blockers != 0 || report.Ready || report.MissingInputs != 1 || len(report.Files) != 1 {
		t.Fatalf("CSV should require an explicit attachment, not filesystem access: %+v", report)
	}
	var mu sync.Mutex
	var rows []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		rows = append(rows, r.Header.Get("X-Fixture-Value"))
		mu.Unlock()
		fmt.Fprint(w, "ok")
	}))
	defer target.Close()
	u, _ := url.Parse(target.URL)
	opts := jmx.Options{AcceptRuntime: true, Properties: map[string]string{"port": u.Port()}, Attachments: map[string]jmx.Attachment{
		report.Files[0].ID: {Name: "rows.csv", Content: "alpha\nbeta\ngamma\n", Encoding: "UTF-8"},
	}}
	report = analyze(t, string(source), opts)
	if !report.Ready || report.Config == nil {
		t.Fatalf("attached CSV did not convert: %+v", report)
	}
	result, err := engine.Run(context.Background(), *report.Config, engine.Options{})
	if err != nil || !result.Passed || result.Completed != 5 {
		t.Fatalf("execution: %v %+v", err, result)
	}
	if !reflect.DeepEqual(rows, []string{"alpha", "beta", "gamma", "alpha", "beta"}) {
		t.Fatalf("rows lost or changed: %v", rows)
	}
	if !strings.HasPrefix(report.Config.Scenarios[0].CSV.Content, "value\nalpha\n") {
		t.Fatal("conversion must add names without consuming first data row")
	}
}

func TestCSVAttachmentPreservesLiteralQuotesAndRequiresEncodingDecision(t *testing.T) {
	data, err := os.ReadFile("../../examples/jmx/csv-headerless.jmx")
	if err != nil {
		t.Fatal(err)
	}
	r := analyze(t, string(data), jmx.Options{AcceptRuntime: true})
	id := r.Files[0].ID
	opts := jmx.Options{AcceptRuntime: true, Attachments: map[string]jmx.Attachment{id: {Name: "explicit.csv", Content: "\"alpha\"\nbeta\n"}}}
	r = analyze(t, string(data), opts)
	if r.Ready || r.MissingInputs != 1 {
		t.Fatal("platform-default CSV encoding must require a decision")
	}
	file := opts.Attachments[id]
	file.Encoding = "UTF-8"
	opts.Attachments[id] = file
	r = analyze(t, string(data), opts)
	if !r.Ready {
		t.Fatalf("explicit source quotes should remain literal data: %+v", r)
	}
	parsed, err := r.Config.Validate()
	if err != nil || parsed.ScenarioPlans[0].CSV.Rows[0]["value"] != "\"alpha\"" {
		t.Fatalf("literal quotes changed: %v", err)
	}
	file.Content = "a,b\n"
	opts.Attachments[id] = file
	r = analyze(t, string(data), opts)
	if r.Ready || r.Blockers == 0 {
		t.Fatal("unequal records must not silently discard CSV fields")
	}
}

func TestCSVImportRejectsImplicitOrMalformedDialectDecisions(t *testing.T) {
	data, err := os.ReadFile("../../examples/jmx/csv-headerless.jmx")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{
		strings.Replace(string(data), `<boolProp name="recycle">true</boolProp>`, ``, 1),
		strings.Replace(string(data), `<boolProp name="quotedData">false</boolProp>`, `<stringProp name="quotedData">yes</stringProp>`, 1),
	} {
		r := analyze(t, source, jmx.Options{AcceptRuntime: true})
		opts := jmx.Options{AcceptRuntime: true, Attachments: map[string]jmx.Attachment{r.Files[0].ID: {Name: "rows.csv", Content: "alpha\n", Encoding: "UTF-8"}}}
		r = analyze(t, source, opts)
		if r.Blockers == 0 {
			t.Fatal("CSV dialect must not use guessed boolean decisions")
		}
	}
}

func TestCSVVariableNamesUseCommasIndependentlyOfTheDataDelimiter(t *testing.T) {
	data, err := os.ReadFile("../../examples/jmx/csv-headerless.jmx")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), `name="delimiter">,`, `name="delimiter">;`, 1)
	src = strings.Replace(src, `name="variableNames">value`, `name="variableNames"> value , other `, 1)
	r := analyze(t, src, jmx.Options{AcceptRuntime: true})
	r = analyze(t, src, jmx.Options{AcceptRuntime: true, Attachments: map[string]jmx.Attachment{r.Files[0].ID: {Name: "rows.csv", Content: "alpha;beta\n", Encoding: "UTF-8"}}})
	if !r.Ready || r.Config.Scenarios[0].CSV.Content != "value,other\nalpha,beta\n" {
		t.Fatalf("JMeter column-name semantics changed: %+v", r)
	}
}
