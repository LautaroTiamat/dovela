# Tiempo real: streams de eventos y WebSockets

[English](../REALTIME.md) · **Español**

Un endpoint puede mantener abierta su respuesta y enviar eventos a medida que ocurren. Algunos ejemplos son un precio que cambia, el progreso de un trabajo o una notificación. Dovela usa server-sent events (`text/event-stream`) para esto. Los navegadores los leen con `EventSource`, y funcionan a través de la infraestructura HTTP común. No es necesario activar nada. Una aplicación sin estos endpoints funciona igual que antes. Si el cliente también necesita enviar datos de forma continua, usa [WebSockets](#websockets).

- [El endpoint](#el-endpoint)
- [El hub](#el-hub)
- [Reanudación y reinicios](#reanudación-y-reinicios)
- [Cuándo publicar](#cuándo-publicar)
- [Varias réplicas](#varias-réplicas)
- [Navegadores y otros clientes](#navegadores-y-otros-clientes)
- [Cómo termina un stream](#cómo-termina-un-stream)
- [WebSockets](#websockets)
- [Límites y configuración](#límites-y-configuración)
- [Seguridad](#seguridad)
- [Detrás de un proxy](#detrás-de-un-proxy)
- [Logs, métricas y herramientas](#logs-métricas-y-herramientas)
- [Qué esperar](#qué-esperar)

Los eventos viajan del servidor al cliente. Cuando el cliente necesita enviar datos, usa solicitudes normales a otros endpoints, que tienen su propia validación y sus propios errores, o un [WebSocket](#websockets).

## El endpoint

Un handler que devuelve `live.Events[T]` define un stream de eventos:

```go
// StockChange es el nuevo stock de un libro.
type StockChange struct {
	// BookID es el libro.
	BookID int64 `json:"book_id" example:"42"`
	// Stock es la cantidad de ejemplares que quedan.
	Stock int `json:"stock" example:"10"`
}

// WatchStockInput es la entrada de WatchStock.
type WatchStockInput struct {
	// LastEventID es el último evento recibido. Los navegadores lo envían al volver a conectarse.
	LastEventID string `header:"Last-Event-ID" validate:"max=100"`
}

// WatchStock envía el stock de los libros a medida que cambia.
//
//dovela:route GET /api/v1/books/stock/events
func (h *BookHandler) WatchStock(ctx context.Context, in WatchStockInput) (live.Events[StockChange], error) {
	return live.Map(h.catalog.WatchStock(ctx, in.LastEventID), toStockChange), nil
}
```

El cliente recibe cada evento con sus datos en JSON:

```
retry: 3120

id: RYEEEKFO7W-44
event: stock
data: {"book_id":1,"stock":956}
```

- El método debe ser `GET` o `POST`. El estado es siempre `200` (DOV101).
- Todo lo que ocurre antes del primer byte funciona como en cualquier otro endpoint. Esto incluye la autenticación, los alcances (scopes), los límites de solicitudes, la validación y el timeout del handler. Si el handler devuelve un error, el cliente recibe una respuesta de problema normal, con su propio estado. Por eso, haz las comprobaciones en el handler, por ejemplo que el recurso exista y que quien llama pueda verlo.
- La respuesta tiene `Content-Type: text/event-stream` y empieza con una línea `retry:`. Cada evento se envía en JSON en una sola línea `data:`. Cuando el evento tiene un ID o un nombre, se envían en las líneas `id:` y `event:`. Un evento sin nombre es un `message`, que es el evento que recibe `EventSource.onmessage`.
- `live.Events[T]` es un iterador de tipo `iter.Seq2[live.Event[T], error]`, así que los eventos pueden venir de cualquier fuente. Si el iterador espera algo, también debe esperar a `ctx`. Este contexto termina cuando el cliente se desconecta:

```go
return func(yield func(live.Event[Progress], error) bool) {
	for p := range job.Progress(ctx) {
		if !yield(live.Event[Progress]{Name: "progress", Data: p}, nil) {
			return // el cliente se fue
		}
	}
}, nil
```

- Si el iterador entrega un error, el stream termina con un evento `dovela.problem`. Sus datos son el documento de problema que habría contenido una respuesta normal, con sus [extensiones](CONVENTIONS.md#extensiones-de-error) si las tiene. Las causas internas se registran en el log y no se envían al cliente. Un handler que devuelve eventos nil y ningún error es un bug, y el cliente recibe un `500`.
- El paquete `live` no importa el servidor (el paquete `dovela`) ni ninguna biblioteca de terceros. Por eso, los puertos y los casos de uso pueden devolver `live.Events` de sus tipos de dominio, y el handler los convierte con `live.Map`. El ejemplo [bookstore](../../examples/bookstore) funciona así.

## El hub

Un `live.Hub` es la fuente habitual de eventos. La aplicación publica en un tema (topic), y cada cliente suscrito a ese tema recibe lo que se publicó:

```go
hub := live.NewHub[domain.StockChange](live.WithLogger(svc.Logger))
svc.OnStop(hub.Close)
return dovelagen.New(dovelagen.Deps{DB: db, Hub: hub}, svc.Options()...)
```

```go
// En un adaptador de salida, detrás de puertos de la aplicación:
func (f *StockFeed) Publish(ctx context.Context, c domain.StockChange) error {
	return f.hub.Publish(ctx, "stock", "stock", c) // tema, nombre del evento, datos
}

func (f *StockFeed) Watch(ctx context.Context, after string) live.Events[domain.StockChange] {
	return f.hub.Subscribe(ctx, after, "stock")
}
```

Llama a `Subscribe` en el handler, o en código que el handler llama. No lo llames dentro de un iterador propio. El cliente recibe todo lo que se publica después de la llamada a `Subscribe`, y esa llamada debe ocurrir antes de que empiece la respuesta.

Los temas no tienen costo hasta que se usan. Por eso, puedes tener un tema para cada cosa que siguen los clientes, como `order:42` o `tenant:7`. Una suscripción puede incluir varios temas. Tu código elige los temas. Nunca tomes un tema del cliente sin comprobarlo (consulta [Seguridad](#seguridad)).

El hub guarda los últimos 1.000 eventos de todos sus temas en un solo historial compartido (`live.WithHistory(n)`, al menos 1). Este historial se guarda una sola vez para todos los clientes. Un cliente que lee despacio se atrasa dentro de ese historial. Nunca demora a los demás clientes y no usa más memoria.

- `Publish(ctx, topic, name, data)` entrega el mismo valor a cada suscriptor. No modifiques aquello a lo que apunta ese valor después de publicarlo. Un nombre vacío envía un `message`. Los nombres que empiezan con `dovela.` están reservados.
- `PublishOnce(ctx, key, topic, name, data)` funciona como `Publish`. Está pensado para código que puede reintentar sin saber si el intento anterior funcionó. Si la clave del evento está entre las últimas 10.000 claves que recibió esta réplica, el evento se omite. `live.WithDedupWindow(n)` cambia esa cantidad, de 1 a 10.000.000. El hub guarda en memoria hasta el doble de claves, mientras exista, y el [control de memoria](RESILIENCE.md#memoria) no las tiene en cuenta en su reparto. Cada clave ocupa unos 60 bytes más su longitud. Por ejemplo, una ventana de 1.000.000 con ID de 36 bytes ocupa unos 200 MiB. Las claves deben ser únicas entre todos los temas, por ejemplo el ID de un mensaje. Un [`messaging.Feed`](#cuándo-publicar) usa este método.
- `Subscribers()` devuelve la cantidad de suscripciones abiertas. Puedes usarlo para una métrica propia.
- `Close()` termina todas las suscripciones. Después, `Publish` devuelve `live.ErrClosed`, y los eventos que devuelve `Subscribe` terminan con ese error. Regístralo con `svc.OnStop(hub.Close)`.
- `live.WithLogger` define el logger que usa el hub. El valor por defecto es `slog.Default()`.

## Reanudación y reinicios

Las conexiones pueden cortarse. Por ejemplo, un teléfono cambia de red, un proxy se reinicia o despliegas una nueva versión. El cliente entonces se reconecta y envía en `Last-Event-ID` el ID del último evento que recibió. El hub le envía los eventos que se publicaron mientras tanto. De vez en cuando, los clientes también reciben un evento que solo contiene un `id`. Los listeners de eventos del cliente nunca reciben este evento. Sirve para mantener reciente la posición del cliente cuando solo hay actividad en otros temas.

A veces se pierden eventos de forma definitiva, porque el cliente estuvo desconectado más tiempo del que cubre el historial. En ese caso, el hub envía primero `dovela.reset`, y el cliente debe volver a cargar el estado que sigue. Un cliente también recibe `dovela.reset` cuando el proceso se reinició y el hub no tiene broadcaster.

Por eso, un cliente que muestra estado sigue estos pasos en orden:

1. Se conecta al stream.
2. Carga el estado con una solicitud normal y le aplica los eventos. Como el estado se carga después de conectarse, ningún cambio puede perderse entre los dos pasos.
3. Cuando llega `dovela.reset`, repite el paso 2.

Un evento puede describir un cambio que el estado cargado ya incluye. Envía el valor nuevo (`stock: 9`) en lugar de la diferencia (`-1`). De esta forma, aplicar el mismo evento dos veces no causa ningún daño.

## Cuándo publicar

Publica el evento después de confirmar el cambio, fuera de la unidad de trabajo. Si publicas dentro de ella, un cliente podría cargar el estado anterior después de recibir el evento, o enterarse de un cambio que luego se revierte:

```go
err := s.uow.WithinTx(ctx, func(ctx context.Context) error { ... })
if err != nil {
	return err
}
if err := s.feed.Publish(ctx, change); err != nil {
	// La venta está hecha. Regístralo en el log; no hagas fallar la solicitud.
}
```

Con este enfoque, se pierde un evento si el proceso se detiene entre el commit y `Publish`, o mientras Valkey no está disponible.

**Si no se puede perder ningún evento**, publica con un `messaging.Feed`. Este guarda el evento en el [outbox](TRANSPORTS.md#mensajería-outbox-relay-y-consumidor) (bandeja de salida), dentro de la misma transacción que el cambio:

```go
store, err := outbox.New(db, outbox.Postgres) // contrib/sqldovela/outbox, o el de gormdovela
…
feed := messaging.NewFeed(messaging.NewOutbox(store), hub, "stock")
relay := messaging.NewRelay(store, messaging.PublishFeeds(broker, feed), cfg.Outbox) // broker puede ser nil
svc.Use(dovela.WithTransport(relay))
```

```go
err := s.uow.WithinTx(ctx, func(ctx context.Context) error {
	…
	return s.feed.Publish(ctx, "stock", "stock", change) // tema, nombre del evento, datos
})
```

- El evento existe solo si el cambio se confirma, y el cambio siempre produce el evento. Después del commit, el relay del mismo proceso entrega el evento al hub. Si el proceso se detuvo, o Valkey no está disponible, el relay de cualquier réplica lo entrega más tarde.
- El evento llega unas centésimas de segundo después del commit, en lugar de llegar al instante. Cada evento ocupa una fila en la base de datos.
- El relay puede publicar un evento dos veces cuando un proceso se detiene. Cada réplica recuerda los últimos 10.000 eventos (`live.WithDedupWindow`) y omite el duplicado. Por eso, los clientes reciben el evento una sola vez, salvo que hayan llegado más eventos que esos entre ambos. El relay de otra réplica reintenta cuando pasa `OUTBOX_LEASE`, que es de 30 segundos por defecto.
- Después de una falla, o cuando varias réplicas publican, los eventos pueden llegar en un orden distinto al de los commits. Si el orden importa, incluye en el evento una versión o la hora del cambio. El cliente debe entonces ignorar los datos más antiguos que los que ya tiene.
- Durante un despliegue, una réplica que ejecuta la versión anterior puede no tener el feed. Su relay deja el evento para las demás réplicas. Después de la cantidad habitual de intentos (`OUTBOX_MAX_ATTEMPTS`), aparta el evento. Por eso, agrega `PublishFeeds` al relay un despliegue antes de la versión que publica eventos por primera vez. Un relay sin ningún feed entrega el evento al broker.
- En el outbox, los eventos de un feed tienen el tema `dovela.live.<name>`. El nombre es el tercer argumento de `NewFeed`. Cada feed de un outbox necesita un nombre propio, y `PublishFeeds` entra en pánico si dos feeds tienen el mismo nombre. El nombre no debe cambiar mientras haya eventos en espera. Si usas solo feeds, pasa un broker nil a `PublishFeeds`. En ese caso, un mensaje con cualquier otro tema se aparta de inmediato.
- Los suscriptores usan el hub como antes. `feed.Subscribe` es lo mismo que `hub.Subscribe`.

En una simulación de la documentación, `Hub.Publish` no hace nada. Lo que guarda un `Feed` se revierte junto con el resto de la transacción.

## Varias réplicas

Por defecto, un hub solo llega a los clientes conectados a su propio proceso. Con varias réplicas, comparte el hub a través de Valkey o Redis:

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

- Cada réplica recibe cada evento en el mismo orden y con el mismo ID. Por eso, un cliente que se reconecta a otra réplica continúa donde se había detenido. Los clientes no notan los despliegues ni las caídas de réplicas.
- `name` (`"stock"` en el ejemplo) identifica al hub. Debe ser el mismo en todas las réplicas y distinto para cada hub. Los eventos se guardan en un stream llamado `dovela:live:<name>`. `Options.Prefix` reemplaza el prefijo `dovela:live:`. El stream guarda aproximadamente los últimos 10.000 eventos (`Options.MaxLen`, al menos 1.000). Si un hub estuvo desconectado más tiempo del que cubre este historial, indica a sus clientes que vuelvan a cargar su estado.
- Mientras `REDIS_URL` no está definida, `redisdovela.Setup` no devuelve un cliente y `New` no devuelve un broadcaster. El hub funciona entonces solo dentro de su propio proceso. Esto permite usar el mismo código en desarrollo.
- Cuando un hub arranca, primero lee los últimos eventos del stream. Durante ese tiempo, `Subscribe` espera esos eventos durante 3 segundos como máximo.
- Mientras el servidor no está disponible, los streams siguen abiertos y `Publish` falla en 5 segundos como máximo. El hub se recupera por sí solo cuando el servidor vuelve. Si la red deja de responder sin cerrar la conexión, el hub lo detecta en unos 3 segundos. Los eventos vuelven a llegar entre 1 y 3 segundos después de que se recupera la red. Los eventos tienen la durabilidad que permite la configuración del servidor (`appendfsync`).
- Si usas una ACL, el usuario necesita `+xadd +xread +xrange +xrevrange` sobre `dovela:live:*`.

**Con un cluster** o con Sentinel, crea el cliente tú mismo y pásalo a `broadcast.New`, que acepta cualquier `redis.UniversalClient`. Los valores cortos de conexión ayudan a que el cliente encuentre antes al nuevo primario:

```go
c := redis.NewClusterClient(&redis.ClusterOptions{
	Addrs: nodes, DialTimeout: time.Second, DialerRetries: 1, ReadTimeout: time.Second,
})
```

En una prueba, se detuvo de forma abrupta el primario que tenía los eventos. La publicación falló durante 5 segundos (20 segundos con los valores por defecto). Después, los streams continuaron sin perder ni repetir ningún evento confirmado. La replicación es asíncrona, así que un primario que falla puede perder lo que confirmó justo antes de fallar. En ese caso, esos eventos, o los clientes que los recibieron, reciben un reset.

Puedes reemplazar Valkey por otro sistema si implementas `live.Broadcaster`.

## Navegadores y otros clientes

Para un endpoint público, `EventSource` se encarga de todo, incluidas las reconexiones:

```js
const events = new EventSource("/api/v1/books/stock/events");
events.addEventListener("open", load);            // también después de cada reconexión
events.addEventListener("stock", (e) => apply(JSON.parse(e.data)));
events.addEventListener("dovela.reset", load);
```

Ten en cuenta dos puntos:

- `EventSource` se detiene ante cualquier respuesta distinta de `200`. Algunos ejemplos son el `502` que devuelve un proxy mientras el servicio se reinicia, o un `429`. Firefox sobre HTTP/1.1 también se detiene cuando el equipo cambia de red. En `onerror`, comprueba `events.readyState === EventSource.CLOSED` y crea un nuevo `EventSource` después de unos segundos. La nueva instancia no conoce la posición de la anterior, así que vuelve a cargar el estado, como hace el listener de `open` en el ejemplo. También puedes usar `watch`, que se describe más abajo y nunca deja de intentarlo.
- `EventSource` se reconecta cuando el servidor termina el stream. Si tu stream tiene un final, como un trabajo que termina, envía un evento que indique el final. Cuando llegue ese evento, llama a `events.close()`.

**`EventSource` no puede enviar encabezados**, así que no puede enviar una clave de API ni un token de acceso. No pongas credenciales en la URL, porque las URL quedan guardadas en logs, historiales del navegador y proxies. En su lugar, lee el stream con `fetch`:

```js
// watch lee un stream de eventos con encabezados propios, que EventSource
// no puede enviar. Se reconecta solo hasta que se aborta signal, o el servidor
// rechaza la solicitud.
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
    } catch { /* se perdió la conexión */ } finally {
      reader?.cancel().catch(() => {}); // si no, una conexión ya terminada queda abierta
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
  onEvent(name, data) { ... },   // también "dovela.reset" y "dovela.problem"
});
```

`watch` lee el formato que envía Dovela. No admite todas las variantes que permite el formato. Si `onEvent` lanza un error, `watch` lo trata como una conexión perdida, así que captura tus propios errores. Cuando se renueve el token, aborta la llamada actual y vuelve a llamar a `watch` con el token nuevo.

Desde una terminal, usa `curl -N -H "X-API-Key: …" https://…/events`.

## Cómo termina un stream

| `stream_end` | Por qué | Qué ve el cliente |
|---|---|---|
| `client` | El cliente se desconectó. | |
| `done` | El iterador terminó. | El final de la respuesta. |
| `error` | El iterador entregó un error o entró en pánico. | Un evento `dovela.problem` con el documento de problema, seguido del final del stream. |
| `max_duration` | El stream alcanzó `HTTP_STREAM_MAX_DURATION`. | El final del stream. El cliente se reconecta y continúa. |
| `ended` | La aplicación llamó a [`Server.EndStreams`](#terminar-los-streams-de-un-llamador). | El final del stream, sin los eventos que todavía esperaban. El cliente se reconecta, y se autentica y autoriza otra vez. |
| `credentials` | La clave de API o el token ya no es válido. | Un evento `dovela.problem` con `401`, seguido del final del stream. El estado es `403` cuando una clave con nombre perdió un alcance que exige el endpoint. |
| `shutdown` | El servicio se está deteniendo. | El final del stream. El cliente se reconecta a otra réplica y continúa. |
| `slow` | El cliente no leyó durante `HTTP_STREAM_WRITE_TIMEOUT` (15 segundos), o un WebSocket no respondió un ping en ese tiempo. | Se cierra la conexión. |
| `refused` | El cliente de un [WebSocket](#websockets) envió un mensaje más largo que `WS_MAX_MESSAGE_BYTES`, o un mensaje binario a un endpoint sin `ReceiveBinary`. | Código de cierre `1008` o `1009`. |

Los nombres que empiezan con `dovela.` están reservados. Si uno de tus eventos usa uno de esos nombres, el stream termina con un error. Lo mismo ocurre con un ID o un nombre que contiene un salto de línea. El tiempo que esperan los clientes antes de reconectarse (`retry:`) es distinto para cada cliente, entre 1 y 5 segundos. Esto evita que todos los clientes se reconecten al mismo tiempo después de un despliegue. `HTTP_STREAM_MAX_DURATION` también varía. Cada stream termina hasta una décima parte antes, para que los streams que empezaron juntos no terminen juntos.

Los streams por otros transportes terminan por los mismos motivos, con el mismo `stream_end`. Por gRPC, el cliente ve un [estado](TRANSPORTS.md#llamadas) en lugar del último evento.

## WebSockets

Los streams de eventos funcionan en un solo sentido. El cliente envía datos en solicitudes normales, que tienen validación, errores, `Idempotency-Key` y caché. Esto es suficiente para la mayoría de las aplicaciones. Un WebSocket es útil cuando el cliente también envía datos de forma continua, en partes pequeñas y en orden. Algunos ejemplos son una caja, un editor compartido, un juego o un dispositivo.

Los WebSockets son opcionales. Un módulo aparte implementa el protocolo, y su única dependencia es [coder/websocket](https://github.com/coder/websocket). Una aplicación que no usa este módulo funciona igual que antes:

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

Un handler que devuelve `live.Socket[In, Out]` define un WebSocket. `Events` es lo que recibe el cliente, igual que en un stream de eventos. `Receive` atiende cada mensaje que envía el cliente:

```go
// Sale es un mensaje de una caja.
type Sale struct {
	// BookID es el libro vendido.
	BookID int64 `json:"book_id" validate:"min=1" example:"42"`
	// Quantity es la cantidad de ejemplares vendidos.
	Quantity int `json:"quantity" validate:"required,min=1,max=100" example:"2"`
}

// Till vende libros desde una caja que permanece conectada.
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

- La ruta siempre es `GET` (DOV101). Todo lo que ocurre antes de que se abra la conexión funciona como en cualquier otro endpoint. Si el handler devuelve un error, el cliente recibe una respuesta de problema normal. Una solicitud que no es un handshake de WebSocket recibe `426 upgrade_required` con `Upgrade: websocket`. El handshake debe usar HTTP/1.1 y no debe tener cuerpo.
- Un servidor con una ruta de WebSocket no arranca sin `wsdovela.Setup` (o `dovela.WithWebSockets`). El error de arranque nombra la ruta.
- **Cada mensaje se atiende como una solicitud independiente.** Se valida con las etiquetas `validate` de su tipo. `Receive` tiene el timeout del handler y usa un lugar de `HTTP_MAX_IN_FLIGHT`. Cada mensaje genera una línea en el log de acceso, una traza y un registro de auditoría. Estos registros contienen el ID de solicitud de la conexión seguido de un número (`5f3c…-12`), y el transporte `websocket`. `PrincipalFrom` devuelve quién llama.
- Los mensajes se atienden uno por uno y en orden, salvo que el endpoint defina [`Concurrency`](#varios-mensajes-a-la-vez). Cada uno recibe una respuesta. Un error se devuelve como el mismo documento de problema que habría recibido una solicitud, [extensiones](CONVENTIONS.md#extensiones-de-error) incluidas. Después, la conversación continúa.
- Escribe `Receive` y `ReceiveBinary` en el handler, o como métodos, para que la documentación y las reglas puedan seguir lo que hacen.
- `Receive` es obligatorio. Sin él, el cliente recibe un `500`. `Events` puede ser nil cuando no hay nada que enviar además de las respuestas. En ese caso, la conversación dura hasta que el cliente se desconecta. Para responder con datos, publica un evento.
- El `ctx` de `Receive` pertenece al mensaje. Se cancela si el cliente se desconecta, pero no cuando el servicio se detiene. Durante el apagado, el servidor espera a los mensajes en curso, hasta `HTTP_SHUTDOWN_TIMEOUT`.

Todo lo descrito arriba sobre el hub, la reanudación, los reinicios y las réplicas también se aplica a los WebSockets. Los navegadores no pueden enviar encabezados, así que el ID del último evento llega en la query: `` After string `query:"after" validate:"max=100"` ``.

### Mensajes

Cada mensaje es un objeto JSON en un frame de texto:

| De | Mensaje | |
|---|---|---|
| Cliente | `{"id":"7","data":{"book_id":42,"quantity":2}}` | `id` es opcional, tiene como máximo 64 bytes y se devuelve en la respuesta. `data` es obligatorio. |
| Servidor | `{"re":"7","event":"dovela.ok"}` | El mensaje 7 se atendió. Esta respuesta no se envía para mensajes sin `id`. |
| Servidor | `{"re":"7","event":"dovela.problem","data":{…}}` | El mensaje 7 falló. Las fallas siempre reciben respuesta. Si el mensaje no tenía `id`, `re` está vacío. |
| Servidor | `{"id":"RYEEEKFO7W-44","event":"stock","data":{…}}` | Un evento. |
| Servidor | `{"id":"RYEEEKFO7W-60"}` | Una posición desde la cual el cliente puede continuar. |
| Servidor | `{"id":"…","event":"dovela.reset"}` | Se perdieron eventos. Vuelve a cargar el estado. |
| Servidor | `{"event":"dovela.problem","data":{…}}` | El motivo por el que termina la conversación, enviado justo antes de que termine. |

El servidor responde con `invalid_json` cuando un mensaje no es JSON, tiene claves distintas de `id` y `data`, o tiene un `id` de más de 64 bytes. Un mensaje sin `data` recibe `body_required`. Los datos que no cumplen las etiquetas `validate` reciben `invalid_input`, como ocurriría con el cuerpo de una solicitud. Ninguno de estos errores termina la conversación.

| Código de cierre | Por qué | Qué hacer |
|---|---|---|
| `1000` | `Events` terminó, o el cliente se desconectó. | |
| `1001` | El servicio se está deteniendo, la conexión alcanzó `HTTP_STREAM_MAX_DURATION`, o la aplicación llamó a `Server.EndStreams`. Los mensajes en curso se atendieron y se respondieron. | Volver a conectarse. |
| `1006` | El servidor nunca envía este código. Un navegador lo muestra cuando se cortó la conexión, y también cuando la conexión fue rechazada, porque el navegador no informa el estado a las páginas. | Volver a conectarse, y esperar más tiempo cada vez. |
| `1008`, `1009` | El cliente envió un mensaje binario a un endpoint que no los recibe, o un mensaje demasiado largo. | Corregir el cliente. |
| `1011` | Ocurrió un error. | Volver a conectarse. |
| `3000` | Las credenciales ya no son válidas. | Obtener credenciales nuevas antes de volver a conectarse. |

### Mensajes binarios

Un endpoint recibe mensajes binarios, como audio o las lecturas de un dispositivo, cuando su handler define `ReceiveBinary`:

```go
// Scan lee etiquetas desde un escáner que permanece conectado.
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

- Sin `ReceiveBinary`, un mensaje binario termina la conversación con el código de cierre `1008`. `Receive` sigue siendo obligatorio, para los mensajes de texto.
- **Nada valida un mensaje binario.** Los bytes llegan como los envió el cliente. Comprueba su tamaño y su formato como lo harías con cualquier entrada de afuera.
- Los límites son los mismos que para el texto: `WS_MAX_MESSAGE_BYTES`, `WS_MESSAGE_RPS`, `HTTP_MAX_IN_FLIGHT` y el timeout del handler. Cada mensaje también tiene su propia línea en el log de acceso, su traza y su registro de auditoría.
- Un mensaje binario no tiene `id`. Cuando funciona, el cliente no recibe respuesta. Cuando falla, el cliente recibe un `dovela.problem` con `re` vacío, que no dice qué mensaje falló. Si el cliente necesita saberlo, envía un evento desde el caso de uso, o incluye un ID en los bytes.
- El servidor envía solo mensajes de texto.
- Esto necesita `contrib/wsdovela` v1.3.0. Con una versión anterior, o con un upgrader propio cuyas conexiones no implementan `dovela.WebSocketBinaryConn`, los mensajes binarios se rechazan como antes, y el servidor registra una advertencia una sola vez.

### Varios mensajes a la vez

`Concurrency` es la cantidad de mensajes de una conexión que se atienden al mismo tiempo. El valor por defecto es uno. El máximo es 64. Es útil cuando cada mensaje espera algo, como una consulta, y los mensajes no dependen unos de otros.

- Con más de uno, `Receive` y `ReceiveBinary` deben poder usarse de forma concurrente. Los mensajes pueden atenderse en un orden distinto al que se enviaron, y cada respuesta se envía en cuanto su mensaje termina. El cliente usa el `id` para relacionarlas, como hace el cliente de más abajo.
- Es un máximo. Cada mensaje que se atiende junto a otro ocupa espacio en `HTTP_BODY_MEMORY`, de la mitad que comparte con los [endpoints con límites más altos](RESILIENCE.md#límites-de-un-endpoint). También ocupa un lugar de su cliente en `HTTP_MAX_IN_FLIGHT_PER_CLIENT`, y no se inicia ninguno mientras la memoria está casi agotada. Cuando no hay lugar, el mensaje espera a que termine otro de su conexión. Una conexión siempre puede atender un mensaje.
- Cuando un mensaje termina, se devuelven su lugar y su espacio, salvo el tamaño de su respuesta. Ese se conserva mientras la respuesta espera a que el cliente lea. El mensaje siguiente empieza cuando la respuesta ya no espera.
- `WS_MESSAGE_RPS` sigue limitando cuántos mensajes inicia cada conexión por segundo.

### Un cliente para navegadores

```js
// connect mantiene una conversación con un WebSocket de Dovela. Se vuelve a
// conectar solo, desde el último evento que recibió, hasta que se aborta signal
// o el servidor deja de aceptar las credenciales (onEnd). send devuelve una
// promesa: se resuelve cuando el mensaje se atendió, o falla con el documento de problema.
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
      // No se sabe si estos se atendieron.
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
  token,                          // o apiKey
  signal: stop.signal,
  onEvent(name, data) { … },      // también "dovela.reset" y "dovela.problem"
  onEnd() { … },                  // iniciar sesión de nuevo
});
try {
  await till.send({ book_id: 42, quantity: 2 });
} catch (problem) {
  show(problem.code);             // "out_of_stock", "invalid_input", "connection_lost"…
}
```

- **Un mensaje sin respuesta puede haberse atendido o no.** La conexión se cortó antes de que el servidor pudiera responder. No vuelvas a enviar el mismo mensaje si atenderlo dos veces causaría un problema. En su lugar, incluye un ID de operación en los datos y haz que el caso de uso ignore una operación que ya realizó. También puedes usar un `POST` con `Idempotency-Key`.
- **Credenciales.** Aquí los navegadores tampoco pueden enviar encabezados, así que `connect` envía las credenciales como subprotocolos. Cada uno es `dovela.bearer.` o `dovela.apikey.` seguido de la credencial en base64url. Se envían junto con `dovela.v1`, que es el subprotocolo que elige el servidor. Las credenciales viajan en el encabezado `Sec-WebSocket-Protocol`, no en la URL. El servidor las quita antes de que tu código vea la solicitud. Si un proxy registra todos los encabezados, excluye este encabezado, como harías con `Authorization`. Los clientes que pueden enviar encabezados usan los habituales.
- **Dovela no autentica con cookies**, así que una página de otro sitio no puede abrir un WebSocket en nombre del usuario con las credenciales de Dovela. Aun así, el servidor comprueba el origen. La página debe estar en el mismo host, figurar en `HTTP_CORS_ORIGINS` o estar permitida por un patrón de `HTTP_CORS_ORIGIN_PATTERNS`. De lo contrario, recibe `403 cors_origin_not_allowed`. El proxy debe pasar el encabezado `Host` original. Cuando la entrada del handshake lee una cookie propia de la aplicación (`cookie:"name"`) o el encabezado `Cookie` completo (`header:"Cookie"`, con cualquier combinación de mayúsculas y minúsculas), el `*` de `HTTP_CORS_ORIGINS` y los patrones no se aplican a ese socket, y solo pasan el mismo host y los orígenes listados por nombre. Lo mismo ocurre cuando la conexión presentó un certificado de cliente (consulta [Seguridad](#seguridad)). Cada origen listado puede abrir igualmente el socket con la cookie del usuario y leer sus mensajes. `SameSite` no detiene a un subdominio hermano listado, porque pertenece al mismo sitio.

## Límites y configuración

Esta configuración forma parte de `dovela.Settings`, en el campo `HTTP` de tipo `dovela.HTTPSettings`:

| Variable | Campo | Valor por defecto | |
|---|---|---|---|
| `HTTP_MAX_STREAMS` | `MaxStreams` | `1000` | La cantidad de streams abiertos al mismo tiempo en cada réplica. Por encima de esta cantidad, los streams nuevos reciben `503 overloaded`. `0` significa sin límite. Cuando el [control de memoria](RESILIENCE.md#memoria) define el tope de conexiones, los streams pueden usar como máximo tres cuartos de él, también cuando este valor es `0`. Así, las solicitudes siempre encuentran una conexión libre. |
| `HTTP_MAX_STREAMS_PER_CLIENT` | `MaxStreamsPerClient` | `100` | El mismo límite para cada cliente. El cliente es quien llama (la clave de API o el sujeto del token). Si no hay nadie identificado, es la dirección IP (en IPv6, el bloque de `HTTP_RATE_LIMIT_IPV6_PREFIX`, `/64` por defecto). Por encima de esta cantidad, los streams nuevos reciben `429 too_many_streams`. `0` significa sin límite. |
| `HTTP_STREAM_MAX_DURATION` | `StreamMaxDuration` | `1h` | Un stream termina después de aproximadamente este tiempo, y el cliente se reconecta. `0` significa nunca. |
| `HTTP_STREAM_HEARTBEAT` | `StreamHeartbeat` | `15s` | Cuando no hay eventos, se envía un comentario con esta frecuencia para mantener abierta la conexión. El mínimo es `1s`. El valor debe ser menor que el timeout de inactividad de cualquier proxy entre el cliente y el servicio. |
| `HTTP_STREAM_RECHECK` | `StreamRecheck` | `30s` | Cada cuánto se vuelven a comprobar las credenciales de un stream abierto, de `1s` a `5m`. Después de este tiempo y un décimo, una clave o un token revocado ya no recibe eventos, sin contar las cachés y el segundo que se describen en [Seguridad](#seguridad). En producción, un valor mayor que `30s` registra una advertencia al arrancar. |
| `HTTP_STREAM_WRITE_TIMEOUT` | `StreamWriteTimeout` | `15s` | Cuánto puede tardar un cliente en leer lo que se le envió, o en responder un ping, de `1s` a `2m`. Después de ese tiempo, el stream termina (`slow`). Mantenlo menor que `HTTP_SHUTDOWN_TIMEOUT`, porque un cliente que no lee puede demorar la detención del servicio durante este tiempo. |
| `HTTP_STREAM_PENDING_BYTES` | `StreamPendingBytes` | `65536` | Cuántos bytes de eventos pueden esperar a un cliente, de `4096` a `1048576`. Un evento más grande se envía igual. Un valor mayor que el valor por defecto tiene [condiciones](#más-bytes-en-espera-para-cada-cliente). |

Con la [introspección de tokens](AUTHENTICATION.md#tokens-opacos-introspección), volver a comprobar las credenciales de un stream llama al proveedor, salvo que la respuesta siga en la caché. Por eso, con muchos streams abiertos, un `HTTP_STREAM_RECHECK` corto le envía muchas solicitudes al proveedor. Por ejemplo, 1.000 streams con tokens distintos y un valor de `5s` pueden enviar hasta 200 solicitudes por segundo.

Ninguno de estos valores puede ser negativo. Las simulaciones de la documentación no cuentan para los límites.

Cada stream usa unos 45 KB de memoria (45 MB para 1.000 streams) y una conexión. Ten esto en cuenta al aumentar `HTTP_MAX_STREAMS`. Cuando `HTTP_MAX_CONNECTIONS` está definido, mantén `HTTP_MAX_STREAMS` por debajo de ese valor. De lo contrario, los streams podrían ocupar todas las conexiones, y al arrancar aparece el warning `event streams can take every connection`. Para `HTTP_MAX_STREAMS_PER_CLIENT`, todos los usuarios de una aplicación web que comparte una clave de API cuentan como un solo cliente. En un endpoint público, todos los usuarios detrás de una misma dirección también cuentan como un solo cliente.

Un cliente que no lee solo demora su propio stream. Cuando hay `HTTP_STREAM_PENDING_BYTES` de eventos (64 KiB) esperando a ese cliente, el iterador de su stream también espera. Después de `HTTP_STREAM_WRITE_TIMEOUT` (15 segundos) sin leer, el stream termina (`slow`).

Los streams de [otros transportes](TRANSPORTS.md#streams-de-eventos), como gRPC, cuentan para los mismos límites. No ocupan una conexión HTTP. Por eso, con `HTTP_MAX_STREAMS=0` igual tienen un límite propio, de 1000 en cada réplica.

Un stream cuyo endpoint recibe un cuerpo, como un `POST`, conserva el lugar de ese cuerpo en el presupuesto de memoria para cuerpos (`HTTP_BODY_MEMORY`) hasta que termina. Muchos streams así con cuerpos grandes pueden llenar el presupuesto, y las demás solicitudes con cuerpo reciben entonces `503 overloaded`. Limita su tamaño, o envía los datos grandes en otra solicitud.

Un WebSocket cuenta como un stream para todos estos límites. `HTTP_STREAM_HEARTBEAT` define cada cuánto el servidor le envía un ping. Un cliente que no responde en `HTTP_STREAM_WRITE_TIMEOUT` se desconecta. Cada WebSocket usa unos 50 KB de memoria. La siguiente configuración se aplica solo a los WebSockets y forma parte de `wsdovela.Settings`:

| Variable | Campo | Valor por defecto | |
|---|---|---|---|
| `WS_MAX_MESSAGE_BYTES` | `MaxMessageBytes` | `65536` | El tamaño máximo de un mensaje del cliente, de 1 a 67108864 (64 MiB). Un cliente que envía un mensaje más grande se desconecta. Cada conexión puede tener dos mensajes en memoria. Con [`Concurrency`](#varios-mensajes-a-la-vez), los adicionales cuentan para `HTTP_BODY_MEMORY`. |
| `WS_MESSAGE_RPS`, `WS_MESSAGE_BURST` | `MessageRPS`, `MessageBurst` | `20`, `40` | La cantidad de mensajes atendidos por segundo en cada conexión, después de una ráfaga inicial de al menos 1. Los mensajes adicionales esperan, porque el servidor deja de leer. Ningún mensaje se rechaza ni se pierde. `WS_MESSAGE_RPS=0` significa sin límite. |
| `WS_COMPRESSION` | `Compression` | `false` | Comprime los mensajes de más de 512 bytes para los clientes que admiten compresión. Usa CPU y alrededor de 1 MB por cada mensaje que se comprime al mismo tiempo. Mantenla desactivada si un mensaje puede contener un secreto junto con datos que eligió un cliente. |

Una vez que un stream empezó, ya no cuenta para `HTTP_MAX_IN_FLIGHT`. `HTTP_REQUEST_TIMEOUT` y `HTTP_WRITE_TIMEOUT` ya no se le aplican. `//dovela:timeout` no se acepta en un stream de eventos ni en un WebSocket (DOV118). [`//dovela:ratelimit`](RESILIENCE.md#límite-de-solicitudes) se acepta, y cuenta los intentos de abrir la conexión. `//dovela:maxbody` se acepta en un stream que se abre con `POST` y un cuerpo. El stream conserva el espacio de ese cuerpo en `HTTP_BODY_MEMORY` hasta que termina ([lo que cuesta un cuerpo más grande](RESILIENCE.md#lo-que-cuesta-un-tiempo-más-largo-o-un-cuerpo-más-grande)). Los streams y los WebSockets no cuentan para `HTTP_MAX_IN_FLIGHT_PER_CLIENT`. `Idempotency-Key` no tiene efecto en estos endpoints.

**Con un `http.Server` propio** (`srv.Handler()` en lugar de `srv.ListenAndServe`), los streams funcionan igual, y su método `Shutdown` los termina. Sin embargo, no espera a los WebSockets, porque net/http no hace seguimiento de las conexiones que entrega. `srv.ListenAndServe` sí espera, así que cada mensaje en curso termina. Un middleware que envuelve el `ResponseWriter` debe implementar `Unwrap() http.ResponseWriter`. De lo contrario, los eventos no se pueden vaciar (flush) y el stream falla. En ese caso, el log muestra `a middleware around the handler hides http.Flusher`. Un WebSocket falla del mismo modo cuando no se puede acceder a `http.Hijacker`.

### Más bytes en espera para cada cliente

Un `HTTP_STREAM_PENDING_BYTES` mayor permite que un cliente se atrase más antes de que su iterador espere. Cada stream puede retener hasta cuatro veces el valor: lo que se está enviando y lo que espera detrás, cada uno en un búfer de hasta el doble de su contenido. Por eso, el servidor no arranca con un valor mayor que `65536` en estos casos, cuando la aplicación tiene un stream de eventos o un WebSocket:

- `HTTP_MAX_STREAMS` es `0` y el control de memoria no define un tope de streams.
- El servicio conoce su límite de memoria, y lo que todos los streams podrían retener por encima del valor por defecto es más de un octavo de él. Esa cantidad es `HTTP_MAX_STREAMS × 4 × (HTTP_STREAM_PENDING_BYTES − 65536)`.

El error indica los valores que funcionarían. Por ejemplo, con 256 MiB y 96 streams, el valor más grande es 152917 bytes. Un hub no necesita un valor mayor, porque ya conserva los eventos que un cliente lento no recibió.

## Seguridad

- **Las credenciales se vuelven a comprobar** cada `HTTP_STREAM_RECHECK` (30 segundos) mientras el stream está abierto, y hasta un décimo más tarde. Un token que venció, o una clave que se revocó o se eliminó, termina el stream. No se envía ningún evento más. Lo que ya se estaba enviando tiene un segundo más, también cuando el cliente lee lentamente, y después se corta la conexión. Las cachés de la comprobación se suman a este tiempo. Un token opaco que el proveedor revocó se detecta después de `OIDC_INTROSPECTION_CACHE` (10 segundos por defecto, hasta 5 minutos). Una clave que se revocó en Redis se detecta después de `REDIS_APIKEY_REFRESH` (10 segundos por defecto). Con los valores por defecto, son hasta 44 segundos en total, más el tiempo que tarda la comprobación. Un JWT que el proveedor revocó no se detecta hasta que vence. Si el verificador no puede responder, por ejemplo porque el proveedor no está disponible, el stream continúa hasta que el verificador pueda responder. Un cambio de alcances o roles en tus propios datos no se detecta. `HTTP_STREAM_MAX_DURATION` limita cuánto tiempo puede pasar inadvertido ese cambio, porque cada reconexión vuelve a ejecutar el handler. Para aplicar el cambio de inmediato, [termina los streams del llamador](#terminar-los-streams-de-un-llamador).
- **Los temas son el mecanismo de autorización.** Un suscriptor recibe todo lo que se publica en sus temas. Comprueba en el handler que quien llama pueda ver esos temas. Arma los nombres de los temas a partir del principal o de datos que ya comprobaste, por ejemplo `"tenant:" + tenantID`. No publiques los datos de varios tenants en un mismo tema con la intención de filtrarlos después.
- Los IDs de evento no revelan nada sobre otros temas. Si un cliente envía un ID inventado, solo recibe un reset.
- Los datos se escriben como JSON, que no contiene saltos de línea. Se rechazan los IDs o nombres que contienen un salto de línea. Por eso, los datos de los usuarios no pueden falsificar un evento. Sin embargo, en el navegador los datos siguen siendo texto de terceros, así que muéstralos con `textContent`.
- Los endpoints de streams de eventos siguen la misma configuración de CORS que los demás endpoints. CORS no se aplica a los WebSockets, así que el servidor comprueba su origen por sí mismo (consulta [arriba](#un-cliente-para-navegadores)).
- **Credenciales que el navegador adjunta por sí solo.** El handshake de un WebSocket no tiene solicitud preflight, y el navegador lo envía con las cookies y el certificado de cliente del usuario. Por este motivo, el `*` y los patrones de `HTTP_CORS_ORIGIN_PATTERNS` abren un socket desde otro origen solo cuando el handshake no lleva ninguno de los dos: el endpoint no lee ninguna cookie, y la conexión no presentó un certificado de cliente (`HTTP_TLS_CLIENT_CA_FILE`). En otro caso, solo pasan el mismo host y los orígenes que `HTTP_CORS_ORIGINS` lista por nombre. Un patrón confía en todos los subdominios, incluido uno olvidado, así que aquí no basta.
- **Certificados de cliente.** Con [certificados de cliente](CONFIGURATION.md#certificados-de-cliente), un stream de eventos y cada mensaje de un WebSocket ven el certificado de su conexión en `dovela.ClientCertificate(ctx)`. Con `HTTP_TLS_CLIENT_CA_RELOAD`, el certificado de un stream o de un WebSocket abierto se vuelve a comprobar junto con las credenciales. Cuando su autoridad ya no está en el archivo, el stream termina con el motivo `credentials`.
- Los mensajes de un WebSocket vienen de afuera, como cualquier cuerpo de solicitud. Se validan. Los mensajes binarios son la excepción: [nada los valida](#mensajes-binarios). Debes comprobar lo que puede hacer cada quien en `Receive`, en `ReceiveBinary` o en el caso de uso, para cada mensaje.

### Terminar los streams de un llamador

`Server.EndStreams(subject)` termina los streams de eventos y los WebSockets que un llamador tiene abiertos. Úsalo cuando un usuario se bloquea, cierra su sesión o pierde un rol. El sujeto es `Principal.Subject`, como `apikey:billing` o el `sub` de un token. Devuelve la cantidad de streams abiertos que terminó. Un stream que está por empezar no cuenta: su llamador se autentica otra vez, o el stream termina en cuanto empieza.

```go
if err := users.Block(ctx, id); err != nil {
	return err
}
srv.EndStreams(id)
```

- **Cambia los datos primero, y después llámalo.** `EndStreams` no prohíbe el acceso a nadie. El cliente se reconecta en unos segundos, y se autentica y autoriza como en cualquier solicitud. Si el cambio todavía no se guardó, el cliente recupera su stream.
- No se envía ningún evento más, y los eventos que esperaban al cliente se descartan. Lo que ya se estaba enviando tiene un segundo más, también cuando el cliente lee lentamente, y después se corta la conexión. Un WebSocket termina y responde los mensajes en curso, y después se cierra con el código `1001`. El motivo es `ended`.
- También termina los streams que el llamador tiene por [otros transportes](TRANSPORTS.md#streams-de-eventos), como gRPC.
- Compara el sujeto completo. Los streams sin llamador no tienen sujeto, así que no puede terminarlos, y un sujeto vacío no termina nada. Si varios usuarios comparten una clave de API, comparten su sujeto, y terminan todos sus streams.
- **Termina solo los streams de su propia réplica.** Con varias réplicas, avisa a las demás a través de un [hub](#varias-réplicas). Hazlo en `start`, después de `dovela.New`:

```go
import "github.com/LautaroTiamat/dovela/contrib/redisdovela/broadcast"

// ended lleva los llamadores cuyos streams deben terminar, en todas las réplicas.
ended := live.NewHub[string](
	live.WithLogger(svc.Logger),
	live.WithBroadcaster(broadcast.New(c, "ended-streams", broadcast.Options{})),
)
svc.OnStop(ended.Close)
go func() {
	for e, err := range ended.Subscribe(svc.Context(), "", "ended") {
		if err != nil {
			return // el hub está cerrado
		}
		srv.EndStreams(e.Data) // un reset o una posición no tiene datos: no termina nada
	}
}()
```

Después llama a `ended.Publish(ctx, "ended", "", id)` en lugar de `srv.EndStreams(id)`. La réplica que publica también recibe el evento. Una réplica que pierde su conexión con Valkey durante mucho tiempo puede perder un evento. Para ese llamador, siguen valiendo `HTTP_STREAM_RECHECK` y `HTTP_STREAM_MAX_DURATION`.

## Detrás de un proxy

- **Buffering.** Un proxy que retiene las respuestas en un buffer demora los eventos. Dovela envía `X-Accel-Buffering: no`, que nginx respeta. En otros proxies, desactiva el buffering de respuestas para estas rutas. Desactiva también la compresión si acumula los datos.
- **Timeouts de inactividad.** Deben ser mayores que `HTTP_STREAM_HEARTBEAT`. El valor habitual de 60 segundos es adecuado.
- **HTTP/2.** Sobre HTTP/1.1, los navegadores abren como máximo 6 conexiones a cada host, compartidas por todas las pestañas, y cada stream usa una de ellas. Sirve HTTP/2 a los navegadores. El framework lo hace sobre TLS, y la mayoría de los proxies también. De lo contrario, las páginas dejan de cargar cuando hay unas pocas pestañas abiertas. Con `HTTP_H2C`, un proxy también puede hablar HTTP/2 con el servicio sin TLS, y los streams de eventos funcionan así (consulta [Detrás de un proxy inverso](CONFIGURATION.md#detrás-de-un-proxy-inverso)).
- **Conexiones largas en nginx.** Cuando `max_fails` tiene su valor por defecto de 1, nginx vuelve a usar un servidor que falló solo cuando *termina* una solicitud a ese servidor. Los streams no terminan. Por eso, después de que se reinicia una réplica, sus clientes se reconectan uno por uno y los demás reciben `502`. Define `max_fails=0` en el bloque `upstream` de estas rutas.
- **Los WebSockets** deben poder pasar por el proxy, sobre HTTP/1.1 hasta el servicio, también cuando `HTTP_H2C` está activada. Un handshake que llega por HTTP/2 recibe `426`. El proxy puede ofrecer HTTP/2 al navegador de todos modos. En ese caso, el navegador abre cada WebSocket en una conexión aparte:

  | Proxy | |
  |---|---|
  | nginx | `proxy_http_version 1.1; proxy_set_header Host $host; proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection $connection_upgrade;` con `map $http_upgrade $connection_upgrade { default upgrade; '' ''; }`, y `proxy_read_timeout` |
  | HAProxy | Solo `timeout tunnel`, que reemplaza a los demás timeouts una vez abierta la conexión |
  | Caddy, Traefik | No requiere configuración |
  | Envoy | `upgrade_configs: [{ upgrade_type: websocket }]`, y `timeout: 0s` en la ruta, también para los streams de eventos |
- **Despliegues.** Los streams terminan en cuanto se le indica al servicio que se detenga, así que los clientes que leen no consumen `HTTP_SHUTDOWN_TIMEOUT`. Un cliente que no lee puede demorar la detención hasta `HTTP_STREAM_WRITE_TIMEOUT` (15 segundos). Por gRPC, puede demorarla durante todo `HTTP_SHUTDOWN_TIMEOUT` (consulta [Streams de eventos por gRPC](TRANSPORTS.md#streams-de-eventos)).

## Logs, métricas y herramientas

- El log de acceso tiene una línea por cada stream, escrita cuando el stream termina. La línea incluye `events` (la cantidad de eventos enviados) y `stream_end` (el motivo por el que terminó el stream, como se describe arriba). Para un WebSocket, la línea también incluye `messages` (la cantidad de mensajes recibidos), y el estado es `101`. Cada mensaje tiene su propia línea con `transport=websocket` y el ID de solicitud de la conexión seguido del número del mensaje. Cuando un WebSocket se cierra por lo que envió su cliente, también se registra el warning `dovela: a WebSocket was closed for what its client sent`. Consulta [el log de acceso](OBSERVABILITY.md#el-log-de-acceso).
- `oteldovela` exporta `dovela.stream.open`, `dovela.stream.ended`, `dovela.stream.events` y `dovela.stream.messages` por ruta (consulta [la lista](OBSERVABILITY.md#métricas)). La duración de un stream no se incluye en `http.server.request.duration`, porque esa métrica dejaría de tener sentido. Los mensajes de un WebSocket sí se miden en esa métrica, con `dovela.transport=websocket`. `Observer.StreamStart` y `StreamEnd` entregan los mismos datos a un exportador propio, como un `dovela.StreamEvent`. `hub.Subscribers()` cuenta las suscripciones.
- Una cantidad constante de finales `slow` significa que los clientes no pueden seguir el ritmo de los eventos. Envía menos eventos, o eventos más pequeños.
- La documentación muestra los eventos del endpoint. En OpenAPI, el endpoint tiene una respuesta `text/event-stream`, y el esquema de los datos está en `x-dovela-event-data`. **Enviar** y **Simular** escuchan durante 4 segundos y muestran los eventos que llegaron.
- OpenAPI no tiene forma de describir los WebSockets, así que un WebSocket aparece como una respuesta `101`. Los esquemas están en `x-dovela-message-data` y `x-dovela-event-data`. La consola de la documentación envía un mensaje y muestra la respuesta y los eventos.
- Un documento AsyncAPI 3.0 describe juntos los streams de eventos y los WebSockets. La documentación lo sirve en `/_dovela/asyncapi.json`, con las mismas reglas de acceso que `/_dovela/openapi.json`, y lo enlaza desde el resumen y desde el menú lateral. El comando `go tool dovela asyncapi` lo imprime. Una aplicación sin streams de eventos y sin WebSockets no tiene documento AsyncAPI. En ese caso, los enlaces no se muestran y el path responde `404`, y el comando imprime un documento sin canales.
- En el documento AsyncAPI, cada endpoint es un canal, y el ID del canal es el ID del endpoint. La operación `<id>.send` enumera lo que envía el servidor: eventos, reinicios y problemas, y para un WebSocket también posiciones y la respuesta a cada mensaje. La operación `<id>.receive` enumera el mensaje que acepta un WebSocket. Los esquemas son los mismos que en el documento OpenAPI. El `id` de un mensaje tiene `maxLength: 64`, y su descripción indica que el límite es de 64 bytes en UTF-8, porque un esquema solo puede contar caracteres.
- En el documento AsyncAPI, los parámetros de consulta están en el binding HTTP de la operación, o en el binding WebSocket del canal junto con los headers. Los bindings no tienen un miembro para las cookies, así que los parámetros de cookie están en la extensión `x-dovela-cookies` del mismo binding, como un esquema de objeto igual al de la consulta. Los scopes que exige el endpoint están en `x-dovela-scopes`, y los de `//dovela:anyscope`, de los que el cliente necesita al menos uno, están en `x-dovela-any-scopes`. AsyncAPI 3.0 no tiene un miembro para marcar un endpoint como obsoleto. Un endpoint con `//dovela:deprecated` tiene `x-dovela-deprecated: true` en sus operaciones, y la descripción de su canal indica que está obsoleto.
- Los [mensajes binarios de un WebSocket](#mensajes-binarios) no se describen en ninguno de los dos documentos. El documento AsyncAPI lo dice en la descripción del canal. Los headers de la solicitud y el cuerpo de un stream de eventos, y las respuestas de error que un stream de eventos o un WebSocket da en lugar de abrirse, están en el documento OpenAPI, bajo el mismo ID de operación.
- Los streams de eventos también están disponibles por gRPC, cuando `GRPC_EVENTS` está definida (consulta [Streams de eventos por gRPC](TRANSPORTS.md#streams-de-eventos)). Cualquier otro transporte puede ejecutarlos con [`Server.InvokeStream`](TRANSPORTS.md#streams-de-eventos-con-invokestream). `Server.Invoke` devuelve `ErrStreamOperation`. Los WebSockets solo están disponibles sobre HTTP. Una ruta de mensajería que apunta a un stream de eventos o a un WebSocket se rechaza al arrancar.

## Qué esperar

Estos resultados se midieron en la máquina de un desarrollador. El servidor estaba limitado a 4 CPU, y los clientes se ejecutaban en la misma máquina. Toma los resultados como órdenes de magnitud:

| Clientes | Entregas por segundo | Mediana | Percentil 99 |
|---|---|---|---|
| 500 | 500.000 | 0,8 ms | 4 ms |
| 2.000 | 397.000 | 6 ms | 34 ms |
| 10.000 | 298.000 | 92 ms | 303 ms |

A través de Valkey con `appendfsync always`, tres réplicas compartieron unos 10.000 eventos por segundo. En una prueba con dos réplicas detrás de nginx y 400 clientes, las réplicas se detuvieron de forma abrupta una tras otra. Ningún cliente perdió ni repitió un evento.

Con WebSockets, 1.000 clientes enviaron un mensaje y esperaron su respuesta de forma repetida. Recibieron unas 200.000 respuestas por segundo (mediana de 4 ms, percentil 99 de 13 ms). 20.000 conexiones ocuparon 1 GB. En una prueba con 200 clientes y dos réplicas detrás de nginx, las réplicas y Valkey se detuvieron de forma abrupta por turnos. Cada mensaje confirmado produjo su evento exactamente una vez en cada cliente.

En una prueba con un `Feed` sobre PostgreSQL, dos réplicas confirmaban 500 cambios por segundo y se detenían de forma abrupta cada 4 segundos, al igual que Valkey. No se perdió ni se repitió ninguno de los 32.000 eventos, y la demora mediana fue de 40 ms. En la misma prueba, publicar después del commit perdió 304 eventos.

Los clientes de esta página se probaron con Chromium, Firefox y WebKit (el motor de Safari). Las pruebas usaron conexiones directas y también nginx, HAProxy, Caddy, Traefik y Envoy. Incluyeron períodos sin actividad más largos que los timeouts de los proxies, y reconexiones.
