// 运行状态：每项数据一行，左边是现在的数值，右边是同一项的走势。
// 左边一直是现在的。指到曲线上某个时间，每一行在竖线旁边写那个时间的数值。
// 放大：先点一下位置再按 +，用鼠标也可以直接拖选一段。

const LEVEL_TEXT = { warning: () => t("High"), critical: () => t("Critical") };
const LOW_TEXT = { warning: () => t("Low"), critical: () => t("Very low") };
const percentText = (v) => [String(Math.round(v)), "%"];
const degreeText = (v) => [String(Math.round(v)), "°C"];
const speedText = (v) => {
  const [number, unit] = sizeText(v).split(" ");
  return [number, `${unit}/s`];
};

const voltageText = (v) => (v == null ? "" : `${v.toFixed(2)} V`);

const coresText = (count) => (count === 1 ? t("1 core") : t("{count} cores", { count: count ?? "?" }));

// warning / critical 是提醒的界线；树莓派约 80°C 开始降频
// series 是这一项在走势数据里的位置。from: 0 的从零画起，其他的只画有变化的范围
// detail 是指到曲线时，跟在数值后面的内容
const GAUGES = [
  {
    label: () => t("CPU"), series: 1, format: percentText, from: 0, warning: 85, critical: 95,
    now: (s) => s.cpu_percent,
    notes: (s) => [
      joinText([coresText(info.hardware?.cores), s.cpu_mhz != null && `${(s.cpu_mhz / 1000).toFixed(1)} GHz`]),
      s.load1 != null && t("Load {load}", { load: s.load1.toFixed(2) }),
    ],
  },
  {
    // 不是每台主机都读得到
    label: () => t("GPU"), series: 6, format: percentText, from: 0, optional: true,
    now: (s) => s.gpu_percent,
    notes: () => [info.hardware?.gpu],
  },
  {
    label: () => t("Memory"), series: 2, format: percentText, warning: 80, critical: 90,
    now: (s) => s.memory?.percent,
    notes: (s) => [usageText(s.memory), s.swap && t("Swap {usage}", { usage: usageText(s.swap) })],
  },
  {
    label: () => t("Temp"), series: 3, format: degreeText, warning: 70, critical: 80,
    now: (s) => s.temperature,
    notes: (s) => [s.fan_rpm != null && (s.fan_rpm > 0 ? t("Fan {speed} RPM", { speed: Math.round(s.fan_rpm) }) : t("Fan stopped"))],
  },
  {
    // 在设置里打开、读得到才显示。low 表示越低越要提醒
    label: () => t("Battery"), series: 7, format: percentText, optional: true, low: true, warning: 20, critical: 10,
    now: (s) => s.battery?.percent,
    off: (s) => s.battery === null,
    notes: (s) => [voltageText(s.battery.voltage)],
    detail: (point) => voltageText(point[8]),
  },
  {
    label: () => t("Download"), series: 4, format: speedText, from: 0,
    now: (s) => s.network?.rx_per_sec,
    notes: (s) => [s.network && t("Total {size}", { size: sizeText(s.network.rx_total) })],
  },
  {
    label: () => t("Upload"), series: 5, format: speedText, from: 0,
    now: (s) => s.network?.tx_per_sec,
    notes: (s) => [s.network && t("Total {size}", { size: sizeText(s.network.tx_total) })],
  },
  {
    // 硬盘变化很慢，用用量条代替走势
    label: () => t("Disk"), format: percentText, bar: true, warning: 80, critical: 90,
    now: (s) => s.disk?.percent,
    notes: (s) => [usageText(s.disk), s.ssd_temperature != null && `SSD ${Math.round(s.ssd_temperature)}°C`],
  },
];

// 放大和缩小时依次经过的范围，单位为秒
const RANGES = { "10m": 600, "1h": 3600, "6h": 21600, "24h": 86400, "7d": 604800 };
const LONGEST = RANGES["7d"];
const SHORTEST_PICK = 60; // 拖选太短时至少看一分钟

