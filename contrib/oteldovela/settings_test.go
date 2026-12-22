package oteldovela

import "github.com/LautaroTiamat/dovela"

// testSettings are Dovela's defaults for a test server, with these API keys
// and without the docs.
func testSettings(keys ...string) dovela.Settings {
	s := dovela.DefaultSettings()
	s.APIKeys = keys
	s.Docs.Enabled = new(false)
	return s
}
