package oidcdovela

import "github.com/LautaroTiamat/dovela"

// testSettings are Dovela's defaults for a test server, with these API keys
// and without the docs.
func testSettings(keys ...string) dovela.Settings {
	s := dovela.DefaultSettings()
	s.APIKeys = keys
	s.Docs.Enabled = new(false)
	return s
}

// ssoSettings turn on the docs for every account of the provider, and
// reserve sending to the role docs-send.
func ssoSettings() dovela.Settings {
	s := testSettings()
	s.Docs.Enabled = new(true)
	s.Docs.ReadRoles, s.Docs.SendRoles = []string{"*"}, []string{"docs-send"}
	return s
}