let shown = { range: "1h" }; // 最近一段用 range，过去的某一段用 from 和 to
let chartData = null;
let chartLoadedAt = 0;
let chartSeq = 0;
let axisFrom = 0; // 图上最左和最右的时间
let axisTo = 0;
let cursor = null; // 指到的是第几个点
let focusAt = null; // 点过的时间
let drag = null; // 正在用鼠标拖选
let touching = false; // 用手指指的，数值要离远一点才不会被挡住

const gaugeRows = GAUGES.map((gauge) => {
  const row = document.createElement("div");
  row.className = `gauge${gauge.bar ? " bar" : ""}${gauge.optional ? " hidden" : ""}`;
  row.innerHTML = `
    <div class="gauge-name"><span class="gauge-label"></span><span class="gauge-notes"></span></div>
    <div class="gauge-now"><span class="gauge-number">—</span><span class="gauge-unit"></span><span class="gauge-level"></span></div>
    <div class="${gauge.bar ? "gauge-bar" : "gauge-chart"}">${gauge.bar ? '<div class="fill"></div>' : ""}</div>
    <div class="gauge-range"></div>`;
  $("gauges").append(row);
  const find = (name) => row.querySelector(`.gauge-${name}`);
  return {
    gauge, row, label: find("label"), notes: find("notes"), number: find("number"), unit: find("unit"), level: find("level"),
    range: find("range"), chart: find("chart"), bar: find("bar"), scale: null, summary: [], hidden: Boolean(gauge.optional),
  };
});
const chartRows = gaugeRows.filter((r) => r.chart);
// 时间轴紧跟在曲线后面，硬盘没有曲线，排在时间轴下面
$("gauges").insertBefore($("axis"), gaugeRows.find((r) => r.bar).row);
for (const { bar } of gaugeRows) {
  if (!bar) continue;
  bar.setAttribute("role", "meter");
  bar.setAttribute("aria-valuemin", "0");
  bar.setAttribute("aria-valuemax", "100");
}

/* ---------- 数值 ---------- */

function renderGauges() {
  for (const r of gaugeRows) {
    const { gauge } = r;
    const value = status && gauge.now(status);
    const known = value != null;
    const past = (limit) => (gauge.low ? value <= limit : value >= limit);
    const level = !known || !gauge.warning ? "" : past(gauge.critical) ? "critical" : past(gauge.warning) ? "warning" : "";
    const [number, unit] = known ? gauge.format(value) : ["—", ""];

    if (gauge.optional && status) {
      const hide = gauge.off?.(status) || (gauge.now(status) == null && !seriesKnown(gauge.series));
      // 设置里刚打开时，图要重新画才有宽度
      if (r.row.classList.toggle("hidden", Boolean(hide)) !== r.hidden) requestAnimationFrame(drawCharts);
      r.hidden = Boolean(hide);
    }
    r.row.dataset.level = level;
    r.label.textContent = gauge.label();
    r.number.textContent = number;
    r.unit.textContent = unit;
    r.level.textContent = (gauge.low ? LOW_TEXT : LEVEL_TEXT)[level]?.() ?? "";
    if (status) {
      const notes = gauge.now(status) == null ? [t("No data")] : gauge.notes(status).filter(Boolean);
      r.notes.replaceChildren(
        ...notes.map((text) => {
          const span = document.createElement("span");
          span.textContent = text;
          return span;
        }),
      );
    }
    if (r.chart) showLines(r.range, r.summary);
    if (r.bar) {
      r.bar.setAttribute("aria-label", gauge.label());
      r.bar.querySelector(".fill").style.width = `${known ? Math.min(Math.max(value, 0), 100) : 0}%`;
      if (known) r.bar.setAttribute("aria-valuenow", Math.round(value));
    }
  }
}

