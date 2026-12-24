module github.com/LautaroTiamat/dovela/contrib/kafkadovela

go 1.26.0

require (
	github.com/LautaroTiamat/dovela v1.2.0
	github.com/LautaroTiamat/dovela/messaging v1.2.0
	github.com/twmb/franz-go v1.22.4
	github.com/twmb/franz-go/pkg/kadm v1.20.1
	github.com/twmb/franz-go/pkg/kmsg v1.15.3
)

require (
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/LautaroTiamat/dovela => ../..

replace github.com/LautaroTiamat/dovela/messaging => ../../messaging
