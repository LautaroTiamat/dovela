# Modelo de amenazas

[English](../THREAT_MODEL.md) · **Español**

Este documento describe qué protege Dovela, contra qué atacantes lo protege y dónde termina su protección. Está dirigido a las personas que despliegan servicios construidos con él, revisan su seguridad o modifican el framework. [SECURITY.md](SECURITY.md) describe los controles en sí. Este documento explica por qué existen esos controles y qué responsabilidades siguen a cargo de la aplicación.

El documento cubre el framework, sus integraciones en `contrib/`, el código que genera y la forma en que se publica. Se revisa con cada versión menor. También se revisa cada vez que un cambio agrega un punto de entrada, una credencial o una frontera de confianza.

## Visión general del sistema

Un servicio Dovela es un único binario de Go. Las solicitudes pueden llegarle por hasta cuatro puntos de entrada. Todos los puntos de entrada llevan a la misma cadena de comprobaciones, que se ejecuta antes de cualquier operación:

```
                       ┌──────────────────────────────── Servicio Dovela ───────────────────────────────┐
 Clientes API ── HTTP ─┤                                                                                │
 Clientes gRPC ─ gRPC ─┤  transporte → límites → autenticación → validación → handler → base de datos   │
 Broker ── mensajes ───┤                                                                                │
 Lectores docs ─ HTTPS ┤  /_dovela: inicio de sesión → sesión → CSRF → Enviar (misma cadena) / Simular  │
                       └────────────────────────────────────────────────────────────────────────────────┘
                              │                      │                         │
                     proveedor de identidad    Redis / Valkey          base de datos
                       (OIDC, opcional)       (límites compartidos,     (outbox, datos)
                                                streams, opcional)
```

### Activos

| Activo | Por qué importa |
|---|---|
| Datos de la aplicación en la base de datos | Es el objetivo principal. Se debe proteger su confidencialidad y la integridad de los registros de los usuarios. |
| Claves de API, clave de acceso de la documentación, secreto de cliente OIDC, claves de firma de mensajes, credenciales de la base de datos y de Redis | Cada uno de estos elementos da acceso a una parte de los activos anteriores. |
| Tokens bearer de los usuarios finales | Un token puede actuar como su usuario hasta que vence. |
| El contrato de la API (rutas, esquemas, detalles internos que muestra la documentación) | Ayuda a un atacante a encontrar endpoints débiles. |
| Disponibilidad del servicio | Todos los límites contra el abuso existen para protegerla. |
| Integridad del propio Dovela (módulos, el comando `dovela`, código generado) | Una versión publicada comprometida compromete todos los servicios construidos con ella. |
| Logs, registros de auditoría, trazas y métricas | Contienen metadatos de las solicitudes. No deben contener secretos. |

### Actores

| Actor | Capacidad que se supone |
|---|---|
| Cliente anónimo de Internet | Puede enviar cualquier secuencia de bytes a cualquier puerto expuesto, desde muchas direcciones y a gran velocidad. |
| Llamador autenticado | Tiene una clave de API o un token bearer válidos. Intenta llegar a datos u operaciones que esa credencial no permite. |
| Lector de la documentación | Inició sesión en `/_dovela` con la clave de acceso o con SSO. Puede ser curioso, descuidado o estar comprometido. |
| Atacante entre sitios | Controla una página web que visita un lector de la documentación o un usuario de la API. |
| Atacante de red | Puede observar o modificar el tráfico entre el cliente, el servicio, el proxy y sus servicios de respaldo, salvo que TLS lo impida. |
| Dependencia o broker comprometidos | Puede escribir datos arbitrarios en lugares que el servicio lee, como un stream, una clave de Redis o un módulo. |
| Colaborador malicioso | Propone cambios a Dovela o manipula su build. |

Algunos atacantes quedan fuera de alcance. Entre ellos están un atacante que puede ejecutar código en el host, que tiene las propias credenciales del servicio o que tiene acceso de administrador a la base de datos, al proveedor de identidad o a la cuenta en la nube. El framework no puede defender un proceso de su propio sistema operativo.

## Fronteras de confianza y amenazas