const seriesKnown = (series) => chartData?.points.some((p) => p[series] != null) ?? false;
const scaleText = (gauge, v) => valueText(gauge, v).replace(/\.0(?= )/, "");
const valueText = (gauge, v) => gauge.format(v).join(gauge.format === speedText ? " " : "");

function showLines(parent, lines) {
  parent.replaceChildren(
    ...lines.map((line) => {
      const span = document.createElement("span");
      span.textContent = line;
      return span;
    }),
  );
}

/* ---------- 走势 ---------- */

const clock = (seconds, precise = false) =>
  new Date(seconds * 1000).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", second: precise ? "2-digit" : undefined });
const day = (seconds) =>
  new Date(seconds * 1000).toLocaleDateString(lang === "zh" ? "zh-CN" : "en-GB", { day: "numeric", month: "short" });
const dayAndClock = (seconds) => `${day(seconds)} ${clock(seconds)}`;

// 超过一天的图要写日期，放大到很细时要写秒
function pointTime(seconds) {
  if (axisTo - axisFrom > RANGES["24h"]) return dayAndClock(seconds);
  return clock(seconds, chartData.step < 60);
}

const TIME_STEPS = [60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800];

// 大屏幕上字会放大，刻度之间也要隔开多一点
const textSize = () => parseFloat(getComputedStyle($("axis")).fontSize);

// timeTicks 在整点、整天这样的时间放刻度，两个之间至少隔开一段距离
function timeTicks(width) {
  const span = axisTo - axisFrom;
  const step = TIME_STEPS.find((s) => (s / span) * width >= 6 * textSize()) ?? span;
  const zone = new Date(axisFrom * 1000).getTimezoneOffset() * 60;
  const ticks = [];
  for (let at = Math.ceil((axisFrom - zone) / step) * step + zone; at <= axisTo; at += step) ticks.push(at);
  return ticks;
}

// 半夜那一格写日期。看过去的某一段时，第一格也写，才知道是哪一天
function tickText(at, index) {
  const midnight = clock(at) === "00:00";
  if (midnight) return day(at);
  return index === 0 && !shown.range && day(at) !== day(hostNow()) ? dayAndClock(at) : clock(at);
}

function drawAxis(width) {
  const labels = timeTicks(width).map((at, i) => {
    const span = document.createElement("span");
    span.textContent = tickText(at, i);
    span.dataset.at = at;
    return span;
  });
  $("axis").replaceChildren(...labels);
  let end = -Infinity;
  for (const label of labels) {
    const half = label.offsetWidth / 2;
    const left = Math.min(Math.max(((label.dataset.at - axisFrom) / (axisTo - axisFrom)) * width, half), width - half);
    // 靠边的会被推进来，碰到前一个就不写
    if (left - half < end + 8) {
      label.remove();
      continue;
    }
    label.style.left = `${left}px`;
    end = left + half;
  }
}

// 数值刻度：选一个刚好放得下的整数
const NICE = [1, 2, 5, 10, 20, 50, 100, 200, 500];

function valueScale(gauge, known) {
  const top = Math.max(...known);
  if (gauge.format === speedText) {
    let unit = 1024;
    while (top > 500 * unit) unit *= 1024;
    return { low: 0, high: NICE.find((n) => n * unit >= top) * unit };
  }
  if (gauge.from === 0) return { low: 0, high: [10, 20, 50, 100].find((n) => n >= top) ?? 100 };
  const low = Math.floor(Math.min(...known) / 10) * 10;
  const high = Math.ceil(top / 10) * 10;
  return high - low >= 20 ? { low, high } : { low: Math.max(high - 20, 0), high: Math.max(high, 20) };
}

function svg(tag, attrs) {
  const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  return el;
}

const chartReady = () => chartData !== null && chartData.points.length >= 2;

