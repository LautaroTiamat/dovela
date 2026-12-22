//go:build race

package rt

// raceEnabled reports a build with -race, where sync.Pool drops items on
// purpose and allocation counts mean nothing.
const raceEnabled = true
