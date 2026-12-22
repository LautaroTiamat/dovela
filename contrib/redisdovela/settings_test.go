package redisdovela

import "github.com/LautaroTiamat/dovela"

// testSettings are Dovela's defaults for a test server, with these API keys
// and without the docs.
func testSettings(keys ...string) dovela.Settings {
	s := dovela.DefaultSettings()
	s.APIKeys = keys
	s.Docs.Enabled = new(false)
	return s
}

// rateLimited returns s with a rate limit per client of rps requests per
// second and burst at once; 0 and 0 turn it off.
func rateLimited(s dovela.Settings, rps float64, burst int) dovela.Settings {
	s.HTTP.RateLimitRPS, s.HTTP.RateLimitBurst = rps, burst
	return s
}