function drawCharts() {
  if (!chartData) return;
  if (!chartReady()) {
    cursor = null;
    for (const r of chartRows) {
      r.chart.replaceChildren();
      r.summary = [];
    }
    $("axis").textContent = shown.range ? t("Collecting data") : t("No data");
    renderGauges();
    return;
  }
  // 刚开始记录时不显示一大片空白，但至少显示 10 分钟
  const { from, to, points } = chartData;
  axisFrom = shown.range ? Math.max(from, Math.min(points[0][0], to - 600)) : from;
  axisTo = to;
  for (const r of chartRows) if (!r.hidden && (!r.gauge.optional || seriesKnown(r.gauge.series))) drawChart(r, axisFrom, axisTo);
  drawAxis(chartRows[0].chart.clientWidth);
  const cursorTime = document.createElement("span");
  cursorTime.className = "axis-cursor hidden";
  $("axis").append(cursorTime);
  renderCursor();
  renderGauges();
}

function drawChart(r, from, to) {
  const { gauge, chart } = r;
  const width = chart.clientWidth;
  const height = chart.clientHeight;
  const { points, peaks, step, average, max } = chartData;
  const index = gauge.series;
  const known = [...points, ...peaks].map((p) => p[index]).filter((v) => v != null);
  const { low, high } = known.length ? valueScale(gauge, known) : { low: 0, high: 1 };
  const x = (at) => ((at - from) / (to - from)) * width;
  const y = (v) => height - 1 - ((v - low) / (high - low)) * (height - 2);

  r.summary = known.length
    ? [t("Max {value}", { value: valueText(gauge, max[index - 1]) }), t("Avg {value}", { value: valueText(gauge, average[index - 1]) })]
    : [];

  const root = svg("svg", {
    width, height, viewBox: `0 0 ${width} ${height}`, role: "img",
    "aria-label": t("{name} trend: {summary}", { name: gauge.label(), summary: joinText(r.summary) || t("No data") }),
  });
  const middle = (low + high) / 2;
  for (const v of [low, middle, high]) root.append(svg("line", { class: "chart-grid", x1: 0, x2: width, y1: y(v), y2: y(v) }));
  for (const at of timeTicks(width)) root.append(svg("line", { class: "chart-grid", x1: x(at), x2: x(at), y1: 0, y2: height }));
  if (gauge.warning && gauge.warning > low && gauge.warning < high) {
    root.append(svg("line", { class: "chart-limit", x1: 0, x2: width, y1: y(gauge.warning), y2: y(gauge.warning) }));
  }

  // 中间有缺数据的地方就断开，不连成假的直线
  const runs = [];
  let previous = null;
  points.forEach((p, i) => {
    const v = p[index];
    if (v == null) {
      previous = null;
      return;
    }
    if (previous === null || p[0] - previous > step * 2.5) runs.push([]);
    runs[runs.length - 1].push([x(p[0]), y(v), y(peaks[i][index])]);
    previous = p[0];
  });
  for (const run of runs) {
    const path = (list, which) => list.map((p) => `${p[0].toFixed(1)},${p[which].toFixed(1)}`).join("L");
    const line = path(run, 1);
    const [start, end] = [run[0][0].toFixed(1), run[run.length - 1][0].toFixed(1)];
    if (gauge.from === 0) root.append(svg("path", { class: "chart-area", d: `M${start},${height}L${line}L${end},${height}Z` }));
    // 平均线上方的浅色是这段时间里的最高值，这样短暂的高峰不会被平均掉
    root.append(
      svg("path", { class: "chart-peak", d: `M${path(run, 2)}L${path([...run].reverse(), 1)}Z` }),
      svg("path", { class: "chart-line", d: `M${line}` }),
    );
  }
  root.append(
    svg("rect", { class: "chart-select hidden", y: 0, height }),
    svg("line", { class: "chart-focus hidden", y1: 0, y2: height }),
    svg("line", { class: "chart-cursor hidden", y1: 0, y2: height }),
    svg("circle", { class: "chart-dot hidden", r: 4 }),
  );
  // 最新的一点
  const last = points[points.length - 1];
  if (shown.range && last[index] != null) root.append(svg("circle", { class: "chart-now", cx: x(last[0]), cy: y(last[index]), r: 3 }));
  // 数值刻度写在图里，盖在线上面
  if (known.length) {
    const size = textSize();
    const spots = [[high, size - 1], [low, height - 4], ...(height >= size * 5.3 ? [[middle, y(middle) + size / 3]] : [])];
    for (const [v, at] of spots) {
      if (v === 0) continue;
      const text = svg("text", { class: "chart-scale", x: 4, y: at });
      text.textContent = scaleText(gauge, v);
      root.append(text);
    }
  }
  const tip = document.createElement("span");
  tip.className = "chart-value hidden";
  chart.replaceChildren(root, tip);
  r.scale = { x, y };
}

