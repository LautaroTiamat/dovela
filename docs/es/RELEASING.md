# Publicación de versiones

[English](../RELEASING.md) · **Español**

Este repositorio contiene varios módulos de Go. El framework está en la raíz, las integraciones están en `contrib/` y el paquete de mensajería está en `messaging/`. Los ejemplos y el generador del sitio web en `site/` también son módulos, pero nunca se etiquetan. Antes de empezar, lee [docs/COMPATIBILITY.md](COMPATIBILITY.md). Una versión no debe romper nada que funcionara con una versión v1 anterior.

## Versiones

Todos los módulos se publican juntos, desde un mismo commit y con un único número de versión. La primera versión es `v1.0.0`, y los ejemplos de abajo la usan.

- Cada módulo de contrib requiere el módulo raíz en la versión que se publica. `contrib/gormdovela` también requiere `contrib/sqldovela` en esa versión. Así, un usuario que instala `gormdovela v1.0.0` obtiene también al menos `dovela v1.0.0`, que contiene toda la API que usa.
- `messaging` requiere el módulo raíz en la versión que se publica.
- `contrib/sqldovela`, `contrib/gormdovela`, `contrib/redisdovela`, `contrib/rabbitdovela`, `contrib/kafkadovela` y `contrib/oteldovela` requieren `messaging` en la versión que se publica. Lo necesitan para sus paquetes `outbox` y `streams`, para los brokers de RabbitMQ y Kafka, y para las métricas de mensajería.
- `dovela new` crea proyectos que requieren `dovela` y `contrib/gormdovela` en `dovela.Version`. Ambas versiones deben existir.
- `TestModulesReleaseTogether`, en el módulo raíz, falla en tres casos. El primer caso es un módulo (`messaging`, un módulo de contrib o un ejemplo) que requiere otro módulo de Dovela en una versión distinta de `dovela.Version`. El segundo caso es un módulo que requiere uno de estos módulos sin una directiva `replace` que apunte a su directorio. El tercer caso es un módulo que declara una directiva `go` distinta de la del módulo raíz.

Durante el desarrollo, las directivas `replace` hacen que cada módulo se compile con el código del mismo commit. Go ignora estas directivas en los módulos de los que depende un usuario. Por eso, los módulos publicados se encuentran entre sí a través de las versiones indicadas en `require`.

Etiquetas:

| Módulo | Etiqueta |
|---|---|
| `github.com/LautaroTiamat/dovela` | `v1.0.0` |
| `github.com/LautaroTiamat/dovela/messaging` | `messaging/v1.0.0` |
| `github.com/LautaroTiamat/dovela/contrib/sqldovela` | `contrib/sqldovela/v1.0.0` |
| `github.com/LautaroTiamat/dovela/contrib/gormdovela` | `contrib/gormdovela/v1.0.0` |
| cualquier otro `contrib/<name>` | `contrib/<name>/v1.0.0` |

Un módulo que no cambió también recibe su etiqueta. De esta forma, un número de versión significa lo mismo en todos los módulos.

## Lista de verificación

