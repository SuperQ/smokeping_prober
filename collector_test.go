package main

import (
	"io"
	"log/slog"
	"math"
	"testing"
	"time"

	probing "github.com/prometheus-community/pro-bing"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

// fakeTracker stands in for the real estimator: it reports a fixed
// median and records what it was fed.
type fakeTracker struct {
	median  float64
	has     bool
	warm    bool
	updates []float64
}

func (f *fakeTracker) Median() (float64, bool) { return f.median, f.has }
func (f *fakeTracker) Warm() bool              { return f.warm }
func (f *fakeTracker) Update(rtt float64) {
	f.updates = append(f.updates, rtt)
	f.has = true
}

// setup builds one probe with the given tracker and wires the collector,
// exactly like main() does, but without starting the pinger.
func setup(t *testing.T, m medianTracker) (*probing.Pinger, []string) {
	t.Helper()
	logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	labelNames := []string{"ip", "host", "source", "tos"}
	rttHist := initMetrics(labelNames,
		[]float64{0.01, 0.1},
		[]float64{0.5, 0.9, 1.0, 1.1, 2.0},
		0) // factor 0: classic buckets only, keeps the test simple

	pinger := probing.New("192.0.2.1") // TEST-NET-1, never pinged here
	if err := pinger.Resolve(); err != nil {
		t.Fatal(err)
	}
	probes := []probe{{pinger: pinger, labels: map[string]string{}, median: m}}
	c := NewSmokepingCollector(probes, labelNames, *rttHist)
	return pinger, c.buildLabelValues(&probes[0], "")
}

// recv simulates one echo reply arriving.
func recv(p *probing.Pinger, rtt time.Duration) {
	p.OnRecv(&probing.Packet{Rtt: rtt, IPAddr: p.IPAddr(), TTL: 64})
}

// ratioHist reads the ratio histogram for one label set.
func ratioHist(t *testing.T, vals []string) *dto.Histogram {
	t.Helper()
	m := &dto.Metric{}
	obs := pingResponseRatio.WithLabelValues(vals...)
	if err := obs.(prometheus.Metric).Write(m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram()
}

func TestMedianGaugeAbsentBeforeFirstReply(t *testing.T) {
	setup(t, &fakeTracker{})
	if n := testutil.CollectAndCount(pingResponseMedian); n != 0 {
		t.Fatalf("median series before first reply: got %d, want 0", n)
	}
}

func TestWarmupPublishesMedianButNoRatio(t *testing.T) {
	f := &fakeTracker{median: 0.020}
	p, vals := setup(t, f)

	recv(p, 25*time.Millisecond)

	if len(f.updates) != 1 || f.updates[0] != 0.025 {
		t.Fatalf("tracker updates: got %v, want [0.025]", f.updates)
	}
	if got := testutil.ToFloat64(pingResponseMedian.WithLabelValues(vals...)); got != 0.020 {
		t.Fatalf("median gauge: got %v, want 0.020", got)
	}
	if n := ratioHist(t, vals).GetSampleCount(); n != 0 {
		t.Fatalf("ratio samples during warm-up: got %d, want 0", n)
	}
}

func TestWarmRatioLandsInRightBucket(t *testing.T) {
	f := &fakeTracker{median: 0.020, has: true, warm: true}
	p, vals := setup(t, f)

	recv(p, 30*time.Millisecond) // ratio 1.5

	h := ratioHist(t, vals)
	// 0.030/0.020 is 1.4999999999999998 in float64, so compare with a tolerance.
	if h.GetSampleCount() != 1 || math.Abs(h.GetSampleSum()-1.5) > 1e-9 {
		t.Fatalf("count/sum: got %d/%v, want 1/1.5", h.GetSampleCount(), h.GetSampleSum())
	}
	// Classic buckets are cumulative: le=1.1 must be 0, le=2.0 must be 1.
	for _, b := range h.GetBucket() {
		want := uint64(0)
		if b.GetUpperBound() >= 2.0 {
			want = 1
		}
		if b.GetCumulativeCount() != want {
			t.Errorf("bucket le=%v: got %d, want %d", b.GetUpperBound(), b.GetCumulativeCount(), want)
		}
	}
}

func TestBelowMedianRatio(t *testing.T) {
	f := &fakeTracker{median: 0.040, has: true, warm: true}
	p, vals := setup(t, f)

	recv(p, 24*time.Millisecond) // ratio 0.6, e.g. right after a route change

	h := ratioHist(t, vals)
	for _, b := range h.GetBucket() {
		want := uint64(0)
		if b.GetUpperBound() >= 0.9 {
			want = 1
		}
		if b.GetCumulativeCount() != want {
			t.Errorf("bucket le=%v: got %d, want %d", b.GetUpperBound(), b.GetCumulativeCount(), want)
		}
	}
}

func TestZeroRTTIgnored(t *testing.T) {
	f := &fakeTracker{median: 0.020, has: true, warm: true}
	p, vals := setup(t, f)

	recv(p, 0)

	if len(f.updates) != 0 {
		t.Fatalf("zero RTT reached tracker: %v", f.updates)
	}
	if n := ratioHist(t, vals).GetSampleCount(); n != 0 {
		t.Fatalf("zero RTT reached ratio histogram")
	}
}

func TestNoTrackerIsNoop(t *testing.T) {
	p, vals := setup(t, nil)

	recv(p, 25*time.Millisecond)

	if n := testutil.CollectAndCount(pingResponseMedian); n != 0 {
		t.Fatalf("median series without tracker: got %d", n)
	}
	if n := ratioHist(t, vals).GetSampleCount(); n != 0 {
		t.Fatalf("ratio samples without tracker: got %d", n)
	}
}