function renderCursor() {
  const point = cursor === null ? null : chartData.points[cursor];
  const picked = drag?.moved ? pickedTimes() : null;
  const focused = focusAt !== null && focusAt >= axisFrom && focusAt <= axisTo;
  chartRows.forEach(({ chart, scale, gauge }) => {
    const part = (name) => chart.querySelector(`.chart-${name}`);
    if (!part("cursor")) return;
    const v = point && point[gauge.series];
    part("cursor").classList.toggle("hidden", !point);
    part("dot").classList.toggle("hidden", v == null);
    part("focus").classList.toggle("hidden", !focused);
    part("select").classList.toggle("hidden", !picked);
    if (focused) {
      part("focus").setAttribute("x1", scale.x(focusAt));
      part("focus").setAttribute("x2", scale.x(focusAt));
    }
    if (picked) {
      part("select").setAttribute("x", scale.x(picked[0]));
      part("select").setAttribute("width", scale.x(picked[1]) - scale.x(picked[0]));
    }
    if (!point) return;
    part("cursor").setAttribute("x1", scale.x(point[0]));
    part("cursor").setAttribute("x2", scale.x(point[0]));
    if (v != null) {
      part("dot").setAttribute("cx", scale.x(point[0]));
      part("dot").setAttribute("cy", scale.y(v));
    }
  });

  const label = $("axis").querySelector(".axis-cursor");
  $("axis").classList.toggle("picking", point !== null);
  $("gauges").classList.toggle("picking", point !== null);
  if (label) {
    label.classList.toggle("hidden", !point);
    if (point) {
      label.textContent = picked ? picked.map(pointTime).join(" – ") : pointTime(point[0]);
      const half = label.offsetWidth / 2;
      const width = $("axis").clientWidth;
      const at = picked ? (picked[0] + picked[1]) / 2 : point[0];
      label.style.left = `${Math.min(Math.max(chartRows[0].scale.x(at), half), width - half)}px`;
    }
  }
  renderPointed(point);
}

// renderPointed 在竖线旁边写指到的数值。先写完再一起量宽度，才不会反复排版
function renderPointed(point) {
  const tips = [];
  for (const { chart, scale, gauge } of chartRows) {
    const tip = chart.querySelector(".chart-value");
    if (!tip) continue;
    const v = point && point[gauge.series];
    tip.classList.toggle("hidden", v == null);
    tip.classList.remove("stacked");
    if (v == null) continue;
    const value = valueText(gauge, v);
    const peak = chartData.step > 5 ? chartData.peaks[cursor][gauge.series] : null;
    const peakText = peak == null ? value : valueText(gauge, peak);
    showLines(tip, [value, gauge.detail?.(point), peakText !== value && t("Max {value}", { value: peakText })].filter(Boolean));
    tips.push({ tip, y: scale.y(v) });
  }
  if (!tips.length) return;
  const gap = textSize() * (touching ? 2.5 : 0.75);
  const at = chartRows[0].scale.x(point[0]);
  const width = chartRows[0].chart.clientWidth;
  // 比半张图还宽的分成两行写，这样不管指到哪里，总有一边放得下
  const wide = tips.filter(({ tip }) => tip.offsetWidth + gap > width / 2);
  for (const { tip } of wide) tip.classList.add("stacked");
  const sizes = tips.map(({ tip }) => [tip.offsetWidth, tip.offsetHeight, tip.parentNode.clientHeight]);
  // 有一行放不下，就全部换到左边，不会左右不一
  const left = at + gap + Math.max(...sizes.map(([w]) => w)) > width;
  tips.forEach(({ tip, y }, i) => {
    const [w, h, room] = sizes[i];
    tip.style.left = `${Math.max(left ? at - gap - w : at + gap, 0)}px`;
    tip.style.top = `${Math.min(Math.max(y - h / 2, 0), room - h)}px`;
  });
}

