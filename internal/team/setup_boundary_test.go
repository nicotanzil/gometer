package team

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Keep this rejection explicit even when the native Config later understands
// setup. Team credential traversal and the executor do not support that stage.
func TestPostgresTeamRejectsUnsupportedSetupAcrossAuthoringAndDrafts(t *testing.T) {
	e := environment(t, 1)
	operator, _ := e.memberSession(t, "operator", "Operator", "operator")
	for _, field := range []string{"setup", "Setup", "SETUP"} {
		document := fmt.Sprintf(`{"schema_version":1,"public_config":{"name":"Unsupported setup","url":"https://target.example","mode":"users","vus":1,"iterations":1,%q:{"url":"https://auth.example","steps":[{"name":"Authenticate","method":"POST","url":"/token","extract":{"token":{"json_pointer":"/access_token"}},"headers":{"Authorization":"PRIVATE_SETUP_CREDENTIAL"}}],"exports":{"accessToken":"token"},"timeout":"1s"}},"secret_bindings":[]}`, field)
		for _, path := range []string{"/api/tests/validate", "/api/tests", "/api/drafts"} {
			body := document
			if path == "/api/drafts" {
				body = `{"document":` + document + `}`
			}
			response, data := e.apiRequest(t, "POST", path, body, operator, nil)
			if response.StatusCode != 400 {
				t.Fatalf("%s admitted unsupported %s configuration: status %d", path, field, response.StatusCode)
			}
			assertPrivateAbsent(t, data, "PRIVATE_SETUP_CREDENTIAL", "auth.example")
		}
	}
	response, data := e.apiRequest(t, "GET", "/api/tests", "", operator, nil)
	var tests struct {
		Tests []json.RawMessage `json:"tests"`
	}
	if response.StatusCode != 200 || json.Unmarshal(data, &tests) != nil || len(tests.Tests) != 0 {
		t.Fatal("rejected setup configuration entered the shared library")
	}
	response, data = e.apiRequest(t, "GET", "/api/drafts", "", operator, nil)
	var drafts struct {
		Drafts []json.RawMessage `json:"drafts"`
	}
	if response.StatusCode != 200 || json.Unmarshal(data, &drafts) != nil || len(drafts.Drafts) != 0 {
		t.Fatal("rejected setup configuration entered recovered drafts")
	}
	ordinary := `{"schema_version":1,"public_config":{"name":"Ordinary shared test","url":"https://target.example"},"secret_bindings":[]}`
	for _, document := range []string{ordinary, strings.Replace(ordinary, `"url":"https://target.example"`, `"url":"https://target.example","setup":null`, 1)} {
		response, _ = e.apiRequest(t, "POST", "/api/tests", document, operator, nil)
		if response.StatusCode != 201 {
			t.Fatal("setup guard blocked a test without a setup stage")
		}
	}
}
