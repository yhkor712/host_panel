const REFRESH_MS = 5000;
const COUNTDOWN_S = 5;
const NOW_GUARD_MS = 700; // 刚开始倒数时先不能按“立即”，免得连点两下就直接执行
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
  reboot: {
    button: $("rebootBtn"),
    name: () => t("Reboot"),
    ask: (host) => t("Reboot {host}?", { host }),
    counting: (host) => t("Rebooting {host}", { host }),
    now: () => t("Reboot now"),
    running: () => t("Rebooting…"),
    offline: () => t("Rebooting…"),
    back: () => t("Reboot complete"),
    noEffect: () => t("Reboot had no effect, host is still running"),
    failed: (reason) => t("Reboot failed: {reason}", { reason }),
    unavailable: (reason) => t("Reboot unavailable: {reason}", { reason }),
    notExecuted: () => t("Test mode: reboot not executed"),
  },
  poweroff: {
    button: $("poweroffBtn"),
    name: () => t("Shut down"),
    ask: (host) => t("Shut down {host}?", { host }),
    counting: (host) => t("Shutting down {host}", { host }),
    now: () => t("Shut down now"),
    running: () => t("Shutting down…"),
    offline: () => t("Host offline, cut power only after it fully stops"),
    back: () => t("Host is back up"),
    noEffect: () => t("Shutdown had no effect, host is still running"),
    failed: (reason) => t("Shutdown failed: {reason}", { reason }),
    unavailable: (reason) => t("Shutdown unavailable: {reason}", { reason }),
    notExecuted: () => t("Test mode: shutdown not executed"),
  },
};

let info = {
  links: [],
  stop_note: "",
  dry_run: false,
  password_kind: "", // panel、sudo，空的表示不能操作
  password_error: null,
  power_errors: {},
  settings: { dockge_port: null, cockpit_port: null, colors },
};
let infoLoaded = false;
let status = null;
let failures = 0;
let pollTimer = null;
let refreshing = false;
let noticeTimer = null;
let noticeText = () => ""; // 用函数，切换语言时可以重新取
let asking = null; // 弹窗正在等密码：{ onPassword }
let countdown = null; // { action, password, deadline, timer }
const onRefresh = []; // 每次刷新后执行，由其他文件加入；返回 Promise 的会等它完成
let sent = null; // 已发出的关机 / 重启：{ action, at, uptime, wentOffline }

/* ---------- 主题 ---------- */

function applyTheme(theme) {
  document.documentElement.setAttribute("data-theme", theme);
  $("themeIcon").innerHTML = theme === "light" ? ICONS.moon : ICONS.sun;
  labelThemeButton();
  applyColors();
  document.dispatchEvent(new Event("themechange"));
}

function labelThemeButton() {
  const light = document.documentElement.getAttribute("data-theme") === "light";
  const label = light ? t("Switch to dark") : t("Switch to light");
  $("themeBtn").title = label;
  $("themeBtn").setAttribute("aria-label", label);
}

function chooseTheme(theme) {
  localStorage.setItem("theme", theme);
  applyTheme(theme);
}

$("themeBtn").addEventListener("click", () =>
  chooseTheme(document.documentElement.getAttribute("data-theme") === "light" ? "dark" : "light"),
);

/* ---------- 链接 ---------- */

// 端口可以在设置页面改。没有改过就用 LINKS 里的网址
const SERVICES = [
  { key: "dockge_port", name: "Dockge" },
  { key: "cockpit_port", name: "Cockpit" },
];

const envLink = (name) => info.links.find((link) => link.name.toLowerCase() === name.toLowerCase());

function servicePort(key) {
  const saved = info.settings[key];
  if (saved != null) return saved;
  const link = envLink(SERVICES.find((service) => service.key === key).name);
  if (!link) return 0;
  const { port, protocol } = new URL(link.url);
  return Number(port) || (protocol === "https:" ? 443 : 80);
}

