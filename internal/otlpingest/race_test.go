//go:build race

package otlpingest

// The race detector makes sync.Pool drop items at random, so what a call
// allocates says little, and it slows large batches down about 20 times.
const raceEnabled = true
