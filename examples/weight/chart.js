// Draws the weight chart of the legacy renderer onto #chart. Every shape is an
// absolutely positioned box on whole pixels, so nothing is antialiased but text.
// Classic script: the engine does not run ES modules.
(function () {
  var GRID_STEP = 5;
  // Larger magnitudes are not weights, and would draw gridlines without end.
  var VALUE_LIMIT = 1000;
  var LEFT = 64, RIGHT = 768, TOP = 64, BOTTOM = 426;
  var PLOT_WIDTH = RIGHT - LEFT, PLOT_HEIGHT = BOTTOM - TOP;
  var CANVAS_WIDTH = 800;
  // Labels of neighbouring months collide only when they share more than the
  // side bearings, the blank pixel on each side of the outermost glyphs.
  var LABEL_SLACK = 2;
  // Rows of a body line box that digits can ink: [top, bottom) below its top.
  var DIGIT_TOP = 3, DIGIT_BOTTOM = 16;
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
  // purpose. align is the fraction of the text's
  // width that lies left of x: 0, 0.5 or 1.
  function text(style, x, y, content, align) {
    var width = textWidth(style, content);
    x -= align === 1 ? width : align ? Math.floor(width / 2) : 0;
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

  // Black boxes drawn so far, which endpoint labels must stay clear of.
  var inked = [];
  function ink(x, y, width, height) {
    box("ink", x, y, width, height);
    inked.push({ x: x, y: y, width: width, height: height });
  }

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

  // placeMonthLabels sets x on each label to draw, leaving it unset to hide it.
  // A label stays centred under its band (but on the canvas) unless it would
  // collide with that of a wider band. Then the first and last may move outward,
  // as far as still reaches under the middle of their band. Where labels between
  // two have been left out, those two keep a space apart, or they would read as
  // one word.
  function placeMonthLabels(labels) {
    var space = advance("body", " ");
    var placed = [];
    labels.slice().sort(function (a, b) {
      return b.bandWidth - a.bandWidth || b.center - a.center;
    }).forEach(function (label) {
      var width = label.width;
      var x = Math.max(0, Math.min(CANVAS_WIDTH - width, label.center - Math.floor(width / 2)));
      var index = labels.indexOf(label);
      var collides = placed.some(function (other) {
        var shared = Math.min(x + width, other.x + other.width) - Math.max(x, other.x);
        return shared > (Math.abs(index - labels.indexOf(other)) === 1 ? LABEL_SLACK : -space);
      });
      if (collides && label === labels[0]) {
        x = Math.min.apply(null, placed.map(function (other) { return other.x; })) - space - width;
        collides = x < Math.max(0, label.center - width);
      } else if (collides && label === labels[labels.length - 1]) {
        x = Math.max.apply(null, placed.map(function (other) { return other.x + other.width; })) + space;
        collides = x > Math.min(CANVAS_WIDTH - width, label.center);
      }
      if (!collides) {
        label.x = x;
        placed.push(label);
      }
    });
  }

  function drawMonthBands(points, xAt) {
    var starts = points.filter(function (p, i) {
      return i === 0 || p.at.getMonth() !== points[i - 1].at.getMonth() ||
        p.at.getFullYear() !== points[i - 1].at.getFullYear();
    });
    var labels = starts.map(function (p, i) {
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
      var name = MONTH_NAMES[month];
      return { name: name, width: textWidth("body", name), bandWidth: to - from,
        center: Math.floor((from + to) / 2) };
    });
    placeMonthLabels(labels);
    labels.forEach(function (label) {
      if ("x" in label) text("body", label.x, BOTTOM + 10, label.name, 0);
    });
  }

  // clearOfInk reports whether digits in a line box at (x, top) would be at least
  // margin pixels away from every inked box.
  function clearOfInk(x, top, width, margin) {
    return !inked.some(function (b) {
      return b.x < x + width + margin && b.x + b.width > x - margin &&
        b.y < top + DIGIT_BOTTOM + margin && b.y + b.height > top + DIGIT_TOP - margin;
    });
  }

  // endpointLabel writes value above its point, at height y. If that would cross
  // the series or a gridline, it takes the nearest clear place in the plot below
  // or above instead, and is left out if there is none within LABEL_REACH.
  function endpointLabel(x, y, value) {
    var content = formatTenths(value);
    var width = textWidth("body", content);
    x = Math.min(x, RIGHT - 1 - width);
    var top = y - 18;
    if (!clearOfInk(x, top, width, 0)) {
      var candidates = [];
      for (var d = 0; d <= LABEL_REACH; d++) candidates.push(y + d, y - 19 - d);
      top = candidates.find(function (t) {
        return t + DIGIT_TOP > TOP && t + DIGIT_BOTTOM <= BOTTOM && clearOfInk(x, t, width, 1);
      });
    }
    if (top !== undefined) text("body", x, top, content, 0);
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

    ink(LEFT, BOTTOM, PLOT_WIDTH, 1);
    ink(LEFT, TOP, 1, PLOT_HEIGHT);
    ink(RIGHT, TOP, 1, PLOT_HEIGHT);
    for (var value = min; value <= max; value += GRID_STEP) {
      ink(LEFT, yAt(value), PLOT_WIDTH, 1);
      text("body", 30, yAt(value) - 9, value.toFixed(0), 0);
    }

    var columns = [];
    points.forEach(function (p, i) {
      var from = points[i && i - 1];
      line(columns, xAt(from.at), yAt(from.value), xAt(p.at), yAt(p.value));
    });
    drawColumns(columns);

    endpointLabel(LEFT + 8, yAt(first.value), first.value);
    endpointLabel(RIGHT - 42, yAt(last.value), last.value);
  }

  draw();
})();
