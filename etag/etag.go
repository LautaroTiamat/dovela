// Package etag writes and reads the entity tags of optimistic concurrency
// (RFC 9110 §8.8.3 and §13.1).
//
// A resource with a numeric version (a row version, a counter, a timestamp)
// sends it as a strong ETag:
//
//	return dovela.Response[ItemResponse]{Header: http.Header{"ETag": {etag.Version(it.Version)}}, Body: ...}
//
// A write sends it back in If-Match. Versions reads the header, and the
// adapter applies the change only if the row still has one of those versions,
// in the same statement (WHERE version = ?), so no other change can slip in
// between:
//
//	versions, conditional := etag.Versions[domain.Version](in.IfMatch)
//
// A GET endpoint that documents the header with //dovela:header ETag gets
// conditional requests for free: when If-None-Match names the version it
// returns, Dovela answers 304 Not Modified without a body.
package etag

import (
	"strconv"
	"strings"
)

// Version returns the strong entity tag of a version: 16 hexadecimal digits in
// quotes, such as "00000000000007d1".
func Version[V ~uint64](v V) string {
	const digits = "0123456789abcdef"
	var b [18]byte
	b[0], b[17] = '"', '"'
	for i := 16; i >= 1; i-- {
		b[i] = digits[v&0xf]
		v >>= 4
	}
	return string(b[:])
}

// Versions reads an If-Match header made of tags written by Version.
//
//   - Empty or "*": no condition. conditional is false and versions is nil.
//     ("*" only asks that the resource exists.)
//   - A list of tags: conditional is true, and versions holds the versions it
//     names. If-Match uses the strong comparison, which compares the exact
//     text: weak tags (W/"…"), malformed tags and tags written differently
//     (other letter case, missing zeros) never match. When none is valid,
//     versions is empty but not nil, so the write must be refused.
func Versions[V ~uint64](ifMatch string) (versions []V, conditional bool) {
	ifMatch = strings.TrimSpace(ifMatch)
	if ifMatch == "" || ifMatch == "*" {
		return nil, false
	}
	versions = []V{}
	for _, t := range strings.Split(ifMatch, ",") {
		t = strings.TrimSpace(t)
		if len(t) != 18 || t[0] != '"' || t[17] != '"' {
			continue
		}
		v, err := strconv.ParseUint(t[1:17], 16, 64)
		if err != nil || Version(v) != t {
			continue
		}
		versions = append(versions, V(v))
	}
	return versions, true
}

// Matches reports whether an If-None-Match header names tag. It uses the weak
// comparison of RFC 9110 §13.1.2: W/"x" matches "x", and "*" matches any tag.
// An empty header or tag matches nothing.
func Matches(ifNoneMatch, tag string) bool {
	tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
	ifNoneMatch = strings.TrimSpace(ifNoneMatch)
	if tag == "" || ifNoneMatch == "" {
		return false
	}
	if ifNoneMatch == "*" {
		return true
	}
	for _, t := range strings.Split(ifNoneMatch, ",") {
		if strings.TrimPrefix(strings.TrimSpace(t), "W/") == tag {
			return true
		}
	}
	return false
}
