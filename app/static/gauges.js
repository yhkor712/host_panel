// 运行状态：每项数据一行，左边是现在的数值，右边是同一项的走势。
// 指到曲线上某个时间，所有行一起变成那个时间的数值。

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

let chartRange = "1h";
let chartData = null;
let chartLoadedAt = 0;
let chartSeq = 0;
let cursor = null; // 选中的是第几个点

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

const clock = (seconds) =>
  new Date(seconds * 1000).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });

function svg(tag, attrs) {
  const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  return el;
}

const chartReady = () => chartData !== null && chartData.points.length >= 2;

function drawCharts() {
  if (!chartData) return;
  if (!chartReady()) {
    $("axis").textContent = t("Collecting data");
    return;
  }
  // 刚开始记录时不显示一大片空白，但至少显示 10 分钟
  const { now, range, points } = chartData;
  const from = Math.max(now - range, Math.min(points[0][0], now - 600));
  chartRows.forEach((r, i) => drawChart(r, i, from, now));
  $("axis").replaceChildren(
    ...[from, (from + now) / 2, now].map((t) => {
      const span = document.createElement("span");
      span.textContent = clock(t);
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
  const { points, step, average, max } = chartData;
  const known = points.map((p) => p[index + 1]).filter((v) => v != null);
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
  for (const p of points) {
    const v = p[index + 1];
    if (v == null) {
      previous = null;
      continue;
    }
    if (previous === null || p[0] - previous > step * 2.5) runs.push([]);
    runs[runs.length - 1].push([x(p[0]), y(v)]);
    previous = p[0];
  }
  for (const run of runs) {
    const line = run.map(([px, py]) => `${px.toFixed(1)},${py.toFixed(1)}`).join("L");
    const [start, end] = [run[0][0].toFixed(1), run[run.length - 1][0].toFixed(1)];
    root.append(
      svg("path", { class: "chart-area", d: `M${start},${CHART_HEIGHT}L${line}L${end},${CHART_HEIGHT}Z` }),
      svg("path", { class: "chart-line", d: `M${line}` }),
    );
  }
  root.append(
    svg("line", { class: "chart-cursor hidden", y1: 0, y2: CHART_HEIGHT }),
    svg("circle", { class: "chart-dot hidden", r: 4 }),
  );
  chart.replaceChildren(root);
  r.scale = { x, y };
}

function renderCursor() {
  const point = cursor === null ? null : chartData.points[cursor];
  chartRows.forEach(({ chart, scale }, i) => {
    const line = chart.querySelector(".chart-cursor");
    const dot = chart.querySelector(".chart-dot");
    if (!line) return;
    const v = point && point[i + 1];
    line.classList.toggle("hidden", !point);
    dot.classList.toggle("hidden", v == null);
    if (!point) return;
    line.setAttribute("x1", scale.x(point[0]));
    line.setAttribute("x2", scale.x(point[0]));
    if (v != null) {
      dot.setAttribute("cx", scale.x(point[0]));
      dot.setAttribute("cy", scale.y(v));
    }
  });

  const label = $("axis").querySelector(".axis-cursor");
  $("axis").classList.toggle("picking", point !== null);
  $("gauges").classList.toggle("picking", point !== null);
  if (label) {
    label.classList.toggle("hidden", !point);
    if (point) {
      label.textContent = clock(point[0]);
      const half = label.offsetWidth / 2;
      const width = $("axis").clientWidth;
      label.style.left = `${Math.min(Math.max(chartRows[0].scale.x(point[0]), half), width - half)}px`;
    }
  }
  renderGauges();
}

function moveCursor(index) {
  cursor = index;
  renderCursor();
}

function pickPoint(event) {
  if (!chartReady() || !event.target.closest(".gauge-chart")) return;
  const { chart, scale } = chartRows[0];
  const px = event.clientX - chart.getBoundingClientRect().left;
  let best = 0;
  chartData.points.forEach((p, i) => {
    if (Math.abs(scale.x(p[0]) - px) < Math.abs(scale.x(chartData.points[best][0]) - px)) best = i;
  });
  moveCursor(best);
}

async function loadCharts() {
  const seq = ++chartSeq;
  chartLoadedAt = Date.now();
  try {
    const data = await getJSON(`/api/history?range=${chartRange}`);
    if (seq !== chartSeq) return;
    chartData = data;
    cursor = null;
    drawCharts();
  } catch {
    chartLoadedAt = 0; // 下次刷新时重试
  } finally {
    if (seq === chartSeq) $("gauges").classList.remove("loading");
  }
}

for (const button of document.querySelectorAll("[data-range]")) {
  button.addEventListener("click", () => {
    chartRange = button.dataset.range;
    for (const other of document.querySelectorAll("[data-range]")) {
      other.setAttribute("aria-pressed", String(other === button));
    }
    $("gauges").classList.add("loading");
    loadCharts();
  });
}

$("gauges").addEventListener("pointermove", pickPoint);
$("gauges").addEventListener("pointerdown", pickPoint);
$("gauges").addEventListener("pointerleave", () => cursor !== null && moveCursor(null));
$("gauges").addEventListener("keydown", (event) => {
  const move = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
  if (!move || !chartReady()) return;
  event.preventDefault();
  const last = chartData.points.length - 1;
  moveCursor(Math.min(Math.max((cursor ?? last + (move > 0 ? 0 : 1)) + move, 0), last));
});
$("gauges").addEventListener("blur", () => cursor !== null && moveCursor(null));
new ResizeObserver(drawCharts).observe($("gauges"));
document.addEventListener("langchange", () => {
  renderGauges();
  drawCharts();
});
renderGauges();

// 主机每分钟记一次，所以这里也每分钟取一次
onRefresh.push((online) => {
  $("gauges").classList.toggle("stale", !online);
  renderGauges();
  if (online && Date.now() - chartLoadedAt > 60000) loadCharts();
});
