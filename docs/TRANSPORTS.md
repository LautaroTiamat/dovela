# Transports: gRPC and messaging

**English** · [Español](es/TRANSPORTS.md)

Besides HTTP, an application can serve its operations over gRPC and can start them from messages that arrive from a broker. No generated code is needed, and there is nothing to keep in sync. Each transport builds its contract from the operations that the analyzer found. It runs them through the same chain as an HTTP request, which includes:

- authentication;
- rate limits and load shedding;
- validation;
- traces, metrics and logs.

As a result, an operation behaves the same way whatever started it. Everything on this page is optional and off by default. An application that adds none of it serves HTTP exactly as before.

| You want | Use | Module |
|---|---|---|
| gRPC clients to call the API | `grpcdovela` | `contrib/grpcdovela` |
| To publish what happened, without losing messages | `messaging.Outbox` and `messaging.Relay`, with a store and a broker | `dovela/messaging` (a separate module), `contrib/sqldovela/outbox` or `contrib/gormdovela/outbox`, `contrib/redisdovela/streams`, `contrib/rabbitdovela` or `contrib/kafkadovela` |
| To run operations when messages arrive | `messaging.Consumer`, with an inbox | The same modules |
| Background jobs for this application, without a broker | [A queue in its database](JOBS.md) | `contrib/sqldovela/queue` or `contrib/gormdovela/queue` |
| Another transport (your own queue, a CLI...) | `dovela.Transport` and `Server.Invoke` | Your own |

## The core: operations, Invoke and Transport

`Server.Operations()` describes every operation. It gives the operation ID, method and path, security and scopes (`Operation.Scopes`, and `Operation.AnyScopes` for the scopes of `//dovela:anyscope`, of which one is enough), parameters, the JSON schemas of the body and the output, the success status and the error codes. This is the same information as the OpenAPI document, expressed as Go values.

`Server.Invoke(ctx, call)` runs one operation without going through the network. For example:

```go
res, err := srv.Invoke(ctx, dovela.Call{
	Operation: "books.get",
	Path:      map[string]string{"id": "42"},
	Header:    http.Header{"X-Api-Key": {key}},
	Transport: "cli",
})
if err != nil { ... }              // unknown operation or invalid call: nothing ran
if p := res.Problem(); p != nil {  // the operation answered with a problem
	log.Print(p.Status, p.Code, p.Detail)
}
```

