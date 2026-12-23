# M0: renderer viability

go-webengine can back the compiler for the weight chart. The spike matches
the legacy renderer pixel for pixel except for text antialiasing, in a
pure-Go binary. It does so by avoiding several engine limitations (below),
and it cannot stop every runaway page without the process exiting. Final
sign-off still needs the user to approve the golden image.

## Version

`github.com/go-webengine/engine` v0.51.0 (commit `cb07552`), built with
`-tags webengine_nonet` and `CGO_ENABLED=0`, using Go 1.27.5.

## How to run

| Command | What it does |
| --- | --- |
| `task preview` | Renders the weight fixture to `bin/weight.png` |
| `task test` | Runs the tests, including the golden image |
| `task test:linux` | Runs them on linux/arm64 in Docker |
| `task measure` | Records the figures below (arm64 Mac only) |
| `task build` | Builds the binaries into `bin/` |

`task test:linux` needs the `golang:1.27-bookworm` image and a filled Go
module cache already on the machine: it pulls nothing and has no network.

The golden image is `examples/weight/fixtures/expected.png`. After a
deliberate change, rewrite it with
`go test -tags webengine_nonet ./cmd/spike -run TestWeightPreview -update`
and review the image.

## Results

Measured on 23 December 2026 on an Apple M4 (10 cores, 32 GiB), macOS
27.3.1, rendering the synthetic weight fixture.

### Binary size

| Target | `go build` | `-trimpath -ldflags="-s -w"` |
| --- | --- | --- |
| linux/amd64 | 48.5 MB | 36.0 MB |
| linux/arm64 | 45.6 MB | 33.8 MB |
| darwin/arm64 | 47.2 MB | 34.9 MB |

### Time and memory (darwin/arm64)

Medians of 10 runs.

| Measure | Median | Range |
| --- | --- | --- |
| Process start only (`-h`) | 6.5 ms | 6.1 to 10.4 ms |
| Cold process: start, render, encode, write | 136 ms | 130 to 138 ms |
| Render only, in one process | 119 ms | 111 to 136 ms |
| Peak RSS (`/usr/bin/time -l`) | 234 MiB | 234 to 236 MiB |

"Cold" means a new process with a warm OS file cache; the cache was not
dropped, so a start after a reboot will be slower. The first run of a newly
built binary, which macOS also verifies, took 0.6 s and 0.8 s in two
single samples.

### Tests

| Platform | Result |
| --- | --- |
| darwin/arm64 | 37 pass, 10 skip |
| linux/arm64 | 37 pass, 10 skip; golden image identical (0 pixels differ) |
| linux/amd64 | Built only, not run |

The ten skips are the engine findings for ES modules, stylesheet-relative
font URLs, inline `@import` and the source-map file read (`file:` URL and
relative path, each from an external script, an inline script and `eval`, and
an absolute path from an external script).

### Comparison with the legacy renderer

`expected-legacy.png` is the legacy Go renderer run on the same fixture,
clock and timezone. 1203 of 384,000 pixels differ from the spike's image,
all in text, from glyph antialiasing. The 64 differing pixels inside the
plot rectangle are all in the two endpoint labels; axes, gridlines, series,
stipple and month boundaries are identical.

## Renderer limitations and workarounds

| Limitation | Workaround in the spike |
| --- | --- |
| `<script>`, `fetch()` and XHR load only over `http(s)`, not from files | Serve the package from `http://package.invalid/` through `Engine.Fetcher` and `Engine.Client` |
| Local ES modules do not run with `webengine_nonet` | Use classic scripts |
| `@font-face` URLs in an external stylesheet resolve against the document | Keep the stylesheet at the package root |
| `@import` in an inline `<style>` is not loaded | Use `<link>` |
| SVG has no `<text>` or `<pattern>` (engine README) | HTML labels; a 4x4 PNG tile for the stipple |
| SVG rasters above 250,000 pixels are drawn smaller and stretched; the plot is 254,848 | Draw shapes as whole-pixel boxes, no SVG |
| Text layout does not match the legacy hinted, whole-pixel advances | One box per character |
| Scripts have no timezone setting; `Date` reads `time.Local` | Set `time.Local` for the whole process |
| The default colour scheme is dark | Request light |
| The output can grow taller than the viewport | Fail when the size is not as requested; there is no crop option |

### Scripts can open files outside the package

**Packages must be trusted.** The engine's JavaScript parser (`goja`) loads
the source map named by a `//# sourceMappingURL=…` comment on a script's last
line with its own file read, bypassing `Engine.Fetcher`, `Engine.Client` and
`os.Root`. External scripts, inline scripts, `eval` and `Function` strings are
all affected. A `file:` URL reads that path from any of them. A value with no
scheme is read according to the script it is in:

