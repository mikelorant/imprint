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
| `task preview` | Builds `bin/imprint` and renders the weight fixture to `bin/weight.png` |
| `task test` | Runs the tests, including the golden image |
| `task test:linux` | Runs them on linux/arm64 in Docker |
| `task measure` | Records the figures below (arm64 Mac only) |
| `task build` | Builds `bin/imprint` into `bin/` |

Direct build and offline preview commands:

```bash
CGO_ENABLED=0 go build -tags webengine_nonet -o bin/imprint ./cmd/imprint
./bin/imprint validate examples/weight
TZ=Australia/Sydney ./bin/imprint preview examples/weight \
  --fixture fixtures/withings-input.json \
  --generated-at 2026-12-23T14:00:00+11:00 \
  -o bin/weight.png
```

`task test:linux` needs the `golang:1.27-bookworm` image and a filled Go
module cache already on the machine: it pulls nothing and has no network.

The golden image is `examples/weight/fixtures/expected.png`. After a
deliberate change, rewrite it with
`go test -tags webengine_nonet ./integration -run TestWeightPreview -update`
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
| darwin/arm64 | 323 pass, 22 skip; golden image identical |
| linux/arm64 | 323 pass, 22 skip; golden image identical |
| linux/amd64 | Built only, not run |

Ten skips are the engine findings for ES modules, stylesheet-relative font
URLs, inline `@import` and the source-map file read (`file:` URL and relative
path, each from an external script, an inline script and `eval`, and an
absolute path from an external script). The other twelve are the tested
failures that go undetected (below).

### Comparison with the legacy renderer

`expected-legacy.png` is the legacy Go renderer run on the same fixture,
clock and timezone. 1602 of 384,000 pixels differ from the spike's image,
all in text, from glyph antialiasing and from "December", which the spike
moves 6px right, clear of "November". The 64 differing pixels inside the
plot rectangle are all in the two endpoint labels; axes, gridlines, series,
stipple and month boundaries are identical.

## Renderer limitations and workarounds

| Limitation | Workaround in the spike |
| --- | --- |
| `<script>`, `fetch()` and XHR load only over `http(s)`, not from files | Serve the package from `http://package.invalid/` through `Engine.Fetcher` and `Engine.Client` |
| External ES modules never load with `webengine_nonet`, and the engine reports success | Use classic scripts; any module script fails the run |
| `@font-face` URLs in an external stylesheet resolve against the document | Keep the stylesheet at the package root |
| `@import` in an inline `<style>` is not loaded, even if missing, and nothing reports it | Use `<link>` |
| `window.onload = …`, `onload = …`, `document.onreadystatechange = …` and `<body onload>` handlers never run, and nothing reports it | Use `addEventListener("load", …)` |
| SVG has no `<text>` or `<pattern>` (engine README) | HTML labels; a 4x4 PNG tile for the stipple |
| SVG rasters above 250,000 pixels are drawn smaller and stretched; the plot is 254,848 | Draw shapes as whole-pixel boxes, no SVG |
| Text layout does not match the legacy hinted, whole-pixel advances | One box per character |
| Scripts have no timezone setting; `Date` reads `time.Local` | Set `time.Local` for the whole process |
| Most failures are only logged, and some not even that | Fail on the log and on refused URLs (below) |
| The default colour scheme is dark | Request light |
| The output can grow taller than the viewport | Fail when the size is not as requested; there is no crop option |

### Scripts can open files outside the package

**Known security issue, to be addressed later. Packages must be trusted.** The
app is for internal use only. The engine's JavaScript parser (`goja`) loads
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
The fix is deferred and does not gate M1. A fix would have to disable
source-map file loading in `goja` or the engine; stripping the comment in the
fetcher would miss `eval`. `goja` is not patched.

### What fails the run

Script errors and missing assets fail the run: `render` returns an error, and
the command exits non-zero and writes no image. An image already at `-out` from
an earlier run stays there, so consumers must check the exit status. It fails
on:

- any diagnostic of the engine's own (`engine: …` in the log): a syntax error,
  an exception from a script, timer, event listener, XHR handler, worker or
  iframe (but not from a timer inside a worker), an interrupted script, the
  timer-job cap, an oversized script, or any module script;
- any URL the engine asked the fetcher for and was not served: a missing,
  oversized or external script, stylesheet, `@import` in an external
  stylesheet, font, image, background image, iframe or `fetch()`, and every
  method but GET. Some references are never asked for (below);
