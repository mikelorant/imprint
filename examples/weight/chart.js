// Draws the weight chart of the legacy renderer onto #chart. Every shape is an
// absolutely positioned box on whole pixels, so nothing is antialiased but text.
// Classic script: the engine does not run ES modules.
(function () {
  var GRID_STEP = 5;
  // Larger magnitudes are not weights, and would draw gridlines without end.
  var VALUE_LIMIT = 1000;
  var LEFT = 64, RIGHT = 768, TOP = 64, BOTTOM = 426;
  var PLOT_WIDTH = RIGHT - LEFT, PLOT_HEIGHT = BOTTOM - TOP;
  var CANVAS_WIDTH = 800, CANVAS_HEIGHT = 480;
  // Rows of a line box that text can ink start this far below its top, and end
  // at the baseline, or this much lower with a descender.
  var INK_TOP = 3, DESCENT = 4;
  // Labels one above another stay this far apart.
  var LINE_GAP = 2;
  // How far an endpoint label may move from beside its point.
  var LABEL_REACH = 48;
  // Distance from the top of a line box to its baseline, as laid out, and from
  // the y the legacy renderer was given to its baseline.
  var BASELINE = { title: 23, body: 15, small: 9 };
  var LEGACY_ASCENT = { title: 23, body: 15, small: 10 };
  var MONTH_NAMES = ["January", "February", "March", "April", "May", "June",
    "July", "August", "September", "October", "November", "December"];

  var chart = document.getElementById("chart");

  function box(className, x, y, width, height) {
    var el = document.createElement("div");
    el.className = className;
    el.style.left = x + "px";
    el.style.top = y + "px";
    el.style.width = width + "px";
    el.style.height = height + "px";
    chart.appendChild(el);
    return el;
  }

  function label(style, content, x, y) {
    var el = document.createElement("div");
    el.className = "text " + style;
    el.textContent = content;
    el.style.left = x + "px";
    el.style.top = y + "px";
    chart.appendChild(el);
    return el;
  }

  // advance is a character's width in whole pixels, rounded as the legacy
  // renderer's hinted font face did: to 1/64 px first, then to 1 px.
  var advances = {};
  function advance(style, character) {
    var key = style + character;
    if (!(key in advances)) {
      var el = label(style, character, 0, 0);
      advances[key] = Math.round(Math.round(el.getBoundingClientRect().width * 64) / 64);
      chart.removeChild(el);
    }
    return advances[key];
  }

  function textWidth(style, content) {
    return Array.from(String(content)).reduce(function (sum, c) { return sum + advance(style, c); }, 0);
  }

  // text places content where the legacy renderer's drawTTF(x, y) did, one
  // character per box. Unlike drawTTF, which kerns, the port omits kerning on
  // purpose.
  function text(style, x, y, content) {
    Array.from(String(content)).forEach(function (c) {
      if (c !== " ") label(style, c, x, y + LEGACY_ASCENT[style] - BASELINE[style]);
      x += advance(style, c);
    });
  }

  // historyWindow keeps every reading, unless the package narrows the window
  // with <div id="chart" data-history-months="8">: then it keeps those from the
  // first day of the latest reading's month, minus that many months, in the
  // render timezone.
  function historyWindow(readings) {
    var setting = chart.getAttribute("data-history-months");
    if (setting === null) return readings;
    var months = Number(setting);
    if (!Number.isInteger(months) || months < 1) {
      throw new Error("chart: data-history-months must be a positive whole number, not \"" + setting + "\"");
    }
    var latest = readings[readings.length - 1].at;
    var cutoff = new Date(latest.getFullYear(), latest.getMonth() - months, 1);
    return readings.filter(function (r) { return r.at >= cutoff; });
  }

  // formatTenths is Go's "%.1f": toFixed(1) differs only on an exact binary tie
  // (an odd number of quarters), which it rounds away from zero, not to even.
  function formatTenths(value) {
    if (Number.isInteger(value * 4) && !Number.isInteger(value * 2)) {
      var below = Math.floor(value * 10);
      value = (below % 2 === 0 ? below : below + 1) / 10;
    }
    return value.toFixed(1);
  }
  window.formatTenths = formatTenths; // for the tests

  // usableReadings drops entries without a finite timestamp (in seconds) and a
  // value within VALUE_LIMIT, and sorts the rest. Repeated timestamps are kept, as before.
  function usableReadings(data) {
    var readings = (data && data.readings) || [];
    return readings.filter(function (r) {
      return r && Number.isFinite(r.timestamp) && Number.isFinite(r.value) &&
        Math.abs(r.value) <= VALUE_LIMIT &&
        Number.isFinite(new Date(r.timestamp * 1000).getTime());
    }).map(function (r) {
      return { at: new Date(r.timestamp * 1000), value: r.value };
    }).sort(function (a, b) { return a.at - b.at; });
  }

  // Black boxes drawn so far, and the pixels taken by the labels placed so far.
  var inked = [], labelled = [];
  function ink(x, y, width, height) {
    box("ink", x, y, width, height);
    inked.push({ left: x, right: x + width, top: y, bottom: y + height });
  }

  // inkBox is what content can ink when text() writes it at (x, y).
  function inkBox(style, x, y, content) {
    var top = y + LEGACY_ASCENT[style] - BASELINE[style];
    var descent = /[gjpqy]/.test(content) ? DESCENT : 0;
    return { left: x, right: x + textWidth(style, content),
      top: top + INK_TOP, bottom: top + BASELINE[style] + 1 + descent };
  }

  function overlaps(a, b, gapX, gapY) {
    return a.left < b.right + gapX && a.right > b.left - gapX &&
      a.top < b.bottom + gapY && a.bottom > b.top - gapY;
  }

  // placeLabel is how every label reaches the chart. It writes the first of the
  // candidates {x, y, content} that lies within bounds (if given), is apart from
  // every label placed before (a word space, or LINE_GAP rows) and is clear of
  // the series and axes, and returns whether there was one.
  // The first candidate, the usual place, may touch ink; others keep 1px off.
  // Callers therefore place labels most important first, and list candidates
  // best first: the usual place, nudged ones, then the same for shorter wording.
  // A label with no free candidate is left out.
  function placeLabel(style, bounds, candidates) {
    var space = advance(style, " ");
    return candidates.some(function (c, i) {
      var area = inkBox(style, c.x, c.y, c.content);
      var margin = i ? 1 : 0;
      if (bounds && (area.left < bounds.left || area.right > bounds.right ||
          area.top < bounds.top || area.bottom > bounds.bottom)) return false;
      if (labelled.some(function (other) { return overlaps(area, other, space, LINE_GAP); })) return false;
      if (inked.some(function (other) { return overlaps(area, other, margin, margin); })) return false;
      labelled.push(area);
      text(style, c.x, c.y, c.content);
      return true;
    });
  }

  var CANVAS = { left: 0, right: CANVAS_WIDTH, top: 0, bottom: CANVAS_HEIGHT };
  var PLOT = { left: LEFT + 1, right: RIGHT, top: TOP + 1, bottom: BOTTOM };
  var BELOW_PLOT = { left: 0, right: CANVAS_WIDTH, top: BOTTOM + 1, bottom: CANVAS_HEIGHT };

  // line marks the pixels of a Bresenham line in columns[x][y].
  function line(columns, x0, y0, x1, y1) {
    var dx = Math.abs(x1 - x0), dy = Math.abs(y1 - y0);
    var sx = x0 < x1 ? 1 : -1, sy = y0 < y1 ? 1 : -1;
    var err = dx - dy;
    for (;;) {
      (columns[x0] || (columns[x0] = []))[y0] = true;
      if (x0 === x1 && y0 === y1) return;
      var e = 2 * err;
      if (e > -dy) { err -= dy; x0 += sx; }
      if (e < dx) { err += dx; y0 += sy; }
    }
  }

  // drawColumns draws the marked pixels as one box per vertical run. A box per
  // line segment would exhaust the engine's script heap on years of readings.
  function drawColumns(columns) {
    columns.forEach(function (rows, x) {
      var start;
      rows.forEach(function (_, y) {
        if (start === undefined) start = y;
        if (!rows[y + 1]) {
          ink(x, start, 1, y - start + 1);
          start = undefined;
        }
      });
    });
  }

  // drawMonthBands draws the stipple and boundary of each month, and returns
  // where to label them.
  function drawMonthBands(points, xAt) {
    var starts = points.filter(function (p, i) {
      return i === 0 || p.at.getMonth() !== points[i - 1].at.getMonth() ||
        p.at.getFullYear() !== points[i - 1].at.getFullYear();
    });
    return starts.map(function (p, i) {
      var from = xAt(p.at);
      var to = i + 1 < starts.length ? xAt(starts[i + 1].at) : RIGHT;
      var month = p.at.getMonth();
      // Even-numbered months: getMonth() counts from zero.
      if (month % 2 === 1 && to > from) {
        var band = box("stipple", from, TOP, to - from, PLOT_HEIGHT);
        // Keep the tile in phase with the canvas, not with the band.
        band.style.backgroundPosition = -(from % 4) + "px " + -(TOP % 4) + "px";
      }
      box("boundary", from, TOP, 1, PLOT_HEIGHT);
      return { name: MONTH_NAMES[month], from: from, to: to, center: Math.floor((from + to) / 2) };
    });
  }

  // nudged lists (x, y), then places ever further right and left of it, up to
  // the reach on each side.
  function nudged(x, y, content, reachLeft, reachRight) {
    var candidates = [{ x: x, y: y, content: content }];
    for (var d = 1; d <= Math.max(reachLeft, reachRight); d++) {
      if (d <= reachRight) candidates.push({ x: x + d, y: y, content: content });
      if (d <= reachLeft) candidates.push({ x: x - d, y: y, content: content });
    }
    return candidates;
  }

  // labelMonths centres each name under its band. Names whose usual places are
  // apart from each other are written first, so a neighbour cannot be nudged
  // into one; the rest follow, wider bands first. A name may move only while
  // its centre stays in its band, then is shortened. The first and last names
  // may also move outwards, until only their end is under the middle of their
  // band.
  function labelMonths(bands) {
    var labels = bands.map(function (band, i) {
      var candidates = [band.name, band.name.slice(0, 3)].reduce(function (all, name) {
        var half = Math.floor(textWidth("body", name) / 2);
        var left = i === 0 ? half : Math.min(half, band.center - band.from);
        var right = i === bands.length - 1 ? half : Math.min(half, band.to - 1 - band.center);
        return all.concat(nudged(band.center - half, BOTTOM + 10, name, left, right));
      }, []);
      return { band: band, candidates: candidates };
    }).sort(function (a, b) {
      return (b.band.to - b.band.from) - (a.band.to - a.band.from) || b.band.center - a.band.center;
    });
    var space = advance("body", " ");
    var usual = labels.map(function (label) {
      var c = label.candidates[0];
      return inkBox("body", c.x, c.y, c.content);
    });
    labels.filter(function (label, i) {
      var contested = usual.some(function (other, j) {
        return j !== i && overlaps(usual[i], other, space, LINE_GAP);
      });
      return contested || !placeLabel("body", BELOW_PLOT, label.candidates.slice(0, 1));
    }).forEach(function (label) {
      placeLabel("body", BELOW_PLOT, label.candidates);
    });
  }

  // endpointLabel writes value above its point, at height y. If that place is
  // taken, it takes the nearest free one in the plot below or above, and is left
  // out if there is none within LABEL_REACH.
  function endpointLabel(x, y, value) {
    var content = formatTenths(value);
    x = Math.min(x, RIGHT - 1 - textWidth("body", content));
    var candidates = [{ x: x, y: y - 18, content: content }];
    for (var d = 0; d <= LABEL_REACH; d++) {
      candidates.push({ x: x, y: y + d, content: content }, { x: x, y: y - 19 - d, content: content });
    }
    placeLabel("body", PLOT, candidates);
  }

  // monthAndYear writes "April 2026", or with length 3 "Apr 2026".
  function monthAndYear(date, length) {
    return MONTH_NAMES[date.getMonth()].slice(0, length) + " " + date.getFullYear();
  }

  function pad(n) {
    return (n < 10 ? "0" : "") + n;
  }

  function drawTimestamp() {
    var t = new Date(window.renderContext.generatedAt * 1000);
    var stamp = t.getFullYear() + "/" + pad(t.getMonth() + 1) + "/" + pad(t.getDate()) +
      " " + pad(t.getHours()) + ":" + pad(t.getMinutes());
    placeLabel("small", CANVAS, [{ x: RIGHT - textWidth("small", stamp), y: 462, content: stamp }]);
  }

  function draw() {
    var data = window.data || {};
    var title = data.title || "";
    var unit = data.unit || "";
    var points = usableReadings(data);
    if (points.length) points = historyWindow(points);
    if (points.length < 2) {
      throw new Error("chart: need at least two readings, have " + points.length);
    }
    // The title is never moved or left out, however long it is.
    placeLabel("title", null, [{ x: LEFT, y: 5, content: title }]);
    drawTimestamp();

    var first = points[0], last = points[points.length - 1];
    var values = points.map(function (p) { return p.value; });
    var min = Math.floor(Math.min.apply(null, values) / GRID_STEP) * GRID_STEP;
    var max = Math.ceil(Math.max.apply(null, values) / GRID_STEP) * GRID_STEP;
    if (max === min) max = min + GRID_STEP;
    var span = last.at - first.at;
    function xAt(at) {
      return span > 0 ? LEFT + Math.trunc((at - first.at) / span * PLOT_WIDTH) : LEFT;
    }
    function yAt(value) {
      return BOTTOM - Math.trunc((value - min) / (max - min) * PLOT_HEIGHT);
    }

    var difference = last.value - first.value;
    var change = (difference >= 0 ? "+" : "") + formatTenths(difference) + " " + unit;
    placeLabel("body", CANVAS, [{ x: RIGHT - textWidth("body", change), y: 34, content: change }]);
    placeLabel("body", CANVAS, [undefined, 3].map(function (length) {
      var range = monthAndYear(first.at, length) + " \u2014 " + monthAndYear(last.at, length);
      return { x: LEFT, y: 34, content: range };
    }));

    var bands = drawMonthBands(points, xAt);

    ink(LEFT, BOTTOM, PLOT_WIDTH, 1);
    ink(LEFT, TOP, 1, PLOT_HEIGHT);
    ink(RIGHT, TOP, 1, PLOT_HEIGHT);
    var ticks = [];
    for (var value = min; value <= max; value += GRID_STEP) {
      ink(LEFT, yAt(value), PLOT_WIDTH, 1);
      ticks.push(value);
    }
    // The ends of the scale are labelled first; crowded numbers between them are
    // left out. A long number starts further left, off the axis.
    [min, max].concat(ticks.slice(1, -1)).forEach(function (value) {
      var tick = value.toFixed(0);
      var x = Math.min(30, LEFT - 2 - textWidth("body", tick));
      placeLabel("body", CANVAS, [{ x: x, y: yAt(value) - 9, content: tick }]);
    });

    var columns = [];
    points.forEach(function (p, i) {
      var from = points[i && i - 1];
      line(columns, xAt(from.at), yAt(from.value), xAt(p.at), yAt(p.value));
    });
    drawColumns(columns);

    labelMonths(bands);
    endpointLabel(RIGHT - 42, yAt(last.value), last.value);
    endpointLabel(LEFT + 8, yAt(first.value), first.value);
  }

  draw();
})();
