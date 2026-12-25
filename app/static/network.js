// 网络情况和 WiFi 设置。

const NETWORK_REFRESH_MS = 30000;
const WIFI_GIVE_UP_MS = 5 * 60 * 1000;
const WIFI_SCAN_MS = 6000; // 扫描完所有频道大约要这么久

let networkLoadedAt = 0;
let network = null;
let wasOnline = false;
let wifi = null;
let wifiTimer = null;
let wifiScanning = false;
let wifiChoice = null; // 正在填密码的网络，手动输入时 ssid 为空
let wifiSwitch = null; // 已提交的切换：{ ssid, at }

/* ---------- 网络情况 ---------- */

const signalText = (percent) => (percent >= 60 ? t("strong") : percent >= 35 ? t("fair") : t("weak"));
// dBm 换成百分比：-50 以上算满格，-100 算没有
const signalPercent = (dbm) => Math.min(Math.max(2 * (dbm + 100), 0), 100);

function nicRow(nic) {
  const name = nic.wifi ? t("WiFi ({name})", { name: nic.name }) : t("Ethernet ({name})", { name: nic.name });
  if (!nic.connected) return [name, t("Not connected")];
  const notes = [
    nic.ssid,
    nic.signal_dbm != null && signalText(signalPercent(nic.signal_dbm)),
    nic.speed_mbps && (nic.speed_mbps >= 1000 ? `${nic.speed_mbps / 1000} Gbps` : `${nic.speed_mbps} Mbps`),
  ];
  return [name, joinText(nic.ips, "、") || t("No IP"), [joinText(notes), nic.mac.toUpperCase()]];
}

async function loadNetwork() {
  networkLoadedAt = Date.now();
  try {
    network = await getJSON("/api/network");
    renderNetwork();
  } catch {
    networkLoadedAt = 0;
  }
}

function renderNetwork() {
  if (!network) return;
  fillRows($("network"), [
    ...network.nics.map(nicRow),
    ["Tailscale", joinText(network.tailscale_ips, "、")],
    [t("Gateway"), network.gateway],
    ["DNS", joinText(network.dns.slice(0, 3), "、")],
  ]);
}

/* ---------- WiFi 列表 ---------- */

async function loadWifi() {
  wifi = await getJSON("/api/wifi");
  $("wifiBtn").classList.toggle("hidden", !wifi.available);
  renderWifiReason();
  if ($("wifiDialog").open) renderWifiList();
}

function renderWifiReason() {
  const reason = pick(wifi?.reason);
  $("wifiReason").textContent = reason && t("WiFi settings unavailable: {reason}", { reason });
  $("wifiReason").classList.toggle("hidden", !reason);
}

function renderWifiList() {
  const list = $("wifiList");
  if (wifi.networks.length === 0) {
    list.textContent = t("Searching…");
    return;
  }
  const focused = document.activeElement?.dataset?.ssid;
  list.replaceChildren(
    ...wifi.networks.map((item) => {
      const button = document.createElement("button");
      const name = document.createElement("span");
      const note = document.createElement("span");
      button.type = "button";
      button.dataset.ssid = item.ssid;
      name.className = "wifi-name";
      name.textContent = item.ssid;
      note.className = "row-note";
      const text = joinText([
        item.active && t("connected"),
        !item.active && item.saved && t("saved"),
        item.security === "open" && t("open"),
        item.security === "unsupported" && t("not supported"),
        signalText(item.signal),
      ]);
      note.textContent = text[0].toUpperCase() + text.slice(1);
      button.append(name, note);
      button.disabled = item.active || item.security === "unsupported";
      button.addEventListener("click", () => showWifiForm(item));
      return button;
    }),
  );
  if (focused) list.querySelector(`[data-ssid="${CSS.escape(focused)}"]`)?.focus();
}

async function openWifi() {
  showWifiList();
  renderWifiList();
  $("wifiDialog").showModal();
  $("wifiClose").focus();
  const update = () => loadWifi().catch(() => {});
  scanWifi();
  update();
  clearInterval(wifiTimer);
  wifiTimer = setInterval(update, 3000);
}

function renderWifiScan() {
  $("wifiScan").textContent = wifiScanning ? t("Scanning…") : t("Scan");
  $("wifiScan").disabled = wifiScanning;
}

// 主机扫描时不会说什么时候结束，所以等一段时间再取一次结果
async function scanWifi() {
  if (wifiScanning) return;
  wifiScanning = true;
  renderWifiScan();
  try {
    await getJSON("/api/wifi/scan", { method: "POST" });
    await new Promise((done) => setTimeout(done, WIFI_SCAN_MS));
    await loadWifi();
  } catch (err) {
    $("wifiHelp").textContent = t("Scan failed: {reason}", { reason: pick(reasonOf(err)) });
  }
  wifiScanning = false;
  renderWifiScan();
}