| Script | A value with no scheme reads |
| --- | --- |
| `src` starting `/` (`/s.js`, `//package.invalid/s.js`) | The value resolved against the `src` path, from the filesystem root: `/abs/o.map` and `abs/o.map` both read `/abs/o.map` |
| Relative `src` (`js/s.js`) | The value joined to the `src` directory, from the working directory: `../` climbs out, and a leading `/` does not make it absolute |
| Inline, `eval`, `Function` | The value joined to the working directory, likewise |
| Full `http(s)` URL `src` | Nothing: the result is an `http(s)` URL |

A `data:application/json` value is decoded in memory and other schemes are not
read.

- Any file the process can read is opened. Its contents reach the page (in
  stack traces) only if it parses as a source map.
- A FIFO blocks the parser until the render deadline, and a device such as
  `/dev/zero` could exhaust memory (not tried).

`TestProbeSourceMapEscape` reproduces the read and skips while it is possible.
The user agreed to defer the fix. **M1 gate:** disable source-map file loading
(a patched or upstream `goja` or engine; stripping the comment in the fetcher
would miss `eval`) before M1 accepts any package.

### Failures that do not fail the run

The command exits 0 and writes a PNG after any of these, reporting them only
on stderr:

- a script error;
- a single endless loop, interrupted when the script budget runs out;
- a missing or refused asset, including a font.

M1 must decide which of these stop the pipeline, since HANDOFF section 2
requires a failed stage to stop before delivery.

### Stalled renders

Scripts get half of `-timeout` (default 15 s) and the whole render gets all
of it. The engine arms its script interrupt only once, so a second endless
loop is not interrupted. Layout and paint do not observe the deadline
either. The spike returns an error at the deadline and abandons the
goroutine, which keeps running until the process exits. That is acceptable
for a CLI that renders once and exits, but not for a long-running process.

## Decisions

- Keep go-webengine, pinned, for M1. Put it behind the renderer interface.
- Content packages use classic scripts, a root-level stylesheet and `<link>`.
- Draw pixel-exact graphics as positioned boxes; do not depend on SVG.
- Serve only regular files inside the package, up to 16 MiB each, through
  `os.Root`. Refuse all other URLs and every method but GET. A non-GET
  request is not listed among the refused URLs.
- Treat packages as trusted code. This is not a sandbox.
- Quantise to the four shades without dithering and write a 2-bit indexed
  PNG.

## Deviations

### From the legacy renderer

- Input is normalised JSON (`title`, `unit`, `readings`), not Withings
  measure groups. The title and unit come from the data, not from code.
- The 8-month history window is fixed in `chart.js`, not a parameter.
- The footer uses the `-generated-at` and `-timezone` values, not the clock
  and zone of the host (the time still defaults to now, the zone to UTC).
- Fewer than two readings draws "Not enough readings" and exits 0; the legacy
  renderer returns an error.
- A zero value range is widened by 5 instead of dividing by zero.
- Readings without a finite timestamp and value, or with a value beyond
  ±1000, are silently dropped.
- Text is not kerned. The legacy renderer applies the font's kerning, which
  changes nothing in this fixture's image; other text could differ.

### From HANDOFF section 6

- **Month-label overlap and endpoint-label collisions are not guarded.**
  November and December nearly touch in the fixture, as in the legacy image.
  A short first or last month could overlap, and an endpoint label can cross
  the series.
- Repeated timestamps are kept and drawn, as before.
- Month bands start at the first reading of each month and the history
  window follows the legacy rule, as the section asks.

## Unverified

- Approval of `expected.png` by the user. The reference screenshot was
  compared by eye only: it shows different readings, so it cannot be compared
  pixel by pixel.
- Running on linux/amd64, including whether the golden image matches there.
- Timings and memory on Linux, and on small hardware.
- Real Withings data, the Withings CLI, LaraPaper upload and display on a
  TRMNL device.
- Blocking of worker and `import()` requests: no test covers them.
  WebSocket and EventSource need no blocking, as this engine's `window` has
  neither.
- Memory or script allocation limits: none are set by the spike.
- Other history lengths, timezones and daylight-saving edges against the
  legacy renderer.

## M0 checklist (HANDOFF section 11)

| Item | Verdict |
| --- | --- |
| Pinned go-webengine renders a complete local package with HTML, CSS and JS | **Met** |
| Existing chart reproduced, comparison reviewed, no regressions hidden by fallback | **Met against the legacy baseline; user approval pending.** Tests check that fonts take effect and the weight package has no refused requests |
| Pure-Go build and footprint measurements recorded | **Met**; linux/amd64 is build-only |
| Decisions on renderer limitations documented | **Met** by this document |

**Verdict: pass, pending the user's approval of the image.**
