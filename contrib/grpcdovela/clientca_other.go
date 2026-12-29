//go:build !unix

package grpcdovela

// openNonblock is nothing where files are not opened that way: readCAs
// refuses what is not a regular file before it opens it.
const openNonblock = 0