- The call goes through the whole handler chain, but it runs only the operation it names. Health checks, the readiness check and the documentation cannot be invoked.
- Request headers are passed as they are. The exception is headers that only make sense on a network connection, such as `Host`, `Cookie`, `Origin` and `X-Forwarded-Proto`. Of the three headers that can name the client (`X-Forwarded-For`, `X-Real-IP` and `Forwarded`), only the one that `HTTP_CLIENT_IP_HEADER` chooses is kept, and the other two are dropped. By default, this is `X-Forwarded-For`. As over HTTP, it counts only when `RemoteAddr` is a trusted proxy (`HTTP_TRUSTED_PROXIES`). Cookie parameters (`cookie:"name"`) are therefore always empty through `Invoke`, and `Operations` leaves them out, so a gRPC request has no field for them. An operation that requires a cookie answers `400 invalid_input`. A `header:"Cookie"` input is a header parameter, but its value is dropped all the same.
- The `User-Agent` of `Call.Header` is what [`dovela.UserAgent`](OBSERVABILITY.md#your-own-audit-records) reports to the operation. Leave it out unless the transport knows the one of the end user. `grpcdovela` passes one only when the operation declares a `User-Agent` header parameter, from the field of the request message. `messaging` passes one only when the route sets it, or when the operation declares a `User-Agent` header parameter (see [Consuming](#consuming)).
- A path value that the router would rewrite is refused with an error. Examples are `a//b`, `./a` and a value with a trailing slash. Empty values, `.` and `..` are refused in the same way.
- An operation that has a body always receives one. If it is called without `Body`, it answers `400 body_required`, as over HTTP.
- `Result.Header` holds the response headers without `Content-Length`. The whole body is in `Result.Body`.
- A body sent with a `Content-Encoding` header other than `identity` is refused with `415 unsupported_content_encoding`, as over HTTP. Send the body uncompressed. `HTTP_ALLOWED_HOSTS` does not apply, because a call has no host.
- An operation that streams events or that is a WebSocket (`Operation.Stream`, see [Real time](REALTIME.md)) cannot be called with `Invoke`. The call returns `ErrStreamOperation`. `Server.InvokeStream` runs an operation that streams events (see [below](#streams-of-events-with-invokestream)). A WebSocket works only over HTTP. `grpcdovela` carries event streams when `GRPC_EVENTS` is set (see [Event streams](#event-streams)). Otherwise it leaves them out of its contract. A messaging route to any of these operations is refused at startup.
- An operation that answers with a [file](CONVENTIONS.md#files) (`Operation.FileTypes` lists its media types) can be called only with `Call.FileSink`, a function that receives the file. Without it, the call returns `ErrFileOperation`, and nothing runs.
  - The function is called at most once, when the operation answers a file with a 2xx status. It receives the response headers and the file. `File.Data` is valid only during the call, and `Result.Body` is nil.
  - While the function runs, the file is counted in the memory budget of bodies (`HTTP_BODY_MEMORY`), as it is while an HTTP response is written. Return when the file is sent, and bound that time. With no room in the budget, the operation answers `503 overloaded` and the function is not called.
  - The error of the function does not change the result. A function that panics makes the result a `500`.
  - A call with an `Idempotency-Key` that the operation honours does not depend on how long the function takes. When the file is one that the idempotency store keeps (up to `HTTP_IDEMPOTENCY_MAX_BYTES`), the response is stored first. The function then receives a copy of the file after the request has ended. The copy is counted in the same budget. A retry with the same key gets the stored response, and the operation does not run again. With no room for the copy, the result is `503 overloaded`, and the retry gets the file.
  - A file larger than `HTTP_MAX_FILE_BYTES` is answered with the same `500` as over HTTP. The `Range` and `If-Range` headers of the call are dropped, so the function always receives the whole file.
- An operation that takes an [upload](CONVENTIONS.md#uploads) as its body (`Operation.UploadTypes` lists its media types) can be called only with `Call.Upload`, which holds the media type, the name and the content of the file. Without it, the call returns `ErrUploadOperation`, and nothing runs. `Operation.Body` is nil for these operations, because the body is not JSON, and `Call.Body` is ignored.
  - The file is checked and read as over HTTP. Its media type comes first (`415 unsupported_upload_type`). Its content is read next, within `HTTP_MAX_BODY_BYTES` and the memory budget of bodies. An empty file answers `400 body_required`.
  - The media type and the name come only from `Call.Upload`. A `Content-Type` or `Content-Disposition` in `Call.Header` is ignored. A media type longer than 255 bytes is not accepted, and only the last 1024 bytes of a name are used.
  - A transport that receives the file in parts sets `Call.UploadBody`, a reader that takes the place of `Upload.Data`. It is read only after the caller is authenticated and the media type is accepted, so the transport holds nothing for a caller that is refused. Its `Read` must return when the context of the call ends. An error that wraps `os.ErrDeadlineExceeded` is answered `400 body_timeout`.
- `grpcdovela` carries files and uploads when `GRPC_FILES` is set (see [Files and uploads](#files-and-uploads)). Otherwise it leaves these operations out of its contract. A messaging route to one of them is refused at startup. Upgrade `grpcdovela` and `messaging` together with the root module. An older `grpcdovela` lists such an operation, and every call to it fails with `InvalidArgument`. An older `messaging` accepts the route, and its messages go to the dead letters.
- When the audit log is on (`AUDIT_LOG`), calls are recorded like HTTP requests, together with their `transport`.
- When `RemoteAddr` is empty, as for a caller in the same process, the IP rate limit does not apply. The per-caller limit still applies. The same holds for the limits that `//dovela:ratelimit` adds to an endpoint.
- The [limits of one endpoint](RESILIENCE.md#limits-of-one-endpoint) apply in part. The time of `//dovela:timeout` bounds the handler. Its `read=` and `write=` do nothing, because a call has no connection. `//dovela:maxbody` bounds `Body`. `HTTP_MAX_IN_FLIGHT_PER_CLIENT` counts a call for its caller, or for `RemoteAddr` when it has no caller.
- `Transport` names the transport that carried the call. It appears in the access log (`transport`), in `RequestEvent.Transport` for observers, and as the `dovela.transport` attribute of `oteldovela` spans and metrics. HTTP requests leave it empty.

The following function calls an operation that takes a file and answers with another:

```go
func convert(ctx context.Context, server *dovela.Server, csv []byte) ([]byte, error) {
	var pdf []byte
	res, err := server.Invoke(ctx, dovela.Call{
		Operation: "reports.convert",
		Upload:    &dovela.Upload{ContentType: "text/csv", Name: "report.csv", Data: csv},
		FileSink: func(_ http.Header, f dovela.File) error {
			pdf = bytes.Clone(f.Data) // f.Data is valid only during the call
			return nil
		},
		Transport: "cli",
	})
	if err != nil {
		return nil, err // the call cannot be made: nothing ran
	}
	if p := res.Problem(); p != nil {
		return nil, fmt.Errorf("%d %s: %s", p.Status, p.Code, p.Detail)
	}
	return pdf, nil
}
```

### Streams of events with InvokeStream

`Server.InvokeStream(ctx, call, sink)` runs an operation that streams events and returns when the stream has ended. The events go to the functions of a `dovela.EventSink`:

```go
func follow(ctx context.Context, server *dovela.Server, last string) (string, error) {
	res, err := server.InvokeStream(ctx, dovela.Call{
		Operation: "books.watchStock",
		Header:    http.Header{"Last-Event-Id": {last}},
		Transport: "cli",
	}, dovela.EventSink{
		Event: func(ctx context.Context, e live.Event[json.RawMessage]) error {
			if e.ID != "" {
				last = e.ID // where to resume from
			}
			if e.Kind != live.Data {
				return nil // a position, a heartbeat or a reset
			}
			_, err := fmt.Printf("%s\n", e.Data)
			return err
		},
	})
	if err != nil {
		return last, err // the call cannot be made: nothing ran
	}
	if p := res.Problem(); p != nil {
		return last, fmt.Errorf("%d %s: %s", p.Status, p.Code, p.Detail)
	}
	return last, nil // res.StreamEnd tells why it ended
}
```

- `Start` is optional. It is called once, with the response headers, before the first event. A call that is refused, for example for its credentials or its input, never reaches the sink. Its `Result` is the same problem that `Invoke` gives.
- `Event` is called with each event, in order and one at a time. `e.Kind` is `live.Data` for an event, `live.Position` for a position to resume from, and `live.Reset` when events were lost. A `live.Position` without an ID is a heartbeat. Ignore the kinds that you do not know. `e.Data` is the JSON of the event and is valid only during the call.
- `Event` must return when its context ends. That happens when the client takes too long to read, or when the call is canceled. Events that were waiting when the call was canceled still arrive, with a context that has ended. When the access of the caller ends (`credentials`, `ended`), no other event arrives, and the context of an `Event` in progress ends after one second.
- An error of `Start` or `Event` ends the stream as `client`. If it is or wraps a `fault.Error`, the stream ends as `error`, and that error is the problem of the `Result`. A panic also ends the stream as `error`, and the result is a `500`.
- The headers, the path and the query of the call are limited together to 32 KiB, as over HTTP. A larger call gets `431 headers_too_large`. A header value with control characters gets `400 invalid_input`.
- `Result.StreamEnd` is why the stream ended, with the [same values as over HTTP](REALTIME.md#how-a-stream-ends). Only `done` means that every event was delivered. When a failure ended the stream (`error`, `credentials`), the `Result` is that problem.
- The stream follows the same rules as over HTTP, including its limits, heartbeats and the check of the credentials every `HTTP_STREAM_RECHECK`. [`Server.EndStreams`](REALTIME.md#ending-the-streams-of-a-caller) ends it too, with the reason `ended`. It counts toward `HTTP_MAX_STREAMS` and `HTTP_MAX_STREAMS_PER_CLIENT`. With `HTTP_MAX_STREAMS=0`, at most 1000 streams of `InvokeStream` can be open at once in each replica.
- When the server stops, these streams end first, with `shutdown`. Once a `ListenAndServe` or `Serve` of a `Server` has ended, its `InvokeStream` starts no more streams, even if you serve it again: they end at once with `shutdown`. Create a new `Server` instead.

### Registering a transport

A `dovela.Transport` is any type with the methods `Name`, `Serve(ctx, srv)` and `Shutdown(ctx)`. Register it with `dovela.WithTransport(t)`, or with `svc.Use(dovela.WithTransport(t))` in the start function. `ListenAndServe` then does the following:

- It starts every transport alongside HTTP.
- If one transport fails, it stops all of them.
- On shutdown, it stops HTTP and the transports at the same time, within the shutdown timeout.

`Server.Ready(ctx)` runs the readiness checks. It is meant for transports that have their own health protocol.

## gRPC: grpcdovela

```sh
go get github.com/LautaroTiamat/dovela/contrib/grpcdovela
```

```go
type Config struct {
	dovela.Settings
	GRPC grpcdovela.Settings
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	if _, err := grpcdovela.Setup(svc, c.GRPC); err != nil { // nothing while GRPC_PORT is unset
		return nil, err
	}
	...
```

| Variable | Default | |
|---|---|---|
| `GRPC_PORT` | `0` | Port of the gRPC server, from `0` to `65535`. `0` turns the server off. |
| `GRPC_TLS_CERT_FILE`, `GRPC_TLS_KEY_FILE` | | PEM certificate and key. They must be set together. They are required in production, unless you use `GRPC_PLAINTEXT` or `grpcdovela.WithTLSConfig`. |
| `GRPC_CLIENT_CA_FILE` | | Certificate authorities for client certificates. When it is set, clients must present a certificate (mutual TLS). It requires the two variables above. |
| `GRPC_CLIENT_CA_RELOAD` | `0` | How often, at most, the file of `GRPC_CLIENT_CA_FILE` is checked for changes when a client connects. `0` reads the file once, at startup. Any other value must be at least `1s`. With the reload on, the file must be one that a reload accepts, also at startup, and the server closes each connection after about an hour (see [below](#the-contract)). |
| `GRPC_PLAINTEXT` | `false` | Serves without TLS in production. Use it behind a proxy or service mesh that terminates TLS. |
| `GRPC_REFLECTION` | on in development | Server reflection, used by `grpcurl`, Postman and other tools. It is on by default only with `APP_ENV=development`, because it lists every operation to anyone who can connect. |
| `GRPC_PACKAGE` | `<app>.v<major>` | Protobuf package, written as lowercase words separated by dots, such as `bookstore.v1`. The default uses the name and the major version of the application (`dovela.json`). If there is no version, or the version is `0.x`, the default uses `v1`. |
| `GRPC_SERVICE` | `<App>Service` | Service name in UpperCamelCase, such as `BookstoreService`. |
| `GRPC_MAX_MESSAGE_BYTES` | `1048576` | Maximum size of a request message. It is the gRPC equivalent of `HTTP_MAX_BODY_BYTES`. `//dovela:maxbody` does not raise it. The limit of the endpoint then applies to the JSON form of the message. |
| `GRPC_MAX_MESSAGE_ELEMENTS` | `100000` | Maximum number of fields, list elements and map entries in a request, including nested ones. Larger requests receive `RESOURCE_EXHAUSTED` before they are decoded. |
| `GRPC_DECODE_MEMORY_BYTES` | `268435456` | Memory available for decoding requests before authentication. The server decodes as many requests at once as fit in this memory, counting `GRPC_MAX_MESSAGE_ELEMENTS` for each one (about 256 bytes per element). With the defaults, this memory holds 10 requests. The number is at least 1. It is never more than the number of CPUs, or 4 on machines with fewer CPUs. Other requests wait. |
| `GRPC_MAX_CONCURRENT_STREAMS` | `100` | Maximum number of calls in progress on one connection. |
| `GRPC_READ_TIMEOUT` | `15s` | Time a call has to send its whole message. The message is read before authentication. When the time runs out, the call ends with `CANCELLED`. With `GRPC_FILES`, it is also the time that the rest of an upload has to arrive. |
| `GRPC_FILES` | `false` | Publishes the operations that take an upload or answer with a file, as streaming methods. Unary interceptors do not run for these methods. See [Files and uploads](#files-and-uploads). |
| `GRPC_WRITE_TIMEOUT` | `35s` | Time a client has to receive the file that a call answers with, from `1ms` to `5m`. When the time runs out, the call ends with `CANCELLED`. It is used only with `GRPC_FILES`. |
| `GRPC_EVENTS` | `false` | Publishes the operations that stream events, as server-streaming methods. Unary interceptors do not run for these methods. See [Event streams](#event-streams). |

At startup, the service checks these settings and stops if they cannot work. For example, it fails in production without TLS. The error message uses the language set in `APP_LANGUAGE`.

The server also limits what any connection can use, whoever opens it. Request metadata can take at most 64 KiB. A connection has 10 seconds to complete its handshake. A connection that stays idle for 5 minutes is closed. A connection whose keepalive pings arrive more often than once every 10 seconds is also closed.

`GRPC_FILES` and `GRPC_EVENTS` keep calls open while their clients may still send. For that reason, either of them also makes the server stricter with what it receives, for every method:

- The flow-control window of each call is fixed at 64 KiB. Without these settings, gRPC lets the window grow with the speed of the connection, up to 16 MiB. A client therefore cannot make the server hold more than 64 KiB that the operation has not read.
- `GRPC_READ_TIMEOUT` also covers the time that a message waits to be decoded. A message that waits longer is dropped with its call.
- The number of requests decoded at once also counts three times `GRPC_MAX_MESSAGE_BYTES` for each request. With the default `GRPC_MAX_MESSAGE_ELEMENTS`, this can change the number only when `GRPC_MAX_MESSAGE_BYTES` is above about 8 MiB.

Options given with `grpcdovela.WithServerOptions` come later and still win, as before.

### The contract

Each operation becomes one unary method, named after the operation ID. For example, `books.get` becomes `BooksGet`. WebSockets are left out. Operations that answer with files or that take uploads are left out too, unless `GRPC_FILES` is set, and so are operations that stream events, unless `GRPC_EVENTS` is set. They then become streaming methods (see [Files and uploads](#files-and-uploads) and [Event streams](#event-streams)). A deprecated operation becomes a method with `option deprecated = true`, also when `//dovela:deprecation` is what marks it. The type of a field follows the schema of the operation, so a type with [`//dovela:schema`](CONVENTIONS.md#types-that-encode-themselves) has the declared type in the contract.

- **Request message.** `<Method>Request` contains the path, query and header parameters as fields. The JSON body goes in a field named `body`. A parameter whose schema is an object or a map becomes a `string` field. A parameter with the option `date` is a `string` field (`2024-02-29`). So is a parameter of a type with `UnmarshalText`, except one that embeds `time.Time`, which is a `Timestamp` like `time.Time` itself. A list parameter is a repeated field, whether HTTP carries it as repeated values, as a `comma` list or as a list header. An element of a `comma` list still cannot contain a comma. Two parameters whose names become the same field, such as `filter[name]` and `filter_name`, make the contract fail to build.
- **Response message.** The response message is the named type of the output. For an unnamed object, it is `<Method>Response`. An array output is wrapped in a message with an `items` field. Any other output is wrapped in a message with a `value` field. An operation with no output returns `google.protobuf.Empty`. When an operation answers `null` and its output allows it, the operation returns the message without fields.
- **Field names.** Field names are the JSON names in snake_case. For example, `createdAt` becomes `created_at`, and the header `X-Tenant` becomes `x_tenant`. Each field keeps its JSON name as its `json_name`.
- **Types.** JSON schemas map to protobuf types as follows:
  - Integers become `int64`. They become `int32` when their format says so, and `uint64` for a Go `uint` or `uint64`.
  - Numbers become `double`, or `float` when their format says so. Booleans become `bool`.
  - `byte` strings (base64) become `bytes`. `date-time` strings become `google.protobuf.Timestamp`, which holds dates from 0001-01-01 to 9999-12-31. An operation that answers with a date outside that range fails.
  - Free-form objects become `google.protobuf.Struct`. Values of any JSON type become `google.protobuf.Value`, and so do lists and maps whose elements are lists or maps.
  - Maps become `map<string, T>`. A type that [`//dovela:schema object`](CONVENTIONS.md#types-that-encode-themselves) declares is a map of values of any type, `map<string, google.protobuf.Value>`. Protobuf does not tell a map without entries from a map that is absent, so an object without members arrives as a field that was left out.
  - Scalars are `optional`. A field that the client leaves out is therefore absent, as it would be in JSON. Required fields are validated in the same way as over HTTP.
- **Field numbers.** Field numbers come from a hash of the field name. Adding, removing or reordering fields never changes the numbers of the other fields. The contract therefore stays compatible as the application grows, in the same way as the HTTP API. Two field names in one message rarely get the same number. This happens in about one message out of 600 with 30 fields. When it happens, the server does not start, and the error names both fields. Rename the new field to fix it. A new field can never take the number of a field that clients already use. The server also refuses to start when two operation IDs produce the same method name, or when two fields of one message produce the same field name.
- **Message names.** Nested objects that have no name of their own become messages named after their position, such as `CreateBookRequestBody`. When two different schemas would get the same name, the second one gets a number, such as `Book2`. Names are not sent over the wire, so existing clients keep working. However, code generated from a new `.proto` file may give such a message a different name. To avoid this, give the schemas distinct names.

The certificate files are read again when they change. The server checks them at most every 10 seconds. A renewed certificate, for example one written by cert-manager or a mounted secret, is therefore served without a restart. If the new files cannot be loaded, the server keeps the old certificate. To serve TLS with your own `tls.Config` instead, use `grpcdovela.WithTLSConfig(cfg)`.

The CA file of `GRPC_CLIENT_CA_FILE` is read once, at startup, unless `GRPC_CLIENT_CA_RELOAD` is set. It is off by default because the file decides who can connect. With `GRPC_CLIENT_CA_RELOAD=1m`, for example:

- The server checks the file when a client connects, at most once a minute. A changed file applies to the connections that are opened after the check.
- A changed file is used only when all of it can be read. It must be a regular file of at most 1 MiB. It must hold at least one certificate, every certificate must parse, and no PEM block may be cut short. Otherwise the server keeps the authorities that it has, and logs an error. The error is repeated every 10 minutes for as long as the file on disk is not the one in use.
- The same rules apply to the file that the server starts with. A file that a reload would refuse stops the startup, and the error says why. Without this, the server would start and then refuse every later version of the file that still has the same fault, so an authority that you remove would stay trusted. Two common causes are an old certificate that Go does not parse, and a comment that contains the text `-----BEGIN`. Without `GRPC_CLIENT_CA_RELOAD`, the startup reads the file as before and skips what it cannot read.
- A FIFO, a device or a directory at that path is never opened or read. If reading the file does not return, for example on a network mount that hangs, the connections that arrive wait for it for at most 2 seconds. After that they are accepted with the authorities in use, and the server logs an error.
- Replace the file with a rename, as Kubernetes does with secrets, and mount it read-only.
- A connection that is already open is not verified again. For that reason, the server closes each connection after one hour, to which gRPC adds up to 10 % at random, and gives its calls 30 seconds to finish. Clients connect again by themselves. An authority that you remove therefore stops being usable after at most the reload interval plus 66 minutes and 30 seconds.
- That bound is the `MaxConnectionAge` of gRPC's keepalive parameters. **If your application passes its own `grpc.KeepaliveParams` with `grpcdovela.WithServerOptions`, its value replaces the parameters of the transport as a whole.** Connections are then closed only if your value sets `MaxConnectionAge` and `MaxConnectionAgeGrace`. Set `MaxConnectionIdle` there too, which the transport sets to 5 minutes. The transport cannot see that option, so it logs nothing. To cut every connection at once, restart the service.
- TLS sessions are not resumed, so every new connection is verified against the current file.

The setting has no effect with `grpcdovela.WithTLSConfig`, or without `GRPC_CLIENT_CA_FILE`. The service logs a warning in both cases.

`grpcdovela.New` is the low-level constructor. It knows nothing about the service, so it does not apply the settings that `Setup` derives from the service. It does not require TLS in production. It treats an unset `GRPC_REFLECTION` as off. It writes its errors in English. Use `Setup` whenever possible.

Clients can get the contract in two ways:

- **Reflection.** Reflection is on in development, for example `grpcurl -plaintext localhost:9090 list`. It serves the contract, the well-known types and gRPC's own services. It never serves other `.proto` files linked into the binary. This applies to lookups by name, by symbol and through extension queries. Extension queries list only the extensions that the public files declare.
- **A `.proto` file.** `grpcdovela.Proto(srv, settings)` returns a `.proto` file for `protoc` or `buf`. Reflection serves the same file as `bookstore/v1/service.proto`, which is the package name with slashes. Write the file from a test or a small command, and generate clients from it.

The standard health service (`grpc.health.v1.Health`) answers with the result of the readiness checks. It answers for the service `""` and for the full name of the service, such as `bookstore.v1.BookstoreService`. A `Check` for another name receives `NOT_FOUND`, and a `Watch` for another name receives the status `SERVICE_UNKNOWN`. The health service needs no credentials. For that reason, all its calls share one result, which is refreshed at most once a second. At most 100 `Watch` streams can be open at once. Watchers learn about changes within about 6 seconds, because the status is checked every 5 seconds from a result that is at most one second old. Watchers receive `NOT_SERVING` when the server shuts down.

#### Files and uploads

With `GRPC_FILES=true`, an operation that takes an [upload](CONVENTIONS.md#uploads) or answers with a [file](CONVENTIONS.md#files) becomes a streaming method. The file travels in parts, so its size does not depend on `GRPC_MAX_MESSAGE_BYTES`. Publishing these operations never changes the method or the messages of another operation.

```proto
// An operation that takes an upload: the client sends one or more messages.
rpc ReportsImport(stream ReportsImportRequest) returns (Report);
// An operation that answers with a file: the server sends one or more messages.
rpc ReportsExport(ReportsExportRequest) returns (stream ReportsExportResponse);
// Both at once.
rpc ReportsConvert(stream ReportsConvertRequest) returns (stream ReportsConvertResponse);

message ReportsImportRequest {
  // ... the parameters, as for any operation ...
  ReportsImportRequestBody body = 176224;
}

message ReportsImportRequestBody {
  optional bytes data = 202946;          // the content, or a part of it
  optional string content_type = 129257; // one of the media types of the operation
  optional string name = 123189;         // the file name, optional
}

message ReportsExportResponse {
  optional bytes data = 202946;          // a part of the content
  optional string content_type = 129257; // in the first message
  optional string name = 123189;         // in the first message, when the file has a name
  optional string content_encoding = 106144; // in the first message, when the content is encoded
}
```

- **Sending an upload.** Send the parameters, `body.content_type` and `body.name` in the first message. Send the content in `body.data` of the first message, or in the messages that follow, in order. Only `body.data` is read from the messages after the first. Parts of 16 to 64 KiB work well, and each message must fit in `GRPC_MAX_MESSAGE_BYTES`. Close the sending side when the file is complete. An operation that takes an upload and answers with JSON returns its usual response message.
- **Receiving a file.** The first message holds `content_type` and, when the file has one, `name`. Each message holds a part of the content. Join the parts in order. A part has at most 32 KiB today, but do not rely on that size. An empty file is one message without `data`. The file is complete only when the call ends with `OK`. Discard what you received when the call ends with another status. An answer without a file, such as `204`, ends with `OK` and no message. The response headers arrive as header metadata before the first part.
- **Encoded content.** A handler may answer content that is already compressed and set `Content-Encoding` (see [Files](CONVENTIONS.md#files)). The first message then holds that value in `content_encoding`, for example `gzip`. The joined content is encoded with it, so decode it before you use it. The field is absent for content that is not encoded. This is separate from gRPC's own compression of messages, which needs nothing from you. The message of an upload has no such field: an encoded upload is refused, as over HTTP.
- **Limits.** The limits are those of HTTP, and there is no size setting for gRPC. An upload is bounded by `HTTP_MAX_BODY_BYTES` (`RESOURCE_EXHAUSTED`, with the reason `body_too_large`), and a file by `HTTP_MAX_FILE_BYTES`. Both are counted in the memory budget of bodies (`HTTP_BODY_MEMORY`), which they share with HTTP bodies and files. With no room in it, the call ends with `UNAVAILABLE` (`overloaded`). Outside the budget, gRPC holds one part of an upload on its way in, and for a moment a second copy of that part, both after authentication. It also holds at most 96 KiB of a file on its way out. `GRPC_MAX_MESSAGE_BYTES` bounds each part, not the file, so it does not need to be raised.
- **Upload speed.** The window of a call is fixed at 64 KiB, so a client sends at most 64 KiB of an upload for each round trip to the server, whatever its bandwidth. The rest of an upload has one `GRPC_READ_TIMEOUT` in all. The largest upload is therefore about `GRPC_READ_TIMEOUT` divided by the round-trip time, times 64 KiB. With the default of 15 seconds, that is about 19 MiB at 50 ms (300 round trips) and about 6 MiB at 150 ms (100 round trips). A larger upload ends with `CANCELLED` and `400 body_timeout`, even when `HTTP_MAX_BODY_BYTES` allows it and HTTP accepts it. For larger uploads from distant clients, raise `GRPC_READ_TIMEOUT`. It is also the time that every call has to send its first message before authentication, so raise it only as far as you need. The same window applies to the request of every other method once `GRPC_FILES` is on. This matters only for messages over 64 KiB.
- **Idempotency keys.** An `idempotency-key` works as over HTTP (see [Idempotency](IDEMPOTENCY.md)). For a file that the store keeps, up to `HTTP_IDEMPOTENCY_MAX_BYTES`, the response is stored before the file is sent. A client that reads slowly, or that is cut by `GRPC_WRITE_TIMEOUT`, therefore gets the stored file when it retries with the same key, and the operation does not run again. Such a file is sent from a copy that is counted in the memory budget. With no room for the copy, the call ends with `UNAVAILABLE` (`overloaded`), and the retry gets the file. A larger file is not stored, over gRPC as over HTTP, and a retry runs the operation again.
- **A memory limit.** Set `MEMORY_LIMIT` or `HTTP_BODY_MEMORY`. Without a known memory limit there is no budget, over gRPC as over HTTP, and the transport logs a warning at startup.
- **Before authentication.** The server reads only the first message before it authenticates the caller, within the limits of any call. It asks for the rest of the upload after the rate limits, authentication and the check of the media type. A caller that is refused never makes the server receive a second message.
- **Timeouts.** The rest of an upload must arrive within `GRPC_READ_TIMEOUT`, counted from the moment the server asks for it. Otherwise the operation records `400 body_timeout`. A client has `GRPC_WRITE_TIMEOUT` to receive a file. In both cases the call ends with `CANCELLED`. Until then, a client that stalls keeps the room of its file in the budget and its place among the requests in flight: 15 and 35 seconds by default. One connection can run `GRPC_MAX_CONCURRENT_STREAMS` such calls, as over HTTP/2. Protect these operations as you protect file endpoints over HTTP, with authentication, rate limits and `HTTP_MAX_IN_FLIGHT`.
- **Metadata.** The media type and the name of an upload come only from the first message. Metadata such as `content-disposition` never sets them. The media type and the name of a file travel in the messages, not as metadata. `File.Inline` is not sent.
- **Interceptors.** For gRPC these methods are streams, so **unary interceptors do not run for them**. If a unary interceptor of your application enforces something, such as an authorization of its own or an audit record, add a stream interceptor that enforces the same before you set `GRPC_FILES`. Otherwise the upload and file methods are published without it. Authentication, scopes and rate limits of Dovela are not affected, because they run inside the operation. gRPC tells the server about unary interceptors only when a unary call arrives, so the server logs a notice at its first unary call, and not at startup. Stream interceptors given with `grpcdovela.WithServerOptions` run for these methods. An interceptor must keep the context of the call, or one derived from it. The transport uses that context to end a call whose client stalls, and it refuses the call with `INTERNAL` when it finds another one.

#### Event streams

With `GRPC_EVENTS=true`, an operation that [streams events](REALTIME.md) becomes a server-streaming method. The client sends one message with the parameters, and the server sends one message for each event. Publishing these operations never changes the method or the messages of another operation, and turning `GRPC_FILES` on or off does not rename their messages.

```proto
rpc BooksWatchStock(BooksWatchStockRequest) returns (stream BooksWatchStockEvent);

message BooksWatchStockRequest {
  optional string last_event_id = 249492 [json_name = "Last-Event-ID"]; // the parameter of the operation
}

message BooksWatchStockEvent {
  optional string id = 30895;    // the position of the event
  optional string event = 69676; // its name
  StockChange data = 202946;     // typed as the output of the operation
}
```

| Message | Meaning |
|---|---|
| With `event`, and `data` when the event has any | An event. `event` is `message` when the event has no name. |
| With only `id` | A position to resume from. Store it, as you do with the `id` of an event. |
| With `event` equal to `dovela.reset` | Events were lost. Load the state again, and store the `id` when there is one. |
| Without fields | A heartbeat, sent every `HTTP_STREAM_HEARTBEAT` when there are no events. Ignore it. |

- **Reconnecting.** gRPC clients do not reconnect a stream by themselves. Store the last `id` that you receive. When the call ends with `UNAVAILABLE`, or because the connection was lost, wait a random time between 1 and 5 seconds. Then call again with the stored value in `last_event_id`. Wait longer after each attempt that fails. The operation must declare the `Last-Event-ID` parameter for this to work (see [Resuming and resets](REALTIME.md#resuming-and-resets)).
- **Planned ends.** A stream ends with `UNAVAILABLE` after about `HTTP_STREAM_MAX_DURATION` and when the server stops. With `GRPC_CLIENT_CA_RELOAD`, the server also closes each connection after about an hour, and its streams end with it.
- **Limits.** Each stream takes one of the `HTTP_MAX_STREAMS` and `HTTP_MAX_STREAMS_PER_CLIENT`, which it shares with the streams over HTTP. It also takes one of the `GRPC_MAX_CONCURRENT_STREAMS` of its connection for as long as it is open. A client with many streams on one connection therefore has fewer calls left on it. Raise that setting, or use another connection for the streams.
- **Slow clients.** A client that does not read delays only its own stream. At most `HTTP_STREAM_PENDING_BYTES` of events (64 KiB) wait in the server, and gRPC holds at most 64 KiB and one message more. The server sends everything that waits at once and gives gRPC `HTTP_STREAM_WRITE_TIMEOUT` (15 seconds) to take all of it. If gRPC cannot, the call is canceled. With the default values, a client that reads less than about 64 KiB in 15 seconds while more events keep arriving is therefore cut too, even if it never stops reading. What gRPC holds is released when the client reads it or when its connection closes.
- **Shutdown.** The streams end as soon as the server stops, but gRPC waits until each client has read what was already sent. A client that does not read can therefore make the shutdown last for all of `HTTP_SHUTDOWN_TIMEOUT`. The transport then closes the connections, and `ListenAndServe` returns an error.
- **Parameters.** The parameters and the metadata of a call are limited together to 32 KiB, as over HTTP, because an open stream keeps them. A larger call ends with `RESOURCE_EXHAUSTED` (`headers_too_large`). A header parameter with control characters, such as a line break, ends it with `INVALID_ARGUMENT` (`invalid_input`). The methods that are not event streams do not have these two limits.
- **Credentials.** They are checked before anything is sent, and again every `HTTP_STREAM_RECHECK` (30 seconds). A stream whose key or token is no longer valid ends with `UNAUTHENTICATED`, or with `PERMISSION_DENIED` when a named key lost a scope that the operation requires.
- **Data that does not fit.** An event that cannot be written as the contract says, for example with a date outside the range of `Timestamp` or an ID that is not valid UTF-8, ends the call with `INTERNAL`, and the stream is recorded as `error`. The log says which field is wrong, without its value.
- **Interceptors.** Everything that [Files and uploads](#files-and-uploads) says about interceptors applies to these methods too. **Unary interceptors do not run for them.** Add a stream interceptor for whatever your application enforces before you set `GRPC_EVENTS`. If an interceptor gives the context a deadline, the call ends with `DEADLINE_EXCEEDED` when it passes, or with `CANCELLED` up to one second later when the client does not read.

### Calls

- **Request metadata.** Request metadata becomes the request headers, for example `authorization`, the API key header, `x-request-id`, `accept-language`, `if-match` and `traceparent`. gRPC's own keys are dropped. These are the keys that start with `:`, `grpc-*`, `content-type`, `te` and `user-agent`. Binary values (`-bin`) are also dropped, and so is `if-none-match`, because gRPC has no "not modified" response.
- **Response headers.** The headers `x-request-id`, `etag`, `location`, `last-modified`, `retry-after`, `content-language`, `deprecation`, `sunset` and `idempotent-replayed` are returned as header metadata. `//dovela:deprecation` and `//dovela:sunset` fill `deprecation` and `sunset` ([Deprecating an endpoint](CONVENTIONS.md#deprecating-an-endpoint)).
- **Problems.** A problem becomes a gRPC status. The status message is the problem's detail, or its title when it has no detail. The status carries these standard error details:
  - `ErrorInfo`, with the problem code as the reason, the application name as the domain, and the request ID. Each [extension](CONVENTIONS.md#error-extensions) of the problem is added to its metadata as `ext_<name>`, such as `ext_legacy_code`. The prefix keeps an extension from replacing `request_id`.
  - `BadRequest`, with the field errors.
  - `RetryInfo`, built from `Retry-After`.

| HTTP status | gRPC code |
|---|---|
| 400, 415, 422 | `INVALID_ARGUMENT` |
| 401 | `UNAUTHENTICATED` |
| 403 | `PERMISSION_DENIED` |
| 404, 410 | `NOT_FOUND` |
| 409 | `ABORTED` |
| 412, 428, other 4xx | `FAILED_PRECONDITION` |
| 413, 429 | `RESOURCE_EXHAUSTED` |
| 499 (the client disconnected) | `CANCELLED` |
| 405, 501 | `UNIMPLEMENTED` |
| 502, 503 | `UNAVAILABLE` |
| 504 | `DEADLINE_EXCEEDED` |
| other 5xx | `INTERNAL` |

The client's deadline becomes the request's deadline. When the client cancels a call, the operation is canceled too.

Some calls cannot be turned into a request, for example when a parameter is not valid or a path parameter is missing. These calls end with `INVALID_ARGUMENT` before the operation runs. A panic, or an answer that does not match the operation's schema, ends the call with `INTERNAL`. The error is logged together with the operation. The connection continues to serve the other calls.

A method with an upload or a file ([`GRPC_FILES`](#files-and-uploads)) ends as follows:

| Outcome | gRPC code |
|---|---|
| The file was sent, or the answer has no file (`204`) | `OK` |
| A problem, also after parts of a file were sent | The code of its status, with the same error details |
| Sending the file failed in the server, for example a panic in an interceptor | `INTERNAL` |
| A part of an upload is over `GRPC_MAX_MESSAGE_BYTES` | `RESOURCE_EXHAUSTED`. The operation records `413 body_too_large`. |
| The call ended without a message | `INVALID_ARGUMENT`. For a method without an upload, gRPC itself answers `INTERNAL`. |
| The client left, did not send the rest of its upload in time, or did not read its file in time | `CANCELLED` |
| The server does not let the transport call the operation | `UNIMPLEMENTED` |

A method that streams events ([`GRPC_EVENTS`](#event-streams)) ends as follows. The first column has the value of `stream_end` in the access log:

| Outcome | gRPC code |
|---|---|
| `done`: the operation sent all its events | `OK` |
| The stream did not start: a problem, such as `429 too_many_streams` or `503 overloaded` | The code of its status, with the same error details |
| `error`, `credentials` | The code of the problem, with the same error details |
| `max_duration`, `shutdown`, `ended` | `UNAVAILABLE`. Call again to continue. |
| `slow`: the client did not read in time | `CANCELLED` |
| `client`: the client canceled the call, or its deadline passed | `CANCELLED` or `DEADLINE_EXCEEDED` |
| `error`: an event does not match the contract, or an interceptor panicked while an event was sent | `INTERNAL` |

## Messaging: outbox, relay and consumer

The `dovela/messaging` package connects the application to a broker without losing messages. It is a separate module, installed with `go get github.com/LautaroTiamat/dovela/messaging`. It has three parts:

1. **Outbox.** A use case publishes messages through an outbound port. The outbox stores each message **in the same transaction** as the change that caused it. As a result, the message exists when the change is committed, and it does not exist when the change is not committed. A request that is rolled back publishes nothing, and neither does a simulation.
2. **Relay.** A transport that sends stored messages to the broker. While the broker is down, the relay retries with backoff, and the messages wait in the database.
3. **Consumer.** A transport that receives messages and runs operations with them through `Invoke`. With an inbox, a message that is delivered twice runs only once.

Each part works through small interfaces:

- **Store.** `contrib/sqldovela/outbox` and `contrib/gormdovela/outbox` keep the outbox and the inbox in the application's own database (PostgreSQL, MySQL, SQL Server, SQLite).
- **Broker.** `contrib/redisdovela/streams` implements `Publisher` and `Subscriber` on [Valkey or Redis Streams](#valkey-and-redis-streams). `contrib/rabbitdovela` implements them on [RabbitMQ](#rabbitmq), and `contrib/kafkadovela` on [Kafka](#kafka). `contrib/sqldovela/queue` implements them on a table in the application's own database, for its [background jobs](JOBS.md).

These interfaces never get new methods, so a store or broker that you write yourself keeps compiling. New capabilities are added as optional interfaces, which the relay, the consumer and `oteldovela` detect. They are `Failer` and `BacklogReader` for stores, `InboxPurger` for inboxes, and `DeadLetterQueue` and `HookedBroker` for brokers. The stores and brokers in this repository implement all of them.

**Order.** Messages are not guaranteed to arrive in order, neither by topic nor by `Message.Key`. A failed message waits for its next attempt while later messages continue. The relay also publishes a retried message after newer ones. When order matters, have consumers order messages by a value in the payload, such as a version or a time.

### Publishing

The use case depends on a port, as with any other outbound call:

```go
// internal/ports
type Events interface {
	BookSold(ctx context.Context, bookID int64, quantity int) error
}

// internal/adapters/events
func NewOutbox(db *sql.DB) (*Outbox, error) {
	store, err := outbox.New(db, outbox.Postgres) // gormdovela/outbox: outbox.New(gormDB)
	if err != nil {
		return nil, err
	}
	return &Outbox{out: messaging.NewOutbox(store)}, nil
}

func (o *Outbox) BookSold(ctx context.Context, bookID int64, quantity int) error {
	m, err := messaging.NewMessage("books.sold", BookSold{BookID: bookID, Quantity: quantity})
	if err != nil {
		return err
	}
	m.Key = strconv.FormatInt(bookID, 10)
	return o.out.Publish(ctx, m)
}
```

Call the port inside the unit of work, together with the change:

```go
return s.uow.WithinTx(ctx, func(ctx context.Context) error {
	if err := s.books.RecordSale(ctx, id, qty); err != nil {
		return err
	}
	return s.events.BookSold(ctx, id, qty)
})
```

Each message receives a UUIDv7 ID (`messaging.NewID`). It also receives the request ID in its `X-Request-Id` header, so the consumer's logs can be traced back to the request. Every message needs a topic. A message published outside a transaction is still stored, but on its own. In that case, it may exist for a change that failed, or be missing for a change that was committed.

The tables are named `dovela_outbox` and `dovela_inbox`. You can choose other names with `outbox.WithTables`, and a schema prefix such as `events.outbox` is allowed. Times are stored as Unix milliseconds in every database. You can create the tables in two ways:

- Call `store.Migrate(ctx)` at startup. It creates the tables, or upgrades older ones to the current version (`outbox.SchemaVersion`). It can run at every start and in several replicas at once, because the replicas take turns.
- Add `store.Schema()` to your own migrations. It creates the tables at version `outbox.SchemaVersion`, so take note of that number. When a release increases it, the changelog says so. Then add `store.Upgrade(from)` as a new migration, passing the version that your tables have.

These are the outbox columns that an operator may want to inspect:

| Column | |
|---|---|
| `id`, `topic`, `msg_key` | The message ID (at most 100 bytes), its topic and its key (at most 255 characters each). |
| `payload`, `headers` | The payload, and the headers as a JSON object. |
| `created_ms`, `available_ms` | When the message was stored, and when its next attempt is due. |
| `attempts`, `last_error` | The number of claims so far, and the last error returned by the broker (at most 500 characters). |
| `owner`, `locked_ms` | The relay that holds the message, and until when. |
| `sent_ms` | When the message was published. `NULL` while it waits. |
| `failed_ms` | When the message was set aside (see [Relaying](#relaying)). `NULL` otherwise. |

The inbox has one row per processed message, with the columns `consumer`, `id` and `processed_ms`. The `consumer` column holds the group and the operation or topic, with at most 200 characters. A message ID from another producer that is longer than 100 bytes is recorded as its SHA-256 hash (`sha256:<hex>`).

On SQL Server, the text columns are `NVARCHAR`. These are the IDs, topics, keys, headers, errors and the inbox consumers. Characters outside the database's code page are therefore stored unchanged. With `VARCHAR`, a signed message whose topic or key contains such characters would fail verification. Different keys could also become the same key, for example `Ł` and `L`, or `東京` and `??`. Tables that you create yourself must also use `NVARCHAR`. `store.Schema()` already does.

### Relaying

```go
broker, err := streams.Setup(svc, c.Redis, c.Streams) // the server of REDIS_URL
if err != nil {
	return nil, err
}
svc.Use(dovela.WithTransport(messaging.NewRelay(store, broker, c.Outbox, messaging.WithRelayLogger(svc.Logger))))
```

`c.Outbox` is a `messaging.RelaySettings` value. It is read together with the rest of the configuration:

| Variable | Default | |
|---|---|---|
| `OUTBOX_INTERVAL` | `1s` | Pause between polls while the outbox is empty. Minimum `10ms`. |
| `OUTBOX_BATCH` | `100` | Number of messages published at a time, from `1` to `1000`. |
| `OUTBOX_LEASE` | `30s` | How long a relay holds the messages it claimed. After that time, another replica may publish them. Minimum `1s`. |
| `OUTBOX_MAX_BACKOFF` | `5m` | Longest wait before a failed message is published again. The wait grows exponentially from one second, with jitter between half and all of the wait. Minimum `1s`. |
| `OUTBOX_MAX_ATTEMPTS` | `20` | Number of claims after which a message that the broker refuses on its own is set aside. |
| `OUTBOX_RETENTION` | `168h` | How long sent messages and inbox records are kept. The relay purges them at most once an hour. `0` keeps them. Messages that were set aside are kept. |

Every replica can run a relay. Relays lease messages from each other, so a message is normally published once. If a relay dies while it holds a lease, another replica publishes its messages when the lease expires. In that case, the messages may be sent twice. Leases compare the clocks of the replicas. Keep the clocks synchronized with NTP, with a difference well below `OUTBOX_LEASE`.

While the broker is down, the relay waits longer after each consecutive failure. It waits twice `OUTBOX_INTERVAL` after the first failure, and doubles the wait up to `OUTBOX_MAX_BACKOFF`. This way, a broker outage does not turn into load on the database. For tests and tools, `relay.Flush(ctx)` publishes one batch. It returns the number of messages it claimed and the error of a failed publish. `relay.Wake()` makes the relay check the outbox immediately, instead of at the end of `OUTBOX_INTERVAL`. Call it after you store a message that should be sent soon.

**Feeds.** You can pass `messaging.PublishFeeds(broker, feeds...)` in place of the broker. The same relay then sends the events of a `messaging.Feed` to the application's live hub, and the other messages to the broker. See [Real time](REALTIME.md#when-to-publish). Topics that start with `dovela.live.` belong to feeds.

**Messages the broker refuses.** Each batch is sent in one call to the broker. The broker may accept some messages and refuse others, for example a message for a stream of the wrong type or a message without a topic. In that case, it returns a `*messaging.PublishError` that names the refused messages. The other messages are marked as sent immediately, and the relay continues without waiting. Each refused message is retried with its own backoff. The store sets a message aside when it is refused permanently (`messaging.Permanent`), or when it is still refused after `OUTBOX_MAX_ATTEMPTS` claims. A message that is set aside stays in the table with its error and is never claimed again, so it cannot block the outbox. The relay logs it as an error. An outage, where the whole call fails, never sets messages aside, because the messages are not the cause. The brokers also report an outage when the server is full, loading or read-only. They do the same when the connection cannot be established because of its certificate, its credentials or its database. Claims made during an outage still count towards `OUTBOX_MAX_ATTEMPTS`. A row whose headers cannot be read, for example because someone changed it by hand, is also set aside. The store logs it (`outbox.WithLogger`).

`store.Failed(ctx, limit)` lists up to 1000 messages that were set aside, oldest first. It includes their topic, error, attempts and times. Once the cause is fixed, `store.RetryFailed(ctx, ids...)` makes them due again and resets their attempts to zero. It returns how many messages it found. A store that does not implement `Failer` retries such messages forever and logs each attempt as an error.

`Shutdown` lets a batch in progress finish within `OUTBOX_LEASE`. If the shutdown timeout passes first, `Shutdown` returns and the batch finishes in the background.

### Consuming

```go
consumer, err := messaging.NewConsumer(broker, "billing", []messaging.Route{
	{Topic: "books.sold", Operation: "invoices.create", Header: http.Header{"X-Api-Key": {c.EventsKey}}},
}, messaging.WithInbox(store))
if err != nil {
	return nil, err
}
svc.Use(dovela.WithTransport(consumer))
```

This is how a message becomes a call:

- **Group.** Each message reaches one replica of the group. Name the group after the application that consumes the messages.
- **Body.** The message payload is the operation's body.
- **Parameters.** Path, query and header parameters take their values from the message headers with the same name. A message header holds one value. A `comma` list and a header list read their elements from it (`ids: 1,2,3`), and a repeated query slice gets one element. A `User-Agent` header parameter therefore takes the header of the message. [`dovela.UserAgent`](OBSERVABILITY.md#your-own-audit-records) then reports it, so audit records hold the value that the publisher chose. Credential headers are the exception, as the next item explains.
- **Headers.** `Route.Header` adds request headers to every call, for example the API key of a secured operation. `Route.Credentials` is a function that returns additional headers for each message. These headers replace the `Route.Header` headers that have the same name. This lets credentials that rotate, such as an API key read from a file or a token that expires, take effect without a restart. For a `bearer` operation, `oidcdovela.NewTokenSource` provides this function. Its `Credentials` method obtains an access token for the service and renews it before it expires (see [Authentication](AUTHENTICATION.md#tokens-for-the-services-own-calls)). If the function fails, the message is retried. If the error is `messaging.Permanent`, the message is moved to the dead letters instead. Other message headers reach the operation only when they are used for tracing or localization (`X-Request-Id`, `traceparent`, `tracestate`, `Accept-Language`). A message never brings its own credentials: Dovela never copies its `Authorization`, `Proxy-Authorization` or `Cookie` header, or the API key header (`security.api_key_header`), into the call. This holds even when the operation declares that header as a parameter. Only `Route.Header` and `Route.Credentials` set these headers.

The operation's answer decides what happens to the message. The table uses the Valkey and Redis variables. With RabbitMQ, the variables start with `RABBITMQ_` instead of `STREAMS_`. With Kafka, they start with `KAFKA_`.

| Answer | Message |
|---|---|
| Success | Acknowledged. |
| 408, 425, 429, 499, 5xx except 501 (a dependency is down, or the server is overloaded or stopping) | Retried after `STREAMS_RETRY_DELAY` by any replica. |
| 501 (the deployment does not offer the operation) | Moved to the dead letters immediately. Requeue them once the deployment offers it. |
| Any other problem (invalid payload, not found, conflict) | Moved to the dead letters immediately. |
| Delivered `STREAMS_MAX_ATTEMPTS` times | Moved to the dead letters. |
| A panic in the operation or around it | Handled like a 5xx answer. The message is retried and then moved to the dead letters. The process keeps running. |
| The process dies while handling it | Another replica retries it. After `STREAMS_MAX_ATTEMPTS` deliveries plus three more, it is moved to the dead letters without running. This prevents a message that crashes the process from doing so forever. Messages that were handled together with it each time may also be moved. Requeue them. |

A consumer of `messaging` v1.0.x retries a `501` like any other `5xx`, until the attempts run out. Upgrade `messaging` together with the root module.

`NewConsumer` needs a group and at least one route. Each route needs a topic and exactly one of `Operation` and `Handle`. A topic can have only one route. `Header` and `Credentials` apply only to operations, and `NewConsumer` refuses a route with `Handle` that sets them. At startup, `Serve` checks that every route names an existing operation that is not a stream, does not answer with a file and does not take an upload. A message whose headers cannot form a call goes to the dead letters, for example when a path parameter is missing or is `.` or `..`. The same happens to a message whose topic has no route.

The consumer is the transport named `messaging`. Its calls carry that name in logs, metrics and the audit log. `messaging.WithConsumerLogger` sets its logger. Without it, the consumer uses `slog.Default`. With `HTTP_MAX_IN_FLIGHT_PER_CLIENT`, the routes that send the same credential count as one client ([Rate limits](RESILIENCE.md#rate-limits)). Routes without a credential are not counted.

A limit by caller, of the server or of a `//dovela:ratelimit`, counts all the messages that send the same credential as one caller. A message over the limit gets `429`, and is retried like any other temporary failure, without waiting for `Retry-After`. After its last attempt it goes to the dead letters. For example, with `//dovela:ratelimit 10/h`, most messages of a burst of 50 end there. Do not put a limit with a long window on an operation that a consumer calls. Give the consumer an operation of its own without the limit, or handle the message with `Route.Handle`, which has no rate limits. If messages are already in the dead letters for this reason, remove the limit and requeue them.

**A function instead of an operation.** Use `Route.Handle` for work that is not an operation of the API:

```go
{Topic: "books.sold", Handle: messaging.HandleJSON(stats.BookSold)}, // func(ctx context.Context, e BookSold) error
```

`HandleJSON` decodes the payload. A `Handle` function that you write yourself receives the whole `messaging.Message`. There is no request around the function, so there are no credentials, rate limits or validation. Check what you receive. The function's error is handled like the answer of an operation. These errors send the message to the dead letters: a `fault` that blames the message (invalid, not found, conflict), a `fault.NotImplemented`, a `messaging.Permanent` error, and a payload that is not the expected JSON. Any other error is retried, and so is a `fault` with `WithRetryAfter`. The inbox works in the same way, with the topic in place of the operation.

**The inbox.** Delivery is at least once. A message may arrive twice, for example after a timeout or a replica restart. With `WithInbox(store)`, the consumer records each message it processed. The record is written in the same transaction as the operation's changes. Both are committed together, and a repeated message is skipped. Without an inbox, make the operations idempotent.

The records are kept per group and operation (`billing:invoices.create`). For a function, they are kept per group and topic. If you rename the operation of a route, or the group, the messages delivered after the rename are processed again. Where a relay runs, the relay's `OUTBOX_RETENTION` purges old records. A service that only consumes purges its own records with `messaging.WithInboxRetention(d)`. It purges within a minute of starting and then every hour. For this, the inbox must implement `messaging.InboxPurger`, as the stores in this repository do. A message that is delivered again after its record was purged runs again, for example a dead letter requeued much later. The exception is a message whose signature is older than `MESSAGING_SIGNATURE_MAX_AGE`. Keep the retention longer than dead letters wait, and not shorter than that signature age. `OUTBOX_RETENTION` and `MESSAGING_SIGNATURE_MAX_AGE` are both 7 days by default. Otherwise, a message replayed in between runs again. When the consumer verifies signatures, `WithInboxRetention` logs a warning if the retention is shorter than the signature age. For `OUTBOX_RETENTION`, you must check this yourself. Message IDs are compared using the collation of the database. Where the collation ignores case, which is the default in MySQL and SQL Server, two IDs that differ only in case count as one. The outbox uses UUIDs as IDs. Keep this in mind for other producers.

### Signing messages

Without signing, anyone who can write to the broker or to the outbox table can start the operations routed from a topic. Signing is optional and prevents this. Producers sign each message with HMAC-SHA256, and consumers handle only messages signed with a key they know.

```go
// Producer: sign what the outbox stores.
sg, err := c.Signing.Signer() // nil while MESSAGING_SIGNING_KEYS is empty: nothing is signed
if err != nil {
	return nil, err
}
events := messaging.NewSignedOutbox(store, sg)

// Consumer: verify before running the operation.
consumer, err := messaging.NewConsumer(broker, "billing", routes,
	messaging.WithInbox(store), messaging.WithSigning(c.Signing))
```

`c.Signing` is a `messaging.SigningSettings` value. It is read together with the rest of the configuration:

| Variable | Default | |
|---|---|---|
| `MESSAGING_SIGNING_KEYS` | | Secret. Comma-separated keys in the form `id:secret`. The ID has 1 to 64 letters, digits, `.`, `_` or `-` (for example `2026-12`). The secret is in base64, with the standard or URL alphabet, and has at least 32 random bytes (for example, `openssl rand -base64 32`). The first key signs, and all keys verify. An empty value turns signing off. `MESSAGING_SIGNING_KEYS_FILE` reads the keys from a file. |
| `MESSAGING_SIGNATURE_MAX_AGE` | `168h` | Maximum age of a signature that consumers accept, counted from when the message was stored. Minimum `1m`. Keep it longer than the longest broker outage plus the consumer backlog. |
| `MESSAGING_ALLOW_UNSIGNED` | `false` | Consumers also accept unsigned messages. Use it while you roll out signing. Invalid signatures are still rejected. |

The signature covers the message ID, topic, key, payload and every header, including the headers that become parameters and the tracing headers. It also covers the key ID and the signing time. Each field is prefixed with its length. The signature travels in the `Dovela-Signature` header (`v1;kid=…;t=…;sig=…`). The time is in Unix milliseconds, and the HMAC is in unpadded base64url. Brokers and stores therefore need no changes. `Message.Time` is not covered, but the signing time is. A signature dated more than 5 minutes in the future is also refused, so keep the clocks of the services synchronized. Header names and values of a signed message must be valid UTF-8.

The outbox signs a message when it **stores** it, not when the relay publishes it. As a result, a row that someone without the key changes or adds in the outbox table also fails verification. The relay never holds the key.

A consumer with keys never handles a message that is unsigned, signed with an unknown key, altered, or older than the allowed window. It logs the rejection with the topic, the message ID and the reason, but never the payload. The message goes to the dead letters immediately, like any other permanent failure, and it is never retried. Within the window, the inbox skips a replayed message, because its ID is signed.

Without keys, nothing changes. Messages carry no signature, and consumers verify nothing.

**Rolling out.** Give every service the same keys. Then follow these steps:

1. Deploy the consumers with `MESSAGING_SIGNING_KEYS` and `MESSAGING_ALLOW_UNSIGNED=true`.
2. Deploy the producers with `MESSAGING_SIGNING_KEYS` and `NewSignedOutbox`.
3. When the messages stored before step 2 have been consumed, remove `MESSAGING_ALLOW_UNSIGNED` from the consumers.

**Rotating a key.** First, add the new key at the end of the key list of every service, and deploy. Next, move the new key to the first position and deploy. From then on, the new key signs messages. Finally, remove the old key once its last messages are older than `MESSAGING_SIGNATURE_MAX_AGE`.

You can also sign without the configuration helpers. `messaging.NewSigner(keys...)` signs and verifies messages (`Sign`, `Verify`), for messages published without an outbox. `messaging.ParseSigningKey` reads a key written as `id:secret`. `Verify` returns `messaging.ErrUnsigned`, or an error that wraps `messaging.ErrInvalidSignature`. The consumer options `WithSigningKeys`, `WithSignatureMaxAge` and `WithUnsignedMessages` configure the same settings as `WithSigning`.

### Valkey and Redis Streams

The `contrib/redisdovela/streams` package reads these variables into `streams.Settings`. `REDIS_URL` comes from `redisdovela.Settings`.

| Variable | Default | |
|---|---|---|
| `REDIS_URL` | | Secret. The server, in the same form as for [shared rate limits](RESILIENCE.md#shared-limits-redisdovela): `rediss://user:password@host:port/db`. Required. In production, it must include credentials and use `rediss://` (TLS), unless `REDIS_PLAINTEXT=true` allows `redis://`. `REDIS_CA_FILE` adds the certificate authorities of a private CA. |
| `STREAMS_PREFIX` | `dovela:stream:` | Prefix of every stream name. For example, the topic `books.sold` uses the stream `dovela:stream:books.sold`. On Redis Cluster, use a hash tag (`{dovela}:stream:`) so that a consumer's streams and dead letters share a slot. |
| `STREAMS_MAX_LEN` | `1000000` | Approximate length of each stream. Older entries are trimmed. Keep it well above how far consumers may fall behind. A message that is trimmed while it waits for another attempt is lost, and the loss is logged as an error. |
| `STREAMS_BATCH` | `16` | Number of messages read at a time, from `1` to `1000`. |
| `STREAMS_CONCURRENCY` | `4` | Number of messages that each replica processes at the same time, from `1` to `256`. Even with `1`, order is not kept, because a failed message waits `STREAMS_RETRY_DELAY` while the next ones are processed. |
| `STREAMS_RETRY_DELAY` | `30s` | Wait before a failed message is tried again (minimum `10ms`). It is also how long a stopped replica holds its messages. **Keep it above the time a replica needs to process what it read.** That time is roughly your slowest operation × `STREAMS_BATCH` × the topics of the consumer ÷ `STREAMS_CONCURRENCY`. A message that is still waiting or running after this delay may also be delivered to another replica, but never twice to the same replica. In that case, the replica that took it last decides whether it goes to the dead letters. |
| `STREAMS_MAX_ATTEMPTS` | `10` | Number of deliveries before a message goes to the dead letters. Every delivery counts, including those made while a dependency is down. For example, 10 attempts 30 seconds apart last about five minutes. |
| `STREAMS_DEAD_MAX_LEN` | `100000` | Exact number of dead letters kept per topic. Beyond this number, the oldest ones are dropped. Each drop is logged as an error and reported with the reason `dropped`, so an alert can detect it. |
| `STREAMS_DEAD_RETENTION` | | Dead letters older than this value are deleted. Each consumer checks every tenth of this value, and at least once a minute. When it is empty, dead letters are kept until they are requeued, discarded or dropped. |

Each consumer group is a stream consumer group. The first time, it is created from the start of the stream, so it receives the messages published before it existed, within `STREAMS_MAX_LEN`. A replica that stops cleanly removes itself from the group, unless it leaves messages for other replicas to take over. Messages are acknowledged in groups of up to 256 per command, without waiting for more to arrive. A replica that dies may therefore leave up to 512 messages that it already handled, and these are delivered again. [The inbox](#consuming) handles this case.

**When the server is down**, including when the service starts, consumers keep retrying and the rest of the service continues. The service stops only if the server refuses the consumers, for example because of credentials, permissions or a key of another type. **If the server loses its data**, for example after a restart without persistence or a `FLUSHALL`, the groups are created again and consumption continues. However, the messages that existed only on the server are lost. Run the server with persistence (`appendonly yes`). Messages that were not yet published remain safe in the outbox.

Messages from other producers also work. Add an entry to the topic's stream with the fields `id` (unique) and `payload`. You can also add `key`, `headers` (a JSON object of strings) and `time` (Unix milliseconds). Without an `id`, the message ID is `<topic>/<entry ID>`, which is the same in every delivery. The fields `group`, `entry`, `attempts`, `error` and `for_group` are reserved for the broker.

Dead letters go to the stream `dovela:stream:dead:<topic>`. Each entry has the fields of the original message plus `group`, `entry` (its ID in the topic's stream), `attempts` and `error`. The broker provides these methods to manage them:

| Method | |
|---|---|
| `DeadLetters(ctx, topic, after, count)` | Lists up to `count` dead letters of a topic, oldest first, starting after the one with the ID `after`. Use `""` for the first page. Each `DeadLetter` has its `ID`, the `Group` that gave up on it, `Attempts`, `Error` and the original `Message`. |
| `Requeue(ctx, topic, ids...)` | Sends dead letters back to their topic, **but only for the group that gave up on them**. The other groups of the topic acknowledge them without delivering them. The message keeps its ID, so a consumer with an inbox still runs it only once. Each dead letter is removed from the dead letters in the same atomic step, by a script that handles 100 at a time. Two requeues of the same dead letter therefore send it only once. Fix the cause first, because a message that fails again comes back. |
| `Discard(ctx, topic, ids...)` | Deletes dead letters permanently. |
| `DeadLetterStats(ctx, topics...)` | Returns, in one round trip, how many dead letters each topic has, since when the oldest one has been waiting, and the limit. Use it for a metric or an alert. Every replica sees the same streams, so aggregate the values with `max`, not with `sum`. |
| `AddHooks(hooks)` | Reports each message that moves to the dead letters, and each one that leaves them without being processed (requeued, discarded, expired or dropped). Use it for counters (`messaging.BrokerHooks`). `streams.WithHooks` does the same when the broker is created. |

These methods make up the interfaces `messaging.DeadLetterQueue` and `messaging.HookedBroker`. Tools and metrics can therefore work with any broker that implements them. The RabbitMQ and Kafka brokers implement them too. `Requeue` and `Discard` return how many dead letters they handled, and they skip the IDs that are no longer dead letters. A dead letter has its own `ID`, which is different from the message ID. On Valkey and Redis, it is the entry ID in the dead-letter stream. An ID in any other form is an error.

Permissions on Valkey or Redis. A service that only publishes needs `XADD`. A service that consumes also needs the consumer group commands and the script commands on the streams. On the dead-letter streams only, it needs a few more commands. These are `XLEN` to count the dead letters before adding one, `XTRIM` for `STREAMS_DEAD_RETENTION`, and `XRANGE` and `XDEL` for the methods above. With Valkey or Redis 7+, an ACL selector keeps those extra commands away from the topic streams:

```text
user app on >PASSWORD ~dovela:stream:* resetchannels -@all +@connection +xadd +xgroup|create +xgroup|delconsumer +xreadgroup +xack +xpending +xclaim +eval +evalsha (~dovela:stream:dead:* +xrange +xdel +xlen +xtrim)
```

Without `xgroup|delconsumer`, everything still works, but the consumers of stopped replicas remain listed in the group. Expose the dead-letter methods only to operators, because they show payloads and can start operations again.

### RabbitMQ

The `contrib/rabbitdovela` package replaces `streams`. Install it with `go get github.com/LautaroTiamat/dovela/contrib/rabbitdovela`. It requires RabbitMQ 3.13 or newer. The outbox, the relay, the consumer and the inbox stay the same:

```go
type Config struct {
	dovela.Settings
	Rabbit rabbitdovela.Settings
	// ...
}

broker, err := rabbitdovela.Setup(svc, c.Rabbit) // the server of RABBITMQ_URL
```

`Setup` checks the settings, writes to the service's logger, and disconnects when the service stops. `rabbitdovela.New` does none of this. If you use it, call `Close` after you stop the relays and consumers that use the broker. The broker connects the first time it is used, not at startup.

| Variable | Default | |
|---|---|---|
| `RABBITMQ_URL` | | Secret. For example, `amqps://user:password@host:5671/vhost`. Reserved characters in the password must be percent-encoded. Without a path, the virtual host is `/`. The only query parameter accepted is `heartbeat` (in seconds). Required. In production, it must use an account other than `guest` and use `amqps://` (TLS). |
| `RABBITMQ_CA_FILE` | | Certificate authorities of the server, in PEM, added to the system ones. For client certificates, use `rabbitdovela.WithTLSConfig`. |
| `RABBITMQ_PLAINTEXT` | `false` | Allows `amqp://` in production. Use it only for a server that is reached through a private network or through a sidecar that encrypts the traffic. |
| `RABBITMQ_PREFIX` | `dovela.` | Prefix of the name of everything the broker declares, at most 100 bytes. Producers and consumers must use the same prefix. |
| `RABBITMQ_DROP_UNROUTED` | `false` | Lets RabbitMQ drop the messages of a topic for which no group has a queue. When it is off, publishing such a message is refused. The outbox keeps the message and the relay tries again, up to `OUTBOX_MAX_ATTEMPTS`. |
| `RABBITMQ_PREFETCH` | `32` | Number of messages of each topic that a replica holds, including those being processed. From `1` to `10000`, and never fewer than `RABBITMQ_CONCURRENCY`. |
| `RABBITMQ_CONCURRENCY` | `4` | Number of messages that each replica processes at the same time, from `1` to `256`. Even with `1`, order is not kept. |
| `RABBITMQ_RETRY_DELAY` | `30s` | Wait before a failed message is tried again, from `1ms` to `24h`. After you lower it, the messages that are already waiting hold back the new ones until they leave. The messages of a replica that stopped are delivered again immediately. |
| `RABBITMQ_MAX_ATTEMPTS` | `10` | Number of deliveries before a message goes to the dead letters, from `1` to `100000`. If the last deliveries of a message ended without an outcome because the process died, the message goes to the dead letters after three more deliveries, without running. |
| `RABBITMQ_DEAD_MAX_LEN` | `100000` | Number of dead letters kept per topic. Beyond this number, the oldest ones are dropped. Each drop is logged as an error and reported with the reason `dropped`. |
| `RABBITMQ_DEAD_RETENTION` | | Dead letters older than this value are deleted. Each consumer checks every tenth of this value, and at least once a minute. When it is empty, dead letters are kept. |

The broker declares the objects it needs, and all of them are durable. For the group `billing` and the topic `books.sold`, these are:

| Name | |
|---|---|
| `dovela.events` | A topic exchange. Every message is sent to it with its topic as the routing key. |
| `dovela.q:billing:books.sold` | A quorum queue that holds the messages of the topic for the group. |
| `dovela.retry:billing:books.sold` | A quorum queue that holds failed messages for `RABBITMQ_RETRY_DELAY`. The messages return only to the queue of the group. A message leaves this queue only once it is in the group's queue. |
| `dovela.dead:books.sold` | A classic queue that holds the dead letters of the topic, for all groups. |
| `dovela.lock:books.sold` | It exists only while a replica reads or changes the dead letters, so that only one replica does so at a time. |

A message counts as published when RabbitMQ confirms that it stored the message in every queue of its topic. The message is acknowledged when the operation ends. When the connection is lost, including at startup, consumers keep retrying and the rest of the service continues. The service stops only if the server refuses the consumers at startup. Possible causes are credentials, a permission, or a queue that already exists with other arguments. When the server is short of memory or disk, it stops accepting messages. `Publish` then fails immediately, the outbox keeps the messages, and consumers continue.

In a cluster, `RABBITMQ_URL` still takes a single address. Use a DNS name or a load balancer that reaches every node. Quorum queues keep a copy on three nodes. Losing one node interrupts consuming and publishing for a few seconds, and no message is lost.

Differences from Valkey Streams:

- **A group receives what is published after its queue exists**, and nothing published before. Start the consumers of a topic once before its producers, or rely on the outbox, which holds the messages of a topic that has no queue. A second group added later receives messages from that moment on.
- **The queues of a group outlive it.** When an application stops consuming a topic permanently, delete its queue and its retry queue. Otherwise, they will fill the disk.
- **`Requeue` is not a single atomic step.** The message is first stored in the queue of its group and then deleted from the dead letters. Two requeues of the same message send it only once. However, if the process dies between the two steps, the message stays in both places. It keeps its ID, so a consumer with an inbox runs it only once.
- **Reading dead letters takes them off the queue for a moment.** AMQP cannot inspect a queue, so the messages are received and then returned to their place. Meanwhile, `DeadLetterStats` on another replica may count fewer messages. A page far from the start also takes longer. For example, 20,000 messages take about half a second. Do not read that queue with other tools at the same time.
- **The dead letters are in a classic queue**, which is the only queue type that keeps a returned message in its place. It survives a restart, but in a cluster it lives on a single node. While that node is down, the messages that should go to it are retried every `RABBITMQ_RETRY_DELAY` instead, and the dead-letter methods fail. Everything else continues, because the other queues are replicated.
- **Operations must finish within the server's `consumer_timeout`** (30 minutes by default). After that time, RabbitMQ closes the channel and delivers the message again.

Limits. A topic cannot contain `*` or `#`. The name of its dead-letter queue, including the prefix, can be at most 255 bytes. A message ID can be at most 255 bytes, and the headers and the key together at most 64 KiB. The headers `CC` and `BCC` are reserved. So are the headers that start with `dovela.`, `x-death`, `x-first-death`, `x-last-death`, `x-delivery-count`, `x-acquired-count` or `x-opt-`. `Publish` refuses a message that breaks these rules permanently (`messaging.Permanent`), and the relay sets it aside. A consumer group cannot contain `:`, and the names of its retry queues can also be at most 255 bytes. Otherwise, the consumer does not start.

Messages from other producers also work. Publish them to `dovela.events` with the topic as the routing key, as persistent messages, and with a unique `message_id`. The inbox needs that ID. Without it, a message delivered again after a crash gets a different ID. Headers that are not strings are ignored.

Permissions. An account that consumes, retries and manages the dead letters needs the following permissions on its virtual host. The default exchange is the way a message is sent to a single queue.

```sh
rabbitmqctl set_permissions -p prod billing '^dovela\.' '^(dovela\.|amq\.default$)' '^dovela\.'
```

An account that only publishes needs `'^dovela\.events$' '^dovela\.events$' '^$'`. With `amq.default`, an account can write to any queue of the virtual host. Give each application that should not have this access its own virtual host, and [sign the messages](#signing-messages).

### Kafka

The `contrib/kafkadovela` package replaces `streams`. Install it with `go get github.com/LautaroTiamat/dovela/contrib/kafkadovela`. It requires Apache Kafka 3.9 or newer. The outbox, the relay, the consumer and the inbox stay the same:

```go
type Config struct {
	dovela.Settings
	Kafka kafkadovela.Settings
	// ...
}

broker, err := kafkadovela.Setup(svc, c.Kafka) // the cluster of KAFKA_BROKERS
```

As with RabbitMQ, `Setup` checks the settings, writes to the service's logger, and disconnects when the service stops. With `kafkadovela.New`, you must call `Close` yourself. `kafkadovela.WithClientOptions` adds options of the Kafka client (`franz-go`). Options that the broker depends on are excluded, such as the group and the way offsets are committed.

| Variable | Default | |
|---|---|---|
| `KAFKA_BROKERS` | | The servers to connect to first, as `host:port` values separated by commas. The cluster provides the other servers. Required. |
| `KAFKA_USER`, `KAFKA_PASSWORD` | | The account (SASL). Both must be set together. The password is secret. Without them, the connection has no credentials. In production, this is logged as a warning, unless a client certificate or `WithClientOptions` provides other credentials. |
| `KAFKA_SASL_MECHANISM` | `SCRAM-SHA-512` | It can also be `SCRAM-SHA-256` or `PLAIN`. For other mechanisms, use `kafkadovela.WithClientOptions(kgo.SASL(…))`. |
| `KAFKA_TLS` | `false` | Encrypts the connections. Required in production, unless `KAFKA_PLAINTEXT=true`. |
| `KAFKA_CA_FILE` | | Certificate authorities of the servers, in PEM, added to the system ones. It requires `KAFKA_TLS=true`. For client certificates, use `kafkadovela.WithTLSConfig`. |
| `KAFKA_PLAINTEXT` | `false` | Allows connections without TLS in production. Use it only for servers that are reached through a private network or through a sidecar that encrypts the traffic. |
| `KAFKA_PREFIX` | | Prefix of the name of every Kafka topic, group and transactional ID. It can have at most 100 letters, digits, `.`, `_` or `-`. Producers and consumers must use the same prefix. |
| `KAFKA_MANUAL_TOPICS` | `false` | The broker never creates Kafka topics, and a missing topic is an error. |
| `KAFKA_PARTITIONS`, `KAFKA_REPLICATION_FACTOR` | `0` | Partitions and replication factor for the topics the broker creates, up to `10000` and `100`. `0` uses the defaults of the cluster (`num.partitions`, `default.replication.factor`). |
| `KAFKA_PREFETCH` | `128` | Number of messages that a replica holds. This includes the messages being processed and excludes those waiting for another attempt. From `1` to `100000`, and never fewer than `KAFKA_CONCURRENCY`. |
| `KAFKA_CONCURRENCY` | `4` | Number of messages that each replica processes at the same time, including messages of the same partition. From `1` to `256`. Even with `1`, order is not kept. |
| `KAFKA_RETRY_DELAY` | `30s` | Wait before a failed message is tried again, from `1ms` to `24h`. After you lower it, the messages that are already waiting wait at most the new time. |
| `KAFKA_MAX_ATTEMPTS` | `10` | Number of deliveries before a message goes to the dead letters, from `1` to `100000`. If the last deliveries of a message ended without an outcome because the process died, the message goes to the dead letters after three more deliveries, without running. |
| `KAFKA_DEAD_MAX_LEN` | `100000` | Number of dead letters kept per topic. Beyond this number, the oldest ones are dropped. Each drop is logged as an error and reported with the reason `dropped`. |
| `KAFKA_DEAD_RETENTION` | | Dead letters older than this value are deleted. Each consumer checks every tenth of this value, and at least once a minute. When it is empty, dead letters are kept. |

The broker uses the following Kafka topics and creates the ones that are missing. For the group `billing` and the topic `books.sold`, without a prefix, they are:

| Name | |
|---|---|
| `books.sold` | The messages of the topic, for all groups. |
| `dovela.retry.billing.books.sold` | The failed messages, held for `KAFKA_RETRY_DELAY`. Only that group reads this topic. |
| `dovela.dead.books.sold` | The dead letters of the topic, for all groups. It has one partition and is compacted. Each dead letter is a key, and deleting a dead letter writes the key without a value. |

A topic name can contain letters, digits, `.`, `_` and `-`. A group name can contain the same characters except the dot. A topic cannot start with `dovela.`, which is reserved. The name of its dead-letter topic (`<prefix>dovela.dead.<topic>`) can be at most 249 characters, and the same limit applies to the names of the retry topics. Kafka does not accept two topics whose names differ only in `.` and `_`.

A message counts as published when every in-sync replica has it. With a replication factor of 3 and `min.insync.replicas=2` on the cluster, losing one server loses no message. Publishing is interrupted for a few seconds, until Kafka elects another leader. When the connection is lost, including at startup, consumers keep retrying and the rest of the service continues. The service stops only if the cluster refuses the consumers at startup. Possible causes are credentials, a permission, the certificate, or a missing topic with `KAFKA_MANUAL_TOPICS`.

Differences from Valkey Streams:

- **Kafka's retention decides how far behind a group may fall** (`retention.ms`, 7 days by default). This also applies to messages that wait for another attempt. Anything that Kafka deletes before the group reads it is lost. The loss is logged as an error when the group reaches that point.
- **A group starts with the oldest message that Kafka has.** The same happens to a group that was stopped for longer than `offsets.retention.minutes` (7 days by default), because Kafka forgets the group's position. The inbox skips the messages it remembers, so keep the inbox retention above the retention of the topics.
- **Partitions limit how many replicas can share a topic.** With more replicas than partitions, some replicas stay idle. `KAFKA_CONCURRENCY` also applies within a partition, so a few partitions are enough.
- **One slow message holds back its replica** after `KAFKA_PREFETCH` other messages, because Kafka only records the point up to which a partition is done. If the process dies at that moment, the messages after the slow one are delivered again, including those already handled. Use [the inbox](#consuming).
- **Partitions are shared out again when replicas join or leave.** A replica that stops cleanly hands over its partitions immediately. A replica that dies holds its messages for 20 to 30 seconds. While this happens, a message that takes longer than 20 seconds may also be delivered to another replica.
- **`Requeue` and `Discard` are a single atomic step.** They use a Kafka transaction of up to 500 dead letters. Two requeues of the same message send it only once, even if the process dies. A requeued message waits behind the messages that are waiting for another attempt, so it arrives within `KAFKA_RETRY_DELAY`.
- **Deleted dead letters stay on disk for a while.** They are no longer listed, but Kafka erases their content only when it compacts the topic, a day or more later. The first request for the dead letters of a topic reads all of them, to find out which ones remain. Later requests read only what is new, and every page takes the same time.

**Large messages.** By default, Kafka accepts messages of about 1 MB. For larger messages, raise `max.message.bytes` on the topic and add `kafkadovela.WithClientOptions(kgo.ProducerBatchMaxBytes(n))`. The retry and dead-letter topics accept up to 16 MiB. Keep messages below that size. Otherwise, a message that fails cannot be moved and holds back its partition.

Messages from other producers also work. The record value is the payload, and the record headers are the message headers. Set a unique `dovela.id` header. Without it, the ID is the position of the message in Kafka (`topic/partition/offset`), which is the same in every delivery. The other headers that start with `dovela.` are reserved.

Permissions, with `KAFKA_PREFIX=prod.`. An account that consumes, retries and manages the dead letters needs the following ACLs:

```sh
kafka-acls.sh … --add --allow-principal User:billing --operation Read --operation Write --operation Describe --operation Create --topic prod. --resource-pattern-type prefixed
kafka-acls.sh … --add --allow-principal User:billing --operation Read --group prod.billing
kafka-acls.sh … --add --allow-principal User:billing --operation Write --operation Describe --transactional-id prod.dovela.dead. --resource-pattern-type prefixed
```

An account that only publishes needs `Write`, `Describe` and `Create` on its own topics, listed by their full names. With these permissions on the whole prefix, it could also write to the retry and dead-letter topics. [Sign the messages](#signing-messages) if others can write to the topics.

Without `Create`, set `KAFKA_MANUAL_TOPICS=true` and create the topics beforehand. The dead-letter topic needs exactly one partition and compaction:

```sh
kafka-topics.sh … --create --topic books.sold --partitions 12
kafka-topics.sh … --create --topic dovela.retry.billing.books.sold --partitions 12 --config max.message.bytes=16777216
kafka-topics.sh … --create --topic dovela.dead.books.sold --partitions 1 --config cleanup.policy=compact --config max.message.bytes=16777216 --config min.cleanable.dirty.ratio=0.1 --config segment.ms=86400000
```

### The dead-letters page

The documentation UI can show the dead letters and requeue or delete them. The page is at `DOCS_PREFIX/dead-letters` (**Dead letters** in the menu):

```go
svc.Use(dovela.WithDeadLetters(messaging.DeadLetterConsole(broker, "books.sold", "orders.paid")))
```

`messaging.DeadLetterConsole` adapts any `messaging.DeadLetterQueue`. It shows only the topics that you pass to it, and the page cannot read or change any other topic. For each topic, the page shows the count, the limit and the age of the oldest dead letter. For the selected topic, it shows 25 dead letters per page, with the group, attempts, error, message ID, key, headers and payload. The page shows the first 8 KiB of the payload. A JSON payload that fits in that limit is shown indented. Long headers and fields are also truncated. The page reads the whole messages from the broker, so a page of very large messages uses the same amount of memory. Each call to the broker has a limit of 5 seconds. Operators select some dead letters and choose **Requeue** or **Discard**, after a confirmation. A dead letter whose ID is longer than 64 bytes is shown but cannot be selected. Other admin implementations can implement `dovela.DeadLetterAdmin` directly.

Access to the page depends on `DOCS_DEAD_LETTER_ROLES`. When it is set, only single sign-on readers who hold one of the roles can see the page. Other readers receive `403`, and so does a session opened with the shared access key. When it is unset, every docs reader can use the page, so set it wherever single sign-on is enabled. Each requeue or discard, including each refused one, is recorded as `docs.dead_letters_requeue` or `docs.dead_letters_discard`, with the topic and the count (see [Authentication](AUTHENTICATION.md#signing-in-to-the-docs)). Each action handles at most 50 messages.

### Metrics

To report metrics with `oteldovela` (see [Traces and metrics](OBSERVABILITY.md)), connect it as follows:

```go
relay := messaging.NewRelay(store, broker, c.Outbox, messaging.WithRelayLogger(svc.Logger), messaging.WithRelayHooks(tel.RelayHooks()))
consumer, err := messaging.NewConsumer(broker, "billing", routes, messaging.WithInbox(store), messaging.WithConsumerHooks(tel.ConsumerHooks()))
err = tel.ObserveOutbox(store)
err = tel.ObserveDeadLetters(broker, "books.sold")
```

| Metric (Prometheus name) | |
|---|---|
| `dovela_messaging_relayed_total{messaging_destination_name, outcome}` | Messages handled by the relay, by outcome: `published`, `retry`, `set_aside`. Alert on any `set_aside`. |
| `dovela_messaging_handled_total{messaging_destination_name, outcome}` and `dovela_messaging_handle_duration_seconds` | Deliveries handled by a consumer, and how long they took, by outcome: `acknowledged`, `duplicate`, `retry`, `rejected`. |
| `dovela_messaging_outbox_pending`, `dovela_messaging_outbox_failed`, `dovela_messaging_outbox_oldest_age_seconds` | The outbox backlog. If the age of the oldest pending message keeps growing, the relay is not publishing. |
| `dovela_messaging_dead_letters{messaging_destination_name}`, `…_oldest_age_seconds`, `…_limit` | The dead letters of each topic. |
| `dovela_messaging_dead_letters_added_total{messaging_destination_name, messaging_consumer_group_name}` | Messages moved to the dead letters. Alert on the rate, not only on the total. |
| `dovela_messaging_dead_letters_removed_total{messaging_destination_name, reason}` | Dead letters that left, by reason: `requeued`, `discarded`, `expired`, `dropped`. Alert on any `dropped`, because those messages are lost. |

When traces are on, `tel.ConsumerHooks()` also creates a span named `process <topic>` for each run of a function route (`Route.Handle`). The span follows the message's `traceparent`. Operations get the same spans as any request. The hooks are empty while metrics and traces are off.

The gauges are read at each scrape, within one second. When the database or the broker does not answer, their series are missing from that scrape, and a warning is logged at most once every five minutes. Every replica reports the same outbox and dead letters, so aggregate them with `max`.

### Writing another broker

To use another broker, implement `messaging.Publisher` (`Publish(ctx, msgs...)`) and `messaging.Subscriber`. The subscriber must behave as follows:

- `Subscribe(ctx, group, topics, handler)` blocks until `ctx` ends.
- It acknowledges a message when the handler returns nil.
- It delivers the message again, with `Delivery.Attempt` increased, when the handler returns an error.
- It gives up on the message when `messaging.IsPermanent(err)` is true.

When `Publish` accepts some messages and refuses others, it returns a `*messaging.PublishError`, so that the relay retries only the refused ones. Wrap a refusal that another attempt cannot fix with `messaging.Permanent`. To support the dead-letter tools and metrics, also implement `messaging.DeadLetterQueue` and `messaging.HookedBroker`. The outbox, relay, consumer and inbox need no changes.

## Security

- **gRPC.** gRPC requires TLS in production, through the certificate files or `grpcdovela.WithTLSConfig`. `Setup` refuses to start without one of them. The alternative is `GRPC_PLAINTEXT=true` behind a proxy or service mesh that terminates TLS. Outside development, reflection is off unless `GRPC_REFLECTION=true`. Use `GRPC_CLIENT_CA_FILE` to accept only clients that present a certificate.
- **Work before authentication.** A request is decoded before its credentials are checked, in the same way that an HTTP body is read. `GRPC_MAX_MESSAGE_BYTES` and `GRPC_MAX_MESSAGE_ELEMENTS` limit that work for each call. Only a few calls are decoded and converted at once. Their number is what fits in `GRPC_DECODE_MEMORY_BYTES` (256 MiB) at the element limit each. It is never more than the number of CPUs, or 4 on machines with fewer CPUs. A request keeps its slot until it is converted. The exception is an interceptor added with `WithServerOptions` that runs in between, because the interceptor then holds the decoded request. A request that the protobuf decoder cannot handle receives `INVALID_ARGUMENT` and never stops the server. `GRPC_READ_TIMEOUT` ends the calls that never finish sending their message. These calls do not take a slot while they are being read.
- **Credentials over gRPC.** Credentials come from metadata (`authorization`, the API key header). They are checked exactly as over HTTP.
- **Client address.** The IP rate limit uses the peer address. Behind a proxy, add the proxy to `HTTP_TRUSTED_PROXIES` so that its `x-forwarded-for` header identifies the client. Otherwise, all clients share the proxy's limit. A peer on a Unix socket counts as `127.0.0.1`.
- **Messages.** Messages carry no credentials. Give each consumer its own API key, one that no HTTP client uses. A named key (`API_KEYS_NAMED`) appears as `apikey:<name>` in logs, the audit log and rate limits. With its own key, the consumer's traffic has its own caller limit, and the key can be revoked on its own. A consumer may use an access token instead of an API key. Register the consumer as a client at your identity provider, and set `Route.Credentials` to the `Credentials` method of `oidcdovela.NewTokenSource` (see [Authentication](AUTHENTICATION.md#tokens-for-the-services-own-calls)). The subject of the token then identifies the consumer in the same way. The broker is part of your trust boundary. Anyone who can write to a stream, an exchange or a Kafka topic can start the operations routed from it. Protect the broker with credentials and TLS (`rediss://`, `amqps://`, `KAFKA_TLS`). Also sign the messages (`MESSAGING_SIGNING_KEYS`, see [Signing messages](#signing-messages)), so that consumers reject messages that were not produced with the key.
- **Payloads.** Payloads are validated like any request body. A message that fails validation goes to the dead letters. It is not retried indefinitely.
