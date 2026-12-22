module github.com/LautaroTiamat/dovela/contrib/rabbitdovela

go 1.26.0

require (
	github.com/LautaroTiamat/dovela v1.0.0
	github.com/LautaroTiamat/dovela/messaging v1.0.0
	github.com/rabbitmq/amqp091-go v1.17.0
)

require (
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/LautaroTiamat/dovela => ../..

replace github.com/LautaroTiamat/dovela/messaging => ../../messaging
