package engine

import (
	"context"
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gometer/internal/config"
	"gometer/internal/metrics"
)

// instantTarget answers without network I/O, so a test observes only the
// scheduler and can run on synctest's fake clock.
type instantTarget struct{ requests *atomic.Int64 }

func (t instantTarget) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests.Add(1)
	return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}

func pacedConfig(stages ...config.Stage) config.Config {
	c := testConfig("http://target.invalid")
	c.Rate, c.Duration, c.Stages, c.MaxInFlight = 0, "", stages, 10000
	return c
}

// pace runs only the scheduler, as if it had first woken late by the given time.
func pace(t *testing.T, c config.Config, late time.Duration, shard *Assignment) (*runner, int64) {
	t.Helper()
	p, err := c.Validate()
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	r := &runner{plan: p, total: metrics.New(), totalJourneys: metrics.New(), shard: shard, client: &http.Client{Transport: instantTarget{&requests}}}
	for range p.Phases {
		r.phases = append(r.phases, metrics.New())
		r.phaseJourneys = append(r.phaseJourneys, metrics.New())
	}
	start := time.Now().Add(-late)
	loadCtx, cancel := context.WithDeadline(context.Background(), start.Add(p.LoadDuration))
	defer cancel()
	r.runRate(context.Background(), loadCtx, start)
	r.wg.Wait()
	return r, requests.Load()
}

func counts(r *runner) metrics.Counts { return r.total.Snapshot(time.Second).Counts }

// maxDelay is rounded because histogram bounds are stored as milliseconds.
func maxDelay(c *metrics.Collector) time.Duration {
	return time.Duration(c.Snapshot(time.Second).StartDelay.MaxMS * float64(time.Millisecond)).Round(time.Microsecond)
}

// One interval is 1 ms here, so "late by N ms" means N arrivals were overslept.
func TestLateWakeSendsOversleptArrivals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		late := maxLateness - 5*time.Millisecond
		r, requests := pace(t, pacedConfig(config.Stage{Duration: "100ms", Rate: 1000}), late, nil)
		if n := counts(r); n.Scheduled != 100 || n.Started != 100 || requests != 100 {
			t.Fatalf("an overslept arrival was lost: %+v requests=%d", n, requests)
		}
		if got := maxDelay(r.total); got != late {
			t.Fatalf("lateness was not recorded: start delay max %v, want %v", got, late)
		}
	})
}

func TestArrivalsBeyondMaxLatenessAreMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, requests := pace(t, pacedConfig(config.Stage{Duration: "100ms", Rate: 1000}), maxLateness+30*time.Millisecond, nil)
		if n := counts(r); n.DroppedScheduler != 30 || n.Started != 70 || n.DroppedCapacity != 0 || requests != 70 {
			t.Fatalf("catch-up was not bounded: %+v requests=%d", n, requests)
		}
		if got := maxDelay(r.total); got != maxLateness {
			t.Fatalf("start delay max %v exceeds %v", got, maxLateness)
		}
	})
}

// A late wake-up at a phase boundary (or at the load deadline, for the final
// phase) must not discard the arrivals due just before it.
func TestLateWakeAcrossPhaseEnds(t *testing.T) {
	stages := []config.Stage{{Duration: "100ms", Rate: 1000}, {Duration: "100ms", Rate: 10}}
	for _, test := range []struct {
		name          string
		stages        []config.Stage
		past          time.Duration
		first, second int64
	}{
		{"into the next phase", stages, 5 * time.Millisecond, int64(maxLateness/time.Millisecond) - 5, 1},
		{"past the deadline", stages[:1], 5 * time.Millisecond, int64(maxLateness/time.Millisecond) - 5, 0},
		{"too late for the first phase", stages, maxLateness, 0, 1},
		{"too late for the run", stages[:1], maxLateness, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, _ := pace(t, pacedConfig(test.stages...), 100*time.Millisecond+test.past, nil)
				first := r.phases[0].Snapshot(time.Second).Counts
				if first.Scheduled != 100 || first.Started != test.first || first.DroppedScheduler != 100-test.first {
					t.Fatalf("first phase: %+v, want %d started", first, test.first)
				}
				if n := counts(r); n.Started != test.first+test.second {
					t.Fatalf("total: %+v, want %d started", n, test.first+test.second)
				}
			})
		})
	}
}

