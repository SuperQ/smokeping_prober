package main

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// warmEstimator returns an estimator that has finished warm-up with
// all warm-up samples equal to base, so its median is exactly base.
func warmEstimator(t *testing.T, horizon time.Duration, base float64) *medianEstimator {
	t.Helper()
	e := newMedianEstimator(time.Second, horizon, 0) // warmN = minWarmupSamples
	for i := 0; i < minWarmupSamples; i++ {
		e.Update(base)
	}
	if !e.Warm() {
		t.Fatal("estimator not warm after warm-up samples")
	}
	return e
}

// relEqual compares two floats with a relative tolerance.
func relEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol*math.Abs(b)
}

func TestNoSampleYet(t *testing.T) {
	e := newMedianEstimator(time.Second, 5*time.Minute, 30*time.Second)
	if _, ok := e.Median(); ok {
		t.Fatal("Median() reports a value before any sample")
	}
	if e.Warm() {
		t.Fatal("Warm() true before any sample")
	}
}

func TestWarmupSize(t *testing.T) {
	cases := []struct {
		interval, warmup time.Duration
		want             int
	}{
		{time.Second, 30 * time.Second, 30},
		{500 * time.Millisecond, 30 * time.Second, 60},
		{time.Second, 2 * time.Second, minWarmupSamples}, // below minimum
		{time.Second, 0, minWarmupSamples},
	}
	for _, c := range cases {
		e := newMedianEstimator(c.interval, 5*time.Minute, c.warmup)
		if e.warmN != c.want {
			t.Errorf("interval=%v warmup=%v: warmN=%d, want %d", c.interval, c.warmup, e.warmN, c.want)
		}
	}
}

func TestWarmupExactMedian(t *testing.T) {
	e := newMedianEstimator(time.Second, 5*time.Minute, 5*time.Second) // warmN = 5

	// Samples and the expected median after each one (upper middle).
	steps := []struct{ in, want float64 }{
		{0.005, 0.005}, // [5]
		{0.001, 0.005}, // [1 5]       -> upper of two middles
		{0.004, 0.004}, // [1 4 5]
		{0.002, 0.004}, // [1 2 4 5]   -> upper of two middles
		{0.003, 0.003}, // [1 2 3 4 5]
	}
	for i, s := range steps {
		if e.Warm() {
			t.Fatalf("warm too early, before sample %d", i+1)
		}
		e.Update(s.in)
		if got, _ := e.Median(); got != s.want {
			t.Fatalf("after sample %d: median=%v, want %v", i+1, got, s.want)
		}
	}
	if !e.Warm() {
		t.Fatal("not warm after warmN samples")
	}
	if e.buf != nil {
		t.Fatal("warm-up buffer not released")
	}
}

func TestConstantInputStays(t *testing.T) {
	e := warmEstimator(t, 5*time.Minute, 0.025)
	for i := 0; i < 1000; i++ {
		e.Update(0.025)
	}
	if got, _ := e.Median(); got != 0.025 {
		t.Fatalf("median=%v, want 0.025", got)
	}
}

// The defining property of the horizon: a 2x jump of the RTT is followed
// in horizon/interval samples (300 for 5m at 1s).
func TestStepResponseMatchesHorizon(t *testing.T) {
	e := warmEstimator(t, 5*time.Minute, 0.020)

	n := 0
	for {
		m, _ := e.Median()
		if m >= 0.040*(1-1e-9) {
			break
		}
		e.Update(0.040)
		n++
		if n > 10000 {
			t.Fatal("median never reached the new level")
		}
	}
	if n < 299 || n > 301 {
		t.Fatalf("2x step took %d samples, want about 300", n)
	}
}

func TestOutlierMovesOneStep(t *testing.T) {
	e := warmEstimator(t, 5*time.Minute, 0.020)
	e.Update(0.200) // 10x spike
	got, _ := e.Median()
	if !relEqual(got, 0.020*e.step, 1e-12) {
		t.Fatalf("after one 10x outlier: median=%v, want %v", got, 0.020*e.step)
	}
}

func TestUpDownSymmetric(t *testing.T) {
	e := warmEstimator(t, 5*time.Minute, 0.020)
	for i := 0; i < 100; i++ {
		e.Update(1.0) // above: step up
	}
	for i := 0; i < 100; i++ {
		e.Update(0.001) // below: step down
	}
	if got, _ := e.Median(); !relEqual(got, 0.020, 1e-12) {
		t.Fatalf("after 100 up and 100 down: median=%v, want 0.020", got)
	}
}

// Noisy input with a known median: log-normal noise around 25 ms plus
// rare large spikes above it. The spikes shift the true median only a
// little (they are counted, not weighed), so the estimate must stay close.
func TestNoisyInputConverges(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2)) // fixed seed: deterministic test
	const base = 0.025
	e := newMedianEstimator(time.Second, 5*time.Minute, 30*time.Second)

	sample := func() float64 {
		if rng.Float64() < 0.02 {
			return base * 20 // 2% spikes of 500 ms
		}
		return base * math.Exp(0.1*rng.NormFloat64())
	}

	for i := 0; i < 3600; i++ { // one hour at 1 pps
		e.Update(sample())
	}
	got, _ := e.Median()
	// 2% of samples above shifts the true median up by about 0.5% here;
	// allow 2% for that plus the estimator's own wander.
	if !relEqual(got, base, 0.02) {
		t.Fatalf("median=%v, want %v within 2%%", got, base)
	}
}
