const REFRESH_MS = 5000;
const COUNTDOWN_S = 10;
const NOTICE_MS = 10000;
const POWER_TIMEOUT_MS = 3 * 60 * 1000; // 这么久还没关掉，就提示可能没成功

const $ = (id) => document.getElementById(id);

// lucide 图标路径，与服务导航页相同
const ICONS = {
  moon: '<path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/>',
  sun:
    '<circle cx="12" cy="12" r="4"/><path d="M12 2v2"/><path d="M12 20v2"/>' +
    '<path d="m4.93 4.93 1.41 1.41"/><path d="m17.66 17.66 1.41 1.41"/>' +
    '<path d="M2 12h2"/><path d="M20 12h2"/>' +
    '<path d="m6.34 17.66-1.41 1.41"/><path d="m19.07 4.93-1.41 1.41"/>',
};

const ACTIONS = {
  reboot: { name: "重启", verb: "重启", button: $("rebootBtn") },
  poweroff: { name: "关机", verb: "关闭", button: $("poweroffBtn") },
};

let info = { links: [], stop_note: "", dry_run: false, power_errors: {} };
let infoLoaded = false;
let status = null;
let failures = 0;
let pollTimer = null;
let refreshing = false;
let noticeTimer = null;
let countdown = null; // { action, deadline, timer }
const onRefresh = []; // 每次刷新后执行，由 gauges.js 和 network.js 加入；返回 Promise 的会等它完成
let sent = null; // 已发出的关机 / 重启：{ action, at, uptime, wentOffline }

/* ---------- 主题 ---------- */

function applyTheme(theme) {
  document.documentElement.setAttribute("data-theme", theme);
  $("themeIcon").innerHTML = theme === "light" ? ICONS.moon : ICONS.sun;
  const label = theme === "light" ? "切换到深色" : "切换到浅色";
  $("themeBtn").title = label;
  $("themeBtn").setAttribute("aria-label", label);
}

$("themeBtn").addEventListener("click", () => {
  const next = document.documentElement.getAttribute("data-theme") === "light" ? "dark" : "light";
  localStorage.setItem("theme", next);
  applyTheme(next);
});

/* ---------- 显示 ---------- */

function usageText(usage) {
  if (!usage) return "";
  const gb = (bytes) => {
    const n = bytes / 1024 ** 3;
    return n >= 100 ? n.toFixed(0) : n.toFixed(1);
  };
  return `${gb(usage.used)} / ${gb(usage.total)} GB`;
}

function sizeText(bytes) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let n = bytes;
  let i = 0;
  while (n >= 1000 && i < units.length - 1) {
    n /= 1024;
    i += 1;
  }
  return `${i === 0 || n >= 100 ? Math.round(n) : n.toFixed(1)} ${units[i]}`;
}

// 填入一组“名称：内容”，没有内容的行不显示
function fillRows(list, rows) {
  list.replaceChildren(
    ...rows
      .filter(([, value]) => value)
      .map(([name, value, notes = []]) => {
        const row = document.createElement("div");
        const dt = document.createElement("dt");
        const dd = document.createElement("dd");
        dt.textContent = name;
        dd.textContent = value;
        if (notes.length > 0) {
          const line = document.createElement("span");
          line.className = "row-notes";
          for (const text of notes.filter(Boolean)) {
            const note = document.createElement("span");
            note.textContent = text;
            line.append(note);
          }
          dd.append(line);
        }
        row.append(dt, dd);
        return row;
      }),
  );
}

function uptimeText(seconds) {
  const minutes = Math.floor(seconds / 60);
  const hours = Math.floor(minutes / 60);
  const days = Math.floor(hours / 24);
  if (days > 0) return `${days} 天 ${hours % 24} 小时`;
  if (hours > 0) return `${hours} 小时 ${minutes % 60} 分钟`;
  return `${minutes} 分钟`;
}