function serviceURL({ key, name }) {
  const link = envLink(name);
  // LINKS 里有这个服务时只换端口；没有的话，用打开这个页面的地址。Cockpit 自己有 HTTPS
  const base = link?.url ?? `${name === "Cockpit" ? "https:" : location.protocol}//${location.hostname}`;
  if (info.settings[key] == null) return base;
  const url = new URL(base);
  url.port = servicePort(key);
  return url.href;
}

function pageLinks() {
  const others = info.links.filter(({ name }) => !SERVICES.some((s) => s.name.toLowerCase() === name.toLowerCase()));
  const services = SERVICES.filter(({ key }) => servicePort(key) > 0);
  return [...services.map((service) => ({ name: service.name, url: serviceURL(service) })), ...others];
}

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
        if (notes.some(Boolean)) {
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
  if (days > 0) return t("{days}d {hours}h", { days, hours: hours % 24 });
  if (hours > 0) return t("{hours}h {minutes}m", { hours, minutes: minutes % 60 });
  return t("{minutes}m", { minutes });
}

function renderSystem() {
  const hw = info.hardware;
  if (!hw) return;
  fillRows($("system"), [
    [t("Model"), hw.model],
    [t("OS"), status.os],
    [t("Kernel"), hw.kernel],
    [t("Uptime"), status.uptime_seconds == null ? "" : uptimeText(status.uptime_seconds)],
    [t("Power"), status.low_voltage == null ? "" : status.low_voltage ? t("Undervoltage") : t("Normal")],
    [t("Panel version"), isLatest() ? t("{version} (latest)", { version: status.version }) : status.version, [pick(update?.error)]],
  ]);
}

function render() {
  const online = status !== null && failures === 0;
  const offline = failures >= 2 || (failures > 0 && (sent !== null || status === null));

  if (online || offline) {
    $("statusDot").className = `status ${online ? "online" : "offline"}`;
    $("statusText").textContent = online ? t("Online") : t("Offline");
  }

  $("hostName").textContent = status ? status.host : offline ? t("Can't connect") : t("Connecting…");
  document.title = status ? `${status.host} · ${t("Host Panel")}` : t("Host Panel");
  if (status) renderSystem();
  $("rebootHint").classList.toggle("hidden", !(status?.reboot_required && !sent));
  $("voltageHint").classList.toggle("hidden", !status?.low_voltage);

  for (const [action, { button }] of Object.entries(ACTIONS)) {
    button.disabled = !online || !infoLoaded || !info.password_kind || sent !== null || action in info.power_errors;
  }
}

// text 是返回文字的函数。done 表示事情已经结束，提示过一会儿自动消失
function showNotice(text, kind = "info", done = false) {
  clearTimeout(noticeTimer);
  noticeText = text;
  $("notice").textContent = text();
  $("notice").className = text() ? `notice ${kind}` : "notice hidden";
  if (done) noticeTimer = setTimeout(() => showNotice(() => ""), NOTICE_MS);
}

function renderInfo() {
  const errors = Object.entries(info.power_errors).map(([a, e]) => ACTIONS[a].unavailable(pick(e)));
  if (!info.password_kind) {
    errors.unshift(t("Actions disabled: {reason}", { reason: pick(info.password_error) }));
  }
  $("wifiBtn").disabled = !info.password_kind;
  for (const label of document.querySelectorAll(".password-label")) {
    label.textContent = info.password_kind === "sudo" ? t("sudo password") : t("Panel password");
  }
  $("powerError").textContent = joinText(errors, "；", "; ");
  $("powerError").classList.toggle("hidden", errors.length === 0);

  $("links").replaceChildren(
    ...pageLinks().map(({ name, url }) => {
      const a = document.createElement("a");
      a.href = url;
      a.target = "_blank";
      a.rel = "noopener";
      a.textContent = name;
      return a;
    }),
  );
  localStorage.setItem("colors", JSON.stringify(info.settings.colors));
  if (!settingsOpen()) showColors(info.settings.colors);
  else if (!settingsChanged) fillSettings();
  if (info.dry_run && !$("notice").textContent) showNotice(() => t("Test mode"));
}

