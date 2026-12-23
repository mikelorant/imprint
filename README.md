# imprint

<p align="left"><img src="assets/logo.png" alt="imprint logo" width="200"></p>

`imprint` is a pure-Go content compiler for e-ink and low-bit-depth displays. It takes a content package directory containing `pipeline.yaml`, acquires data, transforms it, composes HTML/CSS/JS with local assets, renders it offline via `go-webengine` (built with `-tags webengine_nonet`, with no network access inside the renderer), encodes it to a display-ready PNG (such as an 800×480 2-bit greyscale indexed PNG), and delivers it to a configured destination.

## Install

Requires **Go 1.27.5** (`go.mod`) when building from source. Always compile with `CGO_ENABLED=0` and `-tags webengine_nonet` so `go-webengine` has no HTTP client of its own.

### From source

```sh
CGO_ENABLED=0 go install -tags webengine_nonet github.com/mikelorant/imprint/cmd/imprint@latest
```

From a local checkout:

```sh
CGO_ENABLED=0 go build -tags webengine_nonet -o bin/imprint ./cmd/imprint
```

Or with [Task](https://taskfile.dev) (`Taskfile.yml`):

```sh
task build
```

Other tasks in `Taskfile.yml`:

- `task test` — runs `CGO_ENABLED=0 go test -tags webengine_nonet ./...`
- `task vet` — runs `CGO_ENABLED=0 go vet -tags webengine_nonet ./...`
- `task preview` — builds and renders `examples/weight` with `fixtures/withings-input.json` to `bin/weight.png`
- `task render` — builds and renders a package with a fixture (`DIR`, `FIXTURE`, `OUT`)

### Release binaries

Configured in `.goreleaser.yaml` for `linux` and `darwin` on `amd64` and `arm64`, built with `CGO_ENABLED=0`, `-tags=webengine_nonet`, `-trimpath`, and `-ldflags="-s -w"`. Archives are packaged as `imprint_<version>_<os>_<arch>.tar.gz` with a `checksums.txt` file.

### Docker and Compose

Multi-arch images (`linux/amd64`, `linux/arm64`) are configured in `.goreleaser.yaml` under `ghcr.io/mikelorant/imprint` with tags `<version>`, `<major>.<minor>`, and `latest`. The runtime container runs on Alpine as non-root user `65532:65532` with `XDG_STATE_HOME=/var/lib/imprint/state` and entrypoint `/usr/local/bin/imprint`.

```sh
# Build locally from Dockerfile
docker build -t imprint .

# Run a package via compose.yaml
IMPRINT_PACKAGE=/path/to/pkg docker compose run --rm imprint run /package

# Preview with a fixture to stdout
IMPRINT_PACKAGE=/path/to/pkg docker compose run --rm imprint \
  preview /package --fixture fixtures/withings-input.json -o - > preview.png

# OAuth login (browser callbacks to 127.0.0.1 do not reach a container)
IMPRINT_PACKAGE=/path/to/pkg docker compose run --rm imprint \
  auth login /package --manual
```

Because `compose.yaml` mounts the package at `/package:ro` and runs as uid `65532`, the host package directory must be readable by uid `65532`, and file outputs need either `-o -` (stdout) or an extra writable bind mount. `compose.yaml` forwards `TZ` (default `UTC`), `WITHINGS_CLIENT_ID`, and `WITHINGS_CLIENT_SECRET`, and persists OAuth tokens in the `imprint-state` named volume.

## Usage

```sh
imprint [global flags] <command> [command flags] <pkg>
```

On success, `imprint` exits with status `0`. On failure, it prints `imprint: <error>` to stderr and exits with status `1`.

### Global flags

| Flag | Short | Default | Description |
| --- | --- | --- | --- |
| `--verbose` | `-v` | `false` | Enable debug logging (`slog` text handler) on stderr. Default level is `warn`. |

### Common stage flags

Accepted by `compose`, `render`, `preview`, and `run`:

| Flag | Default | Description |
| --- | --- | --- |
| `--generated-at` | current time | Override generation timestamp (RFC3339 format). |
| `--debug-dir` | disabled | Write intermediate stage artifacts to this directory (created with mode `0700`; existing dirs must be `0700` or stricter and not a symlink; files written with mode `0600`). |

Artifacts written to `--debug-dir` as each stage completes:

- `01-raw.json` — raw source bytes (acquire)
- `02-transformed.json` — pretty-printed transformed JSON (transform)
- `03-composed.html` — composed HTML document (compose)
- `04-rendered.png` — raw RGBA render as PNG (render)
- `05-encoded.png` — final encoded PNG (encode)

### Timezone (`TZ`)

`compose`, `render`, `preview`, and `run` resolve the timezone from `TZ` (with embedded `time/tzdata`): unset uses `time.Local`, empty `TZ=""` uses `UTC`, and `Name` or `:Name` is loaded via `time.LoadLocation`.

### Subcommands

| Command | Flags | Output & behavior |
| --- | --- | --- |
| `validate <pkg>` | global only | Checks `pipeline.yaml`, package-local `file` source (if path has no `${VAR}`), `jq` transform compilation, HTML template parsing, and palette rules. Does not expand env vars, execute commands, or touch the network. Produces no stdout output on success (debug messages on stderr with `-v`); exits `1` on error. |
| `fetch <pkg>` | global only | Runs only the acquire stage. Writes raw source bytes to stdout. Logs only warnings/errors (or debug with `-v`) to stderr. Exits `1` on error. |
| `transform <pkg>` | global only | Runs acquire, strict single-document JSON decoding, and transform. Writes JSON (`SetEscapeHTML(false)`) with a trailing newline to stdout. Exits `1` on error. |
| `compose <pkg>` | `-o, --out <path>` (default `""` / stdout), `--generated-at`, `--debug-dir` | Runs acquire, transform, and compose. Writes composed HTML (`text/html; charset=utf-8`) to stdout (when `-o` is empty or `-`) or to the specified file path. Exits `1` on error. |
| `render <pkg>` | `-o, --out <path>` (**required**), `--generated-at`, `--debug-dir` | Runs acquire through encode without delivering to the configured destination and ignores destination env vars. Writes the encoded PNG to the file path or stdout (`-o -`). Exits `1` on error. |
| `preview <pkg>` | `--fixture <path>` (**required**), `-o, --out <path>` (**required**), `--generated-at`, `--debug-dir` | Same as `render`, but reads input from the `--fixture` JSON file instead of the configured `source`. Writes the encoded PNG to the file path or stdout (`-o -`). Exits `1` on error. |
| `run <pkg>` | `--dry-run` (default `false`), `--fixture <path>`, `-o, --out <path>`, `--generated-at`, `--debug-dir` | Runs all stages. Without `--dry-run`, validates and expands `destination` before acquire, rejects `--fixture` and `-o/--out`, and delivers to the configured destination only after all earlier stages succeed. With `--dry-run`, never requires or expands `destination`, writes nothing unless `-o/--out` is set (`-` writes the encoded PNG to stdout; a path writes the PNG file), and allows `--fixture`. |
| `auth login <pkg>` | `--no-browser` (`false`), `--manual` (`false`), `--timeout <duration>` (`0` → `3m`) | Runs interactive OAuth 2.0 login for a package whose `source.type` is `http` with `source.auth` set. Expands only `source.url` and `source.auth.*`. Prompts and authorization URLs are written to stderr; manual callback URL/code is read from stdin. `--no-browser` prints the URL instead of opening a browser. `--manual` skips the local callback server and reads the callback URL or code from stdin. Stores tokens under `$XDG_STATE_HOME/imprint` (if `XDG_STATE_HOME` is an absolute path) or `$HOME/.local/state/imprint`. Exits `1` on error (including negative `--timeout`). |

## Pipeline configuration (`pipeline.yaml`)

Each content package contains a `pipeline.yaml` at its root. Rules enforced by `internal/config`:

- Must be a regular file of at most **65,536 bytes** (64 KiB).
- Must contain **exactly one** YAML document.
- Unknown fields and duplicate mapping keys are rejected (`KnownFields(true)`).
- Whole-number fields (`version`, `source.max_bytes`, `render.width`, `render.height`, `encode.bit_depth`) must be YAML integers (`!!int`).
- `source.args` and `encode.palette` entries, and values in `source.headers`, `source.query`, `source.form`, `source.auth.token_params`, and `source.auth.authorize_params`, must not be `null`.
- `source.json` map keys must be strings and numbers cannot be `NaN` or `Inf`.
- Durations use Go `time.ParseDuration` syntax (e.g. `"15s"`, `"5s"`).
- Config and HTTP errors redact URLs and quoted YAML scalar values so secrets are not echoed.

### Environment variable expansion

`${NAME}` references are expanded using `internal/config/env.go`:

- Valid names match `^[A-Za-z_][A-Za-z0-9_]*$`.
- `$$` escapes a literal `$`. Any other `$` is kept verbatim.
- Unset variables and malformed `${...}` return an error. A variable set to `""` is allowed.
- Expanded values are not expanded again.
- Expanded fields: `source.path`, `source.command`, `source.args`, `source.url`, `source.headers`, `source.query`, `source.form`, string leaves inside `source.json`, `source.auth.client_id`, `source.auth.client_secret`, `source.auth.authorize_params`, `source.auth.token_params`, `destination.path`, and `destination.url`.
- Never expanded (and rejected if containing `${` for URL fields): `source.auth.authorize_url`, `source.auth.token_url`, `source.auth.redirect_url`, `source.auth.scope`, `source.auth.name`, `source.auth.token_root`, `source.auth.token_status_field`, `source.auth.token_status_ok`, `source.auth.client_auth`, `source.auth.pkce`.

### Top-level fields

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `version` | int | yes | Must be `1`. |
| `name` | string | yes | Non-empty package name. |
| `source` | object | yes | Input acquisition config. |
| `transform` | object | no | Defaults to `type: identity`. |
| `render` | object | yes | Template rendering config. |
| `encode` | object | yes | Output image encoding config. |
| `destination` | object | no | Delivery target for `imprint run`. |

### `source`

| Field | Type | Required | Default | Constraints |
| --- | --- | --- | --- | --- |
| `type` | string | yes | — | One of `file`, `stdin`, `exec`, `http`. |
| `path` | string | for `file` | — | Relative slash-separated path confined to the package directory via `os.Root` (no `..`, backslashes, or escaping symlinks). No `command`, `args`, or HTTP fields allowed. |
| `command` | string | for `exec` | — | Looked up on `PATH` (or relative to package root if it contains a path separator). Executed directly without a shell; working directory is the package root. No `path` or HTTP fields allowed. |
| `args` | `[]string` | no (`exec`) | — | Passed verbatim to `command`. Entries must not be `null`. |
| `url` | string | for `http` | — | Must be `https://`, or `http://` to a loopback host (`localhost`, `127.0.0.1`, `::1`, etc.). Valid port, no whitespace, control chars, `\`, `#`, or userinfo. |
| `method` | string | no (`http`) | `POST` if `form` or `json` is set, else `GET` | `GET` or `POST`. `GET` cannot have `form` or `json`. |
| `headers` | `map[string]string` | no (`http`) | — | RFC 7230 header names; no CR/LF/NUL in values. `Host`, `Content-Length`, and `Transfer-Encoding` are forbidden. `Authorization` is forbidden when `auth` is configured. |
| `query` | `map[string]string` | no (`http`) | — | Merged into `url` query parameters. |
| `form` | `map[string]string` | no (`http`) | — | Sent as `application/x-www-form-urlencoded`. Mutually exclusive with `json`. |
| `json` | any JSON value | no (`http`) | — | Sent as `application/json`. Mutually exclusive with `form`. |
| `auth` | object | no (`http`) | — | OAuth 2.0 configuration (see below). |
| `timeout` | duration | no | `15s` | Must be positive. |
| `max_bytes` | int | no | `10485760` (10 MiB) | Must be positive when set. Applies to raw source bytes. |

HTTP source requests are sent **once**: redirects are not followed (`http.ErrUseLastResponse`), keep-alives are disabled, `GetBody` is cleared, and nothing is retried. Any `2xx` response succeeds.

### `source.auth`

| Field | Type | Required | Default | Constraints |
| --- | --- | --- | --- | --- |
| `type` | string | yes | — | Must be `oauth2`. |
| `name` | string | yes | — | Safe single file name matching `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` (no `..`, no trailing `.`). |
| `client_id` | string | yes | — | Expanded via env. |
| `client_secret` | string | no | — | Expanded via env. Required when `client_auth: basic` or `pkce: false`. |
| `authorize_url` | string | yes | — | `https://` or loopback `http://`. Must not contain `${`. |
| `token_url` | string | yes | — | `https://` or loopback `http://`. Must not contain `${`. |
| `redirect_url` | string | no | `http://127.0.0.1:9876/callback` | Loopback `http://` with an explicit port. Must not contain `${`. |
| `scope` | string | no | — | OAuth scope string. Not expanded. |
| `authorize_params` | `map[string]string` | no | — | Extra authorize params; expanded via env. Reserved keys rejected: `response_type`, `client_id`, `redirect_uri`, `state`, `scope`, `code_challenge`, `code_challenge_method`. |
| `token_params` | `map[string]string` | no | — | Extra token request params; expanded via env. Reserved keys rejected: `grant_type`, `code`, `redirect_uri`, `refresh_token`, `client_id`, `client_secret`, `code_verifier`. |
| `token_root` | string | no | — | Dot-separated non-empty path segments for locating the token object in JSON responses. |
| `token_status_field` | string | no | — | Dot-separated non-empty path segments for a status field in token responses. Requires `token_status_ok`. |
| `token_status_ok` | int, string, or bool | with `token_status_field` | — | Expected value of `token_status_field`. Requires `token_status_field`. |
| `client_auth` | string | no | `body` | `body` or `basic`. `basic` requires `client_secret`. |
| `pkce` | bool | no | `true` | Enables PKCE (S256). Cannot be `false` without `client_secret`. |

### `transform`

| Field | Type | Required | Default | Constraints |
| --- | --- | --- | --- | --- |
| `type` | string | no | `identity` | `identity` or `jq`. |
| `file` | string | one of `file`/`expr` for `jq` | — | Relative path inside package directory. Forbidden for `identity`. |
| `expr` | string | one of `file`/`expr` for `jq` | — | Inline `gojq` expression. Forbidden for `identity`. |
| `timeout` | duration | no | `5s` | Must be positive. |

### `render`

| Field | Type | Required | Default | Constraints |
| --- | --- | --- | --- | --- |
| `type` | string | yes | — | Must be `html`. |
| `backend` | string | yes | — | Must be `webengine`. |
| `template` | string | yes | — | Relative path inside package directory. |
| `width` | int | yes | — | Must be positive. |
| `height` | int | yes | — | Must be positive. |
| `javascript` | bool | no | `true` | Enables or disables page scripts. |
| `timeout` | duration | no | `15s` | Must be positive. |

### `encode`

| Field | Type | Required | Default | Constraints |
| --- | --- | --- | --- | --- |
| `format` | string | yes | — | Must be `png`. |
| `bit_depth` | int | no | `2` | Must be `2`. |
| `palette` | `[]string` | yes | — | Exactly 4 distinct greyscale `#RRGGBB` shades (where `RR == GG == BB`). |
| `dithering` | string | no | `none` | Must be `none`. |
| `overflow` | string | no | `error` | Must be `error`. |

### `destination`

| Field | Type | Required | Default | Constraints |
| --- | --- | --- | --- | --- |
| `type` | string | yes | — | One of `file`, `stdout`, `http`. |
| `path` | string | for `file` | — | Output file path. No `url` or `timeout` allowed. |
| `url` | string | for `http` | — | `http://` or `https://` URL with a host, valid port, no whitespace, control chars, `\`, `#`, or userinfo. No `path` allowed. |
| `timeout` | duration | no (`http`) | `30s` | Must be positive. Only allowed for `http`. |

HTTP destination delivery sends a single `POST` with the encoded artifact bytes and its MIME type as `Content-Type`. Any `2xx` response succeeds. Redirects are not followed (`http.ErrUseLastResponse`) and nothing is retried.

## Full pipeline example

Adapted from `examples/weight/pipeline.yaml`:

```yaml
version: 1
name: weight

source:
  type: http
  url: https://wbsapi.withings.net/measure
  method: POST
  form:
    action: getmeas
    meastypes: "1"
    category: "1"
  timeout: 15s
  auth:
    type: oauth2
    name: withings
    client_id: "${WITHINGS_CLIENT_ID}"
    client_secret: "${WITHINGS_CLIENT_SECRET}"
    authorize_url: https://account.withings.com/oauth2_user/authorize2
    token_url: https://wbsapi.withings.net/v2/oauth2
    redirect_url: http://127.0.0.1:9876/callback
    scope: user.metrics
    token_params:
      action: requesttoken
    token_root: body
    token_status_field: status
    token_status_ok: 0
    client_auth: body
    pkce: false

transform:
  type: jq
  file: transform.jq

render:
  type: html
  backend: webengine
  template: index.html
  width: 800
  height: 480
  javascript: true
  timeout: 15s

encode:
  format: png
  bit_depth: 2
  palette: ["#ffffff", "#aaaaaa", "#555555", "#000000"]
  dithering: none
  overflow: error

destination:
  type: http
  # Set TRMNL_WEBHOOK_URL to your TRMNL plugin webhook URL.
  url: "${TRMNL_WEBHOOK_URL}"
  timeout: 15s
```
