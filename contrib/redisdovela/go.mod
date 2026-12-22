module github.com/LautaroTiamat/dovela/contrib/redisdovela

go 1.26.0

require (
	github.com/LautaroTiamat/dovela v1.0.1
	github.com/alicebob/miniredis/v2 v2.41.0
	github.com/redis/go-redis/v9 v9.24.1
)

require (
	github.com/LautaroTiamat/dovela/messaging v1.0.1
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/yuin/gopher-lua v1.1.1 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/LautaroTiamat/dovela => ../..

replace github.com/LautaroTiamat/dovela/messaging => ../../messaging
