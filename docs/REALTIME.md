# Real time: event streams and WebSockets

**English** · [Español](es/REALTIME.md)

An endpoint can keep its response open and send events as they happen. Examples are a price that changes, the progress of a job or a notification. Dovela uses server-sent events (`text/event-stream`) for this. Browsers read them with `EventSource`, and they work through ordinary HTTP infrastructure. You do not need to enable anything. An application without such endpoints behaves as before. If the client also needs to send data continuously, use [WebSockets](#websockets).

- [The endpoint](#the-endpoint)
- [The hub](#the-hub)
- [Resuming and resets](#resuming-and-resets)
- [When to publish](#when-to-publish)
- [Several replicas](#several-replicas)
- [Browsers and other clients](#browsers-and-other-clients)
- [How a stream ends](#how-a-stream-ends)
- [WebSockets](#websockets)
- [Limits and settings](#limits-and-settings)
- [Security](#security)
- [Behind a proxy](#behind-a-proxy)
- [Logs, metrics and tools](#logs-metrics-and-tools)
- [What to expect](#what-to-expect)

Events travel from the server to the client. When the client needs to send data, it uses normal requests to other endpoints, which have their own validation and errors, or a [WebSocket](#websockets).

## The endpoint

A handler that returns `live.Events[T]` defines an event stream:

```go
// StockChange is the new stock of a book.
type StockChange struct {
	// BookID is the book.
	BookID int64 `json:"book_id" example:"42"`
	// Stock is the number of copies left.
	Stock int `json:"stock" example:"10"`
}

// WatchStockInput is the input of WatchStock.
type WatchStockInput struct {
	// LastEventID is the last event received. Browsers send it when they connect again.
	LastEventID string `header:"Last-Event-ID" validate:"max=100"`
}

// WatchStock sends the stock of the books as it changes.
//
//dovela:route GET /api/v1/books/stock/events
func (h *BookHandler) WatchStock(ctx context.Context, in WatchStockInput) (live.Events[StockChange], error) {
	return live.Map(h.catalog.WatchStock(ctx, in.LastEventID), toStockChange), nil
}
```

The client receives each event with its data as JSON:

```
retry: 3120

id: RYEEEKFO7W-44
event: stock
data: {"book_id":1,"stock":956}
```

- The method must be `GET` or `POST`. The status is always `200` (DOV101).
- Everything that happens before the first byte works as in any other endpoint. This includes authentication, scopes, rate limits, validation and the handler timeout. If the handler returns an error, the client receives a normal problem response with its own status. For this reason, perform your checks in the handler, for example that the resource exists and that the caller may see it.
- The response has `Content-Type: text/event-stream` and starts with a `retry:` line. Each event is sent as JSON in a single `data:` line. When the event has an ID or a name, they are sent in the `id:` and `event:` lines. An event without a name is a `message`, which is the event that `EventSource.onmessage` receives.
- `live.Events[T]` is an iterator of type `iter.Seq2[live.Event[T], error]`, so the events can come from any source. If the iterator waits for something, it must also wait on `ctx`. This context ends when the client disconnects:

```go
return func(yield func(live.Event[Progress], error) bool) {
	for p := range job.Progress(ctx) {
		if !yield(live.Event[Progress]{Name: "progress", Data: p}, nil) {
			return // the client left
		}
	}
}, nil
```

- If the iterator yields an error, the stream ends with a `dovela.problem` event. Its data is the problem document that a normal response would have contained, with its [extensions](CONVENTIONS.md#error-extensions) if it has any. Internal causes are written to the log and are not sent to the client. A handler that returns nil events and no error is a bug, and the client receives a `500`.
- The `live` package does not import the server (the `dovela` package) or any third-party library. Ports and use cases can therefore return `live.Events` of their domain types, and the handler converts them with `live.Map`. The [bookstore](../examples/bookstore) example works this way.

## The hub

A `live.Hub` is the usual source of events. The application publishes to a topic, and every client subscribed to that topic receives what was published:

```go
hub := live.NewHub[domain.StockChange](live.WithLogger(svc.Logger))
svc.OnStop(hub.Close)
return dovelagen.New(dovelagen.Deps{DB: db, Hub: hub}, svc.Options()...)
```

```go
// In an outbound adapter, behind ports of the application:
func (f *StockFeed) Publish(ctx context.Context, c domain.StockChange) error {
	return f.hub.Publish(ctx, "stock", "stock", c) // topic, event name, data
}

func (f *StockFeed) Watch(ctx context.Context, after string) live.Events[domain.StockChange] {
	return f.hub.Subscribe(ctx, after, "stock")
}
```

Call `Subscribe` in the handler, or in code that the handler calls. Do not call it inside your own iterator. The client receives everything published after the call to `Subscribe`, and that call must happen before the response starts.

Topics have no cost until they are used. You can therefore have one topic for each thing that clients follow, such as `order:42` or `tenant:7`. A subscription can include several topics. Your code chooses the topics. Never take a topic from the client without checking it (see [Security](#security)).

The hub keeps the last 1,000 events of all its topics in one shared history (`live.WithHistory(n)`, at least 1). This history is stored once for all clients. A client that reads slowly falls behind within that history. It never delays the other clients and does not use more memory.

- `Publish(ctx, topic, name, data)` delivers the same value to every subscriber. Do not modify what that value points to after you publish it. An empty name sends a `message`. Names that start with `dovela.` are reserved.
- `PublishOnce(ctx, key, topic, name, data)` works like `Publish`. It is meant for code that may retry without knowing whether the previous attempt succeeded. If the key of the event is among the last 10,000 keys that this replica received, the event is skipped. `live.WithDedupWindow(n)` changes that number, from 1 to 10,000,000. The hub holds up to twice as many keys in memory, for as long as it lives, and the [memory guard](RESILIENCE.md#memory) does not plan for them. Each key takes about 60 bytes plus its length. For example, a window of 1,000,000 with IDs of 36 bytes takes about 200 MiB. Keys must be unique across all topics, for example the ID of a message. A [`messaging.Feed`](#when-to-publish) uses this method.
- `Subscribers()` returns the number of open subscriptions. You can use it for a metric of your own.
- `Close()` ends every subscription. After that, `Publish` returns `live.ErrClosed`, and the events that `Subscribe` returns end with that error. Register it with `svc.OnStop(hub.Close)`.
- `live.WithLogger` sets the logger that the hub uses. The default is `slog.Default()`.

## Resuming and resets

Connections can break. For example, a phone changes network, a proxy restarts or you deploy a new version. The client then reconnects and sends the ID of the last event it received in `Last-Event-ID`. The hub sends the events that were published in the meantime. From time to time, clients also receive an event that contains only an `id`. The event listeners of the client never receive this event. It keeps the position of the client recent when only other topics have activity.

Sometimes events are lost permanently, because the client was disconnected for longer than the history covers. In that case, the hub first sends `dovela.reset`, and the client must load the state it follows again. A client also receives `dovela.reset` when the process restarted and the hub has no broadcaster.

For this reason, a client that displays state follows these steps in order:

1. Connect to the stream.
2. Load the state with a normal request and apply the events to it. Because the state is loaded after connecting, no change can be missed between the two steps.
3. When `dovela.reset` arrives, repeat step 2.

An event may describe a change that the loaded state already includes. Send the new value (`stock: 9`) instead of the difference (`-1`). In this way, applying the same event twice causes no harm.

## When to publish

Publish the event after the change is committed, outside the unit of work. If you publish inside it, a client could load the old state after it receives the event, or learn about a change that is later rolled back:

```go
err := s.uow.WithinTx(ctx, func(ctx context.Context) error { ... })
if err != nil {
	return err
}
if err := s.feed.Publish(ctx, change); err != nil {
	// The sale is done. Log it; do not fail the request.
}
```

With this approach, an event is lost if the process stops between the commit and `Publish`, or while Valkey is unavailable.

**If no event may be lost**, publish with a `messaging.Feed`. It stores the event in the [outbox](TRANSPORTS.md#messaging-outbox-relay-and-consumer), within the same transaction as the change:

```go
store, err := outbox.New(db, outbox.Postgres) // contrib/sqldovela/outbox, or gormdovela's
…
feed := messaging.NewFeed(messaging.NewOutbox(store), hub, "stock")
relay := messaging.NewRelay(store, messaging.PublishFeeds(broker, feed), cfg.Outbox) // broker may be nil
svc.Use(dovela.WithTransport(relay))
```

```go
err := s.uow.WithinTx(ctx, func(ctx context.Context) error {
	…
	return s.feed.Publish(ctx, "stock", "stock", change) // topic, event name, data
})
```

- The event exists only if the change is committed, and the change always produces the event. After the commit, the relay of the same process delivers the event to the hub. If the process stopped, or Valkey is unavailable, the relay of any replica delivers it later.
- The event arrives a few hundredths of a second after the commit instead of immediately. Each event uses one row in the database.
- The relay may publish an event twice when a process stops. Each replica remembers the last 10,000 events (`live.WithDedupWindow`) and skips the duplicate. Clients therefore receive the event once, unless more events than that arrived in between. The relay of another replica retries once `OUTBOX_LEASE` has passed, which is 30 seconds by default.
- After a failure, or when several replicas publish, events may arrive in a different order from the commits. If the order matters, include a version or the time of the change in the event. The client must then ignore data that is older than the data it already has.
- During a deploy, a replica that runs the previous version may not have the feed. Its relay leaves the event for the other replicas. After the usual number of attempts (`OUTBOX_MAX_ATTEMPTS`), it sets the event aside. For this reason, add `PublishFeeds` to the relay one deploy before the version that first publishes events. A relay without any feed hands the event to the broker.
- In the outbox, the events of a feed have the topic `dovela.live.<name>`. The name is the third argument of `NewFeed`. Each feed of an outbox needs its own name, and `PublishFeeds` panics if two feeds have the same name. The name must not change while events are waiting. If you use only feeds, pass a nil broker to `PublishFeeds`. In that case, a message with any other topic is set aside immediately.
- Subscribers use the hub as before. `feed.Subscribe` is the same as `hub.Subscribe`.

In a simulation from the documentation, `Hub.Publish` does nothing. Anything that a `Feed` stores is rolled back together with the rest of the transaction.

## Several replicas

By default, a hub reaches only the clients connected to its own process. With several replicas, share the hub through Valkey or Redis:

```go
import "github.com/LautaroTiamat/dovela/contrib/redisdovela/broadcast"

c, err := redisdovela.Setup(svc, cfg.Redis) // REDIS_URL
if err != nil {
	return nil, err
}
hub := live.NewHub[domain.StockChange](
	live.WithLogger(svc.Logger),
	live.WithBroadcaster(broadcast.New(c, "stock", broadcast.Options{})),
)
```

- Every replica receives every event in the same order and with the same ID. A client that reconnects to a different replica therefore resumes where it stopped. Clients do not notice deploys or replica crashes.
- `name` (`"stock"` in the example) identifies the hub. It must be the same in every replica and different for each hub. The events are stored in a stream named `dovela:live:<name>`. `Options.Prefix` replaces the `dovela:live:` prefix. The stream keeps approximately the last 10,000 events (`Options.MaxLen`, at least 1,000). If a hub was disconnected for longer than this history covers, it tells its clients to load their state again.
- While `REDIS_URL` is not set, `redisdovela.Setup` returns no client and `New` returns no broadcaster. The hub then works only within its own process. This allows the same code to run in development.
- When a hub starts, it first reads the last events of the stream. During that time, `Subscribe` waits for those events for up to 3 seconds.
- While the server is unavailable, the streams stay open and `Publish` fails within 5 seconds. The hub resumes by itself when the server returns. If the network stops responding without closing the connection, the hub detects it within about 3 seconds. Events resume between 1 and 3 seconds after the network recovers. Events are as durable as the server configuration makes them (`appendfsync`).
- If you use an ACL, the user needs `+xadd +xread +xrange +xrevrange` on `dovela:live:*`.

**With a cluster** or Sentinel, create the client yourself and pass it to `broadcast.New`, which accepts any `redis.UniversalClient`. Short dial settings help the client find the new primary sooner:

```go
c := redis.NewClusterClient(&redis.ClusterOptions{
	Addrs: nodes, DialTimeout: time.Second, DialerRetries: 1, ReadTimeout: time.Second,
})
```

In a test, the primary that held the events was stopped abruptly. Publishing failed for 5 seconds (20 seconds with the default settings). The streams then continued without losing or repeating any confirmed event. Replication is asynchronous, so a primary that fails may lose what it confirmed just before it failed. In that case, those events, or the clients that received them, get a reset.

You can replace Valkey with another system by implementing `live.Broadcaster`.

## Browsers and other clients

For a public endpoint, `EventSource` handles everything, including reconnections:

```js
const events = new EventSource("/api/v1/books/stock/events");
events.addEventListener("open", load);            // also after each reconnection
events.addEventListener("stock", (e) => apply(JSON.parse(e.data)));
events.addEventListener("dovela.reset", load);
```

Keep two points in mind:

- `EventSource` stops on any response other than `200`. Examples are the `502` that a proxy returns while the service restarts, or a `429`. Firefox over HTTP/1.1 also stops when the computer changes network. In `onerror`, check `events.readyState === EventSource.CLOSED` and create a new `EventSource` after a few seconds. The new instance does not know the position of the old one, so load the state again, as the `open` listener does in the example. You can also use `watch`, described below, which never stops trying.
- `EventSource` reconnects when the server ends the stream. If your stream has an end, such as a job that finishes, send an event that indicates the end. When that event arrives, call `events.close()`.

**`EventSource` cannot send headers**, so it cannot send an API key or an access token. Do not put credentials in the URL, because URLs are stored in logs, browser histories and proxies. Read the stream with `fetch` instead:

```js
// watch reads an event stream with headers of its own, which EventSource
// cannot send. It reconnects by itself until signal is aborted, or the server
// refuses the request.
async function watch(url, { headers = {}, signal, onEvent }) {
  let last = "", wait = 2000;
  while (!signal.aborted) {
    let refused, reader;
    try {
      const res = await fetch(url, { signal, headers: last ? { ...headers, "Last-Event-ID": last } : headers });
      if (!res.ok) {
        if (res.status < 500 && res.status !== 429) refused = new Error(`HTTP ${res.status}`);
        await res.body?.cancel();
      } else {
        reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        for (let buf = ""; ; ) {
          const { value, done } = await reader.read();
          if (done) break;
          const blocks = (buf + value).split("\n\n");
          buf = blocks.pop();
          for (const block of blocks) {
            let name = "message", data;
            for (const line of block.split("\n")) {
              const at = line.indexOf(": "), v = line.slice(at + 2);
              switch (line.slice(0, at)) {
                case "id": last = v; break;
                case "event": name = v; break;
                case "data": data = v; break;
                case "retry": wait = Number(v);
              }
            }
            if (data !== undefined) onEvent(name, JSON.parse(data));
          }
        }
      }
    } catch { /* the connection was lost */ } finally {
      reader?.cancel().catch(() => {}); // or a connection of which one is done stays open
    }
    if (refused) throw refused;
    await new Promise((r) => setTimeout(r, wait));
  }
}
```

```js
const stop = new AbortController();
watch("/api/v1/orders/42/events", {
  headers: { Authorization: `Bearer ${token}` },
  signal: stop.signal,
  onEvent(name, data) { ... },   // also "dovela.reset" and "dovela.problem"
});
```

`watch` reads the format that Dovela sends. It does not support every variant that the format allows. If `onEvent` throws an error, `watch` treats it as a lost connection, so catch your own errors. When the token is renewed, abort the current call and call `watch` again with the new token.

From a terminal, use `curl -N -H "X-API-Key: …" https://…/events`.

## How a stream ends

| `stream_end` | Why | What the client sees |
|---|---|---|
| `client` | The client disconnected. | |
| `done` | The iterator returned. | The end of the response. |
| `error` | The iterator yielded an error or panicked. | A `dovela.problem` event with the problem document, followed by the end of the stream. |
| `max_duration` | The stream reached `HTTP_STREAM_MAX_DURATION`. | The end of the stream. The client reconnects and resumes. |
| `ended` | The application called [`Server.EndStreams`](#ending-the-streams-of-a-caller). | The end of the stream, without the events that were still waiting. The client reconnects, and is authenticated and authorized again. |
| `credentials` | The API key or token is no longer valid. | A `dovela.problem` event with `401`, followed by the end of the stream. The status is `403` when a named key lost a scope that the endpoint requires. |
| `shutdown` | The service is stopping. | The end of the stream. The client reconnects to another replica and resumes. |
| `slow` | The client did not read for `HTTP_STREAM_WRITE_TIMEOUT` (15 seconds), or a WebSocket did not answer a ping within that time. | The connection is closed. |
| `refused` | The client of a [WebSocket](#websockets) sent a message longer than `WS_MAX_MESSAGE_BYTES`, or a binary message to an endpoint without `ReceiveBinary`. | Close code `1008` or `1009`. |

Names that start with `dovela.` are reserved. If one of your events uses such a name, the stream ends with an error. The same happens with an ID or a name that contains a line break. The time that clients wait before they reconnect (`retry:`) is different for each client, between 1 and 5 seconds. This prevents all clients from reconnecting at the same moment after a deploy. `HTTP_STREAM_MAX_DURATION` also varies. Each stream ends up to one tenth earlier, so streams that started together do not end together.

Streams over other transports end for the same reasons, with the same `stream_end`. Over gRPC, the client sees a [status](TRANSPORTS.md#calls) in place of the last event.

## WebSockets

Event streams work in one direction only. The client sends data in normal requests, which have validation, errors, `Idempotency-Key` and caching. This is enough for most applications. A WebSocket is useful when the client also sends data continuously, in small parts and in order. Examples are a till, a shared editor, a game or a device.

WebSockets are optional. A separate module implements the protocol, and its only dependency is [coder/websocket](https://github.com/coder/websocket). An application that does not use this module behaves as before:

```go
import "github.com/LautaroTiamat/dovela/contrib/wsdovela"

type Settings struct {
	dovela.Settings
	WebSocket wsdovela.Settings // WS_MAX_MESSAGE_BYTES, WS_MESSAGE_RPS…
}

func start(svc *dovela.Service, s *Settings) (*dovela.Server, error) {
	if err := wsdovela.Setup(svc, s.WebSocket); err != nil {
		return nil, err
	}
	…
}
```

A handler that returns `live.Socket[In, Out]` defines a WebSocket. `Events` is what the client receives, as in an event stream. `Receive` handles each message that the client sends:

```go
// Sale is a message of a till.
type Sale struct {
	// BookID is the book sold.
	BookID int64 `json:"book_id" validate:"min=1" example:"42"`
	// Quantity is the number of copies sold.
	Quantity int `json:"quantity" validate:"required,min=1,max=100" example:"2"`
}

// Till sells books from a till that stays connected.
//
//dovela:route GET /api/v1/books/till
func (h *BookHandler) Till(ctx context.Context, in TillInput) (live.Socket[Sale, StockChange], error) {
	return live.Socket[Sale, StockChange]{
		Events: live.Map(h.catalog.WatchStock(ctx, in.After), toStockChange),
		Receive: func(ctx context.Context, s Sale) error {
			_, err := h.catalog.SellBook(ctx, s.BookID, s.Quantity)
			return err
		},
	}, nil
}
```

- The route is always `GET` (DOV101). Everything that happens before the connection opens works as in any other endpoint. If the handler returns an error, the client receives a normal problem response. A request that is not a WebSocket handshake receives `426 upgrade_required` with `Upgrade: websocket`. The handshake must use HTTP/1.1 and must not have a body.
- A server with a WebSocket route does not start without `wsdovela.Setup` (or `dovela.WithWebSockets`). The startup error names the route.
- **Each message is handled as a separate request.** It is validated with the `validate` tags of its type. `Receive` has the handler timeout and uses one slot of `HTTP_MAX_IN_FLIGHT`. Each message produces a line in the access log, a trace and an audit record. These records contain the request ID of the connection followed by a number (`5f3c…-12`), and the transport `websocket`. `PrincipalFrom` returns the caller.
- Messages are handled one at a time and in order, unless the endpoint sets [`Concurrency`](#several-messages-at-once). Each one receives an answer. An error is returned as the same problem document that a request would have received, [extensions](CONVENTIONS.md#error-extensions) included. The conversation then continues.
- Write `Receive` and `ReceiveBinary` in the handler, or as methods, so that the documentation and the rules can follow what they do.
- `Receive` is required. Without it, the client receives a `500`. `Events` may be nil when there is nothing to send apart from the answers. In that case, the conversation lasts until the client disconnects. To answer with data, publish an event.
- The `ctx` of `Receive` belongs to the message. It is canceled if the client disconnects, but not when the service stops. During shutdown, the server waits for the messages in progress, up to `HTTP_SHUTDOWN_TIMEOUT`.

Everything described above about the hub, resuming, resets and replicas also applies to WebSockets. Browsers cannot send headers, so the ID of the last event comes in the query string: `` After string `query:"after" validate:"max=100"` ``.

### Messages

Each message is a JSON object in a text frame:

| From | Message | |
|---|---|---|
| Client | `{"id":"7","data":{"book_id":42,"quantity":2}}` | `id` is optional, has at most 64 bytes and is returned in the answer. `data` is required. |
| Server | `{"re":"7","event":"dovela.ok"}` | Message 7 was handled. This answer is not sent for messages without an `id`. |
| Server | `{"re":"7","event":"dovela.problem","data":{…}}` | Message 7 failed. Failures always receive an answer. If the message had no `id`, `re` is empty. |
| Server | `{"id":"RYEEEKFO7W-44","event":"stock","data":{…}}` | An event. |
| Server | `{"id":"RYEEEKFO7W-60"}` | A position from which the client can resume. |
| Server | `{"id":"…","event":"dovela.reset"}` | Events were lost. Load the state again. |
| Server | `{"event":"dovela.problem","data":{…}}` | The reason the conversation ends, sent just before it ends. |

The server answers with `invalid_json` when a message is not JSON, has keys other than `id` and `data`, or has an `id` longer than 64 bytes. A message without `data` receives `body_required`. Data that does not meet the `validate` tags receives `invalid_input`, as a request body would. None of these errors ends the conversation.

| Close code | Why | What to do |
|---|---|---|
| `1000` | `Events` ended, or the client disconnected. | |
| `1001` | The service is stopping, the connection reached `HTTP_STREAM_MAX_DURATION`, or the application called `Server.EndStreams`. The messages in progress were handled and answered. | Connect again. |
| `1006` | The server never sends this code. A browser shows it when the connection broke, and also when the connection was refused, because the browser does not give pages the status. | Connect again, and wait longer each time. |
| `1008`, `1009` | The client sent a binary message to an endpoint that does not take them, or a message that is too long. | Fix the client. |
| `1011` | An error occurred. | Connect again. |
| `3000` | The credentials are no longer valid. | Obtain new credentials before you connect again. |

### Binary messages

An endpoint takes binary messages, such as audio or the readings of a device, when its handler sets `ReceiveBinary`:

```go
// Scan reads labels from a scanner that stays connected.
//
//dovela:route GET /api/v1/labels/scan
func (h *LabelHandler) Scan(ctx context.Context) (live.Socket[ScanOptions, Label], error) {
	return live.Socket[ScanOptions, Label]{
		Events:  h.labels.Watch(ctx),
		Receive: h.options,
		ReceiveBinary: func(ctx context.Context, image []byte) error {
			return h.labels.Read(ctx, image)
		},
	}, nil
}
```

- Without `ReceiveBinary`, a binary message ends the conversation with the close code `1008`. `Receive` stays required, for the text messages.
- **Nothing validates a binary message.** The bytes arrive as the client sent them. Check their size and format as you would check any input from outside.
- The limits are the same as for text: `WS_MAX_MESSAGE_BYTES`, `WS_MESSAGE_RPS`, `HTTP_MAX_IN_FLIGHT` and the handler timeout. Each message also has its own line in the access log, its trace and its audit record.
- A binary message has no `id`. When it works, the client receives no answer. When it fails, the client receives a `dovela.problem` with an empty `re`, which does not say which message failed. If the client needs to know that, send an event from the use case, or put an ID in the bytes.
- The server sends only text messages.
- This needs `contrib/wsdovela` v1.3.0. With an older version, or with an upgrader of your own whose connections do not implement `dovela.WebSocketBinaryConn`, the binary messages are refused as before, and the server logs a warning once.

### Several messages at once

`Concurrency` is how many messages of one connection are handled at the same time. The default is one. The maximum is 64. It helps when each message waits for something, such as a query, and the messages do not depend on each other.

- With more than one, `Receive` and `ReceiveBinary` must be safe for concurrent use. Messages may be handled in a different order than the one they were sent in, and each answer is sent as soon as its message is done. The client uses the `id` to match them, as the client below does.
- It is a maximum. Each message that is handled next to another one takes room in `HTTP_BODY_MEMORY`, from the half that it shares with the [endpoints with raised limits](RESILIENCE.md#limits-of-one-endpoint). It also takes a place of its client in `HTTP_MAX_IN_FLIGHT_PER_CLIENT`, and none is started while the memory is nearly exhausted. When there is no room, the message waits for another one of its connection to finish. A connection can always handle one message.
- When a message is done, its place and its room are given back, except for the size of its answer. That is held while the answer waits for the client to read. The next message starts once the answer no longer waits.
- `WS_MESSAGE_RPS` still limits how many messages each connection starts per second.

### A client for browsers

```js
// connect holds a conversation with a WebSocket of Dovela. It connects again
// by itself, from the last event it received, until signal is aborted or the
// server no longer accepts the credentials (onEnd). send returns a promise:
// it settles when the message was handled, or fails with the problem document.
function connect(url, { token, apiKey, signal, onEvent, onEnd = () => {} }) {
  const coded = (s) => btoa(String.fromCharCode(...new TextEncoder().encode(s))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  const protocols = ["dovela.v1"];
  if (token) protocols.push("dovela.bearer." + coded(token));
  if (apiKey) protocols.push("dovela.apikey." + coded(apiKey));
  const answers = new Map();
  let ws, last = "", next = 0, failures = 0;
  (function open() {
    if (signal.aborted) return;
    const at = new URL(url, location.href);
    at.protocol = at.protocol === "https:" || at.protocol === "wss:" ? "wss:" : "ws:";
    if (last) at.searchParams.set("after", last);
    ws = new WebSocket(at, protocols);
    ws.onopen = () => { failures = 0; };
    ws.onmessage = (e) => {
      const m = JSON.parse(e.data);
      if (m.id) last = m.id;
      if (m.re !== undefined) {
        const a = answers.get(m.re);
        answers.delete(m.re);
        if (m.event === "dovela.ok") a?.resolve(); else a?.reject(m.data);
      } else if (m.event || m.data !== undefined) onEvent(m.event ?? "message", m.data);
    };
    ws.onclose = (e) => {
      // Whether these were handled is not known.
      for (const a of answers.values()) a.reject({ code: "connection_lost" });
      answers.clear();
      if (e.code === 3000) return onEnd(e);
      setTimeout(open, Math.min(30000, 1000 * 2 ** failures++) * (0.5 + Math.random()));
    };
  })();
  signal.addEventListener("abort", () => ws.close());
  return {
    send(data) {
      return new Promise((resolve, reject) => {
        if (ws.readyState !== WebSocket.OPEN) return reject({ code: "not_connected" });
        const id = String(++next);
        answers.set(id, { resolve, reject });
        ws.send(JSON.stringify({ id, data }));
      });
    },
  };
}
```

```js
const stop = new AbortController();
const till = connect("/api/v1/books/till", {
  token,                          // or apiKey
  signal: stop.signal,
  onEvent(name, data) { … },      // also "dovela.reset" and "dovela.problem"
  onEnd() { … },                  // sign in again
});
try {
  await till.send({ book_id: 42, quantity: 2 });
} catch (problem) {
  show(problem.code);             // "out_of_stock", "invalid_input", "connection_lost"…
}
```

- **A message without an answer may or may not have been handled.** The connection broke before the server could answer. Do not send the same message again if handling it twice would cause a problem. Instead, include an operation ID in the data and have the use case ignore an operation that it already performed. You can also use a `POST` with `Idempotency-Key`.
- **Credentials.** Browsers cannot send headers here either, so `connect` sends the credentials as subprotocols. Each one is `dovela.bearer.` or `dovela.apikey.` followed by the credential in base64url. They are sent together with `dovela.v1`, which is the subprotocol that the server selects. The credentials travel in the `Sec-WebSocket-Protocol` header, not in the URL. The server removes them before your code sees the request. If a proxy logs all headers, exclude this header, as you would exclude `Authorization`. Clients that can send headers use the usual ones.
- **Dovela does not authenticate with cookies**, so a page on another site cannot open a WebSocket on behalf of the user with Dovela's credentials. The server still checks the origin. The page must be on the same host, listed in `HTTP_CORS_ORIGINS` or allowed by a pattern of `HTTP_CORS_ORIGIN_PATTERNS`. Otherwise, it receives `403 cors_origin_not_allowed`. The proxy must forward the original `Host` header. When the handshake input reads the application's own cookie (`cookie:"name"`) or the whole `Cookie` header (`header:"Cookie"`, in any letter case), `*` in `HTTP_CORS_ORIGINS` and the patterns do not apply to that socket, and only the same host and the origins listed by name pass. The same holds when the connection presented a client certificate (see [Security](#security)). Every listed origin can still open the socket with the user's cookie and read its messages. `SameSite` does not stop a listed sibling subdomain, because it belongs to the same site.

## Limits and settings

These settings are part of `dovela.Settings`, in the `HTTP` field of type `dovela.HTTPSettings`:

| Variable | Field | Default | |
|---|---|---|---|
| `HTTP_MAX_STREAMS` | `MaxStreams` | `1000` | The number of streams open at the same time in each replica. Above this number, new streams receive `503 overloaded`. `0` means no limit. When the [memory guard](RESILIENCE.md#memory) sets the connection cap, streams can use at most three quarters of it, also when this value is `0`. This ensures that requests always find a free connection. |
| `HTTP_MAX_STREAMS_PER_CLIENT` | `MaxStreamsPerClient` | `100` | The same limit for each client. The client is the caller (the API key or the token subject). If there is no caller, it is the IP address (for IPv6, the block of `HTTP_RATE_LIMIT_IPV6_PREFIX`, `/64` by default). Above this number, new streams receive `429 too_many_streams`. `0` means no limit. |
| `HTTP_STREAM_MAX_DURATION` | `StreamMaxDuration` | `1h` | A stream ends after approximately this time, and the client reconnects. `0` means never. |
| `HTTP_STREAM_HEARTBEAT` | `StreamHeartbeat` | `15s` | When there are no events, a comment is sent at this interval to keep the connection open. The minimum is `1s`. The value must be shorter than the idle timeout of any proxy between the client and the service. |
| `HTTP_STREAM_RECHECK` | `StreamRecheck` | `30s` | How often the credentials of an open stream are checked again, from `1s` to `5m`. After this time and a tenth, a revoked key or token no longer receives events, apart from the caches and the second described in [Security](#security). In production, a value over `30s` logs a warning at startup. |
| `HTTP_STREAM_WRITE_TIMEOUT` | `StreamWriteTimeout` | `15s` | How long a client may take to read what was sent, or to answer a ping, from `1s` to `2m`. After that, the stream ends (`slow`). Keep it shorter than `HTTP_SHUTDOWN_TIMEOUT`, because a client that does not read can delay the stop of the service for this long. |
| `HTTP_STREAM_PENDING_BYTES` | `StreamPendingBytes` | `65536` | How many bytes of events may wait for a client, from `4096` to `1048576`. A larger event is still sent. A value over the default has [conditions](#more-bytes-waiting-for-each-client). |

With [token introspection](AUTHENTICATION.md#opaque-tokens-introspection), checking the credentials of a stream again calls the provider, unless the answer is still in the cache. With many open streams, a short `HTTP_STREAM_RECHECK` therefore sends the provider many requests. For example, 1,000 streams with different tokens and a value of `5s` can send up to 200 requests per second.

None of these values may be negative. Simulations from the documentation do not count toward the limits.

Each stream uses about 45 KB of memory (45 MB for 1,000 streams) and one connection. Take this into account when you increase `HTTP_MAX_STREAMS`. When `HTTP_MAX_CONNECTIONS` is set, keep `HTTP_MAX_STREAMS` below it. Otherwise, streams could take every connection, and the warning `event streams can take every connection` appears at startup. For `HTTP_MAX_STREAMS_PER_CLIENT`, all users of a web application that shares one API key count as one client. On a public endpoint, all users behind one address also count as one client.

A client that does not read delays only its own stream. When `HTTP_STREAM_PENDING_BYTES` of events (64 KiB) are waiting for that client, the iterator of its stream also waits. After `HTTP_STREAM_WRITE_TIMEOUT` (15 seconds) without reading, the stream ends (`slow`).

The streams of [other transports](TRANSPORTS.md#event-streams), such as gRPC, count toward the same limits. They do not hold an HTTP connection. For this reason, with `HTTP_MAX_STREAMS=0` they still have a limit of their own, 1000 in each replica.

A stream whose endpoint takes a body, such as a `POST`, keeps the room of that body in the memory budget of bodies (`HTTP_BODY_MEMORY`) until the stream ends. Many of these streams with large bodies can fill the budget, and other requests with a body then receive `503 overloaded`. Limit their size, or send large data in a separate request.

A WebSocket counts as a stream for all of these limits. `HTTP_STREAM_HEARTBEAT` sets how often the server sends it a ping. A client that does not answer within `HTTP_STREAM_WRITE_TIMEOUT` is disconnected. Each WebSocket uses about 50 KB of memory. The following settings apply only to WebSockets and are part of `wsdovela.Settings`:

| Variable | Field | Default | |
|---|---|---|---|
| `WS_MAX_MESSAGE_BYTES` | `MaxMessageBytes` | `65536` | The maximum size of a client message, from 1 to 67108864 (64 MiB). A client that sends a larger message is disconnected. Each connection may hold two messages in memory. With [`Concurrency`](#several-messages-at-once), the additional ones count toward `HTTP_BODY_MEMORY`. |
| `WS_MESSAGE_RPS`, `WS_MESSAGE_BURST` | `MessageRPS`, `MessageBurst` | `20`, `40` | The number of messages handled per second on each connection, after an initial burst of at least 1. Additional messages wait, because the server stops reading. No message is refused or lost. `WS_MESSAGE_RPS=0` means no limit. |
| `WS_COMPRESSION` | `Compression` | `false` | Compresses messages larger than 512 bytes for clients that support compression. It uses CPU and about 1 MB for each message that is compressed at the same time. Keep it disabled if a message may contain a secret together with data that a client chose. |

Once a stream has started, it no longer counts toward `HTTP_MAX_IN_FLIGHT`. `HTTP_REQUEST_TIMEOUT` and `HTTP_WRITE_TIMEOUT` no longer apply to it. `//dovela:timeout` is not accepted on an event stream or a WebSocket (DOV118). [`//dovela:ratelimit`](RESILIENCE.md#rate-limit) is accepted, and counts the attempts to open the connection. `//dovela:maxbody` is accepted on a stream that is opened with `POST` and a body. The stream keeps the room of that body in `HTTP_BODY_MEMORY` until it ends ([what a larger body costs](RESILIENCE.md#what-a-longer-time-or-a-larger-body-costs)). Streams and WebSockets do not count toward `HTTP_MAX_IN_FLIGHT_PER_CLIENT`. `Idempotency-Key` has no effect on these endpoints.

**With your own `http.Server`** (`srv.Handler()` instead of `srv.ListenAndServe`), streams work the same way, and its `Shutdown` method ends them. However, it does not wait for WebSockets, because net/http does not track the connections that it hands over. `srv.ListenAndServe` does wait, so each message in progress finishes. Middleware that wraps the `ResponseWriter` must implement `Unwrap() http.ResponseWriter`. Otherwise, events cannot be flushed and the stream fails. In that case, the log shows `a middleware around the handler hides http.Flusher`. A WebSocket fails in the same way when `http.Hijacker` cannot be reached.

### More bytes waiting for each client

A larger `HTTP_STREAM_PENDING_BYTES` lets a client fall further behind before its iterator waits. Each stream can hold up to four times the value: what is being sent and what waits behind it, each in a buffer of up to twice its content. The server therefore refuses to start with a value over `65536` in these cases, when the application has an event stream or a WebSocket:

- `HTTP_MAX_STREAMS` is `0` and the memory guard sets no cap on the streams.
- The service knows its memory limit, and what all the streams could hold above the default is more than an eighth of it. That amount is `HTTP_MAX_STREAMS × 4 × (HTTP_STREAM_PENDING_BYTES − 65536)`.

The error gives the values that would work. For example, with 256 MiB and 96 streams, the largest value is 152917 bytes. A hub does not need a larger value, because it already keeps the events that a slow client has not received.

## Security

- **Credentials are checked again** every `HTTP_STREAM_RECHECK` (30 seconds) while the stream is open, and up to a tenth later. A token that expired, or a key that was revoked or deleted, ends the stream. No further event is sent. What was already being sent has one second more, also when the client reads slowly, and then the connection is cut. The caches of the check add to this time. An opaque token that the provider revoked is noticed after `OIDC_INTROSPECTION_CACHE` (10 seconds by default, up to 5 minutes). A key that was revoked in Redis is noticed after `REDIS_APIKEY_REFRESH` (10 seconds by default). With the default values, that is up to 44 seconds in total, plus the time that the check takes. A JWT that the provider revoked is not noticed until it expires. If the verifier cannot answer, for example because the provider is unavailable, the stream continues until the verifier can answer. A change of scopes or roles in your own data is not detected. `HTTP_STREAM_MAX_DURATION` limits how long such a change can go unnoticed, because each reconnection runs the handler again. To apply the change at once, [end the streams of the caller](#ending-the-streams-of-a-caller).
- **Topics are the authorization mechanism.** A subscriber receives everything published to its topics. Check in the handler that the caller may see those topics. Build the topic names from the principal or from data that you checked, for example `"tenant:" + tenantID`. Do not publish the data of several tenants to one topic with the intention of filtering it later.
- Event IDs reveal nothing about other topics. If a client sends an ID that it made up, it only receives a reset.
- Data is written as JSON, which contains no line breaks. IDs or names that contain a line break are rejected. As a result, data from users cannot forge an event. In the browser, however, the data is still text from third parties, so display it with `textContent`.
- Event stream endpoints follow the same CORS settings as other endpoints. CORS does not apply to WebSockets, so the server checks their origin itself (see [above](#a-client-for-browsers)).
- **Credentials that the browser attaches by itself.** A WebSocket handshake has no preflight, and the browser sends it with the user's cookies and client certificate. For this reason, `*` and the patterns of `HTTP_CORS_ORIGIN_PATTERNS` open a socket from another origin only when the handshake carries neither: the endpoint reads no cookie, and the connection presented no client certificate (`HTTP_TLS_CLIENT_CA_FILE`). Otherwise, only the same host and the origins that `HTTP_CORS_ORIGINS` lists by name pass. A pattern trusts every subdomain, including a forgotten one, so it is not enough here.
- **Client certificates.** With [client certificates](CONFIGURATION.md#client-certificates), an event stream and each WebSocket message see the certificate of their connection in `dovela.ClientCertificate(ctx)`. With `HTTP_TLS_CLIENT_CA_RELOAD`, the certificate of an open stream or WebSocket is checked again together with the credentials. When its authority is no longer in the file, the stream ends with the reason `credentials`.
- WebSocket messages come from outside, like any request body. They are validated. Binary messages are the exception: [nothing validates them](#binary-messages). You must check what each caller may do in `Receive`, in `ReceiveBinary` or in the use case, for every message.

### Ending the streams of a caller

`Server.EndStreams(subject)` ends the event streams and the WebSockets that a caller has open. Use it when a user is blocked, signs out or loses a role. The subject is `Principal.Subject`, such as `apikey:billing` or the `sub` of a token. It returns the number of open streams that it ended. A stream that is about to start does not count: its caller is authenticated again, or the stream ends as soon as it starts.

```go
if err := users.Block(ctx, id); err != nil {
	return err
}
srv.EndStreams(id)
```

- **Change the data first, and then call it.** `EndStreams` does not ban anyone. The client reconnects within seconds, and it is authenticated and authorized as in any request. If the change is not saved yet, the client gets its stream back.
- No further event is sent, and the events that were waiting for the client are dropped. What was already being sent has one second more, also when the client reads slowly, and then the connection is cut. A WebSocket finishes and answers the messages in progress, and then closes with the code `1001`. The reason is `ended`.
- It also ends the streams that the caller has over [other transports](TRANSPORTS.md#event-streams), such as gRPC.
- It compares the whole subject. Streams without a caller have no subject, so it cannot end them, and an empty subject ends nothing. If several users share one API key, they share its subject, and all their streams end.
- **It ends only the streams of its own replica.** With several replicas, tell the others through a [hub](#several-replicas). Do this in `start`, after `dovela.New`:

```go
import "github.com/LautaroTiamat/dovela/contrib/redisdovela/broadcast"

// ended carries the callers whose streams must end, in every replica.
ended := live.NewHub[string](
	live.WithLogger(svc.Logger),
	live.WithBroadcaster(broadcast.New(c, "ended-streams", broadcast.Options{})),
)
svc.OnStop(ended.Close)
go func() {
	for e, err := range ended.Subscribe(svc.Context(), "", "ended") {
		if err != nil {
			return // the hub is closed
		}
		srv.EndStreams(e.Data) // a reset or a position has no data: it ends nothing
	}
}()
```

Then call `ended.Publish(ctx, "ended", "", id)` in place of `srv.EndStreams(id)`. The replica that publishes receives the event as well. A replica that loses its connection to Valkey for a long time can miss an event. For that caller, `HTTP_STREAM_RECHECK` and `HTTP_STREAM_MAX_DURATION` still apply.

## Behind a proxy

- **Buffering.** A proxy that buffers responses delays the events. Dovela sends `X-Accel-Buffering: no`, which nginx respects. In other proxies, disable response buffering for these routes. Also disable compression if it buffers the data.
- **Idle timeouts.** They must be longer than `HTTP_STREAM_HEARTBEAT`. The common value of 60 seconds is suitable.
- **HTTP/2.** Over HTTP/1.1, browsers open at most 6 connections to each host, shared by all tabs, and each stream uses one of them. Serve HTTP/2 to browsers. The framework does so over TLS, and so do most proxies. Otherwise, pages stop loading when a few tabs are open. With `HTTP_H2C`, a proxy can also speak HTTP/2 to the service without TLS, and event streams work over it (see [Behind a reverse proxy](CONFIGURATION.md#behind-a-reverse-proxy)).
- **Long connections in nginx.** When `max_fails` has its default value of 1, nginx uses a failed server again only when a request to that server *finishes*. Streams do not finish. As a result, after a replica restarts, its clients reconnect one at a time and the others receive `502`. Set `max_fails=0` in the `upstream` block of these routes.
- **WebSockets** must be allowed through the proxy, over HTTP/1.1 to the service, also when `HTTP_H2C` is on. A handshake that arrives over HTTP/2 gets `426`. The proxy can still offer HTTP/2 to the browser. The browser then opens each WebSocket on a separate connection:

  | Proxy | |
  |---|---|
  | nginx | `proxy_http_version 1.1; proxy_set_header Host $host; proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection $connection_upgrade;` with `map $http_upgrade $connection_upgrade { default upgrade; '' ''; }`, and `proxy_read_timeout` |
  | HAProxy | Only `timeout tunnel`, which replaces the other timeouts once the connection is open |
  | Caddy, Traefik | No configuration needed |
  | Envoy | `upgrade_configs: [{ upgrade_type: websocket }]`, and `timeout: 0s` in the route, also for event streams |
- **Deploys.** Streams end as soon as the service is told to stop, so clients that read do not use up `HTTP_SHUTDOWN_TIMEOUT`. A client that does not read can delay the stop for up to `HTTP_STREAM_WRITE_TIMEOUT` (15 seconds). Over gRPC, it can delay it for all of `HTTP_SHUTDOWN_TIMEOUT` (see [Event streams over gRPC](TRANSPORTS.md#event-streams)).

## Logs, metrics and tools

- The access log has one line for each stream, written when the stream ends. The line includes `events` (the number of events sent) and `stream_end` (the reason the stream ended, as described above). For a WebSocket, the line also includes `messages` (the number of messages received), and the status is `101`. Each message has its own line with `transport=websocket` and the request ID of the connection followed by the message number. When a WebSocket is closed because of what its client sent, the warning `dovela: a WebSocket was closed for what its client sent` is also logged. See [the access log](OBSERVABILITY.md#the-access-log).
- `oteldovela` exports `dovela.stream.open`, `dovela.stream.ended`, `dovela.stream.events` and `dovela.stream.messages` by route (see [the list](OBSERVABILITY.md#metrics)). The duration of a stream is not included in `http.server.request.duration`, because it would make that metric meaningless. WebSocket messages are measured in that metric, with `dovela.transport=websocket`. `Observer.StreamStart` and `StreamEnd` provide the same data to an exporter of your own, as a `dovela.StreamEvent`. `hub.Subscribers()` counts subscriptions.
- A steady number of `slow` endings means that clients cannot keep up with the events. Send fewer events, or smaller ones.
- The documentation shows the events of the endpoint. In OpenAPI, the endpoint has a `text/event-stream` response, and the schema of the data is in `x-dovela-event-data`. **Send** and **Simulate** listen for 4 seconds and show the events that arrived.
- OpenAPI has no way to describe WebSockets, so a WebSocket appears as a `101` response. The schemas are in `x-dovela-message-data` and `x-dovela-event-data`. The documentation console sends one message and shows the answer and the events.
- An AsyncAPI 3.0 document describes the event streams and the WebSockets together. The documentation serves it at `/_dovela/asyncapi.json`, with the same access rules as `/_dovela/openapi.json`, and links to it from the overview and from the side menu. The command `go tool dovela asyncapi` prints it. An application without event streams and without WebSockets has no AsyncAPI document. In that case, the links are not shown and the path answers `404`, and the command prints a document with no channels.
- In the AsyncAPI document, each endpoint is a channel, and the ID of the channel is the ID of the endpoint. The operation `<id>.send` lists what the server sends: events, resets and problems, and for a WebSocket also positions and the answer to each message. The operation `<id>.receive` lists the message that a WebSocket accepts. The schemas are the same as in the OpenAPI document. The `id` of a message has `maxLength: 64`, and its description states that the limit is 64 bytes in UTF-8, because a schema can only count characters.
- In the AsyncAPI document, the query parameters are in the HTTP binding of the operation, or in the WebSocket binding of the channel together with the headers. The bindings have no member for cookies, so cookie parameters are in the extension `x-dovela-cookies` of the same binding, as an object schema like the one of the query. The scopes that the endpoint requires are in `x-dovela-scopes`, and the ones of `//dovela:anyscope`, of which the caller needs at least one, are in `x-dovela-any-scopes`. AsyncAPI 3.0 has no member for deprecation. An endpoint with `//dovela:deprecated` has `x-dovela-deprecated: true` in its operations, and the description of its channel says that it is deprecated.
- [Binary WebSocket messages](#binary-messages) are not described in either document. The AsyncAPI document says so in the description of the channel. The request headers and the body of an event stream, and the error responses that an event stream or a WebSocket gives instead of opening, are in the OpenAPI document, under the same operation ID.
- Event streams are also available over gRPC, when `GRPC_EVENTS` is set (see [Event streams over gRPC](TRANSPORTS.md#event-streams)). Any other transport can run them with [`Server.InvokeStream`](TRANSPORTS.md#streams-of-events-with-invokestream). `Server.Invoke` returns `ErrStreamOperation`. WebSockets are available only over HTTP. A messaging route that points to an event stream or a WebSocket is rejected at startup.

## What to expect

These results were measured on a developer's machine. The server was limited to 4 CPUs, and the clients ran on the same machine. Treat the results as orders of magnitude:

| Clients | Deliveries per second | Median | 99th percentile |
|---|---|---|---|
| 500 | 500,000 | 0.8 ms | 4 ms |
| 2,000 | 397,000 | 6 ms | 34 ms |
| 10,000 | 298,000 | 92 ms | 303 ms |

Through Valkey with `appendfsync always`, three replicas shared about 10,000 events per second. In a test with two replicas behind nginx and 400 clients, the replicas were stopped abruptly one after the other. No client lost or repeated an event.

With WebSockets, 1,000 clients repeatedly sent a message and waited for its answer. They received about 200,000 answers per second (median 4 ms, 99th percentile 13 ms). 20,000 connections used 1 GB. In a test with 200 clients and two replicas behind nginx, the replicas and Valkey were stopped abruptly in turn. Every confirmed message produced its event exactly once in every client.

In a test with a `Feed` on PostgreSQL, two replicas committed 500 changes per second and were stopped abruptly every 4 seconds, as was Valkey. None of the 32,000 events was lost or repeated, and the median delay was 40 ms. In the same test, publishing after the commit lost 304 events.

The clients on this page were tested with Chromium, Firefox and WebKit (the engine of Safari). The tests ran with direct connections and through nginx, HAProxy, Caddy, Traefik and Envoy. They included idle periods longer than the proxy timeouts, and reconnections.