function moveCursor(index) {
  cursor = index;
  renderCursor();
}

// nearest 是最接近某个时间的点
function nearest(at) {
  const { points } = chartData;
  let best = 0;
  points.forEach((p, i) => {
    if (Math.abs(p[0] - at) < Math.abs(points[best][0] - at)) best = i;
  });
  return best;
}

function timeAt(event) {
  const box = chartRows[0].chart.getBoundingClientRect();
  const part = Math.min(Math.max((event.clientX - box.left) / box.width, 0), 1);
  return axisFrom + part * (axisTo - axisFrom);
}

const pickedTimes = () => [Math.min(drag.start, drag.end), Math.max(drag.start, drag.end)];

function pickPoint(event) {
  if (!chartReady()) return;
  if (!event.target.closest(".gauge-chart")) {
    // 移到曲线左右两边就不再指着。上下两行之间的空隙不算，才不会一闪一闪
    const box = chartRows[0].chart.getBoundingClientRect();
    if (cursor !== null && !drag && (event.clientX < box.left || event.clientX > box.right)) moveCursor(null);
    return;
  }
  touching = event.pointerType === "touch";
  if (drag) {
    drag.end = timeAt(event);
    drag.moved ||= Math.abs(event.clientX - drag.x) > 5;
  }
  moveCursor(nearest(timeAt(event)));
}

/* ---------- 时间范围 ---------- */

const hostNow = () => chartData.now + (Date.now() - chartLoadedAt) / 1000;

async function loadCharts() {
  const seq = ++chartSeq;
  const query = shown.range ? `range=${shown.range}` : `from=${shown.from}&to=${shown.to}`;
  const loadedAt = Date.now();
  chartLoadedAt = loadedAt;
  try {
    const data = await getJSON(`/api/history?${query}`);
    if (seq !== chartSeq) return;
    const pointed = cursor === null ? null : chartData.points[cursor][0];
    chartData = data;
    drag = null;
    cursor = pointed === null || !chartReady() ? null : nearest(pointed);
    drawCharts();
  } catch {
    if (seq === chartSeq) chartLoadedAt = 0; // 下次刷新时重试
  } finally {
    if (seq === chartSeq) $("gauges").classList.remove("loading");
    renderTools();
  }
}

function show(next) {
  shown = next;
  cursor = null;
  $("gauges").classList.add("loading");
  renderTools();
  loadCharts();
}

// showPart 显示过去的某一段。碰到现在的话，就改成会一直更新的
function showPart(from, to) {
  const now = hostNow();
  const span = Math.min(to - from, LONGEST);
  const end = Math.min(Math.max(to, now - LONGEST + span), now);
  const range = Object.keys(RANGES).find((name) => Math.abs(RANGES[name] - span) < 1);
  if (range && now - end < span / 100) show({ range });
  else show({ from: Math.floor(end - span), to: Math.floor(end) });
}

const shownSpan = () => (shown.range ? RANGES[shown.range] : shown.to - shown.from);