function renderSystem() {
  const hw = info.hardware;
  if (!hw) return;
  fillRows($("system"), [
    ["机型", hw.model],
    ["系统", status.os],
    ["内核", hw.kernel],
    ["已开机", status.uptime_seconds == null ? "" : uptimeText(status.uptime_seconds)],
    ["供电", status.low_voltage == null ? "" : status.low_voltage ? "电压过低" : "正常"],
  ]);
}

function render() {
  const online = status !== null && failures === 0;
  const offline = failures >= 2 || (failures > 0 && (sent !== null || status === null));

  if (online || offline) {
    $("statusDot").className = `status ${online ? "online" : "offline"}`;
    $("statusText").textContent = online ? "在线" : "连不上";
  }

  if (status) {
    $("hostName").textContent = status.host;
    document.title = `${status.host} · 主机面板`;
    renderSystem();
  } else if (offline) {
    $("hostName").textContent = "连不上主机";
  }
  $("rebootHint").classList.toggle("hidden", !(status?.reboot_required && !sent));
  $("voltageHint").classList.toggle("hidden", !status?.low_voltage);

  for (const [action, { button }] of Object.entries(ACTIONS)) {
    button.disabled = !online || !infoLoaded || sent !== null || action in info.power_errors;
  }
}

// done 表示事情已经结束，提示过一会儿自动消失
function showNotice(text, kind = "info", done = false) {
  clearTimeout(noticeTimer);
  $("notice").textContent = text;
  $("notice").className = text ? `notice ${kind}` : "notice hidden";
  if (done) noticeTimer = setTimeout(() => showNotice(""), NOTICE_MS);
}

function renderInfo() {
  const errors = Object.entries(info.power_errors);
  $("powerError").textContent = errors.map(([a, e]) => `不能${ACTIONS[a].name}：${e}`).join("；");
  $("powerError").classList.toggle("hidden", errors.length === 0);

  $("links").replaceChildren(
    ...info.links.map(({ name, url }) => {
      const a = document.createElement("a");
      a.href = url;
      a.target = "_blank";
      a.rel = "noopener";
      a.textContent = name;
      return a;
    }),
  );
  if (info.dry_run && !$("notice").textContent) showNotice("测试模式：不会真的关机或重启");
}

/* ---------- 取数据 ---------- */

async function getJSON(url, options = {}) {
  const res = await fetch(url, { signal: AbortSignal.timeout(8000), ...options });
  const data = await res.json().catch(() => null);
  if (!res.ok) throw new Error(data?.error || `服务器返回 ${res.status}`);
  return data;
}

// 上一次还没结束就不开始新的，否则主机没有回应时，永远等不到超时的结果
async function refresh() {
  if (refreshing) return;
  refreshing = true;
  try {
    await loadStatus();
    followUp();
    render();
    await Promise.all(onRefresh.map((hook) => hook(failures === 0)));
  } finally {
    refreshing = false;
  }
}

async function loadStatus() {
  try {
    if (!infoLoaded) {
      info = await getJSON("/api/info");
      infoLoaded = true;
      renderInfo();
    }
    status = await getJSON("/api/status");
    failures = 0;
  } catch {
    failures += 1;
    if (failures >= 2) infoLoaded = false; // 重新连上后，IP 等信息可能已经变了
  }
}

// 发出关机 / 重启之后，根据连线情况更新提示
function followUp() {
  if (!sent) return;
  const name = ACTIONS[sent.action].name;
  if (failures > 0) {
    sent.wentOffline = true;
    showNotice(
      sent.action === "reboot"
        ? "正在重启，恢复后这里会自动更新"
        : "主机已离线。等它完全停下来，再拔掉电源",
    );
    return;
  }
  const rebooted = status.uptime_seconds != null && sent.uptime != null && status.uptime_seconds < sent.uptime;
  if (rebooted) {
    showNotice(sent.action === "reboot" ? "重启完成" : "主机已重新开机", "info", true);
    sent = null;
  } else if (Date.now() - sent.at > POWER_TIMEOUT_MS) {
    showNotice(`${name}命令已发出，但主机还在运行，可能没有成功`, "error");
    sent = null;
  }
}

