package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLoadRejectsMalformedOrAmbiguousInput(t *testing.T) {
	for _, input := range []string{
		`{"url":"http://localhost","rtae":20}`,
		`{"url":"http://localhost"} {}`,
		`null`, `[]`, `{`,
		strings.Repeat(" ", MaxConfigBytes+1),
	} {
		if _, err := Load(strings.NewReader(input)); err == nil {
			t.Errorf("accepted invalid input %.60q", input)
		}
	}
}

func TestLoadKeepsDefaultsAndParsesStages(t *testing.T) {
	c, err := Load(strings.NewReader(`{"url":"http://localhost","mode":"rate","stages":[{"name":"load","duration":"2s","rate":20},{"name":"pause","duration":"1s","rate":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if p.LoadDuration != 3*time.Second || p.RequestTimeout != 5*time.Second || len(p.Phases) != 2 {
		t.Fatalf("incorrect plan: %+v", p)
	}
	if c.Thresholds.MaxDropPercent == nil || *c.Thresholds.MaxDropPercent != 0 {
		t.Fatal("missing default demand-delivery threshold")
	}
}

func limit(v *float64) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprint(*v)
}

// The scheduler allowance is a default, so it must apply only when nobody wrote a
// limit down. Every configuration saved by v0.9.0 or earlier writes one.
func TestSchedulerAllowanceNeverLoosensAnExplicitLimit(t *testing.T) {
	for _, test := range []struct{ thresholds, total, scheduler string }{
		{``, "0", "1"},
		{`"thresholds":{}`, "0", "1"},
		{`"thresholds":null`, "0", "1"},
		{`"thresholds":{"p95":"1s"}`, "0", "1"},
		{`"thresholds":{"max_drop_percent":0}`, "0", "none"},
		{`"thresholds":{"max_drop_percent":5}`, "5", "none"},
		{`"thresholds":{"max_drop_percent":null}`, "none", "none"},
		{`"thresholds":{"Max_Drop_Percent":0}`, "0", "none"},
		{`"thresholds":{"max_scheduler_drop_percent":2}`, "0", "2"},
		{`"thresholds":{"max_scheduler_drop_percent":0}`, "0", "0"},
		{`"thresholds":{"max_scheduler_drop_percent":null}`, "0", "none"},
		{`"thresholds":{"max_drop_percent":3,"max_scheduler_drop_percent":2}`, "3", "2"},
		{`"thresholds":{"max_drop_percent":3,"max_scheduler_drop_percent":null}`, "3", "none"},
		{`"thresholds":{"max_drop_percent":null,"max_scheduler_drop_percent":2}`, "none", "2"},
	} {
		source := `{"url":"http://localhost","mode":"rate","rate":1`
		if test.thresholds != "" {
			source += "," + test.thresholds
		}
		c, err := Load(strings.NewReader(source + "}"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Validate(); err != nil {
			t.Fatalf("%s: %v", test.thresholds, err)
		}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("%s: %v", test.thresholds, err)
		}
		again, err := Load(strings.NewReader(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		for step, got := range map[string]Thresholds{"load": c.Thresholds, "round trip": again.Thresholds} {
			if limit(got.MaxDropPercent) != test.total || limit(got.MaxSchedulerDropPercent) != test.scheduler {
				t.Errorf("%s after %s: total %s scheduler %s, want %s and %s", test.thresholds, step, limit(got.MaxDropPercent), limit(got.MaxSchedulerDropPercent), test.total, test.scheduler)
			}
		}
	}
	for _, value := range []string{"-1", "101"} {
		c, err := Load(strings.NewReader(`{"url":"http://localhost","mode":"rate","rate":1,"thresholds":{"max_scheduler_drop_percent":` + value + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "max_scheduler_drop_percent") {
			t.Errorf("scheduler limit %s accepted: %v", value, err)
		}
	}
}

func TestValidation(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Config)
	}{
		{"relative URL", func(c *Config) { c.URL = "/api" }},
		{"unsupported scheme", func(c *Config) { c.URL = "ftp://localhost" }},
		{"credentials", func(c *Config) { c.URL = "http://user:password@localhost" }},
		{"fragment", func(c *Config) { c.URL += "#foo" }},
		{"port", func(c *Config) { c.URL = "http://localhost:99999" }},
		{"method", func(c *Config) { c.Method = "GET\r\n" }},
		{"header", func(c *Config) { c.Headers = map[string]string{"X-Test": "value\r\nInjected: yes"} }},
		{"header control", func(c *Config) { c.Headers = map[string]string{"X-Test": "value\x01"} }},
		{"framing header", func(c *Config) { c.Headers = map[string]string{"Content-Length": "99"} }},
		{"mode", func(c *Config) { c.Mode = "unknown" }},
		{"users", func(c *Config) { c.VUs = 0 }},
		{"capacity", func(c *Config) { c.MaxInFlight = 0 }},
		{"duration", func(c *Config) { c.Duration = "-1s" }},
		{"timeout", func(c *Config) { c.Timeout = "0s" }},
		{"response limit", func(c *Config) { c.MaxResponseBytes = 0 }},
		{"rate in users mode", func(c *Config) { c.Rate = 10 }},
		{"missing rate", func(c *Config) { c.Mode = "rate" }},
		{"think time in rate mode", func(c *Config) { c.Mode = "rate"; c.Rate = 10; c.ThinkTime = "1s" }},
		{"too long", func(c *Config) {
			c.Mode = "rate"
			c.Stages = []Stage{{Duration: "24h", Rate: 1}, {Duration: "1s", Rate: 1}}
		}},
		{"all pause", func(c *Config) { c.Mode = "rate"; c.Stages = []Stage{{Duration: "1s"}} }},
		{"two rate sources", func(c *Config) { c.Mode = "rate"; c.Rate = 1; c.Stages = []Stage{{Duration: "1s", Rate: 1}} }},
		{"percent", func(c *Config) { v := 101.0; c.Thresholds.MaxErrorPercent = &v }},
		{"status", func(c *Config) { c.SuccessStatuses = []int{999} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Defaults()
			c.URL = "http://localhost:8787/work"
			tt.edit(&c)
			if _, err := c.Validate(); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}