function showWifiList() {
  wifiChoice = null;
  $("wifiTitle").textContent = t("WiFi settings");
  // 用 WiFi 的 IP 打开时，换网络后 IP 可能会变，页面连不回来就会自动恢复，等于换不了
  const byWifiIP = network?.nics.some((nic) => nic.wifi && nic.ips.includes(location.hostname));
  $("wifiHelp").textContent = [
    t("Reverts within 2 minutes if connecting fails"),
    pick(wifi.note),
    byWifiIP && t("This WiFi IP may change after switching. Use the host name, Ethernet IP or Tailscale"),
  ].filter(Boolean).join("\n");
  $("wifiForm").classList.add("hidden");
  $("wifiList").classList.remove("hidden");
  $("wifiListActions").classList.remove("hidden");
}

function showWifiForm(choice) {
  wifiChoice = choice;
  const { ssid, security, saved } = choice;
  const manual = ssid === "";
  const needsPassword = security !== "open";
  $("wifiTitle").textContent = manual ? t("Other network") : t("Connect to {ssid}", { ssid });
  $("wifiList").classList.add("hidden");
  $("wifiListActions").classList.add("hidden");
  $("wifiForm").classList.remove("hidden");
  $("wifiNameField").classList.toggle("hidden", !manual);
  $("wifiPasswordField").classList.toggle("hidden", !needsPassword);
  $("wifiShowField").classList.toggle("hidden", !needsPassword);
  $("wifiPasswordLabel").textContent = manual
    ? t("WiFi password (optional)")
    : saved ? t("WiFi password (empty to use the saved one)") : t("WiFi password");
  $("wifiName").value = "";
  $("wifiPassword").value = "";
  $("wifiPanelPassword").value = "";
  $("wifiShow").checked = false;
  $("wifiPassword").type = "password";
  showWifiError("");
  (manual ? $("wifiName") : needsPassword ? $("wifiPassword") : $("wifiPanelPassword")).focus();
}

function showWifiError(text) {
  $("wifiError").textContent = text;
  $("wifiError").classList.toggle("hidden", !text);
}

/* ---------- 切换 WiFi ---------- */

async function submitWifi(event) {
  event.preventDefault();
  const manual = wifiChoice.ssid === "";
  const ssid = manual ? $("wifiName").value : wifiChoice.ssid;
  if (!$("wifiPanelPassword").value) {
    showWifiError(passwordMissing());
    $("wifiPanelPassword").focus();
    return;
  }
  $("wifiConnect").disabled = true;
  showWifiError("");
  try {
    await getJSON("/api/wifi/connect", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        ssid,
        password: $("wifiPassword").value,
        hidden: manual,
        panel_password: $("wifiPanelPassword").value,
      }),
      signal: AbortSignal.timeout(25000),
    });
    wifiSwitch = { ssid, at: Date.now() };
    $("wifiDialog").close();
    showNotice(() => t("Switching to {ssid}, keep this page open", { ssid }));
  } catch (err) {
    showWifiError(pick(reasonOf(err)));
  } finally {
    $("wifiConnect").disabled = false;
  }
}

// 切换后，页面能重新连上主机，就说明新网络可用，这时才确认保留。
// 确认之前主机随时会自动恢复原来的网络。
async function followWifiSwitch(online) {
  if (!wifiSwitch) return;
  const current = wifiSwitch;
  if (!online) {
    if (Date.now() - current.at > WIFI_GIVE_UP_MS) {
      showNotice(() => t("Host did not reconnect, check it on site"), "error");
      wifiSwitch = null;
    }
    return;
  }
  try {
    await loadWifi();
    if (wifi.switching?.connected) {
      await getJSON("/api/wifi/confirm", { method: "POST" });
      await loadWifi();
    }
  } catch {
    return; // 下次刷新时再试
  }
  if (wifiSwitch !== current || wifi.switching) return;
  wifiSwitch = null;
  const { ssid } = current;
  if (wifi.last?.ok) {
    const { note } = wifi.last;
    showNotice(() => joinText([t("Connected to {ssid}", { ssid }), pick(note)]), "info", !note);
  } else {
    const reason = wifi.last?.error ?? both("Host restarted, check the current network");
    showNotice(() => t("Switch to {ssid} failed: {reason}", { ssid, reason: pick(reason) }), "error");
  }
  loadNetwork();
}

/* ---------- 事件 ---------- */

document.addEventListener("langchange", () => {
  renderNetwork();
  renderWifiReason();
  renderWifiScan();
});
$("wifiBtn").addEventListener("click", openWifi);
$("wifiScan").addEventListener("click", scanWifi);
$("wifiClose").addEventListener("click", () => $("wifiDialog").close());
$("wifiBack").addEventListener("click", () => {
  showWifiList();
  renderWifiList();
});
$("wifiOther").addEventListener("click", () => showWifiForm({ ssid: "", security: "wpa-psk", saved: false }));
$("wifiForm").addEventListener("submit", submitWifi);
$("wifiShow").addEventListener("change", (event) => {
  $("wifiPassword").type = event.target.checked ? "text" : "password";
});
$("wifiDialog").addEventListener("close", () => {
  clearInterval(wifiTimer);
  $("wifiPassword").value = "";
  $("wifiPanelPassword").value = "";
});

onRefresh.push((online) => {
  const back = online && !wasOnline;
  wasOnline = online;
  if (back) loadWifi().catch(() => { wasOnline = false; });
  if (online && (back || Date.now() - networkLoadedAt > NETWORK_REFRESH_MS)) loadNetwork();
  return followWifiSwitch(online);
});
