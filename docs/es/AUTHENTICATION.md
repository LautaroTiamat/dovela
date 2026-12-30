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
- [Tokens para las llamadas del propio servicio](#tokens-para-las-llamadas-del-propio-servicio)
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
- **scopes**: una lista, separada por espacios, de lo que la clave puede hacer. Puede quedar vacía. Cada alcance es ASCII imprimible sin espacios, comillas dobles ni barras invertidas, de 128 caracteres como máximo, como en OAuth. Una clave con alcances debe otorgar cada alcance que un endpoint exige con `//dovela:scope`, y uno de los alcances de `//dovela:anyscope` cuando el endpoint tiene esa directiva. Si no lo hace, la solicitud recibe `403 insufficient_scope`, igual que con un token. El handler ve los alcances en `Principal.Scopes`. Una clave sin alcances se comporta como una clave de `API_KEYS` y no se compara con los alcances.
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

**Alcances en los endpoints.** `//dovela:scope` y `//dovela:anyscope` funcionan en endpoints `apikey`, `bearer` y `apikey bearer`. No funcionan en los endpoints públicos. Una clave con nombre y alcances debe otorgar cada alcance que enumera `//dovela:scope`, y uno de los alcances que enumera `//dovela:anyscope`. Las claves de `API_KEYS` y las claves con nombre sin alcances se tratan como credenciales de servicio de confianza. Nunca se comparan con los alcances. Por eso, asigna alcances a cada clave que deba quedar limitada. Si las claves con nombre tienen alcances pero ningún endpoint declara `//dovela:scope` ni `//dovela:anyscope`, los alcances no tienen efecto, y el servidor registra una advertencia al arrancar.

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

Un stream de eventos o un WebSocket que ya está abierto vuelve a comprobar su clave cada `HTTP_STREAM_RECHECK` (30 segundos por defecto), y hasta un décimo más tarde. Por eso, una clave quitada o revocada puede conservarlo durante ese tiempo, más un segundo. Para una clave que se revoca mediante Redis, suma `REDIS_APIKEY_REFRESH`. Para terminarlo de inmediato, llama a [`Server.EndStreams`](REALTIME.md#terminar-los-streams-de-un-llamador) con el sujeto de la clave, como `apikey:billing`, después de que la clave deje de funcionar.

Puedes usar cualquier almacén. Implementa `dovela.APIKeyRevocations` (`Revoked(ctx) ([]string, error)`), responde antes del plazo de `ctx` y mantén la lista con un tamaño acotado. Un panic en `Revoked` se trata como una lectura fallida.

## Tokens bearer con OpenID Connect

`contrib/oidcdovela` verifica tokens de acceso JWT de cualquier proveedor OpenID Connect. Comprueba los tokens de forma local con las claves públicas del proveedor. No llama al proveedor en cada solicitud, salvo que actives la [introspección](#tokens-opacos-introspección) para los tokens opacos.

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
3. `iss` es el emisor, `aud` (o el claim de `OIDC_AUDIENCE_CLAIM`) contiene una de las audiencias, `exp` está presente y es futuro, y `nbf` e `iat` no son futuros. Todos estos tiempos se comprueban con la tolerancia de `OIDC_CLOCK_SKEW`.
4. Tiene un sujeto (`OIDC_SUBJECT_CLAIM`). Cuando `OIDC_TOKEN_TYPE` está definida, `typ` debe coincidir con ella.

| Variable | Valor por defecto | |
|---|---|---|
| `OIDC_ISSUER` | — | Activa la verificación de tokens. Debe ser una URL `http(s)` absoluta sin credenciales, query ni fragmento. En producción, debe usar `https`. |
| `OIDC_EXTRA_ISSUERS` | — | Más proveedores cuyos tokens se aceptan, separados por comas. Consulta [Varios emisores](#varios-emisores). |
| `OIDC_AUDIENCE` | — | Obligatoria cuando se define el emisor. Es una lista separada por comas. Uno de los valores debe estar en `aud`. |
| `OIDC_AUDIENCE_CLAIM` | `aud` | El claim que se compara con `OIDC_AUDIENCE`, para los proveedores cuyos tokens de acceso no tienen `aud`. Un punto en el nombre lee un campo dentro de un objeto. Como máximo 128 bytes. Consulta más abajo. |
| `OIDC_JWKS_URL` | del descubrimiento | La URL del conjunto de claves. Defínela para omitir el descubrimiento, por ejemplo para usar una dirección del proveedor dentro del clúster. En producción, debe usar `https`. |
| `OIDC_SCOPES_CLAIM` | `scope,scp` | Los claims que contienen los alcances o roles. Consulta más abajo. |
| `OIDC_SUBJECT_CLAIM` | `sub` | El claim que se usa como `Principal.Subject`. En Microsoft Entra ID, el identificador estable de los usuarios está en `oid`. |
| `OIDC_TOKEN_TYPE` | cualquiera | Se compara con el encabezado `typ`, sin distinguir mayúsculas de minúsculas y sin un prefijo `application/`. `at+jwt` rechaza los ID tokens y otros JWT (RFC 9068). |
| `OIDC_ALGORITHMS` | todos los asimétricos | `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512`, `EdDSA`. Limítala a los algoritmos que usa tu proveedor, por ejemplo `RS256`. |
| `OIDC_CLOCK_SKEW` | `30s` | La tolerancia para los tiempos del token. El máximo es `5m`. `0s` significa el valor por defecto. |
| `OIDC_HTTP_TIMEOUT` | `10s` | El tiempo máximo de cada solicitud al proveedor, entre `1ms` y `1m`. |
| `OIDC_CA_FILE` | CA del sistema | Un archivo PEM con la CA del proveedor, como una CA corporativa o del clúster. Se suma a las CA del sistema. |
| `OIDC_INTROSPECTION_URL` | — | El endpoint de introspección de tokens del proveedor. Al definirla, el verificador acepta tokens que no son JWT. Consulta [Tokens opacos: introspección](#tokens-opacos-introspección), que también describe `OIDC_INTROSPECTION_CLIENT_ID`, `OIDC_INTROSPECTION_CLIENT_SECRET` y `OIDC_INTROSPECTION_CACHE`. |

`OIDC_AUDIENCE` y `OIDC_JWKS_URL` necesitan `OIDC_ISSUER`. Definir cualquiera de ellas sin el emisor es un error de configuración. `OIDC_AUDIENCE_CLAIM`, `OIDC_EXTRA_ISSUERS` y `OIDC_INTROSPECTION_URL` no tienen efecto sin el emisor. No son un error, y `Setup` registra una advertencia que nombra las que están definidas.

`Setup` y `oidcdovela.New` aceptan opciones. `oidcdovela.WithHTTPClient(c)` obtiene los documentos del proveedor con tu propio `*http.Client`, por ejemplo para usar un proxy o certificados de cliente. En ese caso no se usa `OIDC_CA_FILE`, pero `OIDC_HTTP_TIMEOUT` sigue limitando cada solicitud. El verificador trabaja sobre una copia del cliente, así que tu cliente nunca se modifica. Su función `CheckRedirect` se sigue aplicando, después de la regla sobre redirecciones que se describe más abajo. `oidcdovela.WithLogger(log)` define dónde escribe el verificador sus advertencias. `Setup` usa el logger del servicio. `oidcdovela.WithTokenCheck(check)` agrega una comprobación propia a cada token aceptado (consulta [Revocar tokens y comprobaciones propias](#revocar-tokens-y-comprobaciones-propias)).

**El claim de la audiencia.** Algunos proveedores no escriben `aud` en sus tokens de acceso. AWS Cognito escribe `client_id`, que es el cliente de aplicación que obtuvo el token. Con `OIDC_AUDIENCE_CLAIM=client_id`, el verificador compara ese claim con `OIDC_AUDIENCE`, y `aud` no se comprueba. `OIDC_AUDIENCE` lista entonces los clientes de aplicación cuyos tokens acepta la API. El claim debe contener una cadena o un arreglo de cadenas. Uno de sus valores debe ser igual a una de las audiencias, y el valor no se divide en los espacios. Un token sin el claim se rechaza, así que la comprobación de la audiencia no se puede desactivar. Usa solo un claim que el proveedor define y que el cliente no puede elegir. Un claim como `scope` no limita para quién es el token.

**Claves.** Las claves se leen del documento de descubrimiento (`OIDC_ISSUER/.well-known/openid-configuration`). El `issuer` de ese documento debe coincidir, y su `jwks_uri` debe usar `https`, salvo que el propio emisor use `http`. Las claves se guardan en caché durante una hora. Se vuelven a obtener cuando un token nombra una clave desconocida, o cuando su firma no se verifica con ninguna de las claves, como máximo una vez cada diez segundos. Gracias a este límite, un token falsificado no genera carga extra en el proveedor. Las claves con un `use` distinto de `sig` se ignoran. Una clave que no se puede leer se omite con una advertencia. Una clave privada publicada por error se usa solo como clave pública. Si el proveedor no está disponible, las claves en caché siguen en uso. Si nunca se cargó ninguna clave, los tokens reciben `503 auth_unavailable`, y `/readyz` informa que la comprobación `oidc` falla hasta que se cargan las claves. Las solicitudes nunca esperan la actualización horaria. Las claves vencidas siguen verificando tokens mientras una sola lectura se ejecuta en segundo plano. Solo esperan las solicitudes que necesitan esa lectura. Son las solicitudes hechas antes de que se cargara alguna clave, y las que traen un identificador de clave que no está en la caché o una firma que no se verifica con las claves en caché. Cada una de ellas espera como máximo su propio plazo.

Sin `OIDC_JWKS_URL`, el documento de descubrimiento se vuelve a leer en la primera lectura de las claves después de que la dirección que indicó cumple una hora. Las demás lecturas, como las causadas por claves desconocidas, no lo vuelven a leer. Así, si un proveedor cambia su `jwks_uri`, el servicio sigue el cambio sin solicitudes extra. Si en ese momento no se puede leer el documento de descubrimiento, sigue en uso la URL del conjunto de claves que indicó antes, y se registra una advertencia. Las redirecciones se siguen en ambos documentos. La única excepción es una redirección de `https` a otro esquema, que se rechaza. Las claves deciden qué tokens se aceptan, así que nunca se leen por `http` sin cifrar una vez que se pidió `https`.

### Varios emisores

`OIDC_EXTRA_ISSUERS` lista más proveedores cuyos tokens acepta la API. Los casos típicos son varios realms o tenants, y un proveedor nuevo durante una migración. La lista está vacía por defecto.

```sh
OIDC_ISSUER=https://idp.example.com/realms/shop
OIDC_EXTRA_ISSUERS=https://idp.example.com/realms/partners,https://new-idp.example.com
```

- **Qué claves verifican un token.** El verificador lee `iss` del token antes de usar ninguna clave. El valor debe ser exactamente `OIDC_ISSUER` o una entrada de la lista. Después, la firma se verifica solo con las claves de ese emisor. Un token que nombra cualquier otro emisor se rechaza, y no se obtiene nada para él. Cada emisor tiene su propio documento de descubrimiento, su conjunto de claves y su caché. El límite de una lectura cada diez segundos se aplica a cada emisor.
- **El sujeto.** Solo los tokens de `OIDC_ISSUER` conservan su sujeto tal como es. El sujeto de un token de un emisor adicional es `<emisor>#<sujeto>`, por ejemplo `https://idp.example.com/realms/partners#7f3a2c`. Por eso, dos proveedores nunca producen el mismo `Principal.Subject`, aunque emitan el mismo `sub`. Los límites de solicitudes por llamador, el log de auditoría y las claves de idempotencia usan este sujeto, así que los llamadores de emisores distintos nunca los comparten. Un token de `OIDC_ISSUER` cuyo sujeto empieza con un emisor adicional y `#` se rechaza. Después de quitar ese emisor de la lista, un sujeto así se acepta de nuevo. `Principal.Claims` contiene los claims tal como los firmó el proveedor, con `iss` y el sujeto sin prefijo.
- **Qué proveedor es `OIDC_ISSUER`.** El proveedor cuyos sujetos guardó tu aplicación debe seguir siendo `OIDC_ISSUER`. Cuando agregues un proveedor, agrégalo a la lista. Así, los sujetos guardados siguen siendo válidos, y los usuarios del proveedor nuevo reciben sujetos que llevan su emisor. No muevas un proveedor de `OIDC_ISSUER` a la lista. Ese cambio da otro sujeto a cada usuario de ese proveedor, y da los sujetos sin prefijo a los usuarios del proveedor que ocupa su lugar. Si los dos proveedores emiten el mismo identificador para personas distintas, un usuario de un proveedor pasa a ser dueño de los registros de un usuario del otro. Para que un proveedor nuevo sea `OIDC_ISSUER`, cambia primero los sujetos guardados a la forma que van a tener.
- **Qué comparten los emisores.** Todos los emisores usan las mismas `OIDC_AUDIENCE`, `OIDC_AUDIENCE_CLAIM`, `OIDC_ALGORITHMS`, `OIDC_SCOPES_CLAIM`, `OIDC_SUBJECT_CLAIM`, `OIDC_TOKEN_TYPE`, `OIDC_CLOCK_SKEW`, `OIDC_HTTP_TIMEOUT` y `OIDC_CA_FILE`. `OIDC_JWKS_URL` se aplica solo a `OIDC_ISSUER`. Los emisores adicionales siempre usan el descubrimiento.
- **Confianza.** Cada emisor de la lista puede otorgar todos los alcances; lista solo proveedores en los que confías tanto como en el primero. Un proveedor decide qué escribe en sus tokens. Por eso, el administrador de cualquier emisor de la lista puede emitir un token con cualquier audiencia y cualquier alcance que acepte esta API. El sujeto descrito arriba protege los registros que compruebas por dueño. No protege una operación que solo está protegida por un alcance.
- **Disponibilidad.** La comprobación de disponibilidad `oidc` informa solo sobre las claves de `OIDC_ISSUER`. Mientras no se pueden cargar las claves de un emisor adicional, sus tokens reciben `503 auth_unavailable`, y se registra una advertencia con ese emisor. La réplica sigue recibiendo solicitudes. Así, una caída del proveedor de un tenant no detiene a los demás tenants. El servicio intenta cargar esas claves de nuevo como máximo una vez cada diez segundos. Después de que falla el primer intento, los tokens de ese emisor reciben el `503` de inmediato y no esperan al proveedor. La única excepción es la solicitud que inicia el intento siguiente, que lo espera durante `OIDC_HTTP_TIMEOUT` como máximo. Por eso, nadie puede mantener abiertas muchas solicitudes nombrando un emisor que no responde.
- **Arranque.** `Setup` carga las claves de todos los emisores al mismo tiempo, dentro de un solo `OIDC_HTTP_TIMEOUT`. La línea de log `oidcdovela: bearer tokens on` nombra los emisores adicionales en `extra_issuers`.

La lista admite 16 emisores como máximo. Cada uno sigue las reglas de `OIDC_ISSUER`, ocupa como máximo 255 bytes, no contiene `#` y aparece una sola vez. Escribe cada emisor exactamente como lo llevan sus tokens en `iss`. Una entrada que nombra a `OIDC_ISSUER` o a otra entrada de una forma distinta es un error de configuración, porque solo una de las dos formas podría llegar a cargar claves. Las diferencias que cuentan son las mayúsculas en el esquema o en el host, el puerto por defecto y una `/` al final. No se admite un patrón que represente muchos emisores, como un emisor por cada tenant de un proveedor, porque confiaría en emisores que nadie listó. La configuración por emisor, como una audiencia propia o una URL propia del conjunto de claves, necesita [tu propio verificador](#tu-propio-verificador). El inicio de sesión en la documentación no usa la lista.

### Tokens opacos: introspección

Algunos proveedores emiten tokens de acceso que no son JWT. Solo el proveedor puede decir si un token así es válido. Con `OIDC_INTROSPECTION_URL`, el verificador pregunta por estos tokens al endpoint de introspección de tokens del proveedor (RFC 7662). La introspección está desactivada por defecto.

```sh
OIDC_INTROSPECTION_URL=https://idp.example.com/realms/shop/protocol/openid-connect/token/introspect
OIDC_INTROSPECTION_CLIENT_ID=shop-api
OIDC_INTROSPECTION_CLIENT_SECRET_FILE=/run/secrets/oidc_introspection_secret
```

| Variable | Valor por defecto | |
|---|---|---|
| `OIDC_INTROSPECTION_URL` | — | Activa la introspección. Sigue las reglas de `OIDC_ISSUER`. En producción, debe usar `https`. |
| `OIDC_INTROSPECTION_CLIENT_ID` | — | El cliente que usa el servicio en el endpoint, enviado con `client_secret_basic`. Como máximo 255 bytes. Se define junto con el secreto. |
| `OIDC_INTROSPECTION_CLIENT_SECRET` | — | El secreto de ese cliente. Para leerlo de un archivo, usa `OIDC_INTROSPECTION_CLIENT_SECRET_FILE`. |
| `OIDC_INTROSPECTION_CACHE` | `10s` | Cuánto tiempo se reutiliza una respuesta del proveedor, entre `1s` y `5m`. `0s` significa el valor por defecto. Un token revocado puede seguir funcionando durante ese tiempo. |

El ID del cliente, el secreto y la caché no tienen efecto sin `OIDC_INTROSPECTION_URL`. Para el ID del cliente y el secreto, `Setup` registra una advertencia.

**Qué tokens.** Un token que tiene la forma de un JWT se verifica de forma local, como se describe arriba. Nunca se envía al endpoint, sea cual sea el resultado. Un JWT tiene tres segmentos separados por puntos, y su primer segmento es un encabezado JSON en base64url. Todos los demás tokens pasan por la introspección. Por eso, quien llama no puede elegir cómo se verifica un token. `OIDC_TOKEN_TYPE` se aplica solo a los JWT. Un token verificado por introspección pertenece a `OIDC_ISSUER`, y nunca se pregunta a los emisores adicionales.

**La solicitud.** El servicio envía un `POST` con `token=<token>&token_type_hint=access_token`. Agrega credenciales HTTP Basic cuando el ID del cliente está definido. Sin un ID de cliente, `Setup` registra una advertencia, porque la mayoría de los proveedores rechaza una solicitud sin credenciales. La solicitud usa el mismo cliente HTTP que las claves (`OIDC_CA_FILE`, `WithHTTPClient`) y el límite de `OIDC_HTTP_TIMEOUT`. Las redirecciones no se siguen, así que el token solo va a la dirección que configuraste.

**Qué se comprueba.** Un token se acepta cuando la respuesta es un objeto JSON y se cumplen todas las condiciones siguientes:

1. `active` es el booleano `true`.
2. `iss`, cuando está presente, es `OIDC_ISSUER`. `token_type`, cuando está presente, es `bearer`.
3. `exp`, `nbf` e `iat`, cuando están presentes, son números y pasan las comprobaciones de un JWT con la tolerancia de `OIDC_CLOCK_SKEW`. Aquí `exp` es opcional, porque `active` es lo que el proveedor afirma sobre el vencimiento.
4. `aud`, o el miembro nombrado en `OIDC_AUDIENCE_CLAIM`, contiene una de las audiencias. Esta comprobación es obligatoria, porque muchos proveedores responden `active: true` para cualquier token del realm. Si las respuestas de tu proveedor no tienen `aud`, puedes definir `OIDC_AUDIENCE_CLAIM=client_id`, que es un miembro estándar de la respuesta. Ten en cuenta lo que se pierde con esta opción. `client_id` nombra al cliente que pidió el token, no la API a la que está destinado el token. La comprobación limita entonces de qué clientes se aceptan tokens, y también acepta un token que uno de esos clientes obtuvo para otra API del mismo proveedor. Usa `aud` cuando tu proveedor lo informe.
5. Tiene un sujeto (`OIDC_SUBJECT_CLAIM`).

Los alcances salen de `OIDC_SCOPES_CLAIM`, como en un JWT. `Principal.Claims` contiene los miembros de la respuesta.

**Caché.** Una respuesta aceptada se reutiliza durante `OIDC_INTROSPECTION_CACHE`, y nunca más allá del `exp` del token. Los tiempos se comprueban de nuevo en cada solicitud. Un token rechazado se recuerda durante el mismo período, así que enviarlo otra vez no cuesta ninguna solicitud. Esto también se aplica cuando el motivo era pasajero, como un `nbf` un poco adelantado respecto del reloj, o una réplica del proveedor que todavía no había visto el token. Un token así se acepta solo cuando termina el período, que llega a cinco minutos con el `OIDC_INTROSPECTION_CACHE` más largo. Las solicitudes que traen el mismo token al mismo tiempo comparten una sola solicitud al proveedor. La caché guarda resúmenes SHA-256 de los tokens, nunca los tokens. Cada solicitud recibe su propia copia de los claims.

**Tokens conocidos y desconocidos.** Un token que el proveedor aceptó en los últimos diez minutos es conocido. Cualquier otro token que no está en la caché es desconocido. Cada tipo tiene su propio límite de solicitudes en curso y su propia cuenta de fallos. Por eso, una avalancha de tokens inválidos no puede ocupar las solicitudes reservadas a los tokens que están en uso. Sí puede agotar las solicitudes que el proveedor le permite al servicio, como se describe más abajo.

| Límite | Valor |
|---|---|
| Respuesta del endpoint | como máximo 64 KiB |
| Respuestas aceptadas en la caché | como máximo 10 000, y 16 MiB en total |
| Tokens rechazados en la caché | como máximo 2000 |
| Tokens conocidos | como máximo 10 000 |
| Solicitudes en curso para tokens conocidos | como máximo 24 |
| Solicitudes en curso para tokens desconocidos | como máximo 8, y una por cada dirección de cliente (una dirección IPv4 o un `/64` de IPv6) |
| Espera de un token desconocido por su turno | como máximo 1 segundo, y como máximo 256 tokens esperan al mismo tiempo |
| Pausa después de fallos | después de 5 solicitudes fallidas seguidas para un tipo de token, ninguna solicitud durante 1 segundo, y después una solicitud a la vez hasta que 3 seguidas reciben respuesta |
| Pausa de los tokens desconocidos después de un `429` | el `Retry-After` de la respuesta, entre 1 segundo y 1 minuto, o 5 segundos si no lo trae. Se duplica, hasta 1 minuto, cada vez que un `429` vuelve dentro del minuto siguiente a la última pausa |

Estos límites son fijos. Las solicitudes que no tienen dirección de cliente, como las llamadas de una ruta de mensajería, cuentan como una sola dirección.

**Cuando el proveedor falla.** El token no se puede verificar cuando el endpoint está caído, responde con un error, tarda más que `OIDC_HTTP_TIMEOUT` o envía algo que no es una respuesta. En ese caso, la solicitud recibe `503 auth_unavailable` con `Retry-After: 5`. No se guarda nada en la caché, y un token nunca se acepta porque no se puede conectar con el proveedor. Un token cuya respuesta sigue en la caché sigue funcionando hasta que esa respuesta vence. El fallo se registra en `WARN` como máximo una vez por minuto, sin el token. La comprobación de disponibilidad `oidc` no cubre el endpoint, porque no puede preguntar sin un token.

**Qué fallos pausan las solicitudes.** Solo los fallos que muestran un problema del endpoint cuentan para la pausa de la tabla. Son una solicitud que no se puede enviar, un tiempo de espera agotado, una respuesta `5xx`, un `429`, y un `401` o un `403`, que significan que el proveedor rechazó las credenciales del servicio. Cualquier otra respuesta puede depender del token que se envió. Algunos ejemplos son un `400` para una cadena que el proveedor no lee, y una respuesta de más de 64 KiB. Una respuesta así da `503` a la solicitud que traía el token, y no cuenta. Por eso, un llamador no puede pausar los tokens de los demás enviando tokens de ese tipo. Después de una pausa, las solicitudes vuelven de una en una, y tres respuestas seguidas terminan la pausa. Así, un endpoint que acaba de recuperarse no recibe de golpe todas las solicitudes que esperaban.

**Cuando el proveedor limita las solicitudes.** Un `429` significa que el servicio usó las solicitudes que el proveedor le permite. Las solicitudes para tokens desconocidos se detienen entonces durante el tiempo indicado en la tabla, y los tokens desconocidos que esperaban su turno reciben `503` de inmediato. Las solicitudes para tokens conocidos continúan, así que los tokens en uso reciben la capacidad que queda.

Con la introspección, la capacidad del proveedor forma parte de la disponibilidad de la API. Quedan estos riesgos:

- Cada token desconocido le cuesta una solicitud al proveedor, y cualquiera puede enviar uno. Los límites acotan cuántas de estas solicitudes hay en curso al mismo tiempo. No acotan cuántas recibe el proveedor en un minuto. Si el proveedor le permite al servicio una cantidad de solicitudes por período, una avalancha de tokens inválidos desde muchas direcciones puede agotarlas. Los tokens en uso reciben entonces `503` cuando vence su respuesta en la caché, hasta que el proveedor acepta solicitudes de nuevo. La pausa después de un `429` impide que la avalancha use todos los períodos, pero no que use uno. Un `OIDC_INTROSPECTION_CACHE` más largo y un límite más alto en el proveedor reducen el efecto.
- Durante una avalancha así, un token que se usa por primera vez compite con la avalancha por las ocho solicitudes, y no se pregunta por él mientras los tokens desconocidos están en pausa. Puede recibir `503`, y su cliente reintenta.
- Si algo delante del proveedor, como un firewall de aplicaciones web, responde `401`, `403`, `429` o `5xx` según el token, una sola dirección puede pausar los tokens desconocidos enviando un token así repetidamente. Si puedes, haz que responda `400` a esos tokens.
- Los tokens conocidos no tienen límite por dirección ni por llamador. Un llamador que tiene muchos tokens válidos puede ocupar las 24 solicitudes de los tokens conocidos. Ese llamador está identificado: el log de acceso muestra su sujeto y su dirección.
- A un gateway que presenta los tokens de muchos usuarios desde una sola dirección se le verifican los tokens nuevos de uno en uno. Si el gateway reenvía la dirección del cliente, agrégalo a `HTTP_TRUSTED_PROXIES`.

**Refresh tokens.** Algunos proveedores informan que los refresh tokens están activos. Las comprobaciones de `token_type` y de la audiencia rechazan los casos habituales. Con `OIDC_AUDIENCE_CLAIM=client_id`, la comprobación de la audiencia no ayuda: un refresh token de un cliente aceptado lleva ese `client_id`, y se acepta cuando el proveedor informa que está activo sin un `token_type`. Prueba que los refresh tokens de tu proveedor se rechazan. Si no es así, agrega una comprobación propia, como describe la sección siguiente.

**Streams abiertos.** Los streams de eventos y los WebSockets comprueban sus credenciales de nuevo mientras están abiertos (consulta [Tiempo real](REALTIME.md)). Con la introspección, cada una de estas comprobaciones puede ser una solicitud al proveedor. Mientras no se puede conectar con el endpoint, un stream abierto continúa.

En OpenAPI, el esquema `bearer` conserva `bearerFormat: JWT`. Es una indicación para quien lee y no limita los tokens que acepta la API.

### Revocar tokens y comprobaciones propias

Un JWT es válido hasta su `exp`, incluso después de que el usuario cierra la sesión o de que la cuenta se desactiva. Hay dos formas de acortar ese tiempo. La primera es una vida corta de los tokens en el proveedor. La segunda es una comprobación propia, que rechaza tokens que el verificador aceptó. `oidcdovela.WithTokenCheck` agrega una comprobación así. Los usos típicos son una lista de tokens revocados (el claim `jti`), una cuenta desactivada y un claim que todos los tokens deben tener.

```go
// Revoked es tu propia lista de tokens revocados, por ejemplo un set de Redis.
type Revoked interface {
	Has(ctx context.Context, jti string) (bool, error)
}

func notRevoked(list Revoked) oidcdovela.Option {
	return oidcdovela.WithTokenCheck(func(ctx context.Context, p dovela.Principal) error {
		jti, _ := p.Claims["jti"].(string)
		if jti == "" {
			return errors.New("token without jti")
		}
		revoked, err := list.Has(ctx, jti)
		switch {
		case err != nil:
			// La lista no se puede leer: 503, y el cliente reintenta.
			return dovela.ErrAuthUnavailable.Wrap(err)
		case revoked:
			return errors.New("token revoked")
		}
		return nil
	})
}

// en la función de arranque
_, err := oidcdovela.Setup(svc, c.Auth, notRevoked(list))
```

- La comprobación se ejecuta en cada solicitud, después de que el verificador aceptó el token. Esto incluye las solicitudes cuya respuesta de introspección salió de la caché. Nunca se ejecuta para un token que el verificador rechazó, así que no puede aceptar un token.
- La comprobación recibe una copia de quien llama, y `Scheme` todavía no está asignado. Los cambios en la copia se descartan. Una comprobación puede rechazar un token, pero no puede cambiar a quien llama. Nunca recibe el token en sí.
- Un error rechaza el token con `401 invalid_token`. Su texto va al log de acceso como `auth_error`, así que no debe contener un secreto. Para elegir otra respuesta, devuelve `dovela.ErrAuthUnavailable` u otro `*fault.Error` que no sea `unauthenticated`, como hace [tu propio verificador](#tu-propio-verificador).
- Decide qué pasa cuando tu almacén falla. `ErrAuthUnavailable` rechaza todos los tokens durante la caída. Un error `nil` acepta tokens revocados durante ella.
- La comprobación se ejecuta dentro del plazo de la solicitud, en cada solicitud. Mantenla rápida, por ejemplo con una copia de la lista en memoria.
- Varias comprobaciones se ejecutan en el orden dado, y el primer error decide. El inicio de sesión en la documentación y la [fuente de tokens](#tokens-para-las-llamadas-del-propio-servicio) nunca las ejecutan.

Dovela no tiene una lista integrada de tokens revocados. Una lista así necesita un almacén compartido y una regla para las caídas, y ambos dependen de la aplicación. Con la introspección, el propio proveedor informa de un token revocado, después de `OIDC_INTROSPECTION_CACHE` como máximo.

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

Para aceptar uno de varios alcances, enuméralos con `//dovela:anyscope`:

```go
// GetOrder returns one order.
//
//dovela:route GET /api/v1/orders/{id}
//dovela:security bearer
//dovela:scope orders
//dovela:anyscope orders:read orders:admin
func (h *OrderHandler) GetOrder(ctx context.Context, in GetOrderInput) (Order, error)
```

El llamador necesita `orders` y al menos uno de `orders:read` y `orders:admin`. La directiva enumera de 2 a 16 alcances en una línea, y se escribe una sola vez por handler. Solo agrega un requisito: todos los alcances de `//dovela:scope` siguen siendo necesarios. Un llamador que no tiene ninguna de las alternativas recibe `403 insufficient_scope`. La cabecera `WWW-Authenticate` de esa respuesta nombra los alcances de `//dovela:scope` y la primera alternativa, que juntos son un conjunto que el cliente puede solicitar. En OpenAPI, cada alternativa es un requisito de seguridad de la operación. Enumera las alternativas de la menos a la más privilegiada: el desafío nombra la primera, y una simulación se ejecuta con la primera. El handler sabe qué alternativa tiene el llamador con `caller.HasScope`.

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

`Principal` describe a quien llama. `Scheme` es `apikey`, `bearer` o `simulation`. `Subject` es el sujeto del token, `apikey:N` para la N-ésima clave de `API_KEYS`, o `apikey:<name>` para una clave con nombre. Ninguno de estos sujetos revela la clave. Para un token de un emisor listado en `OIDC_EXTRA_ISSUERS`, el sujeto es `<emisor>#<sujeto>` (consulta [Varios emisores](#varios-emisores)). `Scopes` contiene los alcances. `Claims` contiene los claims verificados para tus propias comprobaciones, como un tenant, y es nil para las claves de API. Pasa los datos que necesita el caso de uso como valores simples. Los servicios no deberían depender de cómo se autentica quien llama. `PrincipalFrom` devuelve `false` en los endpoints con `//dovela:security none`. En las pruebas de handlers, construye el contexto con `dovela.ContextWithPrincipal`.

`apikey:N` sigue el orden de `API_KEYS`. Los logs y los límites de solicitudes por llamador lo usan. Para rotar una clave sin cambiar los sujetos de las demás claves, reemplaza la clave en su posición actual. También puedes agregar la clave nueva al final y quitar la anterior más adelante.

Las simulaciones de la documentación omiten la autenticación. Se ejecutan como `Principal{Scheme: "simulation", Subject: "simulation"}` con los alcances del endpoint: todos los alcances de `//dovela:scope` y la primera alternativa de `//dovela:anyscope`, nunca las demás alternativas. Un lector de la documentación que tiene uno de los roles de `DOCS_SIMULATE_AS_ROLES` puede elegir el sujeto, los alcances y los claims de ese llamador. `Scheme` sigue siendo `simulation`. El código que debe distinguir un llamador simulado de uno autenticado comprueba `Scheme` o llama a `dovela.Simulating`. Esto importa para todo lo que tu código guarda por sujeto fuera de la base de datos, como una caché: una simulación como un sujeto elegido escribiría bajo la clave de un llamador real. Consulta [Simulaciones](SECURITY.md#simulaciones).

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

Desde la versión v1.3.0, la regla también cubre los endpoints sin parámetros de ruta que reciben un parámetro de query o un campo de primer nivel del cuerpo cuyo nombre parece un identificador, como `customer_id` en `GET /orders?customer_id=7`. Una comprobación cuyos resultados se descartan, como en `_ = s.authz.Check(ctx, id)`, no cuenta como lectura del llamador.

## Respuestas

| Estado | Código | Cuándo | `WWW-Authenticate` |
|---|---|---|---|
| 401 | `invalid_api_key` | La clave de API falta, es incorrecta, está vencida o fue revocada. | `ApiKey header="X-API-Key"`, más `Bearer` en los endpoints que también aceptan tokens |
| 401 | `invalid_token` | No hay token, o el token no pasa la verificación. También cuando la solicitud no envía ninguna credencial a un endpoint `apikey bearer` de un servicio con verificador de tokens. | `Bearer`, o `Bearer error="invalid_token"` cuando se envió un token, más `ApiKey header="X-API-Key"` en los endpoints que también aceptan claves |
| 403 | `insufficient_scope` | A un token válido, o a una clave de API con nombre y alcances, le falta un alcance requerido. | `Bearer error="insufficient_scope", scope="…"` en los endpoints que aceptan tokens. Ningún encabezado en los endpoints `apikey`. |
| 503 | `auth_unavailable` | No se pueden cargar las claves del proveedor, el endpoint de introspección no puede verificar el token, o el verificador no respondió a tiempo. | — (con `Retry-After: 5`) |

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
| AWS Cognito | `https://cognito-idp.<region>.amazonaws.com/<pool>` | Los tokens de acceso llevan `client_id` en lugar de `aud`. Define `OIDC_AUDIENCE_CLAIM=client_id` y lista los ID de los clientes de aplicación en `OIDC_AUDIENCE`. |

Los tokens de acceso opacos, que no son JWT, requieren introspección de tokens. Define `OIDC_INTROSPECTION_URL` cuando el proveedor tiene un endpoint de introspección (consulta [Tokens opacos: introspección](#tokens-opacos-introspección)).

Los llamadores de máquina a máquina obtienen tokens del mismo proveedor con el grant client credentials de OAuth 2.0. Por eso, `bearer` por sí solo cubre tanto servicios como usuarios. Un servicio Dovela obtiene un token así con `oidcdovela.NewTokenSource`, como describe la sección siguiente.

## Tokens para las llamadas del propio servicio

Un servicio que llama a una operación `bearer` necesita un token propio. Un caso típico es un consumidor que convierte mensajes en llamadas (consulta [Transportes](TRANSPORTS.md#consumir)). `oidcdovela.NewTokenSource` obtiene el token del proveedor con el grant client credentials de OAuth 2.0. Conserva el token y pide uno nuevo poco antes de que el token venza.

```go
type Config struct {
	dovela.Settings
	Auth   oidcdovela.Settings
	Client oidcdovela.ClientSettings // OIDC_CLIENT_*: el cliente propio del servicio
}

func (c *Config) Start(svc *dovela.Service) (*dovela.Server, error) {
	tokens, err := oidcdovela.NewTokenSource(c.Auth, c.Client, oidcdovela.WithLogger(svc.Logger))
	if err != nil {
		return nil, err
	}
	consumer, err := messaging.NewConsumer(broker, "billing", []messaging.Route{
		{Topic: "orders.paid", Operation: "invoices.create", Credentials: tokens.Credentials},
	})
	if err != nil {
		return nil, err
	}
	svc.Use(dovela.WithTransport(consumer))
	return dovelagen.New(dovelagen.Deps{}, svc.Options()...)
}
```

```sh
OIDC_CLIENT_ID=billing-service
OIDC_CLIENT_SECRET_FILE=/run/secrets/oidc_client_secret
OIDC_CLIENT_SCOPES=invoices:write
```

`ClientSettings` no forma parte de `oidcdovela.Settings`. Agrega el campo para leer `OIDC_CLIENT_*`; sin él, estas variables no se leen. Muchas aplicaciones ya usan los nombres `OIDC_CLIENT_ID` y `OIDC_CLIENT_SECRET` en su propio código, y a esas aplicaciones no les cambia nada.

| Variable | Valor por defecto | |
|---|---|---|
| `OIDC_CLIENT_ID` | — | El cliente del servicio en el proveedor. Al definirla se activa la fuente de tokens. Como máximo 255 bytes. |
| `OIDC_CLIENT_SECRET` | — | **Obligatoria** con el ID del cliente. Se envía con `client_secret_basic`. Para leerla de un archivo, usa `OIDC_CLIENT_SECRET_FILE`. |
| `OIDC_TOKEN_URL` | del descubrimiento | El endpoint de tokens. Cuando está vacía, el endpoint sale del documento de descubrimiento de `OIDC_ISSUER`. En producción, debe usar `https`. |
| `OIDC_CLIENT_SCOPES` | — | Los alcances que se piden, separados por comas o espacios. Como máximo 32 nombres. |
| `OIDC_CLIENT_AUDIENCE` | — | Se envía como el parámetro `audience`. Auth0 y otros proveedores lo necesitan para emitir un token para una API. Como máximo 255 bytes. |

`NewTokenSource(settings, client, options...)` toma el emisor, `OIDC_HTTP_TIMEOUT` y `OIDC_CA_FILE` de `oidcdovela.Settings`. Esa configuración puede estar vacía cuando `OIDC_TOKEN_URL` está definida. Por eso, un servicio que solo llama a otros no necesita `OIDC_ISSUER` ni `OIDC_AUDIENCE`. Las opciones son `WithHTTPClient` y `WithLogger`. `NewTokenSource` no se conecta con el proveedor. Devuelve un error cuando el cliente no está configurado o su configuración es incorrecta, para que el servicio no arranque. `oidcdovela.Setup` no crea una fuente de tokens.

`tokens.Token(ctx)` devuelve el token. `tokens.Credentials(ctx)` devuelve el encabezado `Authorization: Bearer <token>`, y tiene el tipo de `messaging.Route.Credentials`. Para otras llamadas, como tus propias solicitudes HTTP, usa `Token`.

- **Reutilización.** El token se reutiliza hasta 30 segundos antes de que venza, o hasta el último quinto de su vida si eso es más corto. Nunca se reutiliza durante más de una hora. La vida del token es el `expires_in` de la respuesta. Sin él, la vida sale del `exp` del token cuando el token es un JWT, y es de 60 segundos en los demás casos.
- **Una solicitud a la vez.** Las llamadas que necesitan un token nuevo al mismo tiempo comparten una sola solicitud al proveedor. Cada llamada espera hasta que termina su propio contexto.
- **Cuando el proveedor falla.** Si al token anterior todavía le quedan más de cinco segundos, se devuelve ese token. En caso contrario, la llamada devuelve un error como `oidcdovela: token endpoint: 400 Bad Request invalid_client`. Después, no se vuelve a preguntar al endpoint durante un segundo. En una ruta, este error deja el mensaje para otro intento, y el mensaje no se mueve a los mensajes muertos. Los fallos se registran en `WARN` como máximo una vez por minuto.
- **La respuesta.** El token debe ser un token bearer (`token_type`) de 8 KiB como máximo, y debe seguir la sintaxis de un encabezado `Authorization`. Su duración debe ser de un segundo como mínimo. Cualquier otra respuesta es un error.
- **El secreto.** El secreto se envía solo al endpoint de tokens, y las redirecciones no se siguen. Un endpoint leído del descubrimiento debe usar `https`, salvo que el propio emisor use `http`. Los errores y los logs nunca contienen el secreto ni un token. De un rechazo del endpoint, un error muestra solo el estado HTTP y el código `error`. El código se omite cuando no tiene la forma de un código (letras, dígitos, `_`, `.` y `-`, 64 bytes como máximo) o cuando repite una parte del secreto. `error_description` y el valor de `token_type` nunca se muestran. Por eso, un endpoint que repite lo que recibió no puede poner el secreto en tus logs. El archivo del secreto se lee una sola vez, al arrancar.

No se admite la autenticación del cliente con un JWT de clave privada ni con TLS mutuo. Tampoco se admite el parámetro `resource` de RFC 8707. Para esos casos, obtén el token en tu propio código y pasa tu función a `Route.Credentials`.

## Tu propio verificador

`oidcdovela` es una implementación de `dovela.TokenVerifier`:

```go
type TokenVerifier func(ctx context.Context, token string) (dovela.Principal, error)
```

Puedes registrar cualquier otra implementación con `dovela.WithBearer(v)`. Algunos ejemplos son una clave estática, un servicio interno de sesiones o un verificador con una configuración distinta para cada emisor. Para elegir la respuesta, devuelve `dovela.ErrAuthUnavailable` u otro `*fault.Error` que no sea `unauthenticated`. Cualquier otro error se convierte en `401 invalid_token`, y su texto se escribe en el log de acceso. Por eso, el texto del error no debe contener el token. Dovela asigna `bearer` a `Scheme` y comprueba los alcances. El verificador solo los informa.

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
- **`X-Requested-With`** es obligatoria. Obliga a una solicitud preflight en otros orígenes, y Dovela rechaza la solicitud preflight salvo que el origen esté en `HTTP_CORS_ORIGINS`. Nunca listes `*` allí para una API así. Esta cabecera obligatoria es lo que protege el endpoint de una página de otro sitio. Sin ella, `dovela check` advierte sobre un endpoint `POST` público que lee una cookie y no recibe cuerpo (DOV705).
- **`Sec-Fetch-Site`** es opcional, porque los clientes que no son navegadores no la envían. Cuando se envía, solo pasa `same-origin`. Los navegadores nunca dejan que una página la fije. Un campo opcional es una comprobación adicional. Por sí sola, `Sec-Fetch-Site` protege el endpoint solo cuando es obligatoria y está limitada a `same-origin` y `none`.
- **`Set-Cookie`** sale de `dovela.Response`, documentada con `//dovela:header Set-Cookie`. Todas las respuestas ya tienen `Cache-Control: no-store`.
- **`//dovela:noidempotency`.** Una respuesta repetida nunca lleva `Set-Cookie`. El cliente conservaría un token de renovación que el servidor ya rotó, y la siguiente renovación parecería una reutilización. Todo endpoint que fija una cookie en una respuesta a un `POST` o un `PATCH` tiene este riesgo, así que márcalos todos. Cuando `http.idempotency` está activado en `dovela.json`, `dovela check` advierte sobre los que no están marcados (DOV704).
- **`//dovela:nosimulate`.** Una simulación rotaría y revocaría tokens reales si el almacén no es la base de datos simulada.
- **Límite de solicitudes.** La renovación es anónima, así que da al endpoint su propio límite por dirección, como `//dovela:ratelimit 30/m` ([Límite de solicitudes](RESILIENCE.md#límite-de-solicitudes)). Haz lo mismo en el endpoint de inicio de sesión, con un valor menor como `5/m`. Un límite en el proxy, por dirección y por path, sigue siendo útil.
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
- La audiencia se comprueba siempre: `aud`, o el claim que definas en `OIDC_AUDIENCE_CLAIM`. Se rechaza un token emitido para otra aplicación del mismo proveedor. Esto también se aplica a los tokens verificados por introspección.
- Con `OIDC_EXTRA_ISSUERS`, cada emisor de la lista puede otorgar todos los alcances; lista solo proveedores en los que confías tanto como en el primero. Un token se verifica solo con las claves del emisor que nombra. Nunca se contacta a un emisor que no está en la lista.
- Con la introspección, un token se envía solo a `OIDC_INTROSPECTION_URL`, nunca después de una redirección. Un token que tiene la forma de un JWT nunca se envía. Un token revocado puede seguir funcionando durante `OIDC_INTROSPECTION_CACHE`, y la capacidad del proveedor pasa a formar parte de la disponibilidad de la API. Los tokens inválidos no pueden ocupar las solicitudes reservadas a los tokens en uso, pero pueden agotar las solicitudes que el proveedor le permite al servicio (consulta [Tokens opacos: introspección](#tokens-opacos-introspección)).
- El secreto del cliente de la fuente de tokens se envía solo al endpoint de tokens, nunca después de una redirección. Sus errores y sus logs nunca contienen el secreto ni un token. De la respuesta del endpoint muestran solo el estado y un código de error que no repite ninguna parte del secreto.
- Los algoritmos HMAC se rechazan, así que una clave pública no puede usarse como secreto compartido ("algorithm confusion"). Las claves publicadas como privadas se usan solo como claves públicas.
- Las respuestas del proveedor se limitan a 1 MiB, y las respuestas de introspección a 64 KiB.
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