/* ---------- 取数据 ---------- */

async function getJSON(url, options = {}) {
  const res = await fetch(url, { signal: AbortSignal.timeout(8000), ...options });
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    const reason = data?.error ?? both("Request failed ({code})", { code: res.status });
    throw Object.assign(new Error(reason.en), { reason });
  }
  return data;
}

// 有 reason 表示主机回应了错误，没有就是连不上或等不到回应
const reasonOf = (err) => err.reason ?? both("Can't reach the host");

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
    const next = await getJSON("/api/status");
    if (status && next.version !== status.version && !document.querySelector("dialog[open]") && !wifiSwitch) {
      sessionStorage.setItem("updated", next.version); // 重新加载后再提示
      location.reload();
    }
    if (status && next.started !== status.started) infoLoaded = false; // 设置可能改过，下次重新读
    status = next;
    failures = 0;
  } catch {
    failures += 1;
    if (failures >= 2) infoLoaded = false; // 重新连上后，IP 等信息可能已经变了
  }
}

// 发出关机 / 重启之后，根据连线情况更新提示
function followUp() {
  if (!sent) return;
  const { offline, back, noEffect } = ACTIONS[sent.action];
  if (failures > 0) {
    sent.wentOffline = true;
    showNotice(offline);
    return;
  }
  const rebooted = status.uptime_seconds != null && sent.uptime != null && status.uptime_seconds < sent.uptime;
  if (rebooted) {
    showNotice(back, "info", true);
    sent = null;
  } else if (Date.now() - sent.at > POWER_TIMEOUT_MS) {
    showNotice(noEffect, "error");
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
  const { ask, name } = ACTIONS[action];
  const lines = [];
  if (info.stop_note) lines.push(t("Affected services: {services}", { services: info.stop_note }));
  if (action === "poweroff") lines.push(t("Can't be powered on remotely"));
  else if (!info.stop_note) lines.push(t("Services will be interrupted"));

  askPassword({
    title: ask(status.host),
    text: lines.join("\n"),
    button: name(),
    kind: "danger",
    onPassword: (password) => startCountdown(action, password),
  });
}

function askPassword({ title, text, button, kind, onPassword }) {
  $("dialogTitle").textContent = title;
  $("dialogText").textContent = text;
  $("dialogText").classList.remove("hidden");
  $("countdown").classList.add("hidden");
  $("confirmBtn").textContent = button;
  $("confirmBtn").className = kind;
  $("confirmBtn").disabled = false;
  $("powerPassword").value = "";
  $("powerPasswordField").classList.remove("hidden");
  showPasswordError("");
  asking = { onPassword };
  $("dialog").showModal();
  $("powerPassword").focus();
}

const passwordMissing = () =>
  info.password_kind === "sudo" ? t("Enter the sudo password") : t("Enter the panel password");

function showPasswordError(text) {
  $("powerPasswordError").textContent = text;
  $("powerPasswordError").classList.toggle("hidden", !text);
}

// 先检查密码再继续，免得倒数完才知道输错
async function submitPassword(event) {
  event.preventDefault();
  if (countdown) {
    finishCountdown(); // 倒数时这个按钮是“立即关机”或“立即重启”
    return;
  }
  const current = asking;
  const password = $("powerPassword").value;
  if (!current || $("confirmBtn").disabled) return;
  if (!password) {
    showPasswordError(passwordMissing());
    return;
  }
  $("confirmBtn").disabled = true;
  showPasswordError("");
  let problem = "";
  try {
    await getJSON("/api/check-password", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ panel_password: password }),
    });
  } catch (err) {
    problem = pick(reasonOf(err));
  }
  if (asking !== current) return; // 等待时已经取消
  $("confirmBtn").disabled = false;
  if (document.hidden) return; // 页面在后台时不能开始倒数，回来再按一次
  if (problem) {
    showPasswordError(problem);
    $("powerPassword").select();
    return;
  }
  current.onPassword(password);
}

