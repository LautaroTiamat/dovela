//go:build race

package respond

// raceEnabled reports a build with -race, where sync.Pool drops items on
// purpose and allocation counts mean nothing.
const raceEnabled = true
