// 走势图：CPU、内存、温度各一张，共用时间轴。指到哪里，三张图一起显示那个时间的数值。

const TREND_HEIGHT = 64;
const TRENDS = [
  { label: "CPU", unit: "%", min: 0, max: 100 },
  { label: "内存", unit: "%", min: 0, max: 100 },
  { label: "温度", unit: "°C", min: 30, max: 90 },
];

let trendRange = "1h";
let trendData = null;
let trendLoadedAt = 0;
let trendSeq = 0;
let trendCursor = null; // 选中的是第几个点

const trendCharts = TRENDS.map((series) => {
  const box = document.createElement("div");
  box.className = "trend";
  box.innerHTML = `
    <div class="trend-head">
      <span class="trend-label">${series.label}</span>
      <span class="trend-summary"></span>
      <span class="trend-value"></span>
    </div>
    <div class="trend-plot"></div>`;
  $("trends").append(box);
  return {
    series,
    summary: box.querySelector(".trend-summary"),
    value: box.querySelector(".trend-value"),
    plot: box.querySelector(".trend-plot"),
  };
});
const trendAxis = document.createElement("div");
trendAxis.className = "trend-axis";
$("trends").append(trendAxis);

const clock = (seconds) =>
  new Date(seconds * 1000).toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false });

function svg(tag, attrs) {
  const el = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  return el;
}

// 刚开始记录时不显示一大片空白，但至少显示 10 分钟
function trendDomain() {
  const { now, range, points } = trendData;
  return [Math.max(now - range, Math.min(points[0][0], now - 600)), now];
}

function drawTrends() {
  const ready = trendData !== null && trendData.points.length >= 2;
  $("trends").classList.toggle("hidden", !ready);
  $("trendsEmpty").classList.toggle("hidden", ready || trendData === null);
  if (!ready) return;

  const [from, to] = trendDomain();
  trendAxis.replaceChildren(
    ...[from, (from + to) / 2, to].map((t) => {
      const span = document.createElement("span");
      span.textContent = clock(t);
      return span;
    }),
  );
  trendCharts.forEach((chart, i) => drawTrend(chart, i, from, to));
  showTrendPoint();
}

function drawTrend({ series, summary, plot }, index, from, to) {
  const width = plot.clientWidth;
  const { points, step, average, max } = trendData;
  const known = points.map((p) => p[index + 1]).filter((v) => v != null);
  const low = Math.min(series.min, ...known);
  const high = Math.max(series.max, ...known);
  const x = (t) => ((t - from) / (to - from)) * width;
  const y = (v) => TREND_HEIGHT - 1 - ((v - low) / (high - low)) * (TREND_HEIGHT - 2);

  summary.textContent = known.length
    ? `平均 ${Math.round(average[index])}${series.unit} · 最高 ${Math.round(max[index])}${series.unit}`
    : "读不到数据";

  const root = svg("svg", {
    width, height: TREND_HEIGHT, viewBox: `0 0 ${width} ${TREND_HEIGHT}`, role: "img",
    "aria-label": `${series.label}走势，${summary.textContent}`,
  });
  for (const ratio of [0, 0.5, 1]) {
    const lineY = Math.round((TREND_HEIGHT - 1) * ratio) + 0.5;
    root.append(svg("line", { class: "trend-grid", x1: 0, x2: width, y1: lineY, y2: lineY }));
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
    runs.at(-1).push([x(p[0]), y(v)]);
    previous = p[0];
  }
  for (const run of runs) {
    const line = run.map(([px, py]) => `${px.toFixed(1)},${py.toFixed(1)}`).join("L");
    root.append(
      svg("path", {
        class: "trend-area",
        d: `M${run[0][0].toFixed(1)},${TREND_HEIGHT}L${line}L${run.at(-1)[0].toFixed(1)},${TREND_HEIGHT}Z`,
      }),
      svg("path", { class: "trend-line", d: `M${line}` }),
    );
  }
  root.append(
    svg("line", { class: "trend-cursor hidden", y1: 0, y2: TREND_HEIGHT }),
    svg("circle", { class: "trend-dot hidden", r: 4 }),
  );
  plot.replaceChildren(root);
  plot.scale = { x, y };
}

// 没有选中时，右边显示最新的数值
function showTrendPoint() {
  if (!trendData?.points.length) return;
  const { points } = trendData;
  const point = points[trendCursor ?? points.length - 1] ?? points.at(-1);
  const selected = trendCursor !== null;

  $("trendsTime").textContent = selected ? clock(point[0]) : "";
  trendCharts.forEach(({ series, value, plot }, i) => {
    const v = point[i + 1];
    value.textContent = v == null ? "—" : `${Math.round(v)}${series.unit}`;
    const line = plot.querySelector(".trend-cursor");
    const dot = plot.querySelector(".trend-dot");
    if (!line) return;
    line.classList.toggle("hidden", !selected);
    dot.classList.toggle("hidden", !selected || v == null);
    if (!selected) return;
    const px = plot.scale.x(point[0]);
    line.setAttribute("x1", px);
    line.setAttribute("x2", px);
    if (v != null) {
      dot.setAttribute("cx", px);
      dot.setAttribute("cy", plot.scale.y(v));
    }
  });
}

function pickTrendPoint(event) {
  if (!trendData || trendData.points.length < 2) return;
  const plot = trendCharts[0].plot;
  const px = event.clientX - plot.getBoundingClientRect().left;
  let best = 0;
  trendData.points.forEach((p, i) => {
    if (Math.abs(plot.scale.x(p[0]) - px) < Math.abs(plot.scale.x(trendData.points[best][0]) - px)) best = i;
  });
  trendCursor = best;
  showTrendPoint();
}

function clearTrendPoint() {
  trendCursor = null;
  showTrendPoint();
}

async function loadTrends() {
  const seq = ++trendSeq;
  trendLoadedAt = Date.now();
  try {
    const data = await getJSON(`/api/history?range=${trendRange}`);
    if (seq !== trendSeq) return;
    trendData = data;
    trendCursor = null;
    drawTrends();
  } catch {
    trendLoadedAt = 0; // 下次刷新时重试
  } finally {
    if (seq === trendSeq) $("trends").classList.remove("loading");
  }
}

for (const button of document.querySelectorAll("[data-range]")) {
  button.addEventListener("click", () => {
    trendRange = button.dataset.range;
    for (const other of document.querySelectorAll("[data-range]")) {
      other.setAttribute("aria-pressed", String(other === button));
    }
    $("trends").classList.add("loading");
    loadTrends();
  });
}

$("trends").addEventListener("pointermove", pickTrendPoint);
$("trends").addEventListener("pointerdown", pickTrendPoint);
$("trends").addEventListener("pointerleave", clearTrendPoint);
$("trends").tabIndex = 0;
$("trends").setAttribute("aria-label", "走势图，用左右方向键查看各个时间");
$("trends").addEventListener("keydown", (event) => {
  const move = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
  if (!move || !trendData?.points.length) return;
  event.preventDefault();
  const last = trendData.points.length - 1;
  trendCursor = Math.min(Math.max((trendCursor ?? last + (move > 0 ? 0 : 1)) + move, 0), last);
  showTrendPoint();
});
$("trends").addEventListener("blur", clearTrendPoint);
new ResizeObserver(drawTrends).observe($("trends").parentElement);

// 主机每分钟记一次，所以这里也每分钟取一次
onRefresh.push((online) => {
  if (online && Date.now() - trendLoadedAt > 60000) loadTrends();
});
