package main

import (
	"math"
	"slices"
	"time"
)

// minWarmupSamples is the lower bound for the warm-up buffer, so that a
// very short (or zero) warmup still gives an exact median of several
// samples instead of trusting the very first reply.
const minWarmupSamples = 5

// medianEstimator tracks a running median of RTT samples for one probe.
//
// Phase 1 (warm-up): the first warmN samples are kept and the estimate is
// the exact median of what has been collected so far.
//
// Phase 2 (streaming): no samples are kept. On every sample the estimate
// is multiplied by step if the sample is above it, or divided by step if
// it is below. This is the "frugal" median: only the sign of the
// deviation matters, never its size, so outliers move it by one step.
//
// Not safe for concurrent use: it is called only from the goroutine of
// its own pinger (OnRecv), see collector.go.
type medianEstimator struct {
	step   float64   // multiplicative step, slightly above 1.0
	warmN  int       // number of warm-up samples
	buf    []float64 // warm-up samples; nil once warm
	median float64   // current estimate, seconds
	has    bool      // at least one sample seen
	warm   bool      // warm-up finished
}

// Compile-time check that medianEstimator satisfies the interface the
// collector expects. If a method is missing or has a wrong signature,
// the build fails here instead of somewhere far away.
var _ medianTracker = (*medianEstimator)(nil)

// newMedianEstimator builds an estimator for a probe with the given ping
// interval. horizon is the time the streaming estimate needs to follow a
// 2x change of the path RTT. warmup is the duration of the exact-median
// phase. interval and horizon must be > 0 (validated in config).
func newMedianEstimator(interval, horizon, warmup time.Duration) *medianEstimator {
	// Doubling takes horizon/interval samples, each moving the estimate
	// by logStep in log scale, so logStep = ln(2) * interval / horizon.
	logStep := math.Ln2 * interval.Seconds() / horizon.Seconds()

	n := int(warmup / interval)
	if n < minWarmupSamples {
		n = minWarmupSamples
	}

	return &medianEstimator{
		step:  math.Exp(logStep),
		warmN: n,
		buf:   make([]float64, 0, n),
	}
}

// Update feeds one RTT sample in seconds. The caller guarantees rtt > 0.
func (e *medianEstimator) Update(rtt float64) {
	e.has = true

	if !e.warm {
		// The order of samples does not matter for a median, so the
		// buffer is simply kept sorted in place.
		e.buf = append(e.buf, rtt)
		slices.Sort(e.buf)
		// Upper middle element: the true middle for odd length, the
		// upper of the two middles for even length.
		e.median = e.buf[len(e.buf)/2]

		if len(e.buf) >= e.warmN {
			e.warm = true
			e.buf = nil // let the GC free the buffer
		}
		return
	}

	switch {
	case rtt > e.median:
		e.median *= e.step
	case rtt < e.median:
		e.median /= e.step
	}
	// rtt == e.median: no change.
}

// Median returns the current estimate in seconds and false if no sample
// has been seen yet.
func (e *medianEstimator) Median() (float64, bool) {
	return e.median, e.has
}

// Warm reports whether the warm-up phase is over.
func (e *medianEstimator) Warm() bool {
	return e.warm
}
