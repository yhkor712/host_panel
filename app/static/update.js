// 版本号和更新。

const UPDATE_RELOAD_MS = 60 * 60 * 1000; // 页面一直开着时，隔这么久再问一次
const UPDATE_GIVE_UP_MS = 10 * 60 * 1000;

let update = null; // { latest, available, running, error }
let updateLoadedAt = 0;
let checkingUpdate = false;
let updateStarted = 0; // 正在更新时，是开始的时间

function updateText() {
  if (updateStarted) return "正在更新…";
  if (checkingUpdate) return "正在检查…";
  if (!update || update.error) return ""; // 出错的原因另外显示一行
  return update.available ? `有新版本 ${update.latest}` : "已是最新版";
}

function renderUpdate() {
  const button = $("updateBtn");
  const available = Boolean(update?.available);
  button.textContent = available ? `更新到 ${update.latest}` : "检查更新";
  button.classList.toggle("primary", available);
  button.disabled =
    status === null || failures > 0 || checkingUpdate || updateStarted > 0 || (available && !info.password_set);
  if (status) renderSystem();
}

async function loadUpdate(force = false) {
  checkingUpdate = true;
  updateLoadedAt = Date.now();
  renderUpdate();
  try {
    update = await getJSON(force ? "/api/update/check" : "/api/update", {
      method: force ? "POST" : "GET",
      signal: AbortSignal.timeout(25000),
    });
    if (update.running && !updateStarted) updateStarted = Date.now(); // 在别的设备上开始的
  } catch {
    update = { latest: "", available: false, running: false, error: "没有查到，请稍后再试" };
  } finally {
    checkingUpdate = false;
    renderUpdate();
  }
}

function askUpdate() {
  askPassword({
    title: `把面板更新到 ${update.latest}？`,
    text: "面板会重新启动，几秒钟打不开，走势也会重新开始记录。主机和其他服务不受影响。",
    button: "更新",
    kind: "primary",
    onPassword: startUpdate,
  });
}

async function startUpdate(password) {
  closePowerDialog();
  updateStarted = Date.now();
  renderUpdate();
  showNotice(`正在更新到 ${update.latest}，完成后页面会自动刷新`);
  try {
    await getJSON("/api/update", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ panel_password: password }),
    });
  } catch (err) {
    if (err instanceof TypeError || err.name === "TimeoutError") return; // 可能已经开始，由后续刷新判断
    stopUpdate(err.message);
  }
}

function stopUpdate(reason) {
  updateStarted = 0;
  showNotice(`没有更新：${reason}`, "error");
  renderUpdate();
}

// 更新成功时版本号会变，页面在 loadStatus 里重新加载，所以这里只处理失败
async function followUpdate(online) {
  if (!updateStarted) return;
  if (Date.now() - updateStarted > UPDATE_GIVE_UP_MS) {
    stopUpdate("等太久没有完成，请在主机上检查");
    return;
  }
  if (!online) return;
  try {
    update = await getJSON("/api/update");
  } catch {
    return; // 可能刚好在重启，下次再看
  }
  if (updateStarted && !update.running) stopUpdate(update.error || "面板重新启动过，但版本没有变");
}

$("updateBtn").addEventListener("click", () => (update?.available ? askUpdate() : loadUpdate(true)));

onRefresh.push((online) => {
  if (online && !updateStarted && !checkingUpdate && Date.now() - updateLoadedAt > UPDATE_RELOAD_MS) loadUpdate();
  else renderUpdate();
  return followUpdate(online);
});
