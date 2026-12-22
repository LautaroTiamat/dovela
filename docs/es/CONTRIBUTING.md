# Cómo contribuir

[English](../../.github/CONTRIBUTING.md) · **Español**

Gracias por tu interés en contribuir. Dos reglas son más importantes que todas las demás:

1. **Nunca romper la compatibilidad.** Antes de cambiar algo exportado, el manifiesto, `dovela.json`, los códigos de error, los ID de las reglas o la CLI, lee [docs/COMPATIBILITY.md](COMPATIBILITY.md).
2. **Mantener los valores por defecto seguros.** Una opción nueva no debe debilitar la seguridad, salvo que el usuario la active de forma explícita.

## Desarrollo

El repositorio contiene varios módulos:

- el framework, en la raíz;
- las integraciones en `contrib/` (`gormdovela`, `sqldovela`, `oidcdovela`, `redisdovela`, `rabbitdovela`, `kafkadovela`, `oteldovela`, `grpcdovela`, `wsdovela`), cada una con sus propias dependencias;
- `messaging/`, que contiene el outbox, el relay y el consumidor;
- los ejemplos `examples/bookstore` y `examples/bookstore-sql`;
- `site/`, que construye el sitio web a partir de los documentos.

Las directivas `replace` conectan estos módulos, así que cada cambio se prueba en todos ellos. Todos los módulos se publican juntos, con una única versión. [RELEASING.md](RELEASING.md) explica cómo se etiqueta una versión. [COMPATIBILITY.md](COMPATIBILITY.md) explica qué promete cada módulo.

Desde la raíz del repositorio, ejecuta los mismos comandos que el job `test` de CI:

```sh
test -z "$(gofmt -l .)"           # todos los archivos tienen formato
go vet ./... && go test ./...
for m in messaging contrib/*/; do (cd "$m" && go vet ./... && go test ./...); done
for e in examples/bookstore examples/bookstore-sql; do (cd "$e" && go tool dovela check && go vet ./... && go test ./...); done
sh scripts/scaffold-check.sh    # el proyecto de dovela new compila y pasa sus comprobaciones
go run scripts/docs/examples.go # los ejemplos de Go de la documentación compilan
(cd site && go run . -check)    # el sitio web se construye y sus enlaces resuelven
```

CI también ejecuta las pruebas con `-race`. Esta opción necesita cgo y un compilador de C. Agrégala si tu máquina tiene un compilador de C. El job `test` también ejecuta `go run scripts/wiki/wiki.go -check`. Este comando comprueba que cada enlace relativo y cada ancla de los documentos resuelven, y que cada documento tiene una versión en español con los mismos títulos y la misma cantidad de bloques de código.

Solo necesitas tener Docker instalado. Los mismos comandos se ejecutan en un contenedor de Go. El volumen conserva los módulos descargados entre ejecuciones:

```sh
docker run --rm -v "$PWD:/src" -w /src -v dovela-gomod:/go/pkg/mod golang:1.27-alpine \
  sh -c 'go vet ./... && go test ./...'
```

En Git Bash en Windows, define `MSYS_NO_PATHCONV=1` y usa `"$(pwd -W)"` en lugar de `"$PWD"`. Así las rutas llegan a Docker sin cambios. `scripts/security/security.sh` usa el mismo enfoque.

Algunas pruebas necesitan servidores reales, y se omiten cuando esos servidores no están disponibles. Son las pruebas de integración de `contrib/sqldovela` y `contrib/gormdovela`, que usan PostgreSQL, MySQL y SQL Server y se ejecutan con `-tags integration`. También son las pruebas de `contrib/redisdovela` (Valkey), `contrib/rabbitdovela` y `contrib/kafkadovela`. El job `databases` de [ci.yml](../../.github/workflows/ci.yml) muestra las imágenes de los servidores. También muestra las variables que indican a las pruebas dónde están esos servidores (`SQLDOVELA_PG_HOST`, `REDISDOVELA_URL`, `RABBITDOVELA_URL`, `KAFKADOVELA_BROKERS`…). `sh scripts/load/memory.sh` ejecuta el job `memory`. Este job envía ráfagas de cuerpos de solicitud grandes a la aplicación de ejemplo, que se ejecuta en un contenedor limitado a 256 MiB. La protección de memoria debe mantener la aplicación en funcionamiento durante esas ráfagas. El script necesita Go y Docker.

## Cambios