Las amenazas se agrupan por frontera de confianza. Cada amenaza se clasifica con STRIDE: **S**poofing (suplantación), **T**ampering (manipulación), **R**epudiation (repudio), **I**nformation disclosure (revelación de información), **D**enial of service (denegación de servicio) y **E**levation of privilege (elevación de privilegios). Cada entrada lista los controles que ofrece Dovela y el riesgo residual que queda a cargo del operador o de la aplicación.

### 1. Red → servidor HTTP

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Escuchar o modificar el tráfico | T, I | TLS nativo (`HTTP_TLS_CERT_FILE`, `HTTP_TLS_KEY_FILE`) con TLS 1.2+ y suites de cifrado modernas. Los certificados se recargan cuando cambian los archivos. HSTS se envía en las conexiones TLS y detrás de un proxy que informa HTTPS. En producción, se registra una advertencia cuando no hay TLS ni un proxy de confianza configurado. | Cuando TLS termina en un proxy, el operador es responsable de la conexión entre el proxy y el servicio. |
| Slowloris, cabeceras o cuerpos enormes, avalanchas de conexiones | D | Tiempos máximos para cada fase de una solicitud. Límites al tamaño de las cabeceras y los cuerpos. `HTTP_MAX_CONNECTIONS` limita las conexiones abiertas. Al llegar a ese límite, una conexión inactiva, o una conexión que sigue enviando sus cabeceras después de un segundo, cede su lugar a un cliente nuevo. Límites conservadores de HTTP/2 para los streams concurrentes. Límites de solicitudes por dirección IP y por llamador. El límite por IP se aplica por `/64` en IPv6 e incluye las solicitudes preflight de CORS. Su tabla guarda como máximo 100.000 clientes, y un cliente nuevo reemplaza al usado menos recientemente entre unos pocos clientes elegidos al azar. Descarte de carga con `HTTP_MAX_IN_FLIGHT`. | Los ataques volumétricos requieren protección a nivel de red, como una CDN o un balanceador de carga. |
| Muchos cuerpos grandes a la vez, o conexiones que llenan sus búferes, hasta que el kernel termina el proceso por falta de memoria | D | La protección de memoria, que está activa por defecto cuando hay un límite de contenedor o `MEMORY_LIMIT`. El runtime de Go, las conexiones, sus búferes en el sistema operativo y los cuerpos que se leen al mismo tiempo reciben cada uno una parte del límite. Los cuerpos ocupan memoria a medida que llegan. Cuando no hay espacio, esperan o reciben `503`. Mientras la memoria está casi agotada, las solicitudes nuevas reciben `503` antes de que se lea nada de su contenido, y sus conexiones se cierran. | Sin un límite de memoria, solo se aplican los valores definidos a mano. La memoria que un handler usa por su cuenta, como respuestas grandes o cachés propias, solo se limita rechazando solicitudes nuevas. |
| Streams de eventos que se mantienen abiertos para agotar la memoria o las conexiones, o que se leen lentamente | D | `HTTP_MAX_STREAMS` y `HTTP_MAX_STREAMS_PER_CLIENT`. Una duración máxima para cada stream. Un cliente que no lee durante 15 s se desconecta. Los datos que esperan a un cliente se limitan a 64 KiB. Los eventos de un hub se guardan una sola vez para todos los clientes. | El límite de cada cliente se aplica por réplica. Los usuarios detrás de una misma dirección lo comparten. |
| Una página de otro sitio abre un WebSocket en nombre de un usuario (secuestro de WebSocket entre sitios), porque CORS no se aplica a los WebSockets | S, E | Ninguna cookie autentica la API, así que la página necesitaría la credencial misma. El `Origin` debe ser el mismo host o uno de `HTTP_CORS_ORIGINS`. Esta comprobación se ejecuta antes de la autenticación. | Los clientes que no son navegadores pueden enviar cualquier `Origin`, o ninguno. |
| Un cliente de WebSocket que satura el servidor, envía mensajes muy grandes, se detiene en medio de un mensaje o nunca responde | D | Se aplican los límites de los streams. `WS_MAX_MESSAGE_BYTES` limita el tamaño de los mensajes. El servidor atiende un mensaje a la vez, al ritmo de `WS_MESSAGE_RPS`, y no lee más mientras tanto. Cada mensaje ocupa un lugar de `HTTP_MAX_IN_FLIGHT`. Los pings desconectan a los clientes que dejan de responder. El cierre de una conexión también tiene un tiempo máximo. | Los límites se aplican por conexión, y un cliente puede abrir hasta `HTTP_MAX_STREAMS_PER_CLIENT` conexiones. |
| Un stream de eventos que sigue abierto después de que el llamador pierde el acceso | E, I | Las credenciales se vuelven a comprobar cada 30 s. `HTTP_STREAM_MAX_DURATION` obliga a hacer una solicitud nueva, que vuelve a ejecutar las comprobaciones del handler. | El acceso que se retira en los datos propios de la aplicación sigue vigente hasta esa solicitud nueva. La aplicación decide qué temas puede seguir un llamador. |
| Falsear la dirección del cliente para evitar los límites | S | `X-Forwarded-For` se usa solo cuando viene de `HTTP_TRUSTED_PROXIES`. En producción, se rechazan los rangos más amplios que `/8` (IPv4) o `/16` (IPv6). | Un proxy de confianza que reenvía sin cambios las cabeceras definidas por el cliente. |
| Ataques a la cabecera Host, DNS rebinding | S, T | `HTTP_ALLOWED_HOSTS` responde `421` a los hosts desconocidos. | Este ajuste está desactivado por defecto. Los servicios que construyen URL a partir de `Host` deberían activarlo. |
| Request smuggling y confusión del parser | T | El parser HTTP de Go rechaza los delimitadores de mensaje ambiguos. Se rechaza un `Content-Encoding` de solicitud distinto de identity (`415`). Los cuerpos JSON se analizan de forma estricta (ver más abajo). | |

