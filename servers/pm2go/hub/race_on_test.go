//go:build race

package hub

// raceOn shrinks the heavy log store tests: the SQLite build is about 20 times slower under the race detector.
const raceOn = true
