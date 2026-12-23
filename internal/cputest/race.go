//go:build race

package cputest

// raceSlow is how many times over Within's limit stretches in a race
// build: the detector's instrumentation costs CPU itself, several times
// the code's own, and the limit is a guard against a hang, not a measure.
const raceSlow = 10
