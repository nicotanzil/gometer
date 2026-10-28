package engine_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gometer/internal/config"
	"gometer/internal/engine"
)

func TestRedirectsAreOptInAndCountLogicalAttemptsSeparately(t *testing.T) {
	var first, final atomic.Int64
	end := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		final.Add(1)
		if r.Header.Get("Authorization") != "" || r.Host == "original.fixture" {
			t.Error("cross-origin redirect retained scoped credentials or Host")
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("cross-origin redirect retained cookie or proxy credentials")
		}
		fmt.Fprint(w, "done")
	}))
	defer end.Close()
	start := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		http.Redirect(w, r, end.URL+"/done", http.StatusFound)
	}))
	defer start.Close()
	c := config.Defaults()
	c.URL = start.URL
	c.VUs = 1
	c.Iterations = 1
	c.Duration = ""
	c.Headers = map[string]string{"Authorization": "Bearer private-fixture", "Host": "original.fixture", "Cookie": "session=fixture", "Proxy-Authorization": "Basic fixture"}
	c.SuccessStatuses = []int{200, 302}
	r, err := engine.Run(context.Background(), c, engine.Options{})
	if err != nil || !r.Passed || first.Load() != 1 || final.Load() != 0 {
		t.Fatal("default redirect behavior changed", err)
	}
	c.Redirects = &config.Redirects{Follow: true, MaxHops: 3}
	r, err = engine.Run(context.Background(), c, engine.Options{})
	if err != nil || !r.Passed || first.Load() != 2 || final.Load() != 1 || r.Completed != 1 || r.RedirectHops != 1 {
		t.Fatalf("redirect accounting: %v %+v", err, r)
	}
	p, _ := c.Validate()
	if err = r.ValidateIterations(p); err != nil {
		t.Fatal(err)
	}
}

func TestRedirectMethodsAndSameOriginCookies(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var calls atomic.Int64
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path == "/first" {
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "fixture", Path: "/"})
					w.Header().Set("Location", "/last")
					w.WriteHeader(code)
					return
				}
				method, body := "GET", ""
				if code == 307 || code == 308 {
					method, body = "POST", "payload"
				}
				observed, _ := io.ReadAll(r.Body)
				cookie, _ := r.Cookie("session")
				if r.Method != method || string(observed) != body || cookie == nil || cookie.Value != "fixture" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("redirect lost method, body or same-origin session scope")
				}
				fmt.Fprint(w, "ok")
			}))
			defer target.Close()
			c := config.Defaults()
			c.URL = target.URL
			c.VUs = 1
			c.Iterations = 1
			c.Duration = ""
			c.Scenarios = []config.Scenario{{Name: "Redirect", Steps: []config.Step{{Name: "Post", URL: "/first", Method: "POST", Body: "payload", Headers: map[string]string{"Authorization": "Bearer fixture"}, Redirects: &config.Redirects{Follow: true, MaxHops: 2}}}}}
			r, err := engine.Run(context.Background(), c, engine.Options{})
			if err != nil || !r.Passed || r.Completed != 1 || r.RedirectHops != 1 || calls.Load() != 2 {
				t.Fatalf("redirect execution: %v %+v", err, r)
			}
		})
	}
}

func TestRedirectChainUsesOneRequestDeadline(t *testing.T) {
	var calls atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-time.After(70 * time.Millisecond):
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/last", 302)
			} else {
				fmt.Fprint(w, "ok")
			}
		case <-r.Context().Done():
		}
	}))
	defer target.Close()
	c := config.Defaults()
	c.URL = target.URL
	c.VUs = 1
	c.Iterations = 1
	c.Duration = ""
	c.Timeout = "100ms"
	c.Redirects = &config.Redirects{Follow: true, MaxHops: 3}
	r, err := engine.Run(context.Background(), c, engine.Options{})
	if err != nil || r.Passed || calls.Load() != 2 || r.Completed != 1 || r.Errors["timeout"] != 1 {
		t.Fatalf("redirect deadline was reset: %v calls=%d errors=%v", err, calls.Load(), r.Errors)
	}
}

func TestRedirectChainSharesTheResponseByteLimit(t *testing.T) {
	var calls atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/again")
		w.WriteHeader(302)
		fmt.Fprint(w, strings.Repeat("x", 100))
	}))
	defer target.Close()
	c := config.Defaults()
	c.URL = target.URL
	c.VUs = 1
	c.Iterations = 1
	c.Duration = ""
	c.MaxResponseBytes = 20
	c.Redirects = &config.Redirects{Follow: true, MaxHops: 2}
	r, err := engine.Run(context.Background(), c, engine.Options{})
	if err != nil || r.Passed || r.Completed != 1 || r.Errors["response_too_large"] != 1 || calls.Load() > 2 {
		t.Fatalf("redirect bodies escaped response cap: %v calls=%d errors=%v", err, calls.Load(), r.Errors)
	}
}

func TestRedirect307ReplaysBodyAndHopLimitFailsTheAttempt(t *testing.T) {
	var calls atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/first" {
			w.Header().Set("Location", "/last")
			w.WriteHeader(307)
			return
		}
		if r.URL.Path == "/last" {
			if r.Method != "POST" {
				t.Error("307 changed method")
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) != "payload" {
				t.Error("307 lost body")
			}
			fmt.Fprint(w, "ok")
			return
		}
		w.Header().Set("Location", "/loop")
		w.WriteHeader(302)
	}))
	defer target.Close()
	c := config.Defaults()
	c.URL = target.URL + "/first"
	c.Method = "POST"
	c.Body = "payload"
	c.VUs = 1
	c.Iterations = 1
	c.Duration = ""
	c.Redirects = &config.Redirects{Follow: true, MaxHops: 2}
	r, err := engine.Run(context.Background(), c, engine.Options{})
	if err != nil || !r.Passed || calls.Load() != 2 || r.RedirectHops != 1 {
		t.Fatalf("307 replay failed: %v %+v", err, r)
	}
	c.URL = target.URL + "/loop"
	r, err = engine.Run(context.Background(), c, engine.Options{})
	if err != nil || r.Passed || r.Errors["redirect_limit"] != 1 || r.RedirectHops != 2 {
		t.Fatalf("hop bound failed: %v %+v", err, r)
	}
}
