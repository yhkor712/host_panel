// 版本号和更新。

const UPDATE_RELOAD_MS = 60 * 60 * 1000; // 页面一直开着时，隔这么久再问一次
const UPDATE_GIVE_UP_MS = 10 * 60 * 1000;

let update = null; // { latest, available, running, error }
let updateLoadedAt = 0;
let checkingUpdate = false;
let updateStarted = 0; // 正在更新时，是开始的时间

const isLatest = () => Boolean(update && !update.error && !update.available && !updateStarted);

// 检查和更新的进度只写在按钮上，不在别处重复
function updateLabel() {
  if (updateStarted) return t("Updating…");
  if (checkingUpdate) return t("Checking…");
  return update?.available ? t("Update to {version}", { version: update.latest }) : t("Check for updates");
}

function renderUpdate() {
  const button = $("updateBtn");
  const available = Boolean(update?.available);
  button.textContent = updateLabel();
  button.classList.toggle("primary", available);
  button.disabled =
    status === null || failures > 0 || checkingUpdate || updateStarted > 0 || (available && !info.password_kind);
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
    update = { latest: "", available: false, running: false, error: both("Check failed") };
  } finally {
    checkingUpdate = false;
    renderUpdate();
  }
}

function askUpdate() {
  askPassword({
    title: t("Update to {version}?", { version: update.latest }),
    text: t("The panel will restart, other services are not affected"),
    button: t("Update"),
    kind: "primary",
    onPassword: startUpdate,
  });
}

async function startUpdate(password) {
  closePowerDialog();
  updateStarted = Date.now();
  renderUpdate();
  const version = update.latest;
  showNotice(() => t("Updating to {version}…", { version }));
  try {
    await getJSON("/api/update", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ panel_password: password }),
    });
  } catch (err) {
    if (!err.reason) return; // 可能已经开始，由后续刷新判断
    stopUpdate(err.reason);
  }
}

function stopUpdate(reason) {
  updateStarted = 0;
  showNotice(() => t("Update failed: {reason}", { reason: pick(reason) }), "error");
  renderUpdate();
}

// 更新成功时版本号会变，页面在 loadStatus 里重新加载，所以这里只处理失败
async function followUpdate(online) {
  if (!updateStarted) return;
  if (Date.now() - updateStarted > UPDATE_GIVE_UP_MS) {
    stopUpdate(both("Timed out"));
    return;
  }
  if (!online) return;
  try {
    update = await getJSON("/api/update");
  } catch {
    return; // 可能刚好在重启，下次再看
  }
  if (updateStarted && !update.running) stopUpdate(update.error ?? both("Version did not change"));
}

document.addEventListener("langchange", renderUpdate);
renderUpdate();
$("updateBtn").addEventListener("click", () => (update?.available ? askUpdate() : loadUpdate(true)));

onRefresh.push((online) => {
  if (online && !updateStarted && !checkingUpdate && Date.now() - updateLoadedAt > UPDATE_RELOAD_MS) loadUpdate();
  else renderUpdate();
  return followUpdate(online);
});
