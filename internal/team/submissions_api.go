package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gometer/internal/sharedtest"
	"gometer/internal/workspace"
)

// These routes store intent only. Slot claims and execution are never browser APIs.
func (s *Server) submissions(w http.ResponseWriter, r *http.Request, actorID string) {
	collection := r.URL.Path == "/api/submissions"
	if !collection {
		id := strings.TrimPrefix(r.URL.Path, "/api/submissions/")
		if !workspace.ValidID(id) || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != "GET" {
			w.Header().Set("Allow", "GET")
			apiFailure(w, 405, "Saved submissions are immutable.")
			return
		}
		value, err := s.db.Submission(r.Context(), s.workspaceID, actorID, id)
		if err != nil {
			repositoryFailure(w, err)
			return
		}
		apiJSON(w, 200, value)
		return
	}
	if r.Method == "GET" {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(r.URL.RawQuery) > 128 || len(query["after"]) > 1 {
			apiFailure(w, 400, "Invalid queue cursor.")
			return
		}
		for key := range query {
			if key != "after" {
				apiFailure(w, 400, "Invalid queue cursor.")
				return
			}
		}
		var after int64
		if text, exists := query["after"]; exists {
			after, err = strconv.ParseInt(text[0], 10, 64)
			if err != nil || after < 0 || strconv.FormatInt(after, 10) != text[0] {
				apiFailure(w, 400, "Invalid queue cursor.")
				return
			}
		}
		values, err := s.db.ListSubmissions(r.Context(), s.workspaceID, actorID, after)
		if err != nil {
			repositoryFailure(w, err)
			return
		}
		apiJSON(w, 200, struct {
			Submissions []workspace.SubmissionMetadata `json:"submissions"`
		}{values})
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "GET, POST")
		apiFailure(w, 405, "Use POST to submit a saved test revision.")
		return
	}
	if r.URL.RawQuery != "" {
		apiFailure(w, 400, "Submission creation does not accept query parameters.")
		return
	}
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 {
		apiFailure(w, 400, "Supply one Idempotency-Key header.")
		return
	}
	raw, ok := jsonInput(w, r, 4096)
	if !ok {
		return
	}
	var input struct {
		TestID   string `json:"test_id"`
		Revision int64  `json:"revision"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !sharedtest.UnambiguousJSON(raw) || decoder.Decode(&input) != nil {
		apiFailure(w, 400, "Supply one saved test ID and revision; workload or actor fields are not accepted.")
		return
	}
	saved, created, err := s.db.SubmitTest(r.Context(), s.workspaceID, actorID, workspace.SubmissionRequest{TestID: input.TestID, Revision: input.Revision, IdempotencyKey: keys[0]}, s.queueCapacity)
	if err != nil {
		switch {
		case errors.Is(err, workspace.ErrQueueDisabled):
			apiFailure(w, 503, "New submissions are disabled. Ask the administrator to configure queue capacity.")
		case errors.Is(err, workspace.ErrQueueFull):
			apiFailure(w, 409, "The submission queue is full. Existing submissions are unchanged.")
		case errors.Is(err, workspace.ErrIdempotencyConflict):
			apiFailure(w, 409, "This idempotency key already identifies a different submission.")
		default:
			repositoryFailure(w, err)
		}
		return
	}
	w.Header().Set("Location", "/api/submissions/"+saved.ID)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	apiJSON(w, status, saved)
}