- **Regla nueva:** Agrega la regla a `analyzer.Rules`. Agrega un caso a `ruleCases` en `internal/analyzer/analyzer_test.go`. Documenta la regla en `docs/RULES.md`. Las pruebas fallan hasta que existen las tres cosas.
- **API pública nueva:** Ejecuta `go test -run TestAPICompatibility -update` en el módulo que cambió e incluye su archivo `api/v1.txt` en el commit. Un método nuevo en una interfaz existente se rechaza. En su lugar, agrega una interfaz separada (consulta [COMPATIBILITY.md](COMPATIBILITY.md#para-quienes-contribuyen)).
- **Código generado que usa API nueva del runtime:** Esto incluye cualquier helper nuevo de `rt`. Si la última versión publicada no tiene la API nueva, sube `rt.Generation`. Luego ejecuta `go test ./internal/codegen -run TestGeneratedAPIRecorded -record` e incluye `internal/codegen/testdata/generated_api.txt` en el commit. Consulta [generaciones](COMPATIBILITY.md#generaciones-del-código-generado).
- **Cambio visible para el usuario:** Agrega una entrada a `CHANGELOG.md`.
- **Documentación:** Cada documento existe en inglés (`README.md`, `docs/`) y en español (`README.es.md`, `docs/es/`). Las dos versiones usan los mismos nombres de archivo y tienen las mismas secciones en el mismo orden. Actualiza ambos idiomas en el mismo pull request.
- **Plantilla de proyecto** (`internal/scaffold/template`): `sh scripts/scaffold-check.sh` crea un proyecto a partir de la plantilla. Luego comprueba que el proyecto genera su código, compila y pasa sus pruebas, de la misma forma que CI.
- **Ejemplos en la documentación:** CI compila cada bloque de Go de los README y de `docs/`, en ambos idiomas (`go run scripts/docs/examples.go`). Informa cada error en la línea correspondiente del documento. Un ejemplo puede omitir código con `...`. También puede usar las variables habituales (`svc`, `ctx`, `tel`…) y omitir los imports de los paquetes del framework. Si un ejemplo usa algo más de la aplicación que lo rodea, decláralo en [scripts/docs/context.txtar](../../scripts/docs/context.txtar). Colócalo en una sección que lleve el nombre del documento en inglés y un fragmento de texto del ejemplo. La copia en español del ejemplo usa la misma sección.
- **Comprobaciones:** CI también ejecuta `go mod tidy -diff` en cada módulo con las dos versiones más recientes de Go. Con la versión más reciente, también ejecuta [staticcheck](https://staticcheck.dev) en cada módulo, y govulncheck en el módulo raíz, en `messaging` y en los módulos de `contrib`. Para silenciar un hallazgo de staticcheck, usa un comentario `//lint:ignore` que explique el motivo. No silencies hallazgos de ninguna otra forma.
- **Comprobaciones de seguridad:** CI ejecuta [gosec](https://github.com/securego/gosec), CodeQL y ClusterFuzzLite. Antes de enviar un cambio que afecte el manejo de la entrada, la autenticación o la interfaz de documentación, ejecuta estas herramientas en tu máquina, en contenedores:

  ```sh
  sh scripts/security/security.sh gosec          # un minuto
  sh scripts/security/security.sh codeql         # la primera ejecución descarga el paquete de CodeQL (unos 2,5 GB descomprimido)
  sh scripts/security/security.sh fuzz 60        # compila cada prueba de fuzzing como CI, y luego 60 s cada una
  sh scripts/security/security.sh all 60         # las tres anteriores
  sh scripts/security/security.sh clean          # quita los volúmenes y las imágenes que crean
  ```

  Los resultados se guardan en `.security/`, que git ignora. Los resultados de gosec y CodeQL se comparan con [scripts/security/baseline.txt](../../scripts/security/baseline.txt). Este archivo contiene los resultados que ya se revisaron, con el motivo por el que cada uno es seguro. Cualquier otro resultado hace fallar el comando. Un resultado nuevo de gosec también hace fallar el job `gosec` de CI. Corrige el problema o agrega el resultado a la línea base con un motivo que valga para todo el archivo. En ambos casos, menciónalo en el pull request. Cuando un fuzzer falla, guarda su entrada en `.security/crashes/`. Cuando corrijas el error, agrega esa entrada como semilla (`f.Add`) de la prueba de fuzzing. `TestSecurityToolVersions` asegura que el script y CI usen la misma versión de gosec.
- **Estilo:** Ejecuta `gofmt`. Escribe los comentarios y el código en inglés, para alguien que lee el código por primera vez.