### 2. Solicitud → operación (autenticación, autorización, entrada)

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Llamar a un endpoint sin credenciales | S, E | Todo endpoint exige una clave de API, salvo que esté marcado de otra forma. `dovela.New` se niega a arrancar cuando falta un verificador necesario. | Un endpoint marcado deliberadamente con `//dovela:security none`. |
| Adivinar o robar claves de API | S | Las claves tienen 24+ caracteres. Se guardan como resúmenes SHA-256, se comparan en tiempo constante y nunca se registran. Las claves con nombre (`API_KEYS_NAMED`) tienen un nombre, y pueden tener alcances y una fecha de vencimiento. Así, una clave filtrada tiene derechos limitados y se puede atribuir a su dueño. Se rechazan las claves con nombre fáciles de adivinar. En `API_KEYS`, esas claves solo producen una advertencia. Una clave filtrada se puede quitar sin reiniciar (`API_KEYS_RELOAD` con archivos de claves). También se puede revocar por nombre en todas las réplicas dentro de `REDIS_APIKEY_REFRESH` (`REDIS_APIKEY_REVOCATION`). Una clave revocada recibe la misma respuesta que una clave desconocida. | Claves guardadas fuera de un gestor de secretos. Una clave revocada sigue funcionando durante hasta un intervalo de actualización. También sigue funcionando en una réplica que no leyó la lista de revocaciones desde que arrancó, porque el almacén estaba caído (falla en abierto). Las claves de `API_KEYS` no se pueden revocar por nombre. Cualquiera que pueda escribir el conjunto de revocaciones puede bloquear las claves con nombre. |
| Tokens bearer falsificados o reutilizados | S | `oidcdovela` acepta solo firmas asimétricas y siempre comprueba `iss`, `aud` y `exp`. Limita la frecuencia con la que se descargan las claves. El verificador tiene un tiempo máximo. | Vidas útiles largas de los tokens, definidas en el proveedor. |
| Usar una credencial válida más allá de sus derechos | E | Alcances por operación (`//dovela:scope`). Se aplican a los tokens y a las claves de API con nombre que listan alcances. | Alcances demasiado amplios. |
| Leer o modificar el registro de otro usuario (BOLA/IDOR) | E, I | El analizador muestra la advertencia DOV700 para los endpoints que aceptan tokens bearer y tienen parámetros de ruta cuando ningún código alcanzable desde el handler lee la identidad del llamador. El patrón documentado es cargar el registro por id **y** propietario, y responder `404` si no se encuentra. Los endpoints que puede usar cualquier llamador se marcan con `//dovela:shared`. | El framework no puede conocer las reglas de propiedad. La aplicación debe hacer esta comprobación. |
| Asignación masiva, confusión de tipos, entrada de tamaño excesivo | T, E | El enlazado generado convierte cada parámetro a su tipo declarado y lo valida. Se rechazan los campos JSON desconocidos y los datos sobrantes al final. | |
| Diferencias entre parsers JSON (`{"role":"user","Role":"admin"}`) | T, E | Las claves duplicadas y el UTF-8 inválido se rechazan antes de decodificar. Por defecto, las claves que solo difieren en mayúsculas y minúsculas también cuentan como duplicadas. | Otros servicios que vuelven a analizar el mismo cuerpo con otras reglas. |
| Inyección SQL | T, I, E | Las integraciones de base de datos usan marcadores de posición. El analizador muestra una advertencia (DOV701) cuando el texto SQL se construye con formateo o concatenación. | El SQL en bruto marcado con `//dovela:trustedsql` debe construirse de verdad a partir de una lista permitida. |
| Efectos secundarios duplicados por reintentos | T | Soporte de `Idempotency-Key` (`HTTP_IDEMPOTENCY`). Cada clave se ejecuta una vez por llamador, y los llamadores anónimos se identifican por su dirección de cliente. Las solicitudes repetidas reciben la respuesta guardada. Reutilizar una clave para una solicitud distinta se rechaza con `422 idempotency_key_reused`. El almacén en memoria nunca olvida una solicitud en curso. Olvida primero las respuestas del llamador que más guarda. No guarda ninguna respuesta de error de más de 64 KiB. Así, un llamador no puede desplazar las respuestas de los demás llamadores. | Esta función está desactivada por defecto. Los efectos secundarios fuera de la base de datos siguen necesitando su propia idempotencia. El almacén en memoria tiene un tamaño limitado, así que llamadores desde muchas direcciones al mismo tiempo aún pueden desplazar respuestas antiguas. En ese caso, usa `contrib/redisdovela` dimensionado para el tráfico. |

