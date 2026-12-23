// Draws the weight chart of the legacy renderer onto #chart. Every shape is an
// absolutely positioned box on whole pixels, so nothing is antialiased but text.
// Classic script: the engine does not run ES modules.
(function () {
  var GRID_STEP = 5;
  // Larger magnitudes are not weights, and would draw gridlines without end.
  var VALUE_LIMIT = 1000;
  var LEFT = 64, RIGHT = 768, TOP = 64, BOTTOM = 426;
  var PLOT_WIDTH = RIGHT - LEFT, PLOT_HEIGHT = BOTTOM - TOP;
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

  // text places content where the legacy renderer's drawTTF(x, y) did, one
  // character per box. Unlike drawTTF, which kerns, the port omits kerning on
  // purpose. align is the fraction of the text's
  // width that lies left of x: 0, 0.5 or 1.
  function text(style, x, y, content, align) {
    var characters = Array.from(String(content));
    var width = characters.reduce(function (sum, c) { return sum + advance(style, c); }, 0);
    x -= align === 1 ? width : align ? Math.floor(width / 2) : 0;
    characters.forEach(function (c) {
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

  // line marks the pixels of a Bresenham line, merging horizontal runs.
  function line(x0, y0, x1, y1) {
    var dx = Math.abs(x1 - x0), dy = Math.abs(y1 - y0);
    var sx = x0 < x1 ? 1 : -1, sy = y0 < y1 ? 1 : -1;
    var err = dx - dy, runStart = x0;
    for (;;) {
      var done = x0 === x1 && y0 === y1;
      var e = 2 * err, nextX = x0, nextY = y0;
      if (!done && e > -dy) { err -= dy; nextX += sx; }
      if (!done && e < dx) { err += dx; nextY += sy; }
      if (done || nextY !== y0) {
        box("ink", Math.min(runStart, x0), y0, Math.abs(x0 - runStart) + 1, 1);
        if (done) return;
        runStart = nextX;
      }
      x0 = nextX;
      y0 = nextY;
    }
  }

  function drawMonthBands(points, xAt) {
    var starts = points.filter(function (p, i) {
      return i === 0 || p.at.getMonth() !== points[i - 1].at.getMonth() ||
        p.at.getFullYear() !== points[i - 1].at.getFullYear();
    });
    starts.forEach(function (p, i) {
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
      text("body", Math.floor((from + to) / 2), BOTTOM + 10, MONTH_NAMES[month], 0.5);
    });
  }

  function monthAndYear(date) {
    return MONTH_NAMES[date.getMonth()] + " " + date.getFullYear();
  }

  function pad(n) {
    return (n < 10 ? "0" : "") + n;
  }

  function drawTimestamp() {
    var t = new Date(window.renderContext.generatedAt * 1000);
    var stamp = t.getFullYear() + "/" + pad(t.getMonth() + 1) + "/" + pad(t.getDate()) +
      " " + pad(t.getHours()) + ":" + pad(t.getMinutes());
    text("small", RIGHT, 462, stamp, 1);
  }

  function draw() {
    var data = window.data || {};
    var title = data.title || "";
    var unit = data.unit || "";
    var points = usableReadings(data);
    if (points.length) points = historyWindow(points);

    text("title", LEFT, 5, title, 0);
    drawTimestamp();
    if (points.length < 2) {
      console.error("chart: need at least two readings, have " + points.length);
      text("body", (LEFT + RIGHT) / 2, (TOP + BOTTOM) / 2, "Not enough readings", 0.5);
      return;
    }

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

    text("body", LEFT, 34, monthAndYear(first.at) + " \u2014 " + monthAndYear(last.at), 0);
    var change = last.value - first.value;
    text("body", RIGHT, 34, (change >= 0 ? "+" : "") + formatTenths(change) + " " + unit, 1);

    drawMonthBands(points, xAt);

    box("ink", LEFT, BOTTOM, PLOT_WIDTH, 1);
    box("ink", LEFT, TOP, 1, PLOT_HEIGHT);
    box("ink", RIGHT, TOP, 1, PLOT_HEIGHT);
    for (var value = min; value <= max; value += GRID_STEP) {
      box("ink", LEFT, yAt(value), PLOT_WIDTH, 1);
      text("body", 30, yAt(value) - 9, value.toFixed(0), 0);
    }

    points.forEach(function (p, i) {
      var x = xAt(p.at), y = yAt(p.value);
      if (i === 0) {
        box("ink", x, y, 1, 1);
      } else {
        line(xAt(points[i - 1].at), yAt(points[i - 1].value), x, y);
      }
    });

    text("body", LEFT + 8, yAt(first.value) - 18, formatTenths(first.value), 0);
    text("body", RIGHT - 42, yAt(last.value) - 18, formatTenths(last.value), 0);
  }

  draw();
})();
