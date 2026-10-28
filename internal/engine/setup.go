package engine

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"gometer/internal/config"
	"gometer/internal/metrics"
)

type SetupResult struct {
	RedirectHops int64            `json:"redirect_hops,omitempty"`
	State        string           `json:"state"`
	Passed       bool             `json:"passed"`
	Seconds      float64          `json:"seconds"`
	Requests     metrics.Snapshot `json:"requests"`
	ExportNames  []string         `json:"export_names"`
	Error        string           `json:"error,omitempty"`
}

// ValidateObservation checks received stage data without trusting imported
// counts or allowing a running stage to masquerade as a completed setup.
func (s SetupResult) ValidateObservation(p config.Plan, wall float64, final bool) error {
	bad := func() error { return fmt.Errorf("invalid setup observation") }
	if p.Setup == nil || math.IsNaN(s.Seconds) || math.IsInf(s.Seconds, 0) || s.Seconds < 0 || s.Seconds > wall || s.RedirectHops < 0 || s.RedirectHops > s.Requests.Started*20 {
		return bad()
	}
	if p.SetupPlan != nil && !p.SetupPlan.HasRedirects() && s.RedirectHops != 0 {
		return bad()
	}
	n := s.Requests
	if n.Started < 0 || n.Completed < 0 || n.Succeeded < 0 || n.Failed < 0 || n.BytesRead < 0 || n.Scheduled != n.Started || n.Started > int64(len(p.Setup.Steps)) || n.Completed != n.Succeeded+n.Failed || n.Started != n.Completed+n.InFlight || n.InFlight < 0 || n.InFlight > 1 || n.DroppedCapacity != 0 || n.DroppedScheduler != 0 || n.Latency.Samples != n.Completed {
		return bad()
	}
	for _, value := range []float64{n.Latency.MinMS, n.Latency.MeanMS, n.Latency.P50MS, n.Latency.P95MS, n.Latency.P99MS, n.Latency.MaxMS} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > s.Seconds*1000+1 {
			return bad()
		}
	}
	if s.Passed {
		if s.State != "completed" || s.Error != "" || n.Completed != int64(len(p.Setup.Steps)) || n.Failed != 0 || n.InFlight != 0 || len(s.ExportNames) != len(p.Setup.Exports) {
			return bad()
		}
		seen := map[string]bool{}
		for _, name := range s.ExportNames {
			if seen[name] {
				return bad()
			}
			seen[name] = true
			if _, ok := p.Setup.Exports[name]; !ok {
				return bad()
			}
		}
	} else {
		if len(s.ExportNames) != 0 || (s.State != "pending" && s.State != "running" && s.State != "failed" && s.State != "interrupted") {
			return bad()
		}
		if final && (s.State == "pending" || s.State == "running" || n.InFlight != 0) {
			return bad()
		}
	}
	return nil
}

func (r *runner) executeSetup(ctx context.Context, opts Options) (*SetupResult, map[string]string) {
	p := r.plan
	if p.SetupPlan == nil {
		return nil, nil
	}
	start := time.Now()
	summary := &SetupResult{State: "running", ExportNames: []string{}}
	progress := func(point Progress) {
		if opts.OnProgress == nil {
			return
		}
		value := *summary
		value.Seconds = time.Since(start).Seconds()
		value.Requests = point.Snapshot
		workload := "requests"
		if p.IsJourney() {
			workload = "journeys"
		}
		opts.OnProgress(Progress{PhaseName: "Setup", Workload: workload, Setup: &value, WallElapsed: time.Since(start), UserSchedule: r.userSchedule(0), FailurePolicy: r.failurePolicy(), Datasets: r.datasets()})
	}
	progress(Progress{})
	var values map[string]string
	result, err := Run(ctx, p.SetupPlan.Config, Options{OnProgress: progress, captureValues: func(input map[string]string) {
		values = make(map[string]string, len(p.Setup.Exports))
		for name, variable := range p.Setup.Exports {
			if value := input[variable]; value != "" {
				values[name] = value
			}
		}
	}})
	summary.Seconds = time.Since(start).Seconds()
	summary.Requests = result.Snapshot
	summary.RedirectHops = result.RedirectHops
	summary.Passed = err == nil && result.Passed && len(values) == len(p.Setup.Exports)
	summary.State = "completed"
	if !summary.Passed {
		summary.State = "failed"
		summary.Error = "Setup failed or a required export was missing."
		values = nil
	}
	if ctx.Err() != nil {
		summary.State = "interrupted"
		summary.Passed = false
		summary.Error = "Setup was interrupted."
		values = nil
	}
	for name := range values {
		summary.ExportNames = append(summary.ExportNames, name)
	}
	sort.Strings(summary.ExportNames)
	if opts.OnProgress != nil {
		workload := "requests"
		if p.IsJourney() {
			workload = "journeys"
		}
		opts.OnProgress(Progress{PhaseName: "Setup " + summary.State, Workload: workload, Setup: summary, WallElapsed: time.Since(start), UserSchedule: r.userSchedule(0), FailurePolicy: r.failurePolicy(), Datasets: r.datasets()})
	}
	return summary, values
}

func (r Result) validateSetup(p config.Plan) error {
	if p.Setup == nil {
		if r.Setup != nil || (r.SchemaVersion == 12 && !p.HasRedirects()) {
			return fmt.Errorf("unexpected setup result")
		}
		return nil
	}
	s := r.Setup
	if s != nil {
		if err := s.ValidateObservation(p, r.TotalSeconds, true); err != nil {
			return err
		}
	}
	if s == nil || r.SchemaVersion != 12 || math.IsNaN(s.Seconds) || math.IsInf(s.Seconds, 0) || s.Seconds < 0 || s.Seconds > r.TotalSeconds || s.Seconds+r.LoadSeconds > r.TotalSeconds+1e-6 {
		return fmt.Errorf("invalid setup result timing or schema")
	}
	if s.Requests.Scheduled != s.Requests.Started || s.Requests.Started < 0 || s.Requests.Completed > int64(len(p.Setup.Steps)) || s.Requests.Completed != s.Requests.Started || s.Requests.Completed != s.Requests.Succeeded+s.Requests.Failed || s.Requests.InFlight != 0 || s.Requests.Latency.Samples != s.Requests.Completed {
		return fmt.Errorf("invalid setup request counts")
	}
	if s.Passed {
		if s.State != "completed" || s.Requests.Failed != 0 || s.Requests.Completed < 1 || len(s.ExportNames) != len(p.Setup.Exports) {
			return fmt.Errorf("setup completion or exports disagree")
		}
		seen := map[string]bool{}
		for _, name := range s.ExportNames {
			if seen[name] {
				return fmt.Errorf("duplicate setup export")
			}
			seen[name] = true
			if _, ok := p.Setup.Exports[name]; !ok {
				return fmt.Errorf("unknown setup export")
			}
		}
	} else if (s.State != "failed" && s.State != "interrupted") || len(s.ExportNames) != 0 || r.Started != 0 || r.Journeys.Started != 0 || r.LoadSeconds != 0 || (r.StopReason != "setup_failed" && r.StopReason != "interrupted") || r.Passed {
		return fmt.Errorf("failed setup must prevent workload admission")
	}
	return nil
}