### 3. Operación → respuesta, logs y telemetría

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Revelar detalles internos en los errores | I | Documentos de problema con códigos estables. Los errores inesperados y los panics se convierten en un `500` genérico. El texto de los errores de base de datos se oculta. La causa de un fault (`Wrap`) se registra en el log y nunca se envía. | Las [extensiones](CONVENTIONS.md#extensiones-de-error) y los detalles de los errores son un canal que controla la aplicación, y llegan al cliente tal cual. Nunca pongas en ellos `err.Error()` ni el texto de un driver. |
| Devolver secretos en las respuestas | I | El analizador muestra la advertencia DOV702 para los campos de respuesta cuyo nombre parece una credencial (`password`, `token`, `secret`, `api_key`…). | Secretos guardados con nombres que no parecen secretos. |
| Secretos en los logs | I | Dovela nunca registra claves ni tokens. El analizador muestra una advertencia (DOV703) cuando se registran valores cuyo nombre parece una credencial. Las trazas nunca exportan argumentos ni filas SQL. | Logs de la aplicación que escriben objetos completos. |
| Negar una acción, o no detectar un abuso | R | El registro de auditoría (`AUDIT_LOG`) escribe un registro por cada escritura y por cada `401`/`403`. Cada registro contiene el llamador, la operación, el estado, el ID de la solicitud y la dirección del cliente, y nunca cuerpos ni credenciales. También se registran las acciones en la documentación. Un destino configurable puede enviar los registros a un almacén a prueba de manipulaciones. | Cualquiera que controle el host puede borrar los registros guardados en ese host. Envía los registros a otro lugar. Con `AUDIT_USER_AGENT`, los registros contienen un valor que elige el cliente. Se limpia y se corta a 512 bytes, pero nunca prueba nada. |
| Guardar en caché respuestas privadas | I | Toda respuesta de la API incluye `Cache-Control: no-store` y otras cabeceras de seguridad. | |

### 4. Interfaz de documentación (`/_dovela`)

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Ataques de fuerza bruta contra la clave de acceso | S | La clave tiene 32+ caracteres y su resumen se compara en tiempo constante. Los intentos se limitan a 10 cada 15 minutos por cliente. Un cliente es una dirección IPv4 o un `/56` de IPv6. Después de 1.000 intentos de todos los clientes, cada cliente queda limitado a un intento cada 15 minutos. Es un estado de presión, no un bloqueo, así que la clave correcta sigue entrando. Con un almacén compartido de la documentación (`REDIS_DOCS_STATE`), todas las réplicas cuentan los intentos juntas. | Sin un almacén compartido de la documentación, cada réplica cuenta sus propios fallos, así que N réplicas permiten N veces el límite. Bajo presión, un atacante con muchas direcciones sigue teniendo un intento por dirección. |
| Dejar fuera a los lectores, saturar el almacén de la documentación | D | Bajo presión, el inicio de sesión limita a cada cliente por separado en lugar de bloquear a todos. Cada cliente puede iniciar como máximo 20 inicios de sesión único cada 15 minutos. `NewMemoryDocsStore` mantiene una cuota para cada tipo de clave, así que los inicios de sesión en curso nunca desalojan sesiones ni contadores. | Cuando la cuota de inicios de sesión en curso está llena, los inicios de sesión único nuevos reciben `503` durante hasta 10 minutos. La cantidad de claves de Redis depende de cuántos clientes controla un atacante. Dimensiona Redis en consecuencia y monitoréalo. |
| Una clave compartida sin trazabilidad | R, E | Cada lector inicia sesión con SSO mediante OpenID Connect (`oidcdovela`), con el flujo Authorization Code con PKCE, state y nonce. Los roles deciden quién puede usar **Enviar** o **Simular**, y el servidor los aplica. Cada acción en la documentación va al registro de auditoría. | Cuando solo se usa la clave compartida, no se puede distinguir a los lectores. |
| Cualquier cuenta del proveedor de identidad se convierte en lector de la documentación | S, E | `DOCS_READ_ROLES` es obligatoria con SSO. Solo los lectores que tienen uno de los roles obtienen una sesión. Los demás lectores se rechazan y se registran (`no_read_role`). `*` admite cualquier cuenta, y solo cuando se define a propósito. | Con `DOCS_READ_ROLES=*`, cualquier cuenta del proveedor puede leer la documentación. Sin `DOCS_SEND_ROLES` y `DOCS_SIMULATE_ROLES`, esas cuentas también pueden enviar y simular. |
| CSRF, clickjacking, XSS | S, T, E | Todo cambio de estado exige un token CSRF y supera comprobaciones de mismo origen. Una CSP estricta prohíbe el código en línea. Se define `frame-ancestors 'none'`. Los datos se escriben con `textContent`. | |
| Robo de sesión | S | Las sesiones usan tokens aleatorios de 256 bits guardados como resúmenes, en memoria o en el almacén compartido de la documentación. El almacén compartido no guarda el token de la sesión ni el token CSRF. Las cookies son `HttpOnly` y `Secure`, y usan el prefijo `__Host-` sobre HTTPS. Las sesiones tienen un vencimiento por inactividad y un vencimiento absoluto. Cerrar sesión termina la sesión en todas las réplicas. | Con un almacén compartido de la documentación, cualquiera que pueda escribir sus claves puede abrir una sesión. Limita la cuenta de Redis a sus prefijos. |
| Redirecciones abiertas después de iniciar sesión | S | Los destinos de vuelta se limitan a rutas dentro de la documentación. | |
| Lectores de la documentación que ven el contenido de los mensajes o borran mensajes muertos | I, T, R | La página existe solo con `WithDeadLetters`. `DOCS_DEAD_LETTER_ROLES` la limita a los lectores de inicio de sesión único que tienen un rol, y el servidor lo aplica. La página muestra solo los temas configurados y lista 25 mensajes muertos a la vez. Cada acción maneja como máximo 50 de ellos. Cada intento se registra en el registro de auditoría con el tema y los ID. | Sin `DOCS_DEAD_LETTER_ROLES`, cualquier lector de la documentación puede usar la página. Una advertencia lo indica al arrancar en producción y con inicio de sesión único. Un descarte no se puede deshacer. |
| Mensajes preparados para agotar o engañar a la página de mensajes muertos | D, S | Cada parte de un mensaje se limita antes de mostrarse: 8 KiB de contenido, 1 KiB por campo, 50 cabeceras y sangría solo hasta 32 niveles. Cada parte también se escapa. Los formularios se limitan a 8 KiB. El resultado que se muestra después de una acción está firmado para la sesión. | Una página lee hasta 26 mensajes completos del broker. Limita el tamaño de los mensajes en los productores. |
| Lectores de la documentación que inician o detienen tareas programadas | D, T, I, R | La página existe solo con `WithTasks`. `DOCS_TASK_ROLES` la limita a los lectores de inicio de sesión único que tienen un rol, y el servidor lo aplica. La página ofrece solo las tareas definidas en el código y no acepta ninguna entrada del lector. Una tarea nunca se superpone consigo misma, sin importar cuántas veces se pida. Cada intento se registra en el registro de auditoría con la tarea. | Sin `DOCS_TASK_ROLES`, cualquier lector de la documentación puede usar la página. Una advertencia lo indica al arrancar en producción y con inicio de sesión único. La página muestra los errores que devuelven las tareas (hasta 500 caracteres), así que deja fuera de ellos los secretos y los datos personales. Una tarea pausada sigue pausada hasta que se reanuda. Configura una alerta sobre `dovela.schedule.last_success_age`. |
| Simulaciones que modifican datos reales | T | Las simulaciones se ofrecen solo cuando todo acceso a la base de datos se ejecuta en la transacción de la solicitud, que siempre se revierte. Se rechazan en producción. Una protección en tiempo de ejecución en los manejadores de base de datos comprueba las sentencias que llevan el contexto de la solicitud. | Los efectos secundarios fuera de la base de datos, como el correo electrónico y los pagos. Las sentencias ejecutadas sin el contexto de la solicitud, como las goroutines, `context.Background()` y las llamadas de GORM sin `WithContext`, que la protección no puede ver. Marca esos endpoints con `//dovela:nosimulate`. |
| Valores reales en las trazas de las solicitudes enviadas | I | Las trazas de **Enviar** muestran las sentencias sin argumentos ni filas. Muestran los errores por tipo, código o tipo de Go, y nunca muestran su texto. | Las trazas de simulación muestran los valores y los errores completos. Esto es así por diseño. |
| La documentación expone el contrato | I | La documentación está desactivada en producción, salvo que se defina `DOCS_ENABLED=true`. Está activa por defecto en los demás entornos. Se exige una clave de acceso o inicio de sesión único. Producción rechaza las cookies inseguras. | Cuando la documentación está activada, revela la API a todos sus lectores. |

### 5. Mensajería y gRPC

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Mensajes falsificados o alterados en el broker o en la tabla del outbox | S, T | Firmas HMAC-SHA256 opcionales (`MESSAGING_SIGNING_KEYS`). La firma se crea cuando el outbox guarda el mensaje. Cubre el ID, el tema, la clave, las cabeceras y el contenido del mensaje, además de la hora de la firma. También incluye un identificador de clave para la rotación. Los consumidores envían directamente a los mensajes muertos los mensajes sin firma, alterados, con una clave desconocida o demasiado antiguos. Los mensajes nunca llevan credenciales. Cada ruta de consumidor agrega las credenciales con las que se configuró. | Sin claves de firma, cualquiera que pueda escribir en un stream o en la tabla del outbox puede iniciar las operaciones que se enrutan desde él. Un mensaje repetido dentro de la ventana de antigüedad se absorbe solo cuando el consumidor tiene un inbox configurado. |
| Mensajes envenenados | D | Los mensajes inválidos van de inmediato a los mensajes muertos. Los demás mensajes van allí después de una cantidad limitada de intentos. Esto también se aplica cuando hacen entrar en panic al handler o hacen caer el proceso. Un tema lleno de fallos no retrasa los reintentos de los demás temas. | Los mensajes muertos conservan el contenido. Protégelos de la misma forma que los streams. |
| Agotar los recursos de gRPC antes de la autenticación | D | Límites al tamaño y a la cantidad de elementos de los mensajes antes de decodificar. La decodificación concurrente se limita con un presupuesto de memoria (`GRPC_DECODE_MEMORY_BYTES`). Los panics del decodificador se recuperan. | |
| gRPC sin TLS, listado del contrato | I | TLS es obligatorio en producción, salvo que lo termine un proxy. La reflexión está desactivada fuera de desarrollo. Se limita al contrato y a los archivos `.proto` públicos (tipos conocidos, salud, reflexión), incluidas las extensiones. | |

### 6. Servicios de respaldo (base de datos, Redis, proveedor de identidad)

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Conexiones a la base de datos sin cifrar o sin verificar | I, T | En producción, se rechazan las conexiones sin cifrar o sin verificar a SQL Server, PostgreSQL y MySQL. | |
| Conexiones sin cifrar a Redis o a los brokers | I, T | Producción exige `rediss://` con credenciales para Redis, `amqps://` con una cuenta distinta de `guest` para RabbitMQ y `KAFKA_TLS` para Kafka. La excepción es cuando `REDIS_PLAINTEXT`, `RABBITMQ_PLAINTEXT` o `KAFKA_PLAINTEXT` indica que al servidor se llega solo por una red privada. | Una red privada que es menos privada de lo que se supone. |
| Cuentas de servicio con demasiados privilegios | E | Los proyectos generados usan una cuenta aparte para las migraciones. Las ACL de Redis están documentadas. | El operador define los derechos de cada cuenta. |
| El proveedor de identidad redirige a HTTP sin cifrar | S | `oidcdovela` rechaza una redirección de HTTPS a otro esquema. Vuelve a leer las claves y el documento de descubrimiento cada hora. | Un proveedor comprometido queda fuera de alcance. |

### 7. Cadena de suministro

| Amenaza | STRIDE | Controles | Riesgo residual |
|---|---|---|---|
| Versiones de módulos manipuladas | T | La base de datos de sumas de verificación de Go fija cada versión publicada. Las etiquetas están protegidas y nunca se mueven. | |
| Binarios publicados manipulados | T | Los builds son reproducibles. La procedencia de build SLSA y las attestations del SBOM se firman con Sigstore. Las descargas se pueden verificar con `gh attestation verify`. | Usuarios que no verifican sus descargas. |
| Etiquetas de versión falsificadas | S | Las etiquetas están firmadas. Un ruleset de etiquetas bloquea las modificaciones y los borrados. | |
| Dependencias vulnerables o maliciosas | T, E | Las dependencias se mantienen al mínimo. CI ejecuta `govulncheck` y CodeQL. Dependabot actualiza las actions y los módulos. Las actions están fijadas a un commit. Los tokens de workflow tienen solo los privilegios que necesitan. OpenSSF Scorecard se ejecuta sobre el repositorio. | Una dependencia que se compromete antes de que alguien lo detecte. |
| Errores de seguridad de memoria y de parsers | D, E | El framework está escrito en Go puro, y el código generado no usa `unsafe`. Cada parser tiene pruebas de fuzzing, que se ejecutan en cada pull request y cada semana con ClusterFuzzLite. | |

## Supuestos

- El operador guarda las credenciales en un gestor de secretos o en archivos montados, y define `APP_ENV=production` en producción.
- Los proxies listados en `HTTP_TRUSTED_PROXIES` sobrescriben las cabeceras de reenvío que reciben de los clientes, en lugar de agregarles valores. Si no lo hacen, la lista incluye solo los proxies que están delante del servicio.
- Los relojes están razonablemente sincronizados. Esto importa para el vencimiento de los tokens, la antigüedad de los mensajes y el vencimiento de las claves.
- La aplicación implementa su propia autorización de negocio, como la propiedad de los registros. Dovela autentica al llamador, aplica los alcances y advierte sobre los endpoints que nunca leen la identidad del llamador. No puede decidir quién es dueño de cada registro.

## Cómo informar

Informa las vulnerabilidades de forma privada, como se describe en la [política de seguridad](../../.github/SECURITY.md). Un informe está dentro del alcance si muestra que falla alguno de los controles anteriores, o si describe una amenaza que este documento no cubre.