function startPolling() {
  if (pollTimer) return;
  refresh();
  pollTimer = setInterval(refresh, REFRESH_MS);
}

function stopPolling() {
  clearInterval(pollTimer);
  pollTimer = null;
}

/* ---------- 关机和重启 ---------- */

function askPower(action) {
  const { name, verb } = ACTIONS[action];
  const lines = [];
  if (info.stop_note) lines.push(`会停止：${info.stop_note}。`);
  lines.push(action === "poweroff" ? "关机后要到机器旁边才能重新开机。" : "重启期间这些服务和本页面会暂时打不开。");

  $("dialogTitle").textContent = `${verb} ${status.host}？`;
  $("dialogText").textContent = lines.join("\n");
  $("dialogText").classList.remove("hidden");
  $("countdown").classList.add("hidden");
  $("confirmBtn").textContent = name;
  $("confirmBtn").classList.remove("hidden");
  $("confirmBtn").onclick = () => startCountdown(action);
  $("dialog").showModal();
  $("cancelBtn").focus();
}

function startCountdown(action) {
  if (countdown) return;
  $("dialogTitle").textContent = `即将${ACTIONS[action].verb} ${status.host}`;
  $("dialogText").textContent = "倒数结束前都可以取消，切到其他应用也会取消。";
  $("confirmBtn").classList.add("hidden");
  $("countdown").classList.remove("hidden");
  $("countdown").textContent = COUNTDOWN_S;
  $("cancelBtn").focus();
  countdown = { action, deadline: Date.now() + COUNTDOWN_S * 1000, timer: setInterval(tick, 200) };
}

function tick() {
  if (!countdown) return;
  const left = countdown.deadline - Date.now();
  // 手机锁屏或电脑睡眠后计时器会停住，醒来时不能补执行
  if (left < -2000) {
    cancelPower("倒数被中断，已取消");
    return;
  }
  $("countdown").textContent = Math.max(Math.ceil(left / 1000), 0);
  if (left <= 0) {
    const { action } = countdown;
    stopCountdown();
    $("dialog").close();
    sendPower(action);
  }
}

function stopCountdown() {
  if (countdown) clearInterval(countdown.timer);
  countdown = null;
}

function cancelPower(reason) {
  const wasCounting = countdown !== null;
  stopCountdown();
  if ($("dialog").open) $("dialog").close();
  if (wasCounting) showNotice(reason, "info", true);
}

async function sendPower(action) {
  const { name } = ACTIONS[action];
  sent = { action, at: Date.now(), uptime: status?.uptime_seconds ?? null, wentOffline: false };
  showNotice(`正在${name}…`);
  render();
  try {
    await getJSON("/api/power", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action }),
    });
    if (info.dry_run) {
      sent = null;
      showNotice(`测试模式：已收到${name}命令，没有执行`);
      render();
    }
  } catch (err) {
    // 主机关得太快时可能收不到回应，所以网络错误先当作已发出，由后续刷新判断
    if (err instanceof TypeError || err.name === "TimeoutError") return;
    sent = null;
    showNotice(`${name}失败：${err.message}`, "error");
    render();
  }
}

for (const [action, { button }] of Object.entries(ACTIONS)) {
  button.addEventListener("click", () => askPower(action));
}
$("cancelBtn").addEventListener("click", () => cancelPower("已取消"));
// 按 Esc 关闭弹窗
$("dialog").addEventListener("cancel", (event) => {
  event.preventDefault();
  cancelPower("已取消");
});

document.addEventListener("visibilitychange", () => {
  if (document.hidden) {
    if (countdown) cancelPower("页面切到了后台，已取消");
    stopPolling();
  } else {
    startPolling();
  }
});

/* ---------- 启动 ---------- */

applyTheme(
  localStorage.getItem("theme") ||
    (window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark"),
);
// 等 gauges.js 和 network.js 也加载好再开始
document.addEventListener("DOMContentLoaded", startPolling);
