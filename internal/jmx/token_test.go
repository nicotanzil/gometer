package jmx_test

import (
	"context"
	"fmt"
	"io"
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

func TestFormRequestExtractsScalarTokenForLaterRequest(t *testing.T) {
	src := source(t)
	src = strings.Replace(src, `<stringProp name="HTTPSampler.method">GET</stringProp>`, `<stringProp name="HTTPSampler.method">POST</stringProp><elementProp name="HTTPsampler.Arguments" elementType="Arguments"><collectionProp name="Arguments.arguments"><elementProp name="grant_type" elementType="HTTPArgument"><stringProp name="Argument.name">grant_type</stringProp><stringProp name="Argument.value">client_credentials</stringProp><stringProp name="Argument.metadata">=</stringProp><boolProp name="HTTPArgument.always_encode">false</boolProp><boolProp name="HTTPArgument.use_equals">true</boolProp></elementProp></collectionProp></elementProp>`, 1)
	src = strings.Replace(src, `</HTTPSamplerProxy><hashTree/>`, `</HTTPSamplerProxy><hashTree><JSONPostProcessor testclass="JSONPostProcessor" testname="Token" enabled="true"><stringProp name="JSONPostProcessor.referenceNames">token</stringProp><stringProp name="JSONPostProcessor.jsonPathExprs">access_token</stringProp><stringProp name="JSONPostProcessor.match_numbers">0</stringProp></JSONPostProcessor><hashTree/></hashTree>`, 1)
	src = strings.Replace(src, `{"item":"${item}"}`, `{"token":"${token}"}`, 1)
	src = strings.Replace(src, `<intProp name="LoopController.loops">-1</intProp>`, `<intProp name="LoopController.loops">1</intProp>`, 1)
	var login, writes atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "client_credentials" {
				t.Error("wrong form")
			}
			login.Add(1)
		} else {
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"token":"fixture-token"}` {
				t.Errorf("wrong token body: %s", body)
			}
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"fixture-token","ok":true}`)
	}))
	defer target.Close()
	u, _ := url.Parse(target.URL)
	r := analyze(t, src, jmx.Options{AcceptRuntime: true, Properties: map[string]string{"host": u.Hostname(), "port": u.Port()}})
	if !r.Ready {
		t.Fatalf("form and scalar extraction should convert: %+v", r)
	}
	result, err := engine.Run(context.Background(), *r.Config, engine.Options{})
	if err != nil || !result.Passed || login.Load() != 1 || writes.Load() != 2 {
		t.Fatalf("token flow failed: %v login=%d writes=%d result=%+v", err, login.Load(), writes.Load(), result)
	}
}

func TestFormImportPreservesJMeterEncodingAndDuplicateOrder(t *testing.T) {
	data, err := os.ReadFile("../../examples/jmx/authenticated-csv.jmx")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(data), "</elementProp>\n            </collectionProp>", `</elementProp><elementProp name="q" elementType="HTTPArgument"><stringProp name="Argument.name">q</stringProp><stringProp name="Argument.value">a b+c%é&amp;=*~</stringProp><stringProp name="Argument.metadata">=</stringProp><boolProp name="HTTPArgument.always_encode">true</boolProp><boolProp name="HTTPArgument.use_equals">true</boolProp></elementProp><elementProp name="q" elementType="HTTPArgument"><stringProp name="Argument.name">q</stringProp><stringProp name="Argument.value">second</stringProp><stringProp name="Argument.metadata">=</stringProp><boolProp name="HTTPArgument.always_encode">true</boolProp><boolProp name="HTTPArgument.use_equals">true</boolProp></elementProp></collectionProp>`, 1)
	var form string
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form = string(body)
		fmt.Fprint(w, `{"access_token":"fixture-token"}`)
	}))
	defer auth.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer app.Close()
	a, _ := url.Parse(auth.URL)
	b, _ := url.Parse(app.URL)
	opts := jmx.Options{AcceptRuntime: true, Properties: map[string]string{"auth_port": a.Port(), "app_port": b.Port(), "users": "1", "iterations": "1"}}
	r := analyze(t, src, opts)
	opts.Attachments = map[string]jmx.Attachment{r.Files[0].ID: {Name: "rows.csv", Content: "alpha\n", Encoding: "UTF-8"}}
	r = analyze(t, src, opts)
	if !r.Ready {
		t.Fatalf("form rejected: %+v", r)
	}
	result, err := engine.Run(context.Background(), *r.Config, engine.Options{})
	if err != nil || !result.Passed {
		t.Fatal(err)
	}
	if form != "grant_type=client_credentials&q=a+b%2Bc%25%C3%A9%26%3D*%7E&q=second" {
		t.Fatalf("form differs from pinned JMeter fixture: %s", form)
	}
}