function startCountdown(action, password) {
  if (countdown) return;
  asking = null;
  $("powerPassword").value = "";
  $("powerPasswordField").classList.add("hidden");
  $("dialogTitle").textContent = ACTIONS[action].counting(status.host);
  $("dialogText").textContent = t("Leaving this page cancels it");
  $("confirmBtn").textContent = ACTIONS[action].now();
  $("confirmBtn").disabled = true;
  $("countdown").classList.remove("hidden");
  $("countdown").textContent = COUNTDOWN_S;
  $("cancelBtn").focus();
  countdown = { action, password, deadline: Date.now() + COUNTDOWN_S * 1000, timer: setInterval(tick, 200) };
  const current = countdown;
  setTimeout(() => {
    if (countdown === current) $("confirmBtn").disabled = false;
  }, NOW_GUARD_MS);
}

function tick() {
  if (!countdown) return;
  const left = countdown.deadline - Date.now();
  // 手机锁屏或电脑睡眠后计时器会停住，醒来时不能补执行
  if (left < -2000) {
    cancelPower(() => t("Canceled, countdown was interrupted"));
    return;
  }
  $("countdown").textContent = Math.max(Math.ceil(left / 1000), 0);
  if (left <= 0) finishCountdown();
}

function finishCountdown() {
  const { action, password } = countdown;
  stopCountdown();
  $("dialog").close();
  sendPower(action, password);
}

function stopCountdown() {
  if (countdown) clearInterval(countdown.timer);
  countdown = null;
}

function cancelPower(reason) {
  const wasCounting = countdown !== null;
  stopCountdown();
  closePowerDialog();
  if (wasCounting) showNotice(reason, "info", true);
}

function closePowerDialog() {
  asking = null;
  $("powerPassword").value = "";
  if ($("dialog").open) $("dialog").close();
}

async function sendPower(action, password) {
  const { running, failed, notExecuted } = ACTIONS[action];
  sent = { action, at: Date.now(), uptime: status?.uptime_seconds ?? null, wentOffline: false };
  showNotice(running);
  render();
  try {
    await getJSON("/api/power", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action, panel_password: password }),
    });
    if (info.dry_run) {
      sent = null;
      showNotice(notExecuted);
      render();
    }
  } catch (err) {
    // 主机关得太快时可能收不到回应，所以网络错误先当作已发出，由后续刷新判断
    if (!err.reason) return;
    sent = null;
    showNotice(() => failed(pick(err.reason)), "error");
    render();
  }
}

for (const [action, { button }] of Object.entries(ACTIONS)) {
  button.addEventListener("click", () => askPower(action));
}
$("powerForm").addEventListener("submit", submitPassword);
$("cancelBtn").addEventListener("click", () => cancelPower(() => t("Canceled")));
// 按 Esc 关闭弹窗
$("dialog").addEventListener("cancel", (event) => {
  event.preventDefault();
  cancelPower(() => t("Canceled"));
});

document.addEventListener("visibilitychange", () => {
  if (document.hidden) {
    if (countdown) cancelPower(() => t("Canceled, you left the page"));
    stopPolling();
  } else {
    startPolling();
  }
});

document.addEventListener("langchange", () => {
  labelThemeButton();
  if (info.hardware) renderInfo();
  render();
  $("notice").textContent = noticeText();
});

/* ---------- 启动 ---------- */

applyTheme(
  localStorage.getItem("theme") ||
    (window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark"),
);
const updatedTo = sessionStorage.getItem("updated");
if (updatedTo) showNotice(() => t("Updated to {version}", { version: updatedTo }), "info", true);
sessionStorage.removeItem("updated");
// 等其他文件也加载好再开始
document.addEventListener("DOMContentLoaded", () => {
  render();
  startPolling();
});