// At low rates one interval is longer than maxLateness. The newest due arrival
// is still sent, so a stall shorter than the interval loses nothing.
func TestLowRateSendsNewestDueArrival(t *testing.T) {
	for _, test := range []struct {
		late, delay time.Duration
		dropped     int64
	}{
		{900 * time.Millisecond, 900 * time.Millisecond, 0},
		{1500 * time.Millisecond, 500 * time.Millisecond, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			r, _ := pace(t, pacedConfig(config.Stage{Duration: "5s", Rate: 1}), test.late, nil)
			if n := counts(r); n.Scheduled != 5 || n.DroppedScheduler != test.dropped || maxDelay(r.total) != test.delay {
				t.Fatalf("late by %v: %+v start delay max %v", test.late, n, maxDelay(r.total))
			}
		})
	}
}

func TestLateJitterMatchesItsSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := pacedConfig(config.Stage{Duration: "100ms", Rate: 1000})
		c.ArrivalDistribution, c.Seed = "jitter", 42
		late := maxLateness + 30*time.Millisecond
		began := time.Now().Add(-late)
		cutoff := time.Now().Add(-maxLateness)
		r, requests := pace(t, c, late, nil)
		var overdue int64
		for i := range int64(100) {
			if !r.due(began, 100*time.Millisecond, i, 1000, i).After(cutoff) {
				overdue++
			}
		}
		// The newest arrival due at the cutoff is sent; older ones are missed.
		if n := counts(r); n.Scheduled != 100 || n.DroppedScheduler != overdue-1 || requests != n.Started {
			t.Fatalf("%d arrivals were due by the cutoff: %+v", overdue, n)
		}
	})
}

// Workers own interleaved global slots. Lateness is judged per slot, so sharing
// a rate between workers must neither lose nor duplicate arrivals.
func TestLateShardsMissOnlyOverdueSlots(t *testing.T) {
	for _, test := range []struct {
		late             time.Duration
		dropped, started int64
	}{
		{maxLateness - 5*time.Millisecond, 0, 100},
		{maxLateness + 30*time.Millisecond, 30, 70},
	} {
		synctest.Test(t, func(t *testing.T) {
			var total metrics.Counts
			for index := range 3 {
				r, _ := pace(t, pacedConfig(config.Stage{Duration: "100ms", Rate: 1000}), test.late, &Assignment{Index: index, Count: 3, Capacity: 10000})
				n := counts(r)
				total.Scheduled += n.Scheduled
				total.Started += n.Started
				total.DroppedScheduler += n.DroppedScheduler
			}
			if total.Scheduled != 100 || total.DroppedScheduler != test.dropped || total.Started != test.started {
				t.Fatalf("late by %v: %+v", test.late, total)
			}
		})
	}
}

func TestClosedAdmissionSendsNoOverdueArrivals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, err := pacedConfig(config.Stage{Duration: "100ms", Rate: 1000}).Validate()
		if err != nil {
			t.Fatal(err)
		}
		loadCtx, cancel := context.WithCancel(context.Background())
		cancel()
		var requests atomic.Int64
		r := runner{plan: p, total: metrics.New(), phases: []*metrics.Collector{metrics.New()}, client: &http.Client{Transport: instantTarget{&requests}}}
		r.runRate(context.Background(), loadCtx, time.Now().Add(-5*time.Millisecond))
		r.wg.Wait()
		if n := counts(&r); n.Started != 0 || n.DroppedScheduler != 100 || requests.Load() != 0 {
			t.Fatalf("closed admission still sent arrivals: %+v", n)
		}
	})
}

// Real timers on Linux wake about 1 ms late, which once discarded two thirds of a
// 2000/s schedule on an idle machine. Timer granularity affects every short window,
// while a stall on a busy CI machine affects some, so one clean window is enough.
func TestRealTimersKeepPace(t *testing.T) {
	best := int64(math.MaxInt64)
	for range 10 {
		r, _ := pace(t, pacedConfig(config.Stage{Duration: "100ms", Rate: 2000}), 0, nil)
		n := counts(r)
		if n.Scheduled != 200 {
			t.Fatalf("planned arrivals changed: %+v", n)
		}
		best = min(best, n.DroppedScheduler+n.DroppedCapacity)
		if best <= 10 {
			return
		}
	}
	t.Fatalf("scheduler cannot hold 2000 arrivals/s: at least %d of 200 dropped in every window", best)
}
