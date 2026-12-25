package rt

// ResetTextPanics forgets which types have panicked in UnmarshalText, so that
// a test of the line that ParseText logs once for each type can run more than
// once in a process. Tests only.
func ResetTextPanics() { textPanics.Clear() }
