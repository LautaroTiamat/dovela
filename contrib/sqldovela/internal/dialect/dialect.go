// Package dialect holds what the stores of sqldovela (outbox, queue, tasks) share to
// write the same statement for every database.
package dialect

import (
	"hash/fnv"
	"regexp"
	"strconv"
	"strings"
)

// The dialects, as the packages with a store name them.
const (
	Postgres  = "postgres"
	MySQL     = "mysql"
	SQLServer = "sqlserver"
	SQLite    = "sqlite"
)

// Known reports whether d is one of the dialects.
func Known(d string) bool {
	switch d {
	case Postgres, MySQL, SQLServer, SQLite:
		return true
	}
	return false
}

var table = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

// ValidTable reports whether name is a plain table name, with an optional
// schema.
func ValidTable(name string) bool { return table.MatchString(name) }

// Rebind rewrites the ? placeholders of query for d.
func Rebind(d, query string) string {
	var prefix string
	switch d {
	case Postgres:
		prefix = "$"
	case SQLServer:
		prefix = "@p"
	default:
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r != '?' {
			b.WriteRune(r)
			continue
		}
		n++
		b.WriteString(prefix + strconv.Itoa(n))
	}
	return b.String()
}

// Marks is n placeholders separated by commas.
func Marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// Script joins statements into a script for migration tools.
func Script(sts []string) string {
	var b strings.Builder
	for _, st := range sts {
		b.WriteString(st)
		b.WriteString(";\n")
	}
	return b.String()
}

// MigrationLock is the statement that takes the lock called name until its
// transaction ends, empty when d needs none. PostgreSQL and SQL Server check
// that a table is missing and create it in two steps, so two replicas could
// both find it missing. MySQL does it in one, and its DDL is not
// transactional; SQLite has one writer.
func MigrationLock(d, name string) string {
	switch d {
	case Postgres:
		h := fnv.New64a()
		_, _ = h.Write([]byte(name))
		return "SELECT pg_advisory_xact_lock(" + strconv.FormatInt(int64(h.Sum64()), 10) + ")"
	case SQLServer:
		return "DECLARE @r INT; EXEC @r = sp_getapplock @Resource = N'" + name + "', @LockMode = 'Exclusive', @LockOwner = 'Transaction', @LockTimeout = 60000; " +
			"IF @r < 0 THROW 51000, N'another migration holds the lock', 1"
	}
	return ""
}

// Truncate is s in n characters at most.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