- a render that lasts as long as the script budget, because the engine then
  drops the remaining scripts and timers without a diagnostic;
- the whole render deadline, or an output of the wrong size.

Console output never fails the run, `console.error` and caught exceptions
included. A script that must stop the run throws instead, as the weight chart
does with fewer than two usable readings.

The rules are strict in three ways a package author may not expect. A missing
font fails the run even if no text uses it or a later `src` in the same rule
loads. A module script fails even when it is inline and would work, because the
engine's log does not tell it apart from one whose imports are missing. A slow
render can fail on the script budget although every script finished.

The engine's other diagnostics (the heap guard, the script cap, a skipped
re-layout, recovered panics) carry the same prefix and so should fail the run,
but no test provokes them.

### Failures that go undetected

The run succeeds, with nothing in the log, after any of these.
`TestProbeUndetectedFailures` skips on each:

- a rejected promise, including **any exception in a `.then` callback or an
  `async` function**;
- a corrupt image or font, or a `font-family` that no `@font-face` declares:
  the text falls back silently;
- a `data:` or `file:` URL in `<script src>`, which does not run;
- a `file:` stylesheet or image, which does not load;
- an inline handler such as `<body onload="…">`, which never runs;
- a handler assigned as `window.onload = …`, which **never runs**: a page that
  draws from it comes out blank and passes;
- a missing `@import` in an inline `<style>`, which is never requested.

Seen with the built command but not covered by a test:

- `onload = …`, `document.body.onload = …` and
  `document.onreadystatechange = …` handlers, which never run either;
- an exception in a `setTimeout` callback inside a worker;
- a `<link rel="stylesheet">` added by a script: a missing one is never
  requested;
- a missing file named only by `srcset`, `list-style-image`, `border-image`,
  `content: url()` on `::before`, SVG `<image>`, a video `poster`, `<object>`
  or `<input type="image">`: it is never requested;
- a `data:` stylesheet, which is ignored;
- script requests past the first 100, which are rejected: a promise rejects and
  XHR fires `onerror`.

Read from the engine source but not tested: it also silently skips a font
whose `format()` it does not support and raster images past the first 40, and
truncates oversized stylesheets and fonts.

So a successful run does not prove the page is complete. Check the image.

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
  `os.Root`. Refuse all other URLs and every method but GET.
- Script errors and missing assets fail the run; no image is written.
- Treat packages as trusted code. This is not a sandbox. The source-map file
  read is a known security issue, accepted for now as the app is internal.
- The chart's history window defaults to the range of the data. A package can
  narrow it with `data-history-months` on the `#chart` element.
- Dates use `-timezone`, else `TZ`, else the system zone.
- Quantise to the four shades without dithering and write a 2-bit indexed
  PNG.

## Deviations

### From the legacy renderer

- Input is normalised JSON (`title`, `unit`, `readings`), not Withings
  measure groups. The title and unit come from the data, not from code.
- The chart covers every reading, not the last 8 months.
  `data-history-months` restores a window, by the legacy rule; a value that is
  not a positive whole number fails the run.
- Month bands also split on a change of year.
- The footer's time is the `-generated-at` value (default now). Its zone, and
  that of every date, is `-timezone`, else `TZ`, else the system zone. A
  misspelt `TZ` silently gives UTC. With `TZ` unset and no `-timezone`,
  `.Context.Timezone` is `Local`, not an IANA name; the weight chart does not
  read it.
- Fewer than two usable readings fails the run, as in the legacy renderer.
- A zero value range is widened by 5 instead of dividing by zero.
- Readings without a finite timestamp and value, or with a value beyond
  ±1000, are silently dropped.
- Text is not kerned. The legacy renderer applies the font's kerning, which
  changes nothing in this fixture's image; other text could differ.

### From HANDOFF section 6

- Month-label overlap and endpoint-label collisions are guarded by one
  placement routine for every label. It keeps the usual place if free, else
  nudges, then abbreviates, and leaves out a label with no free place. The
  title is never moved or left out.
  - Month labels carry no year. Each stays centred within its own band; only
    the first and last may move outwards. A long history therefore shows only
    some months, and which of two near-equal bands keeps its name can depend
    on a pixel of width.
  - No label is drawn over the series or axes; an endpoint label moves at
    most 48px before it is left out.
- Repeated timestamps are kept and drawn, as before.
- Month bands start at the first reading of each month, and a narrowed history
  window follows the legacy rule, as the section asks. Covering all readings
  by default departs from its history window.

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
