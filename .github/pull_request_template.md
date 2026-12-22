<!-- English or Spanish. / En inglés o en español. -->

## What and why / Qué y por qué



## Checklist

- [ ] Tests for the change, and `go test -race ./...` passes in every module I touched. / Pruebas del cambio, y `go test -race ./...` pasa en cada módulo que toqué.
- [ ] No breaking change ([docs/COMPATIBILITY.md](https://github.com/LautaroTiamat/dovela/blob/main/docs/COMPATIBILITY.md)); a change to the public API updates `api/v1.txt` with `go test -run TestAPICompatibility -update` and only adds lines. / Sin cambios incompatibles; un cambio de la API pública actualiza `api/v1.txt` y solo agrega líneas.
- [ ] The docs say what changed, in English (`docs/`) and Spanish (`docs/es/`), and `go run scripts/wiki/wiki.go -check` passes. / La documentación explica el cambio en inglés y en español.
- [ ] A line in `CHANGELOG.md` under "Unreleased". / Una línea en `CHANGELOG.md` en "Unreleased".
- [ ] No secrets, credentials or private data in the code, tests or history. / Sin secretos, credenciales ni datos privados.
