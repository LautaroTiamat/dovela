module github.com/LautaroTiamat/dovela/examples/bookstoresql

go 1.26.0

require (
	github.com/LautaroTiamat/dovela v1.0.1
	github.com/LautaroTiamat/dovela/contrib/redisdovela v1.0.1
	github.com/LautaroTiamat/dovela/contrib/sqldovela v1.0.1
	modernc.org/sqlite v1.64.0
)

require github.com/redis/go-redis/v9 v9.24.1 // indirect

require (
	github.com/LautaroTiamat/dovela/messaging v1.0.1
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
	modernc.org/libc v1.80.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

replace (
	github.com/LautaroTiamat/dovela => ../..
	github.com/LautaroTiamat/dovela/contrib/redisdovela => ../../contrib/redisdovela
	github.com/LautaroTiamat/dovela/contrib/sqldovela => ../../contrib/sqldovela
)

tool github.com/LautaroTiamat/dovela/cmd/dovela

replace github.com/LautaroTiamat/dovela/messaging => ../../messaging
