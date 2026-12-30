//go:build unix

package grpcdovela

import "syscall"

// openNonblock opens the client CA file without waiting: see readCAs.
const openNonblock = syscall.O_NONBLOCK