1. CI pasa en `main` con todas las versiones de Go de su matriz.
2. Un único commit en `main`, el commit de la versión, cumple estas condiciones:
   - `const Version` en `dovela.go` contiene la versión nueva, sin la `v` inicial.
   - Cada `require` de un módulo de Dovela en `messaging/go.mod`, `contrib/*/go.mod`, `examples/*/go.mod` y `site/go.mod` indica la versión nueva. El sitio nunca se etiqueta, pero arma la documentación con el módulo raíz.
   - El código generado de los ejemplos se vuelve a generar con `go tool dovela generate` en cada ejemplo, porque su manifiesto registra la versión. CI ejecuta `dovela check` en los ejemplos, y esta comprobación falla en caso contrario.
   - Los ejemplos de comandos de `README.md` y `README.es.md` que indican una versión, como la etiqueta de la imagen de contenedor, indican la versión nueva.
   - `CHANGELOG.md` tiene una sección para la versión, y el título de esa sección es exactamente `## v1.0.0`. El workflow de publicación copia las líneas que están debajo de este título en las notas de la versión, y falla si la sección no existe. Las entradas de la sección describen qué cambió para los usuarios.
   - La API pública nueva está registrada en `api/v1.txt`, `messaging/api/v1.txt` y `contrib/*/api/v1.txt`, y no se quitó nada de estos archivos.
   - Cada línea agregada a `internal/codegen/testdata/generated_api.txt` desde la versión anterior tiene una generación mayor que el `rt.Generation` de esa versión. Puedes ver estas líneas con `git diff <previous tag> -- internal/codegen/testdata/generated_api.txt`. Si no se cumple esta condición, el código generado por esta versión se compilaría con la versión anterior y luego fallaría por un nombre que falta. En ese caso, sube `rt.Generation` y vuelve a registrar el archivo. `rt.MinGeneration` solo cambia con una corrección de seguridad (consulta [docs/COMPATIBILITY.md](COMPATIBILITY.md#generaciones-del-código-generado)).
   - Si `rt.Generation` cambió, el final de [Generaciones del código generado](COMPATIBILITY.md#generaciones-del-código-generado) indica los valores de la versión nueva.
3. Ejecuta todas las pruebas sobre ese commit, de la misma forma que CI. `TestModulesReleaseTogether` detecta cualquier versión que no se haya actualizado.

## Etiquetado

Las etiquetas se firman para que cualquier persona pueda comprobar que las creó un mantenedor. Configura la firma una sola vez, con una clave SSH (o una clave GPG). La misma clave también debe estar agregada a tu cuenta de GitHub como **signing key**. `git tag -v` comprueba las firmas SSH contra una lista de firmantes permitidos, que también debes crear:

```sh
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519.pub
git config --global gpg.ssh.allowedSignersFile ~/.ssh/allowed_signers
echo "$(git config user.email) $(cat ~/.ssh/id_ed25519.pub)" >> ~/.ssh/allowed_signers
```

Etiqueta el commit de la versión y comprueba la firma. Después sube primero las etiquetas de `messaging` y de `contrib`, y por último la etiqueta raíz:

```sh
v=v1.0.0
git tag -s "$v" -m "Dovela $v"
for m in messaging contrib/*/; do
  m=${m%/}
  git tag -s "$m/$v" -m "Dovela $m $v"
done
git tag -v "$v"
git push --atomic origin $(git tag --points-at HEAD | grep /)
git push origin "$v"
```

Antes de subir, comprueba que `git tag --points-at HEAD` lista una etiqueta para el módulo raíz, una para `messaging` y una para cada directorio de `contrib/`.

La etiqueta raíz se sube por separado por dos motivos. Primero, al subirla se inicia la comprobación de la versión, y esa comprobación falla cuando falta la etiqueta de algún módulo. Segundo, GitHub no inicia ningún workflow para las etiquetas de un push que crea más de tres etiquetas a la vez.

Subir la etiqueta raíz inicia el workflow **Release check** (`.github/workflows/release.yml`). Su job `published` realiza estos pasos:

- Comprueba que `dovela.Version` coincide con la etiqueta. También comprueba que `messaging` y cada módulo de contrib tienen su etiqueta en el mismo commit que el módulo raíz.
- Descarga todos los módulos del proxy de módulos de Go. Mientras el proxy obtiene la versión nueva, el job lo intenta hasta seis veces, con 30 segundos entre intentos.
- En `messaging`, en cada módulo de contrib y en cada ejemplo, quita las directivas `replace` de los módulos del repositorio. Luego ejecuta `go mod tidy`, vet y las pruebas contra las versiones publicadas. En los ejemplos, también ejecuta `dovela check`.
- Crea un proyecto con `dovela new` usando el comando publicado. Luego genera el código de ese proyecto, lo comprueba, ejecuta vet y ejecuta sus pruebas.

Cuando esas comprobaciones pasan, el job `artifacts` realiza estos pasos:

- Ejecuta `go mod verify`. Luego compila el comando `dovela` para Linux, macOS y Windows, en amd64 y arm64. La compilación es reproducible: usa `-trimpath`, no incluye build ID y usa marcas de tiempo fijas en los archivos comprimidos. Los archivos comprimidos son `.tar.gz`, o `.zip` para Windows, y cada uno incluye la `LICENSE`. Por último, el job escribe `SHA256SUMS`.
- Escribe un SBOM CycloneDX del módulo raíz (`dovela.cdx.json`).
- Firma la procedencia de build SLSA y el SBOM de cada archivo comprimido con las attestations de artefactos de GitHub. Estas attestations usan Sigstore sin claves. La identidad que firma es este workflow ejecutado en esta etiqueta.
- Crea una versión **borrador** de GitHub llamada `Dovela v1.0.0`. El borrador contiene los archivos comprimidos, las sumas de verificación, el SBOM y el paquete de procedencia (`dovela_v1.0.0.intoto.jsonl`), y usa la sección del changelog como notas, con los enlaces relativos al repositorio apuntando a los archivos del tag.

Los archivos comprimidos se llaman `dovela_<tag>_<os>_<arch>`. Los usuarios verifican una descarga con la CLI de GitHub:

```sh
gh attestation verify dovela_v1.0.0_linux_amd64.tar.gz --repo LautaroTiamat/dovela
gh attestation verify dovela_v1.0.0_linux_amd64.tar.gz --repo LautaroTiamat/dovela \
  --predicate-type https://cyclonedx.org/bom
```

Al mismo tiempo, el job `image` construye `cmd/dovela/Dockerfile` para linux/amd64 y linux/arm64 y lo publica en `ghcr.io/lautarotiamat/dovela`, con la versión sin la `v` inicial (`1.0.0`) y `latest` como etiquetas. Firma la procedencia de la compilación de la imagen, que se guarda en el registro junto a ella. Los usuarios verifican la imagen con:

```sh
gh attestation verify oci://ghcr.io/lautarotiamat/dovela:1.0.0 --repo LautaroTiamat/dovela
```

Los módulos de Go no necesitan una firma adicional. El comando `go` comprueba cada descarga contra la base de datos de sumas de verificación (sum.golang.org), así que una versión publicada no puede cambiar.

## Después de etiquetar

- Revisa el borrador de la versión que creó el workflow, incluidos sus archivos y sus notas, y publícalo.
- La primera vez que se publica una imagen, GitHub puede crear el paquete como privado. En ese caso, hazlo público una sola vez: en la página del paquete (**Packages** del repositorio), abre **Package settings → Change visibility**.
- pkg.go.dev muestra la versión nueva después de que alguien la descarga. La comprobación de la versión ya lo hizo.

## Cuando una versión está rota

Nunca muevas ni borres una etiqueta que ya se subió. El proxy de módulos y la base de datos de sumas de verificación conservan el primer contenido que recibieron. Si una etiqueta se mueve, los usuarios obtienen errores de suma de verificación.

En su lugar, publica una versión de parche con la corrección. Si una versión no debe usarse, agrega una directiva `retract` para ella al archivo `go.mod` de cada módulo afectado en esa versión de parche. Incluye un comentario que explique el motivo:

```
retract v1.0.0 // Las simulaciones podían escribir datos reales; usa v1.0.1.
```

## Publicar en GitHub por primera vez

Sigue estos pasos una sola vez, para subir el repositorio a GitHub y publicar v1.0.0:

1. Crea un repositorio público vacío llamado `dovela` en `LautaroTiamat`. No agregues un README, una licencia ni un archivo `.gitignore`, porque el repositorio ya los tiene.
2. Sube `main`. Esto inicia los workflows de CI, CodeQL, Scorecard, Website y Wiki. El workflow de Website falla hasta que completes el paso 3, y el de Wiki falla hasta que completes el paso 4.

   ```sh
   git remote add origin git@github.com:LautaroTiamat/dovela.git
   git push -u origin main
   ```

3. Aplica la [configuración del repositorio](#configuración-del-repositorio) con `scripts/github/setup.sh`. El script necesita la CLI de GitHub y un token. Su encabezado muestra cómo ejecutarlo en un contenedor, así que no necesitas instalar nada. Crea un token de acceso personal de grano fino, limitado a este repositorio, con estos permisos: Administration (lectura y escritura), Contents (lectura), Metadata (lectura) y Pages (lectura y escritura). Pásalo como `GH_TOKEN` y bórralo después. Puedes volver a ejecutar el script sin problemas, porque aplica los mismos valores cada vez. El script también activa GitHub Pages. Cuando termine, ejecuta el workflow **Website** (Actions → Website → Run workflow) para publicar el sitio web en `https://lautarotiamat.github.io/dovela/`. A partir de ese momento, `main` solo cambia mediante pull requests, y esto también se aplica a los mantenedores.
4. Abre la pestaña **Wiki**, crea la primera página con cualquier texto y guárdala. GitHub crea el repositorio de la wiki solo en ese momento, y ninguna API puede crearlo. Después ejecuta el workflow **Wiki** (Actions → Wiki → Run workflow). El workflow reemplaza todas las páginas por páginas generadas a partir de los README, `docs/`, la guía de contribución y `CHANGELOG.md`. Se vuelve a ejecutar en cada push a `main` que cambie estos archivos. Por eso, haz los cambios en los documentos y no en la wiki, porque la siguiente ejecución sobrescribe la wiki.
5. Espera a que la CI pase en `main`. Luego sigue la [lista de verificación](#lista-de-verificación) y [etiqueta](#etiquetado) v1.0.0.
6. Cuando pase el **Release check**, revisa el borrador de la versión y publícalo. pkg.go.dev muestra los módulos pocos minutos después de que el release check los descarga del proxy de módulos. Si los módulos no aparecen, abre `https://pkg.go.dev/github.com/LautaroTiamat/dovela` y solicítalos ahí.

## Configuración del repositorio

`scripts/github/setup.sh` aplica cada ajuste de la lista siguiente que permite la API de GitHub. Ejecútalo una vez después del primer push de `main` (consulta [más arriba](#publicar-en-github-por-primera-vez)), y vuelve a ejecutarlo cada vez que cambie esta lista:

- **General:** la descripción, la dirección del sitio web y los temas. Los issues, las discusiones y la wiki están activados, y los proyectos están desactivados. Solo se permiten merges con squash, y cada uno toma el título de su pull request. Las ramas se borran después del merge.
- **Private vulnerability reporting** (Settings → Code security). La [política de seguridad](../../.github/SECURITY.md#español) pide a quienes informan una vulnerabilidad que usen esta función.
- **Secret scanning** y **push protection** (Settings → Code security).
- **Dependabot alerts** y **Dependabot security updates** (Settings → Code security). `.github/dependabot.yml` además propone actualizaciones mensuales de las actions, de las dependencias de Go y de las imágenes base de los Dockerfiles. Excluye los módulos de este repositorio, porque se actualizan juntos al publicar una versión.
- Un **ruleset** para `main`. Exige pull requests fusionados con squash, y las comprobaciones de CI: las pruebas en ambas versiones de Go, gosec, la prueba de memoria, las pruebas de bases de datos y CodeQL. Además, CodeQL no debe informar ninguna alerta nueva de severidad alta o superior. El historial debe ser lineal y cada commit debe estar firmado; GitHub firma los merges con squash que hace. También bloquea los force push y el borrado de la rama. Nadie puede saltarse este ruleset.
- Dos **rulesets** para las etiquetas `v*`, `contrib/*/v*` y `messaging/v*`. El primero permite crear estas etiquetas solo a los administradores. El segundo bloquea las modificaciones y los borrados, sin excepciones. Así, una etiqueta publicada nunca se mueve, ni siquiera por un administrador.
- **Workflow permissions** (Settings → Actions → General). Son de solo lectura por defecto. Cada workflow pide, por job, los permisos adicionales que necesita. Cada action debe estar fijada a un SHA de commit completo.
- **Immutable releases** (Settings → General → Releases). Una vez publicada una versión, su etiqueta y sus archivos no pueden cambiar.
- **Pages** (Settings → Pages), con GitHub Actions como origen, para el sitio web.

Un ajuste no tiene API, así que configúralo a mano: en Settings → General → Features, en Wikis, selecciona **Restrict editing to collaborators only**.

Codecov también necesita un paso manual: inicia sesión una vez en [codecov.io](https://about.codecov.io/) con la cuenta de GitHub del repositorio. Hasta entonces, los pasos de subida del CI muestran un error en su registro, pero no hacen fallar los jobs.

Las siguientes funciones no necesitan configuración. Solo necesitan los workflows de `.github/workflows`:

- **Code scanning.** El workflow de CodeQL (`codeql.yml`) y Scorecard (`scorecard.yml`) suben sus resultados a Security → Code scanning. Agrega la insignia de Scorecard al README cuando la primera ejecución haya publicado resultados.
- **ClusterFuzzLite** (`cflite.yml`) ejecuta pruebas de fuzzing en los pull requests y ejecuta una tanda más larga cada semana. Los fallos aparecen como ejecuciones fallidas, con la entrada que los reproduce adjunta.
- **Website** (`pages.yml`) construye el sitio web desde `site/`. El sitio incluye los README, `docs/`, la guía de contribución, el registro de cambios y los diagramas de `examples/bookstore`, en inglés y en español. El workflow publica el sitio en GitHub Pages en cada push a `main` que cambie estos archivos. En los pull requests, solo construye el sitio y comprueba sus enlaces.
- **Wiki** (`wiki.yml`) publica los documentos una vez que existe la primera página de la wiki.
- **Cobertura.** El job `test` (con el Go más nuevo) y el job `databases` del CI miden la cobertura de cada módulo y la suben a Codecov, con las marcas `unit` e `integration`. Inician sesión con el token OIDC del job, así que no hace falta ningún secreto. `.github/codecov.yml` define lo que Codecov ignora; sus estados solo informan y no bloquean las fusiones.
- **Discussions.** Los formularios de `.github/DISCUSSION_TEMPLATE/` se aplican a las categorías predeterminadas Q&A, Ideas y Show and tell. Las preguntas van a Q&A y los errores van a los issues.

## Versiones de Go

Dovela admite las dos versiones más recientes de Go, de acuerdo con la política de soporte del propio Go. La directiva `go` de cada módulo indica la más antigua de las dos, y CI prueba ambas. Cuando Go deja de dar soporte a una versión, una versión menor puede subir la versión mínima de Go. El changelog indica este cambio.
