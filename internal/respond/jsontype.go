package respond

import "strings"

// maxVendorSubtype bounds the subtype of VendorJSON before its "+json".
const maxVendorSubtype = 81

// VendorJSON reports whether mt is a JSON media type that an application may
// declare for its responses (//dovela:produces): "application/", a subtype in
// lower case that ends in "+json", and no parameters. It is the grammar
//
//	^application/[a-z0-9][a-z0-9!#$&^_.+-]{0,80}\+json$
//
// without application/problem+json, which is the type of errors. Nothing but
// such a type passes: no space, no ";" and no upper case, so no parameter and
// no second type can hide in the value. It does not allocate.
func VendorJSON(mt string) bool {
	const prefix, suffix = "application/", "+json"
	if len(mt) <= len(prefix)+len(suffix) || len(mt) > len(prefix)+maxVendorSubtype+len(suffix) {
		return false
	}
	if mt[:len(prefix)] != prefix || mt[len(mt)-len(suffix):] != suffix || mt == "application/problem+json" {
		return false
	}
	sub := mt[len(prefix) : len(mt)-len(suffix)]
	for i := 0; i < len(sub); i++ {
		switch c := sub[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && strings.IndexByte("!#$&^_.+-", c) >= 0:
		default:
			return false
		}
	}
	return true
}
