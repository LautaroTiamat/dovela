# Autenticación

[English](../AUTHENTICATION.md) · **Español**

Cada endpoint declara cómo se autentican quienes lo llaman. Dovela comprueba las credenciales antes de que se ejecute el handler. También documenta el esquema en OpenAPI y en la interfaz de documentación. Cuando la autenticación falla, el framework responde con un documento de problema estándar y un desafío `WWW-Authenticate`.

- [Esquemas](#esquemas)
- [Claves de API con nombre](#claves-de-api-con-nombre)
- [Rotar y revocar claves](#rotar-y-revocar-claves)
- [Tokens bearer con OpenID Connect](#tokens-bearer-con-openid-connect)
- [Alcances y roles](#alcances-y-roles)
- [El llamador en tu código](#el-llamador-en-tu-código)
- [Autorización a nivel de objeto](#autorización-a-nivel-de-objeto)
- [Respuestas](#respuestas)
- [Proveedores](#proveedores)
- [Tu propio verificador](#tu-propio-verificador)
- [Renovar la sesión con una cookie](#renovar-la-sesión-con-una-cookie)
- [Iniciar sesión en la documentación](#iniciar-sesión-en-la-documentación)
- [Notas de seguridad](#notas-de-seguridad)

## Esquemas

| Directiva | Quien llama envía | Se configura con |
|---|---|---|
| `//dovela:security apikey` | `X-API-Key: <key>` (el nombre del encabezado se define en `security.apiKeyHeader`) | `API_KEYS`, `API_KEYS_NAMED` |
| `//dovela:security bearer` | `Authorization: Bearer <access token>` | `OIDC_ISSUER`, `OIDC_AUDIENCE` (`contrib/oidcdovela`, o `dovela.WithBearer`) |
| `//dovela:security apikey bearer` | cualquiera de los dos | uno o ambos |
| `//dovela:security none` | nada | — |

Los endpoints sin la directiva usan `security.default` de `dovela.json`. Su valor es `apikey`, salvo que lo cambies. El servicio no arranca si un endpoint necesita un esquema que no está configurado. Un endpoint `apikey bearer` acepta los esquemas que estén configurados. Así, el mismo código puede ejecutarse con claves de API en un entorno y con un proveedor de identidad en otro.

Cuando una solicitud envía una clave y un token a la vez, tiene prioridad el token. Un token inválido se rechaza aunque la clave sea válida. En un endpoint `apikey bearer` de un servicio sin verificador de tokens, el encabezado `Authorization` se ignora y solo se comprueba la clave.

`API_KEYS` contiene la forma más simple de claves. Las claves se separan con comas, y cada una debe tener al menos 24 caracteres. Una misma clave no puede aparecer dos veces en la lista. Para leerlas desde un archivo, como un secreto de Docker o Kubernetes, usa `API_KEYS_FILE`. Configurar varias claves permite rotarlas sin interrumpir el servicio.

## Claves de API con nombre

Las claves de `API_KEYS` son anónimas. Quienes las usan son `apikey:1`, `apikey:2`… según el orden de la lista, y cada clave puede hacerlo todo. `API_KEYS_NAMED` agrega claves que tienen nombre, alcances y fecha de vencimiento. Puedes usar ambas listas a la vez.

```sh
API_KEYS_NAMED='billing|orders:read orders:write|2026-06-30|<key>,reporting|orders:read||<key>,ops|||<key>'
```

Cada entrada tiene la forma `name|scopes|expiry|key`:

- **name**: de 1 a 64 caracteres, con letras minúsculas, dígitos, `.`, `_` o `-`. El nombre debe ser único y no puede estar formado solo por dígitos. Quien llama es `Principal{Scheme: "apikey", Subject: "apikey:<name>"}`. Los logs, el log de auditoría y los límites de solicitudes por llamador usan este sujeto. Si cambias el nombre de una clave, cambia su sujeto.
- **scopes**: una lista, separada por espacios, de lo que la clave puede hacer. Puede quedar vacía. Cada alcance es ASCII imprimible sin espacios, comillas dobles ni barras invertidas, de 128 caracteres como máximo, como en OAuth. Una clave con alcances debe otorgar cada alcance que un endpoint exige con `//dovela:scope`. Si no lo hace, la solicitud recibe `403 insufficient_scope`, igual que con un token. El handler ve los alcances en `Principal.Scopes`. Una clave sin alcances se comporta como una clave de `API_KEYS` y no se compara con los alcances.
- **expiry**: una fecha con la forma `YYYY-MM-DD`. Puede quedar vacía. La clave funciona hasta el final de ese día (UTC). Después, la clave recibe `401 invalid_api_key`, como una clave desconocida, y el log de acceso muestra `auth_error` "expired API key apikey:<name>". Al arrancar, el servicio registra una advertencia por cada clave vencida o que vence dentro de 14 días.
- **key**: la clave en sí. Va al final, así que puede contener `|`, pero no puede contener `,`. Debe tener al menos 24 caracteres y no debe ser fácil de adivinar. Se rechazan las claves con menos de 8 caracteres distintos o formadas por un patrón corto repetido. Genera las claves con `openssl rand -base64 32`. Una clave con nombre no puede repetir otra clave con nombre ni una clave de `API_KEYS`. Tampoco puede ser igual a `DOCS_ACCESS_KEY`.

Para leer las entradas desde un archivo, como un secreto de Docker o Kubernetes, usa `API_KEYS_NAMED_FILE`, con una entrada por línea. Los errores de configuración identifican la entrada por su posición y su nombre, como en `API_KEYS_NAMED entry #2 (billing): …`. Nunca muestran una clave.

En código, coloca las mismas entradas en `Settings.APIKeysNamed`:

```go
s.APIKeysNamed = []string{
	"billing|orders:read orders:write|2026-07-01|" + billingKey,
	"ops|||" + opsKey,
}
```

En cada solicitud, cada clave configurada se compara en tiempo constante. El tiempo que tarda la comprobación no revela qué clave coincidió, si alguna coincidió ni si la clave estaba vencida. En memoria solo se guardan los resúmenes SHA-256 de las claves.

**Alcances en los endpoints.** `//dovela:scope` funciona en endpoints `apikey`, `bearer` y `apikey bearer`. No funciona en los endpoints públicos. Una clave con nombre y alcances debe otorgar cada alcance que el endpoint enumera. Las claves de `API_KEYS` y las claves con nombre sin alcances se tratan como credenciales de servicio de confianza. Nunca se comparan con los alcances. Por eso, asigna alcances a cada clave que deba quedar limitada. Si las claves con nombre tienen alcances pero ningún endpoint declara `//dovela:scope`, los alcances no tienen efecto, y el servidor registra una advertencia al arrancar.

**Rotación.** Agrega la clave nueva con otro nombre, como `billing-2026`. Cambia el cliente a la clave nueva y después quita la entrada vieja. Las fechas de vencimiento hacen que las claves olvidadas dejen de funcionar automáticamente. Con `API_KEYS_RELOAD`, ninguno de estos pasos necesita reiniciar el servicio (ver [Rotar y revocar claves](#rotar-y-revocar-claves)).

Las claves de `API_KEYS` se comprueban por longitud, pero no se rechazan por ser fáciles de adivinar. Una clave así solo genera una advertencia al arrancar y después de cada recarga. La advertencia indica la posición de la clave, como `apikey:2`.

## Rotar y revocar claves

Las claves se leen al arrancar. Dos funciones opcionales pueden cambiarlas mientras el servicio se ejecuta. La primera recarga los archivos de claves. La segunda es una lista de claves revocadas que comparten todas las réplicas. Ambas funciones están desactivadas por defecto.

**Recargar los archivos de claves.** Define `API_KEYS_RELOAD` con un intervalo, como `30s`. El mínimo es `1s`. Guarda las claves en archivos (`API_KEYS_FILE`, `API_KEYS_NAMED_FILE`), como un volumen de secretos de Kubernetes. El servicio aplica entonces los cambios de los archivos sin reiniciarse. Puedes agregar una clave, cambiar el cliente y quitar la clave vieja, cada vez reescribiendo el archivo. En código, los ajustes son `Settings.APIKeysReload`, `APIKeysFile` y `APIKeysNamedFile`.

- Los archivos se revisan cuando una solicitud presenta una clave, como máximo una vez por intervalo. El servicio compara el contenido de los archivos mediante un hash SHA-256 y sigue los enlaces simbólicos. Por eso detecta una reescritura del mismo tamaño dentro del mismo segundo. También detecta el cambio de un volumen de secretos de Kubernetes (`..data`) y un archivo renombrado en su lugar. Un servicio inactivo no realiza ningún trabajo. La primera solicitud después del intervalo ya usa las claves nuevas. Escribe los archivos de forma atómica, es decir, escribe un archivo temporal y renómbralo sobre el anterior, como hace Kubernetes. Un archivo reescrito en el mismo lugar puede leerse cuando está escrito a medias. En ese caso, una clave truncada que aún tenga 24 caracteres se aceptaría como clave nueva.
- Un archivo modificado se lee y se comprueba con las mismas reglas que al arrancar. Estas reglas abarcan las longitudes, las claves con nombre fáciles de adivinar, los nombres, los alcances, las fechas, una clave que repite otra clave y una clave igual a `DOCS_ACCESS_KEY`. La nueva tabla de claves reemplaza a la anterior en un solo paso. Una solicitud ve las claves anteriores o las nuevas, nunca una mezcla de ambas.
- Si una versión modificada incumple una regla o no contiene ninguna clave, el servicio conserva sus claves actuales. Registra un `ERROR` (`reloading the API keys failed; the current keys stay in use`) que identifica las entradas, como `#2 (billing)`, pero nunca muestra una clave. El servicio no vuelve a intentar esa versión de los archivos, pero sí intenta el siguiente cambio. Si los archivos no pueden leerse en absoluto, por ejemplo porque falta uno mientras se reemplaza, también se conservan las claves actuales. En ese caso el error se registra como máximo una vez por minuto, y los archivos se vuelven a leer en el siguiente intervalo.
- Una recarga correcta se registra en `INFO` como `API keys reloaded`. El registro incluye los totales (`keys`, `named_keys`) y los nombres que fueron `added`, `removed` y `changed` (mismo nombre, clave nueva), con un máximo de 20 nombres de cada tipo. Las advertencias de vencimiento y de claves fáciles de adivinar se registran de nuevo.
- Las claves definidas directamente en las variables (`API_KEYS`, `API_KEYS_NAMED`) no pueden cambiar mientras el proceso se ejecuta. Si `API_KEYS_RELOAD` está definida y no se usa ningún archivo, el servicio registra una advertencia al arrancar. Cuando solo una de las listas viene de un archivo, la lista definida en una variable queda como está.
- Una recarga no puede activar las claves de API en endpoints que arrancaron sin ninguna. Esto se aplica a los endpoints `apikey bearer` de un servicio que solo tenía un verificador de tokens.

**Revocar una clave en todas las réplicas.** Una clave filtrada debe dejar de funcionar en todas las réplicas a la vez, sin esperar un despliegue. `dovela.WithAPIKeyRevocations(source, refresh)` rechaza las claves con nombre que enumera `source.Revoked(ctx)`. `refresh` indica cada cuánto se vuelve a leer la lista. El valor `0` significa `10s`. Cualquier otro valor debe ser de al menos `1s`. `contrib/redisdovela` ofrece una fuente basada en Redis. Actívala con `REDIS_APIKEY_REVOCATION=true` (ver [Resiliencia](RESILIENCE.md#claves-de-api-revocadas-compartidas-por-las-réplicas)). Por ejemplo:

```sh
redis-cli SADD dovela:apikeys:revoked billing   # revoca apikey:billing
redis-cli SREM dovela:apikeys:revoked billing   # la restaura
```

```go
rev := redisdovela.NewAPIKeyRevocations(client, "dovela:apikeys:", time.Second)
err := rev.Revoke(ctx, "billing") // rev.Restore(ctx, "billing") lo deshace
```

El conjunto se llama `<REDIS_APIKEY_PREFIX>revoked`. Por defecto, es `dovela:apikeys:revoked`.

- Una clave revocada recibe exactamente la misma respuesta que una clave desconocida. La respuesta es `401 invalid_api_key`, con el mismo cuerpo y los mismos encabezados, después de la misma comparación en tiempo constante con cada clave. El log de acceso muestra `auth_error` "revoked API key apikey:billing".
- Cada réplica conserva la última lista que obtuvo. Mientras atiende solicitudes, vuelve a leer la lista en segundo plano cada intervalo `refresh` (`REDIS_APIKEY_REFRESH`, por defecto `10s`). Por eso, una revocación surte efecto dentro de ese intervalo y ninguna solicitud espera al almacén. Cada lectura puede tardar como máximo 5 segundos. Un servidor que solo se usa mediante `Server.Invoke` lee la lista en segundo plano cuando una solicitud presenta una clave y corresponde actualizar la lista.
- La lista se lee por primera vez al construir el servidor (`dovela.New`), con un límite de 2 segundos. Así, un servicio reiniciado no acepta claves que se revocaron mientras estaba detenido.
- Un cambio se registra en `INFO` como `revoked API keys updated`. El registro incluye la cantidad de claves revocadas y los nombres que fueron `newly_revoked` y `restored`.
- **Falla abierta.** Si una lectura falla, la última lista sigue en uso y el fallo se registra en `ERROR` como máximo una vez por minuto. Hasta que la primera lectura tenga éxito, por ejemplo cuando el almacén no está disponible al arrancar, no se revoca ninguna clave. Esto evita que una caída del almacén bloquee a todos los que llaman. Revocar es una forma rápida de detener una clave, pero no debería ser la única. Quita también la clave de su archivo o variable, o deja que pase su fecha de vencimiento.
- Solo se pueden revocar las claves con nombre, y se revocan por su nombre. Los nombres que no corresponden a ninguna clave se ignoran, así que una misma lista puede servir a varios servicios. Las claves de `API_KEYS` (`apikey:1`, `apikey:2`…) no se pueden revocar. En su lugar, quítalas de la lista, o del archivo si usas `API_KEYS_RELOAD`. Si las revocaciones están activas y no hay ninguna clave con nombre, el servicio registra una advertencia al arrancar.
- La fuente de Redis rechaza un conjunto con más de 10.000 nombres. En ese caso la lectura falla, y la última lista sigue en uso.

Puedes usar cualquier almacén. Implementa `dovela.APIKeyRevocations` (`Revoked(ctx) ([]string, error)`), responde antes del plazo de `ctx` y mantén la lista con un tamaño acotado. Un panic en `Revoked` se trata como una lectura fallida.

## Tokens bearer con OpenID Connect

`contrib/oidcdovela` verifica tokens de acceso JWT de cualquier proveedor OpenID Connect. Comprueba los tokens de forma local con las claves públicas del proveedor. No llama al proveedor en cada solicitud.

```sh
go get github.com/LautaroTiamat/dovela/contrib/oidcdovela
```

```go
type Config struct {
	dovela.Settings
	Auth oidcdovela.Settings // OIDC_ISSUER, OIDC_AUDIENCE…
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	if _, err := oidcdovela.Setup(svc, c.Auth); err != nil {
		return nil, err
	}
	return dovelagen.New(dovelagen.Deps{}, svc.Options()...)
}
```

```sh
OIDC_ISSUER=https://idp.example.com/realms/shop   # exactamente el iss de los tokens
OIDC_AUDIENCE=shop-api                            # el aud que acepta esta API
```

Si `OIDC_ISSUER` no está definida, `Setup` no hace nada, salvo que esté configurado el inicio de sesión en la documentación que se describe más abajo. Si está definida, `Setup` registra el verificador (`dovela.WithBearer`) y una comprobación de disponibilidad llamada `oidc`. También intenta cargar de inmediato las claves del proveedor. Si todavía no se puede conectar con el proveedor, el servicio arranca igualmente y registra una advertencia. Un token se acepta cuando se cumplen todas las condiciones siguientes:

1. Es un JWT firmado con un algoritmo asimétrico de `OIDC_ALGORITHMS` (de RS256 a EdDSA). `none` y HMAC nunca se aceptan.
2. Su firma se verifica con una de las claves del proveedor, elegida según `kid`.
3. `iss` es el emisor, `aud` contiene una de las audiencias, `exp` está presente y es futuro, y `nbf` e `iat` no son futuros. Todos estos tiempos se comprueban con la tolerancia de `OIDC_CLOCK_SKEW`.
4. Tiene un sujeto (`OIDC_SUBJECT_CLAIM`). Cuando `OIDC_TOKEN_TYPE` está definida, `typ` debe coincidir con ella.

| Variable | Valor por defecto | |
|---|---|---|
| `OIDC_ISSUER` | — | Activa la verificación de tokens. Debe ser una URL `http(s)` absoluta sin credenciales, query ni fragmento. En producción, debe usar `https`. |
| `OIDC_AUDIENCE` | — | Obligatoria cuando se define el emisor. Es una lista separada por comas. Uno de los valores debe estar en `aud`. |
| `OIDC_JWKS_URL` | del descubrimiento | La URL del conjunto de claves. Defínela para omitir el descubrimiento, por ejemplo para usar una dirección del proveedor dentro del clúster. En producción, debe usar `https`. |
| `OIDC_SCOPES_CLAIM` | `scope,scp` | Los claims que contienen los alcances o roles. Consulta más abajo. |
| `OIDC_SUBJECT_CLAIM` | `sub` | El claim que se usa como `Principal.Subject`. En Microsoft Entra ID, el identificador estable de los usuarios está en `oid`. |
| `OIDC_TOKEN_TYPE` | cualquiera | Se compara con el encabezado `typ`, sin distinguir mayúsculas de minúsculas y sin un prefijo `application/`. `at+jwt` rechaza los ID tokens y otros JWT (RFC 9068). |
| `OIDC_ALGORITHMS` | todos los asimétricos | `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512`, `EdDSA`. Limítala a los algoritmos que usa tu proveedor, por ejemplo `RS256`. |
| `OIDC_CLOCK_SKEW` | `30s` | La tolerancia para los tiempos del token. El máximo es `5m`. `0s` significa el valor por defecto. |
| `OIDC_HTTP_TIMEOUT` | `10s` | El tiempo máximo de cada solicitud al proveedor, entre `1ms` y `1m`. |
| `OIDC_CA_FILE` | CA del sistema | Un archivo PEM con la CA del proveedor, como una CA corporativa o del clúster. Se suma a las CA del sistema. |

`OIDC_AUDIENCE` y `OIDC_JWKS_URL` necesitan `OIDC_ISSUER`. Definir cualquiera de ellas sin el emisor es un error de configuración.

`Setup` y `oidcdovela.New` aceptan opciones. `oidcdovela.WithHTTPClient(c)` obtiene los documentos del proveedor con tu propio `*http.Client`, por ejemplo para usar un proxy o certificados de cliente. En ese caso no se usa `OIDC_CA_FILE`, pero `OIDC_HTTP_TIMEOUT` sigue limitando cada solicitud. El verificador trabaja sobre una copia del cliente, así que tu cliente nunca se modifica. Su función `CheckRedirect` se sigue aplicando, después de la regla sobre redirecciones que se describe más abajo. `oidcdovela.WithLogger(log)` define dónde escribe el verificador sus advertencias. `Setup` usa el logger del servicio.

**Claves.** Las claves se leen del documento de descubrimiento (`OIDC_ISSUER/.well-known/openid-configuration`). El `issuer` de ese documento debe coincidir, y su `jwks_uri` debe usar `https`, salvo que el propio emisor use `http`. Las claves se guardan en caché durante una hora. Se vuelven a obtener cuando un token nombra una clave desconocida, o cuando su firma no se verifica con ninguna de las claves, como máximo una vez cada diez segundos. Gracias a este límite, un token falsificado no genera carga extra en el proveedor. Las claves con un `use` distinto de `sig` se ignoran. Una clave que no se puede leer se omite con una advertencia. Una clave privada publicada por error se usa solo como clave pública. Si el proveedor no está disponible, las claves en caché siguen en uso. Si nunca se cargó ninguna clave, los tokens reciben `503 auth_unavailable`, y `/readyz` informa que la comprobación `oidc` falla hasta que se cargan las claves. Las solicitudes nunca esperan la actualización horaria. Las claves vencidas siguen verificando tokens mientras una sola lectura se ejecuta en segundo plano. Solo esperan las solicitudes que necesitan esa lectura. Son las solicitudes hechas antes de que se cargara alguna clave, y las que traen un identificador de clave que no está en la caché o una firma que no se verifica con las claves en caché. Cada una de ellas espera como máximo su propio plazo.

Sin `OIDC_JWKS_URL`, el documento de descubrimiento se vuelve a leer en la primera lectura de las claves después de que la dirección que indicó cumple una hora. Las demás lecturas, como las causadas por claves desconocidas, no lo vuelven a leer. Así, si un proveedor cambia su `jwks_uri`, el servicio sigue el cambio sin solicitudes extra. Si en ese momento no se puede leer el documento de descubrimiento, sigue en uso la URL del conjunto de claves que indicó antes, y se registra una advertencia. Las redirecciones se siguen en ambos documentos. La única excepción es una redirección de `https` a otro esquema, que se rechaza. Las claves deciden qué tokens se aceptan, así que nunca se leen por `http` sin cifrar una vez que se pidió `https`.

## Alcances y roles

```go
// CreateOrder places an order.
//
//dovela:route POST /api/v1/orders
//dovela:security bearer
//dovela:scope orders:write
func (h *OrderHandler) CreateOrder(ctx context.Context, in CreateOrderInput) (Order, error)
```

El token debe otorgar cada alcance enumerado. Si no lo hace, la solicitud recibe `403 insufficient_scope`. Para exigir varios alcances, repite la directiva o enumera varios alcances en una línea. Los alcances aparecen en OpenAPI y en la documentación. En OpenAPI, son los roles del requisito `bearer`. En los endpoints que solo aceptan claves de API, son los roles del requisito `apiKey`, como permite OpenAPI 3.1. En un endpoint `apikey`, la misma directiva limita las claves con nombre que tienen alcances (ver [Claves de API con nombre](#claves-de-api-con-nombre)). Si un endpoint con `//dovela:security none` tiene un alcance, el servicio no arranca.

Los proveedores ubican los permisos en claims distintos. `OIDC_SCOPES_CLAIM` enumera los claims que se leen, y sus valores se combinan. Cada claim contiene una cadena separada por espacios o un arreglo. Un punto en el nombre lee un campo dentro de un objeto.

| Proveedor | `OIDC_SCOPES_CLAIM` |
|---|---|
| Alcances OAuth (la mayoría de los proveedores) | `scope` (el valor por defecto, junto con `scp`) |
| Microsoft Entra ID | `scp` para los permisos delegados y `roles` para los roles de aplicación, es decir, `scp,roles` |
| Roles de realm de Keycloak / Red Hat build of Keycloak | `scope,realm_access.roles` |
| Auth0 RBAC | `scope,permissions` |
| Un claim propio con espacio de nombres | `https://example.com/roles` (los nombres exactos tienen prioridad sobre las rutas con puntos) |

Las claves de `API_KEYS` y las claves con nombre sin alcances son credenciales de servicio de confianza, así que no se comparan con los alcances. Asigna alcances a las claves con nombre (ver [Claves de API con nombre](#claves-de-api-con-nombre)), o usa solo `bearer` en los endpoints que siempre deben comprobar los alcances.

## El llamador en tu código

```go
func (h *OrderHandler) CreateOrder(ctx context.Context, in CreateOrderInput) (Order, error) {
	caller, _ := dovela.PrincipalFrom(ctx)
	return h.orders.Create(ctx, caller.Subject, in.toDomain())
}
```

`caller.HasScope("orders:approve")` indica si quien llama tiene un alcance. Úsalo para decisiones que dependen de los datos y no del endpoint. `//dovela:scope` ya cubre el endpoint en sí.

`Principal` describe a quien llama. `Scheme` es `apikey`, `bearer` o `simulation`. `Subject` es el sujeto del token, `apikey:N` para la N-ésima clave de `API_KEYS`, o `apikey:<name>` para una clave con nombre. Ninguno de estos sujetos revela la clave. `Scopes` contiene los alcances. `Claims` contiene los claims verificados para tus propias comprobaciones, como un tenant, y es nil para las claves de API. Pasa los datos que necesita el caso de uso como valores simples. Los servicios no deberían depender de cómo se autentica quien llama. `PrincipalFrom` devuelve `false` en los endpoints con `//dovela:security none`. En las pruebas de handlers, construye el contexto con `dovela.ContextWithPrincipal`.

`apikey:N` sigue el orden de `API_KEYS`. Los logs y los límites de solicitudes por llamador lo usan. Para rotar una clave sin cambiar los sujetos de las demás claves, reemplaza la clave en su posición actual. También puedes agregar la clave nueva al final y quitar la anterior más adelante.

Las simulaciones de la documentación omiten la autenticación. Se ejecutan como `Principal{Scheme: "simulation", Subject: "simulation"}` con los alcances del endpoint. Un lector de la documentación que tiene uno de los roles de `DOCS_SIMULATE_AS_ROLES` puede elegir el sujeto, los alcances y los claims de ese llamador. `Scheme` sigue siendo `simulation`. El código que debe distinguir un llamador simulado de uno autenticado comprueba `Scheme` o llama a `dovela.Simulating`. Esto importa para todo lo que tu código guarda por sujeto fuera de la base de datos, como una caché: una simulación como un sujeto elegido escribiría bajo la clave de un llamador real. Consulta [Simulaciones](SECURITY.md#simulaciones).

## Autorización a nivel de objeto

Un token válido identifica a quien llama, y los alcances definen qué tipo de acciones puede realizar. Ninguno de los dos demuestra que el pedido 42 le pertenece. Considera un endpoint como `GET /orders/{id}` que carga el pedido solo por su ID. Ese endpoint devuelve cualquier pedido a cualquiera que tenga un token y pruebe otros IDs. Este problema se llama autorización a nivel de objeto rota, o IDOR. Es el primer riesgo del OWASP API Security Top 10. Comprueba la propiedad donde se cargan los datos. Busca el recurso por su ID *y* por su dueño. Cuando el recurso no pertenece a quien llama, responde 404 en lugar de 403. Así, quien llama no puede averiguar qué IDs existen.

```go
// rest: pasa a quien llama al caso de uso como un valor simple.
func (h *OrderHandler) GetOrder(ctx context.Context, in GetOrderInput) (Order, error) {
	caller, _ := dovela.PrincipalFrom(ctx)
	o, err := h.orders.Get(ctx, caller.Subject, in.ID)
	if err != nil {
		return Order{}, err
	}
	return toOrder(o), nil
}

// store: el dueño es parte de la consulta, así que el pedido de otro es "no encontrado".
func (s *OrderStore) Find(ctx context.Context, owner string, id int64) (*domain.Order, error) {
	row := sqldovela.Conn(ctx, s.db).QueryRowContext(ctx,
		"SELECT id, total FROM orders WHERE id = $1 AND owner = $2", id, owner)
	// ... domain.ErrOrderNotFound ante sql.ErrNoRows
}
```

`dovela check` advierte sobre los endpoints que aceptan tokens bearer y tienen parámetros de ruta cuando ninguna parte del código que alcanzan lee a quien llama (DOV700, ver [RULES.md](RULES.md#seguridad)). Si cualquier llamador autenticado puede acceder a cualquier recurso, como en un catálogo compartido, marca el handler con `//dovela:shared`.

## Respuestas

| Estado | Código | Cuándo | `WWW-Authenticate` |
|---|---|---|---|
| 401 | `invalid_api_key` | La clave de API falta, es incorrecta, está vencida o fue revocada. | `ApiKey header="X-API-Key"`, más `Bearer` en los endpoints que también aceptan tokens |
| 401 | `invalid_token` | No hay token, o el token no pasa la verificación. También cuando la solicitud no envía ninguna credencial a un endpoint `apikey bearer` de un servicio con verificador de tokens. | `Bearer`, o `Bearer error="invalid_token"` cuando se envió un token, más `ApiKey header="X-API-Key"` en los endpoints que también aceptan claves |
| 403 | `insufficient_scope` | A un token válido, o a una clave de API con nombre y alcances, le falta un alcance requerido. | `Bearer error="insufficient_scope", scope="…"` en los endpoints que aceptan tokens. Ningún encabezado en los endpoints `apikey`. |
| 503 | `auth_unavailable` | No se pueden cargar las claves del proveedor, o el verificador no respondió a tiempo. | — (con `Retry-After: 5`) |

El encabezado nombrado en `ApiKey header="…"` es `security.apiKeyHeader`. El cliente nunca recibe el motivo por el que se rechazó un token o una clave, como un token vencido, una audiencia incorrecta, una clave desconocida o la falta de un alcance. El motivo va al log de acceso como `auth_error`. Para los llamadores aceptados, y para los rechazados por la falta de un alcance, el log de acceso también registra `auth` (el esquema) y `subject`. Los tokens y las claves nunca se registran. Cuando el [log de auditoría](OBSERVABILITY.md#log-de-auditoría) está activo, cada `401` y `403` también genera un registro `audit`.

## Proveedores

Funciona cualquier proveedor que publique un documento de descubrimiento de OpenID Connect y firme los tokens de acceso como JWT. La siguiente tabla muestra configuraciones típicas.

| Proveedor | `OIDC_ISSUER` | `OIDC_AUDIENCE` |
|---|---|---|
| Keycloak / Red Hat build of Keycloak | `https://<host>/realms/<realm>` | El ID del cliente, agregado a `aud` con un audience mapper. |
| Microsoft Entra ID (tokens v2) | `https://login.microsoftonline.com/<tenant>/v2.0` | El ID de la aplicación (cliente). |
| Auth0 | `https://<tenant>.auth0.com/` (con la barra final) | El identificador de la API. |
| Okta | `https://<org>.okta.com/oauth2/<server>` | La audiencia del servidor de autorización. |
| Google | `https://accounts.google.com` | Tu ID de cliente. Los tokens de acceso de Google son opacos, así que esta configuración verifica ID tokens. |
| AWS Cognito | `https://cognito-idp.<region>.amazonaws.com/<pool>` | Los tokens de acceso llevan `client_id` en lugar de `aud`. Usa ID tokens o escribe un verificador propio. |

Los tokens de acceso opacos, que no son JWT, requieren introspección de tokens. Para ellos, escribe tu propio verificador, como se describe más abajo.

Los llamadores de máquina a máquina obtienen tokens del mismo proveedor con el grant client credentials de OAuth 2.0. Por eso, `bearer` por sí solo cubre tanto servicios como usuarios.

## Tu propio verificador

`oidcdovela` es una implementación de `dovela.TokenVerifier`:

```go
type TokenVerifier func(ctx context.Context, token string) (dovela.Principal, error)
```

Puedes registrar cualquier otra implementación con `dovela.WithBearer(v)`. Algunos ejemplos son la introspección de tokens, una clave estática o un servicio interno de sesiones. Para elegir la respuesta, devuelve `dovela.ErrAuthUnavailable` u otro `*fault.Error` que no sea `unauthenticated`. Cualquier otro error se convierte en `401 invalid_token`, y su texto se escribe en el log de acceso. Por eso, el texto del error no debe contener el token. Dovela asigna `bearer` a `Scheme` y comprueba los alcances. El verificador solo los informa.

Antes de que se ejecute el verificador, el token debe ocupar como máximo 8 KiB y seguir la sintaxis de un `token68` de RFC 9110. Un token vacío o mal formado se rechaza sin llamar al verificador.

El contexto del verificador tiene un plazo. Ese plazo es el timeout del handler (`HTTP_REQUEST_TIMEOUT`), que en los demás casos empieza a contar solo después de la autenticación. Si el verificador falla después de vencido ese plazo, la solicitud recibe `503 auth_unavailable`, con `auth_error` "the token verifier did not answer in time". Durante una caída del proveedor, todas las solicitudes fallan de la misma manera. Por eso, estas solicitudes no se registran como errores. El log de acceso registra cada una en `WARN`, y `ErrAuthUnavailable` se registra como `dovela: request refused` solo en el nivel Debug. Registra la causa una sola vez en el verificador, como hace `oidcdovela`.

## Renovar la sesión con una cookie

Algunas aplicaciones de navegador guardan un token de acceso de vida corta en memoria y un token de renovación de vida larga en una cookie HttpOnly. Dovela nunca autentica con cookies, pero un endpoint puede leer una con la etiqueta `cookie` y comprobarla en el caso de uso. Si puedes, prefiere un backend for frontend (BFF) (consulta [SECURITY.md](SECURITY.md)). Todos los demás endpoints de la API siguen usando `Authorization: Bearer`.

La receta supone que la página y la API comparten un mismo origen, por ejemplo detrás de un único proxy, de modo que los navegadores envían `Sec-Fetch-Site: same-origin`. El endpoint de renovación es público (`//dovela:security none`), porque la cookie es la credencial:

```go
// RefreshInput es la entrada de Refresh.
type RefreshInput struct {
	// Session es el token de renovación.
	Session string `cookie:"__Host-refresh" validate:"required,max=256"`
	// RequestedWith prueba que la solicitud viene de la aplicación:
	// una página de otro origen no puede enviarla.
	RequestedWith string `header:"X-Requested-With" validate:"required,oneof=app"`
	// FetchSite lo fijan los navegadores.
	FetchSite string `header:"Sec-Fetch-Site" validate:"oneof=same-origin"`
}

// Tokens es un token de acceso nuevo.
type Tokens struct {
	// AccessToken es el token de acceso nuevo.
	AccessToken string `json:"access_token"` //dovela:public
	// ExpiresIn es su duración, en segundos.
	ExpiresIn int `json:"expires_in"`
}

// Refresh cambia la cookie de renovación por un token de acceso nuevo y rota la cookie.
//
//dovela:route POST /api/v1/auth/refresh
//dovela:security none
//dovela:header Set-Cookie El token de renovación nuevo.
//dovela:noidempotency una repetición no llevaría la cookie nueva
//dovela:nosimulate la rotación revoca tokens
func (h *AuthHandler) Refresh(ctx context.Context, in RefreshInput) (dovela.Response[Tokens], error) {
	s, err := h.sessions.Refresh(ctx, in.Session)
	if err != nil {
		return dovela.Response[Tokens]{}, err
	}
	c := &http.Cookie{
		Name: "__Host-refresh", Value: s.Refresh, Path: "/",
		MaxAge: int(s.RefreshTTL / time.Second), HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	}
	return dovela.Response[Tokens]{
		Header: http.Header{"Set-Cookie": {c.String()}},
		Body:   Tokens{AccessToken: s.Access, ExpiresIn: int(s.AccessTTL / time.Second)},
	}, nil
}
```

Notas:

- **La etiqueta cookie** lee una sola cookie. Una solicitud que la lleva dos veces con valores distintos recibe `400 invalid_input` (regla `duplicate`).
- **El prefijo `__Host-`.** El navegador acepta una cookie `__Host-` solo con `Secure`, `Path=/` y sin `Domain`. En los navegadores actuales, ningún otro host, ni siquiera un subdominio hermano, puede entonces fijar una cookie con ese nombre. La cookie se envía con cada solicitud al origen, y los demás endpoints la ignoran. Una cookie `__Secure-` con un path más estrecho es una opción más débil: un subdominio hermano todavía puede fijarla con `Domain` igual al dominio padre. En ese caso, el rechazo de duplicados protege al usuario solo mientras el navegador conserva la cookie real.
- **`X-Requested-With`** es obligatoria. Obliga a una solicitud preflight en otros orígenes, y Dovela rechaza la solicitud preflight salvo que el origen esté en `HTTP_CORS_ORIGINS`. Nunca listes `*` allí para una API así.
- **`Sec-Fetch-Site`** es opcional, porque los clientes que no son navegadores no la envían. Cuando se envía, solo pasa `same-origin`. Los navegadores nunca dejan que una página la fije.
- **`Set-Cookie`** sale de `dovela.Response`, documentada con `//dovela:header Set-Cookie`. Todas las respuestas ya tienen `Cache-Control: no-store`.
- **`//dovela:noidempotency`.** Una respuesta repetida nunca lleva `Set-Cookie`. El cliente conservaría un token de renovación que el servidor ya rotó, y la siguiente renovación parecería una reutilización. Todo endpoint que fija una cookie en una respuesta a un `POST` o un `PATCH` tiene este riesgo, así que márcalos todos.
- **`//dovela:nosimulate`.** Una simulación rotaría y revocaría tokens reales si el almacén no es la base de datos simulada.
- **Límite de solicitudes.** La renovación es anónima, así que limítala también en el proxy, por dirección y por path.
- **Almacenamiento.** Guarda solo un resumen (SHA-256) de cada token de renovación. Rótalo en cada uso. Cuando vuelve un token que ya se rotó, revoca toda la familia. Permite una ventana de gracia corta en la que el token anterior devuelve el mismo sucesor, para que dos pestañas que renuevan en el mismo momento no terminen la sesión. Un ladrón que tenga el token anterior dentro de esa ventana también obtiene el sucesor, así que limita la ventana a unos pocos segundos.
- **El cierre de sesión** borra la cookie con los mismos `Name`, `Path` y `Domain` y `MaxAge: -1`. El borrado también debe llevar los atributos que exige el prefijo del nombre. Si no, el navegador lo ignora, conserva la cookie y no informa nada. Para `__Host-refresh`, eso significa `Secure: true`, `Path: "/"` y sin `Domain`. Mantén `HttpOnly` y `SameSite` como en la cookie que fija la renovación. Haz opcional su entrada de cookie, para que un cliente sin la cookie también pueda cerrar la sesión.
- **Borrar un duplicado.** Un enlace fallido detiene la solicitud antes del handler, así que un endpoint que declara la cookie no puede borrarla. Cuando una renovación falla con la regla `duplicate`, el cliente llama a un endpoint sin entradas de cookie que borra la cookie. Un borrado elimina una cookie solo cuando coinciden su nombre, su dominio y su path. Por eso, ese endpoint envía un borrado por cada prefijo de path de los endpoints que leen la cookie (`/`, `/api`, `/api/v1`, `/api/v1/auth`), una vez sin `Domain` y otra con `Domain` igual a cada dominio padre hasta el dominio registrable. Este conjunto es finito, porque un navegador envía una cookie solo cuando su path es un prefijo del path de la solicitud. Para un nombre `__Secure-`, cada borrado del conjunto necesita `Secure`, o el navegador lo ignora. Con `__Host-refresh`, el conjunto se reduce al único borrado del cierre de sesión, porque los navegadores actuales no aceptan ninguna cookie con ese nombre que tenga otro path o un `Domain`.
- **Otros transportes.** gRPC, la mensajería y `Server.Invoke` nunca llevan cookies, así que estos endpoints funcionan solo por HTTP.

## Iniciar sesión en la documentación

La interfaz de documentación (`/_dovela/`) está protegida por `DOCS_ACCESS_KEY`. Es una sola clave compartida por todas las personas que leen la documentación. Debe tener al menos 32 caracteres. Para leerla desde un archivo, usa `DOCS_ACCESS_KEY_FILE`. Para un equipo, puedes hacer que los lectores inicien sesión con sus propias cuentas en tu proveedor de identidad (inicio de sesión único). Así, cada lector es una persona identificada. El lector tiene un nombre en la barra superior, un sujeto en el log de auditoría y roles que deciden qué puede hacer.

`contrib/oidcdovela` implementa esto con OpenID Connect. Usa el flujo authorization code con PKCE (S256), `state` y `nonce`. Registra un cliente para la documentación en el proveedor, con la URL de redirección `https://<host>/_dovela/login/callback`. Si cambiaste `DOCS_PREFIX`, usa ese prefijo. Después, define las siguientes variables.

| Variable | Valor por defecto | |
|---|---|---|
| `DOCS_OIDC_CLIENT_ID` | | El cliente de la documentación. Definirlo activa el inicio de sesión único. Los ID tokens deben nombrar este cliente en `aud`. |
| `DOCS_OIDC_CLIENT_SECRET` | | Se usa para un cliente confidencial y se envía con `client_secret_basic`. Déjalo vacío para un cliente público, que queda protegido solo por PKCE. Para leerlo desde un archivo, usa `DOCS_OIDC_CLIENT_SECRET_FILE`. |
| `DOCS_OIDC_REDIRECT_URL` | | **Obligatoria.** La URL pública de `<prefix>/login/callback`. En producción, debe usar `https`. |
| `DOCS_OIDC_ISSUER` | `OIDC_ISSUER` | El proveedor, cuando no es el que emite los tokens de la API. En producción, debe usar `https`. |
| `DOCS_OIDC_SCOPES` | `openid,profile,email` | Una lista separada por comas, sin espacios ni comillas. `openid` siempre se agrega. |
| `DOCS_OIDC_ROLES_CLAIM` | `roles` | Los claims del ID token que contienen los roles del lector, que se leen igual que `OIDC_SCOPES_CLAIM`. Por ejemplo, `realm_access.roles` para los roles de realm de Keycloak, `roles` para los roles de aplicación de Entra ID, o `groups`… |
| `DOCS_OIDC_REQUIRE_VERIFIED_EMAIL` | `false` | Rechaza los ID tokens que no tienen `email_verified: true`. |
| `DOCS_READ_ROLES` | | **Obligatoria.** Una lista separada por comas de los roles que pueden leer la documentación. `*` permite leerla a cualquier cuenta del proveedor. |
| `DOCS_SEND_ROLES` | | Una lista separada por comas de los roles que pueden enviar solicitudes reales desde la consola. |
| `DOCS_SIMULATE_ROLES` | | Una lista separada por comas de los roles que pueden ejecutar simulaciones. |
| `DOCS_SIMULATE_AS_ROLES` | | Una lista separada por comas de los roles que pueden elegir el llamador de una simulación. Cuando no está definida, nadie puede. |

El inicio de sesión en la documentación comparte `OIDC_ALGORITHMS`, `OIDC_CLOCK_SKEW`, `OIDC_HTTP_TIMEOUT` y `OIDC_CA_FILE` con la verificación de los tokens bearer. También comparte `OIDC_JWKS_URL` cuando ambos usan el mismo emisor. `DOCS_OIDC_CLIENT_SECRET`, `DOCS_OIDC_REDIRECT_URL` y `DOCS_OIDC_ISSUER` necesitan `DOCS_OIDC_CLIENT_ID`. El inicio de sesión único necesita un emisor (`DOCS_OIDC_ISSUER` u `OIDC_ISSUER`). El documento de descubrimiento del proveedor debe indicar endpoints de autorización y de token con `https`, salvo que el propio emisor use `http`. Si el documento enumera los métodos PKCE que admite el proveedor, la lista debe incluir `S256`. El nombre que se muestra es el claim `name` del ID token, o `preferred_username` si falta `name`. La dirección de e-mail se toma de `email`.

`oidcdovela.Setup` activa el inicio de sesión en la documentación a partir de estas variables, con o sin tokens bearer. `OIDC_ISSUER` puede quedar sin definir cuando `DOCS_OIDC_ISSUER` está definida. `DOCS_ACCESS_KEY` pasa a ser opcional. Si ambos están configurados, la página de inicio de sesión muestra primero **Iniciar sesión con SSO** y debajo el formulario de la clave. Así, los operadores pueden seguir entrando cuando el proveedor no está disponible. Si ninguno está configurado, el servicio no arranca. En código, `dovela.WithDocsSignIn` acepta cualquier `dovela.DocsSignIn`, y `oidcdovela.NewDocsSignIn` construye uno.

**Quién puede leer.** Mientras la documentación está activa y se usa el inicio de sesión único, `DOCS_READ_ROLES` es obligatoria en todos los entornos. Sin ella, el servicio no arranca. El motivo es que el cliente de la documentación en el proveedor suele permitir el inicio de sesión a cualquier cuenta del realm o tenant, incluidos los clientes del mismo emisor. Sin este ajuste, cada una de esas cuentas podría leer la documentación. Sin los roles que se describen más abajo, también podría enviar solicitudes y ejecutar simulaciones, y una simulación omite la clave de API. Un lector que no tiene ninguno de los roles enumerados no obtiene una sesión. La página de inicio de sesión indica que la cuenta no puede leer la documentación (`403`). El intento se registra como `signin_failed` con `reason` `no_read_role` y el sujeto del lector, y cuenta para el límite de inicios de sesión. Define `DOCS_READ_ROLES=*` solo cuando cualquier cuenta a la que el proveedor permita iniciar sesión en el cliente de la documentación pueda leerla, por ejemplo con un proveedor dedicado al personal. Las sesiones abiertas con la clave de acceso no se ven afectadas.

El proveedor debe incluir los roles en el **ID token**. En Keycloak, activa *Add to ID token* en el mapper de roles de realm del client scope. Entra ID agrega automáticamente los roles de aplicación a los ID tokens.

**Roles.** Cuando `DOCS_SEND_ROLES` o `DOCS_SIMULATE_ROLES` está definida, solo los lectores que tienen uno de los roles enumerados pueden enviar o simular. Los demás lectores pueden leer la documentación. Ven los botones desactivados, junto con los roles que necesitan. El servidor responde sus solicitudes con `403 {"code": "forbidden"}`, sin importar lo que muestre la página. Una sesión abierta con la clave de acceso no identifica a una persona, así que no tiene ningún rol. Cuando hay roles definidos, esa sesión puede leer la documentación, pero no puede enviar ni simular. Cuando no hay roles definidos, cualquier lector con sesión puede hacerlo todo. Si se definen roles sin inicio de sesión único, el servicio registra una advertencia al arrancar, porque solo los lectores del inicio de sesión único tienen roles. `DOCS_DEAD_LETTER_ROLES` funciona de la misma manera para la página de mensajes muertos ([Transportes](TRANSPORTS.md#la-página-de-mensajes-muertos)). Esa página muestra el contenido de los mensajes y puede borrarlos. Si la página está activa sin este ajuste, en producción o con inicio de sesión único, el servicio registra una advertencia al arrancar. `DOCS_TASK_ROLES` funciona de la misma manera para la página de [tareas programadas](SCHEDULING.md#la-página-de-la-documentación), que ejecuta y pausa las tareas. Se aplica la misma advertencia.

**Simular como un llamador.** `DOCS_SIMULATE_AS_ROLES` funciona de manera distinta a los demás ajustes de roles. Cuando no está definida, ningún lector puede elegir el llamador de una simulación. Cuando está definida, solo los lectores de inicio de sesión único que tienen uno de sus roles y pueden simular ven los campos **Simular como** en la consola. `*` permite a cualquier lector de inicio de sesión único que pueda simular. Una sesión abierta con la clave de acceso siempre se rechaza. Las reglas y los límites están en [Simulaciones](SECURITY.md#simulaciones).

**Sesiones.** Por HTTPS, la cookie de sesión es `__Host-dovela_docs`. Esto se aplica a las conexiones HTTPS directas y a las que pasan por un proxy de `HTTP_TRUSTED_PROXIES` que envía `X-Forwarded-Proto: https`. La cookie es `Secure` y `HttpOnly`, tiene `Path=/` y no tiene `Domain`. Por eso, otro subdominio no puede leerla ni definirla. Por HTTP sin cifrar, la cookie conserva el nombre `dovela_docs` y queda limitada al prefijo de la documentación. Es `Secure`, salvo que se defina `DOCS_INSECURE_COOKIE=true`. Ese ajuste es solo para desarrollo local y se rechaza en producción. Con inicio de sesión único, la cookie es `SameSite=Lax`. En los demás casos es `Strict`. Lax es necesario porque el proveedor devuelve el navegador mediante una navegación entre sitios, y una cookie `Strict` se perdería en esa navegación. Las cookies Lax solo se envían en solicitudes `GET` de nivel superior desde otros sitios, y esas solicitudes no cambian nada. Cada solicitud `POST` (enviar, simular, cerrar sesión) sigue necesitando el token CSRF de la sesión y una solicitud del mismo origen. Una sesión termina después de una hora de inactividad. También termina ocho horas después de un inicio de sesión único, o doce horas después de un inicio de sesión con la clave. Los roles se vuelven a leer en el siguiente inicio de sesión. Cerrar sesión en la documentación no cierra la sesión del lector en el proveedor. Sin un almacén de la documentación, cada proceso guarda como máximo 1.000 sesiones. Cuando se alcanza ese límite, termina la sesión que se usó hace más tiempo.

**Réplicas.** Por defecto, las sesiones, la cuenta de inicios de sesión fallidos y los inicios de sesión en curso se guardan en la memoria de cada proceso. Con varias réplicas, dirige a cada lector siempre a la misma réplica (sesiones persistentes). Con `contrib/redisdovela` y `REDIS_DOCS_STATE=true`, o con cualquier `dovela.DocsStore` pasado a `dovela.WithDocsStore`, este estado se guarda en Redis. Así, cualquier réplica puede atender a cualquier lector. Una sesión abierta en una réplica funciona en las demás. Cerrar sesión en una réplica termina la sesión en todas. Los inicios de sesión fallidos se cuentan en conjunto. En este modo, la documentación falla cerrada. Mientras el almacén falla, nadie puede iniciar sesión, y las páginas que requieren sesión responden `503`. Un `dovela.DocsSignIn` propio recibe el almacén si tiene un método `UseDocsStore(dovela.DocsStore)`. Consulta [Resiliencia](RESILIENCE.md#estado-de-la-documentación-compartido-por-las-réplicas) para ver las claves y la cuenta de Redis que necesita este modo.

**El inicio de sesión en sí.** Sin un almacén de la documentación, empezar un inicio de sesión no guarda nada en el servidor. El `state`, el `nonce`, el verificador PKCE y la página a la que volver se guardan en una cookie. La cookie es `__Host-dovela_docs_oidc` cuando `DOCS_OIDC_REDIRECT_URL` usa `https`, y `dovela_docs_oidc` en los demás casos. Es `HttpOnly` y `SameSite=Lax`, y dura diez minutos. Está sellada con AES-GCM con una clave que se guarda en memoria. El callback debe volver a la instancia que empezó el inicio de sesión, igual que las sesiones de la documentación en este modo. Con un almacén de la documentación, el inicio de sesión se guarda en el almacén durante diez minutos bajo un resumen de su `state`. La misma cookie lleva entonces solo el `state`, que vincula el inicio de sesión con el navegador. El callback puede llegar a cualquier réplica. Debe traer el `state` de la cookie, que se compara en tiempo constante. El callback toma el inicio de sesión del almacén, y lo lee y lo borra en un solo paso. En ambos casos, el callback acepta cada `state` una sola vez. Canjea el código en el endpoint de token sin seguir redirecciones. Después verifica el ID token con las claves del proveedor. Las comprobaciones abarcan la firma asimétrica, el emisor, `aud` (y `azp` cuando hay varias audiencias), el vencimiento y el `nonce`. La página a la que volver debe ser una ruta bajo el prefijo de la documentación. Los callbacks cuentan para los mismos límites que las claves de acceso incorrectas. Cada callback se cuenta antes de comprobar la respuesta del proveedor, y se descuenta cuando el inicio de sesión tiene éxito. Por eso, varios callbacks simultáneos no pueden superar el límite. El motivo de un callback fallido va al log y nunca se muestra en la página. Cada cliente (una dirección IPv4 o un `/56` IPv6) puede empezar como máximo 20 inicios de sesión cada 15 minutos, porque cada uno puede guardar estado en el almacén de la documentación hasta que vence. El siguiente inicio de sesión recibe `429`.

**Límites.** Cada cliente (una dirección IPv4 o un `/56` IPv6) puede hacer 10 intentos de inicio de sesión cada 15 minutos, contando tanto las claves como los callbacks. Cuando entre todos los clientes hicieron 1.000 intentos en 15 minutos, se considera que el inicio de sesión está bajo presión. Nadie queda bloqueado, pero cada cliente puede hacer solo un intento cada 15 minutos hasta que termina la presión. De este modo, un operador con la clave correcta entra igualmente en el primer intento, mientras que una botnet obtiene solo un intento por dirección. Un intento rechazado recibe `429` con `Retry-After: 900` y no se cuenta.

**Auditoría.** Dovela registra cada inicio de sesión, inicio de sesión fallido y cierre de sesión, cada envío y simulación, cada reencolado o descarte de mensajes muertos, y cada ejecución, pausa o reanudación de una tarea programada. Cuando el log de auditoría está activo (`AUDIT_LOG`, `WithAuditSink`), cada acción es un registro `audit` cuya `action` es `docs.<kind>` ([OBSERVABILITY.md](OBSERVABILITY.md#log-de-auditoría)). Si no, la acción se registra en `INFO` como `docs action`. El registro contiene `kind` (`signin`, `signin_failed`, `signout`, `send`, `simulate`, `dead_letters_requeue`, `dead_letters_discard`, `task_run`, `task_pause`, `task_resume`), `method` (`key` o `sso`), `subject` y `operation` (el ID del endpoint). También contiene `status`, que es el estado de la respuesta enviada o simulada, o la respuesta propia de la documentación, como `403`, e `ip`. Un inicio de sesión fallido agrega `reason` (`invalid_key`, `sso_failed`, `no_read_role`). Las acciones sobre mensajes muertos agregan `topic`, `ids` y `count`, y las acciones sobre tareas programadas agregan `task`. Una simulación que se ejecutó como un llamador elegido agrega `simulated_as`, el sujeto elegido. Un intento que la documentación rechazó porque el lector no puede elegir un llamador agrega `simulated_as` y el `reason` `no_simulate_as_role`. Los alcances y los claims no se registran. También se registran los intentos rechazados y fallidos sobre mensajes muertos y tareas programadas. No se registra ninguna clave, token ni cuerpo de solicitud.

## Notas de seguridad

- El tamaño (8 KiB) y la sintaxis de los tokens se comprueban antes de que el verificador los reciba.
- `aud` se comprueba siempre. Se rechaza un token emitido para otra aplicación del mismo proveedor.
- Los algoritmos HMAC se rechazan, así que una clave pública no puede usarse como secreto compartido ("algorithm confusion"). Las claves publicadas como privadas se usan solo como claves públicas.
- Las respuestas del proveedor se limitan a 1 MiB.
- Los navegadores de otros orígenes pueden enviar `Authorization` cuando un endpoint acepta tokens bearer y `HTTP_CORS_ORIGINS` permite el origen.
- Dovela nunca autentica con cookies. Un endpoint que lee una es público en lo que respecta a Dovela (consulta [Renovar la sesión con una cookie](#renovar-la-sesión-con-una-cookie)).
- Un certificado de cliente (`HTTP_TLS_CLIENT_CA_FILE`, consulta [Certificados de cliente](CONFIGURATION.md#certificados-de-cliente)) no es un esquema ni un `Principal`. Un endpoint que confía en él lo comprueba en su handler, como se muestra abajo.

**Certificados de cliente en un handler.** `PrincipalFrom` nunca devuelve un certificado de cliente, `//dovela:security` no puede exigirlo, y el límite por llamador no lo usa. El servidor verifica que el certificado encadena con tus autoridades. Qué puede hacer cada titular es una comprobación tuya:

```go
var errClientNotAllowed = fault.Forbidden("client_not_allowed", "This client may not read reports.")

// GetReport responde solo al cliente cuyo certificado nombra al servicio de facturación.
func (h *ReportHandler) GetReport(ctx context.Context, in GetReportInput) (Report, error) {
	cert := dovela.ClientCertificate(ctx)
	if cert == nil || cert.Subject.CommonName != "billing" {
		return Report{}, errClientNotAllowed
	}
	return h.reports.Get(ctx, in.ID)
}
```

`ClientCertificate` devuelve nil para un cliente sin certificado (`HTTP_TLS_CLIENT_AUTH=optional`), y para las llamadas que no llegaron por una conexión así: `Server.Invoke`, gRPC, mensajes, simulaciones y solicitudes enviadas desde la documentación. El navegador adjunta el certificado por sí solo, como hace con una cookie, así que un endpoint que confía en él necesita las mismas defensas (consulta [Seguridad](SECURITY.md#api)).
