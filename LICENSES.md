# Licenses

The toolkit's own code is licensed under GPL-3.0 (file `LICENSE`).

`internal/srtla/srtla.go` is derived from [go-irl](https://github.com/e04/go-irl)
v4.0.0 and licensed under AGPL-3.0 (`LICENSES/AGPL-3.0.txt`). Section 13 of the
GPL-3.0 allows this combination. The network clause of the AGPL therefore applies
to the finished program: if you modify it and let others use it over a network,
you must offer them your source code. That is why the dashboard links to this
repository. If you make changes, please update the link in
`internal/web/static/index.html`.

Libraries used include gosrt, gortmplib and mediacommon (MIT), gorilla/websocket
(BSD-2-Clause), BurntSushi/toml (MIT) and golang.org/x (BSD-3-Clause).

The dashboard icons are Material icons by Google (Apache License 2.0).
