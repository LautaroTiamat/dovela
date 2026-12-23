// Package faultinfo gives the runtime what package fault records about an
// error but does not export. It depends on nothing, so that package fault
// keeps depending only on the standard library and on Dovela itself.
package faultinfo

// DroppedExtensions returns the names of the extensions that
// (*fault.Error).WithExtension left out of err, a *fault.Error, because they
// broke its rules: at most 16 names, in the order of the calls. It returns nil
// for any other error. Package fault sets it when it is initialized.
var DroppedExtensions func(err error) []string