function zoom(closer) {
  const spans = Object.values(RANGES);
  const next = closer ? spans.filter((s) => s < shownSpan()).pop() : spans.find((s) => s > shownSpan());
  if (!next || !chartData) return;
  const focused = closer && focusAt !== null && focusAt >= axisFrom && focusAt <= axisTo;
  if (shown.range && !focused) {
    show({ range: Object.keys(RANGES).find((name) => RANGES[name] === next) });
    return;
  }
  const center = focused ? focusAt : (shown.range ? hostNow() : (shown.from + shown.to) / 2);
  showPart(center - next / 2, center + next / 2);
}

function move(direction) {
  if (!chartData) return;
  const span = shownSpan();
  const to = (shown.range ? hostNow() : shown.to) + (direction * span) / 2;
  showPart(to - span, to);
}

function renderTools() {
  for (const button of document.querySelectorAll("[data-range]")) {
    button.setAttribute("aria-pressed", String(button.dataset.range === shown.range));
  }
  const span = shownSpan();
  $("zoomInBtn").disabled = !chartData || span <= RANGES["10m"];
  $("zoomOutBtn").disabled = !chartData || span >= LONGEST;
  $("laterBtn").disabled = !chartData || Boolean(shown.range);
  $("earlierBtn").disabled = !chartData || span >= LONGEST || (!shown.range && shown.from <= hostNow() - LONGEST + 60);
}

for (const button of document.querySelectorAll("[data-range]")) {
  button.addEventListener("click", () => {
    focusAt = null;
    show({ range: button.dataset.range });
  });
}
$("zoomInBtn").addEventListener("click", () => zoom(true));
$("zoomOutBtn").addEventListener("click", () => zoom(false));
$("earlierBtn").addEventListener("click", () => move(-1));
$("laterBtn").addEventListener("click", () => move(1));

$("gauges").addEventListener("pointerdown", (event) => {
  const chart = event.target.closest(".gauge-chart");
  if (!chart || !chartReady()) return;
  // 触屏上横向滑动是看数值，所以只有鼠标可以拖选
  if (event.pointerType === "mouse" && event.button === 0) {
    drag = { x: event.clientX, start: timeAt(event), end: timeAt(event), moved: false };
    chart.setPointerCapture(event.pointerId);
  }
  pickPoint(event);
});
$("gauges").addEventListener("pointermove", pickPoint);
$("gauges").addEventListener("pointerup", (event) => {
  if (!chartReady() || !event.target.closest(".gauge-chart")) return;
  const picked = drag?.moved ? pickedTimes() : null;
  drag = null;
  if (!picked) {
    focusAt = timeAt(event);
    renderCursor();
    return;
  }
  focusAt = null;
  const center = (picked[0] + picked[1]) / 2;
  const half = Math.max(picked[1] - picked[0], SHORTEST_PICK) / 2;
  showPart(center - half, center + half);
});
$("gauges").addEventListener("pointercancel", () => { drag = null; });
$("gauges").addEventListener("pointerleave", () => cursor !== null && !drag && moveCursor(null));
$("gauges").addEventListener("keydown", (event) => {
  const step = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
  if (!step || !chartReady()) return;
  event.preventDefault();
  touching = false;
  const last = chartData.points.length - 1;
  moveCursor(Math.min(Math.max((cursor ?? last + (step > 0 ? 0 : 1)) + step, 0), last));
  focusAt = chartData.points[cursor][0];
  renderCursor();
});
$("gauges").addEventListener("blur", () => cursor !== null && moveCursor(null));
new ResizeObserver(drawCharts).observe($("gauges"));
document.addEventListener("langchange", () => {
  renderGauges();
  drawCharts();
});
renderGauges();
renderTools();

// 图上多久多一个点，就多久取一次。过去的某一段不会变，不用再取
onRefresh.push((online) => {
  $("gauges").classList.toggle("stale", !online);
  renderGauges();
  const wait = Math.min(Math.max(chartData?.step ?? 0, 15), 300) * 1000;
  if (online && !drag && (chartLoadedAt === 0 || (shown.range && Date.now() - chartLoadedAt >= wait))) loadCharts();
});
