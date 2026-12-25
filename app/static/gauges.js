// 运行状态：每项数据一行，左边是现在的数值，右边是同一项的走势。
// 指到曲线上某个时间，所有行一起变成那个时间的数值。
// 放大：先点一下位置再按 +，用鼠标也可以直接拖选一段。

const CHART_HEIGHT = 48;
const LEVEL_TEXT = { warning: () => t("High"), critical: () => t("Critical") };
const percentText = (v) => [String(Math.round(v)), "%"];
const degreeText = (v) => [String(Math.round(v)), "°C"];
const speedText = (v) => {
  const [number, unit] = sizeText(v).split(" ");
  return [number, `${unit}/s`];
};

const coresText = (count) => (count === 1 ? t("1 core") : t("{count} cores", { count: count ?? "?" }));

// warning / critical 是提醒的界线；树莓派约 80°C 开始降频
const GAUGES = [
  {
    label: () => t("CPU"), format: percentText, min: 0, max: 100, warning: 85, critical: 95,
    now: (s) => s.cpu_percent,
    notes: (s) => [
      joinText([coresText(info.hardware?.cores), s.cpu_mhz != null && `${(s.cpu_mhz / 1000).toFixed(1)} GHz`]),
      s.load1 != null && t("Load {load}", { load: s.load1.toFixed(2) }),
    ],
  },
  {
    label: () => t("Memory"), format: percentText, min: 0, max: 100, warning: 80, critical: 90,
    now: (s) => s.memory?.percent,
    notes: (s) => [usageText(s.memory), s.swap && t("Swap {usage}", { usage: usageText(s.swap) })],
  },
  {
    label: () => t("Temp"), format: degreeText, min: 30, max: 90, warning: 70, critical: 80,
    now: (s) => s.temperature,
    notes: (s) => [s.fan_rpm != null && (s.fan_rpm > 0 ? t("Fan {speed} RPM", { speed: Math.round(s.fan_rpm) }) : t("Fan stopped"))],
  },
  {
    label: () => t("Download"), format: speedText, min: 0, max: 10240,
    now: (s) => s.network?.rx_per_sec,
    notes: (s) => [s.network && t("Total {size}", { size: sizeText(s.network.rx_total) })],
  },
  {
    label: () => t("Upload"), format: speedText, min: 0, max: 10240,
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

const gaugeRows = GAUGES.map((gauge) => {
  const row = document.createElement("div");
  row.className = "gauge";
  row.innerHTML = `
    <div class="gauge-name"><span class="gauge-label"></span><span class="gauge-notes"></span></div>
    <div class="gauge-now"><span class="gauge-number">—</span><span class="gauge-unit"></span><span class="gauge-level"></span></div>
    <div class="${gauge.bar ? "gauge-bar" : "gauge-chart"}">${gauge.bar ? '<div class="fill"></div>' : ""}</div>
    <div class="gauge-range"></div>`;
  $("gauges").append(row);
  const find = (name) => row.querySelector(`.gauge-${name}`);
  return {
    gauge, row, label: find("label"), notes: find("notes"), number: find("number"), unit: find("unit"), level: find("level"),
    range: find("range"), chart: find("chart"), bar: find("bar"), scale: null,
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
  const point = cursor === null ? null : chartData.points[cursor];
  for (const r of gaugeRows) {
    const { gauge } = r;
    const seriesIndex = chartRows.indexOf(r);
    const value = point && !gauge.bar ? point[seriesIndex + 1] : status && gauge.now(status);
    const known = value != null;
    const level = !known || !gauge.warning ? "" : value >= gauge.critical ? "critical" : value >= gauge.warning ? "warning" : "";
    const [number, unit] = known ? gauge.format(value) : ["—", ""];

    r.row.dataset.level = level;
    r.label.textContent = gauge.label();
    r.number.textContent = number;
    r.unit.textContent = unit;
    r.level.textContent = LEVEL_TEXT[level]?.() ?? "";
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
    if (r.bar) {
      r.bar.setAttribute("aria-label", gauge.label());
      r.bar.querySelector(".fill").style.width = `${known ? Math.min(Math.max(value, 0), 100) : 0}%`;
      if (known) r.bar.setAttribute("aria-valuenow", Math.round(value));
    }
  }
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

// 图太窄时少写一点，文字才不会挤在一起
function axisLabels() {
  const width = chartRows[0].chart.clientWidth;
  const times = width < 220 ? [axisFrom, axisTo] : [axisFrom, (axisFrom + axisTo) / 2, axisTo];
  if (axisTo - axisFrom > RANGES["24h"]) return times.map(width < 300 ? day : dayAndClock);
  if (shown.range) return times.map((at) => clock(at));
  return times.map((at, i) => (i === 0 || day(at) !== day(times[i - 1]) ? dayAndClock(at) : clock(at)));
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
    for (const { chart, range } of chartRows) {
      chart.replaceChildren();
      range.replaceChildren();
    }
    $("axis").textContent = shown.range ? t("Collecting data") : t("No data");
    renderGauges();
    return;
  }
  // 刚开始记录时不显示一大片空白，但至少显示 10 分钟
  const { from, to, points } = chartData;
  axisFrom = shown.range ? Math.max(from, Math.min(points[0][0], to - 600)) : from;
  axisTo = to;
  chartRows.forEach((r, i) => drawChart(r, i, axisFrom, axisTo));
  $("axis").replaceChildren(
    ...axisLabels().map((text) => {
      const span = document.createElement("span");
      span.textContent = text;
      return span;
    }),
  );
  const cursorTime = document.createElement("span");
  cursorTime.className = "axis-cursor hidden";
  $("axis").append(cursorTime);
  renderCursor();
}

function drawChart(r, index, from, to) {
  const { gauge, chart, range } = r;
  const width = chart.clientWidth;
  const { points, peaks, step, average, max } = chartData;
  const known = [...points, ...peaks].map((p) => p[index + 1]).filter((v) => v != null);
  const low = Math.min(gauge.min, ...known);
  const high = Math.max(gauge.max, ...known);
  const x = (t) => ((t - from) / (to - from)) * width;
  const y = (v) => CHART_HEIGHT - 1 - ((v - low) / (high - low)) * (CHART_HEIGHT - 2);
  const text = (v) => gauge.format(v).join(gauge.format === speedText ? " " : "");

  const summary = known.length
    ? [t("Max {value}", { value: text(max[index]) }), t("Avg {value}", { value: text(average[index]) })]
    : [];
  range.replaceChildren(
    ...summary.map((line) => {
      const span = document.createElement("span");
      span.textContent = line;
      return span;
    }),
  );

  const root = svg("svg", {
    width, height: CHART_HEIGHT, viewBox: `0 0 ${width} ${CHART_HEIGHT}`, role: "img",
    "aria-label": t("{name} trend: {summary}", { name: gauge.label(), summary: joinText(summary) || t("No data") }),
  });
  for (const lineY of [0.5, CHART_HEIGHT - 0.5]) {
    root.append(svg("line", { class: "chart-grid", x1: 0, x2: width, y1: lineY, y2: lineY }));
  }

  // 中间有缺数据的地方就断开，不连成假的直线
  const runs = [];
  let previous = null;
  points.forEach((p, i) => {
    const v = p[index + 1];
    if (v == null) {
      previous = null;
      return;
    }
    if (previous === null || p[0] - previous > step * 2.5) runs.push([]);
    runs[runs.length - 1].push([x(p[0]), y(v), y(peaks[i][index + 1])]);
    previous = p[0];
  });
  for (const run of runs) {
    const path = (list, which) => list.map((p) => `${p[0].toFixed(1)},${p[which].toFixed(1)}`).join("L");
    const line = path(run, 1);
    const [start, end] = [run[0][0].toFixed(1), run[run.length - 1][0].toFixed(1)];
    // 平均线上方的浅色是这段时间里的最高值，这样短暂的高峰不会被平均掉
    root.append(
      svg("path", { class: "chart-area", d: `M${start},${CHART_HEIGHT}L${line}L${end},${CHART_HEIGHT}Z` }),
      svg("path", { class: "chart-peak", d: `M${path(run, 2)}L${path([...run].reverse(), 1)}Z` }),
      svg("path", { class: "chart-line", d: `M${line}` }),
    );
  }
  root.append(
    svg("rect", { class: "chart-select hidden", y: 0, height: CHART_HEIGHT }),
    svg("line", { class: "chart-focus hidden", y1: 0, y2: CHART_HEIGHT }),
    svg("line", { class: "chart-cursor hidden", y1: 0, y2: CHART_HEIGHT }),
    svg("circle", { class: "chart-dot hidden", r: 4 }),
  );
  chart.replaceChildren(root);
  r.scale = { x, y };
}

function renderCursor() {
  const point = cursor === null ? null : chartData.points[cursor];
  const picked = drag?.moved ? pickedTimes() : null;
  const focused = focusAt !== null && focusAt >= axisFrom && focusAt <= axisTo;
  chartRows.forEach(({ chart, scale }, i) => {
    const part = (name) => chart.querySelector(`.chart-${name}`);
    if (!part("cursor")) return;
    const v = point && point[i + 1];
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
  renderGauges();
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
  if (!chartReady() || !event.target.closest(".gauge-chart")) return;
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
