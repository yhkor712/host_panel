// 网络情况和 WiFi 设置。

const NETWORK_REFRESH_MS = 30000;
const WIFI_GIVE_UP_MS = 5 * 60 * 1000;

let networkLoadedAt = 0;
let nics = [];
let wasOnline = false;
let wifi = null;
let wifiTimer = null;
let wifiChoice = null; // 正在填密码的网络，手动输入时 ssid 为空
let wifiSwitch = null; // 已提交的切换：{ ssid, at }

/* ---------- 网络情况 ---------- */

const signalText = (percent) => (percent >= 60 ? "信号强" : percent >= 35 ? "信号中等" : "信号弱");
// dBm 换成百分比：-50 以上算满格，-100 算没有
const signalPercent = (dbm) => Math.min(Math.max(2 * (dbm + 100), 0), 100);

function nicRow(nic) {
  const name = `${nic.wifi ? "WiFi" : "有线"}（${nic.name}）`;
  if (!nic.connected) return [name, "没有连接"];
  const notes = [
    nic.ssid,
    nic.signal_dbm != null && signalText(signalPercent(nic.signal_dbm)),
    nic.speed_mbps && (nic.speed_mbps >= 1000 ? `${nic.speed_mbps / 1000} Gbps` : `${nic.speed_mbps} Mbps`),
  ];
  return [name, nic.ips.join("、") || "没有 IP 地址", [notes.filter(Boolean).join("，"), nic.mac.toUpperCase()]];
}

async function loadNetwork() {
  networkLoadedAt = Date.now();
  try {
    const net = await getJSON("/api/network");
    nics = net.nics;
    fillRows($("network"), [
      ...net.nics.map(nicRow),
      ["Tailscale", net.tailscale_ips.join("、")],
      ["网关", net.gateway],
      ["DNS", net.dns.slice(0, 3).join("、")],
    ]);
  } catch {
    networkLoadedAt = 0;
  }
}

/* ---------- WiFi 列表 ---------- */

async function loadWifi() {
  wifi = await getJSON("/api/wifi");
  $("wifiBtn").classList.toggle("hidden", !wifi.available);
  $("wifiReason").textContent = wifi.reason && `这里不能设置 WiFi：${wifi.reason}`;
  $("wifiReason").classList.toggle("hidden", !wifi.reason);
  if ($("wifiDialog").open) renderWifiList();
}

function renderWifiList() {
  const list = $("wifiList");
  if (wifi.networks.length === 0) {
    list.textContent = "正在搜索…";
    return;
  }
  const focused = document.activeElement?.dataset?.ssid;
  list.replaceChildren(
    ...wifi.networks.map((network) => {
      const button = document.createElement("button");
      const name = document.createElement("span");
      const note = document.createElement("span");
      button.type = "button";
      button.dataset.ssid = network.ssid;
      name.className = "wifi-name";
      name.textContent = network.ssid;
      note.className = "row-note";
      note.textContent = [
        network.active && "正在使用",
        !network.active && network.saved && "已保存",
        network.security === "open" && "没有密码",
        network.security === "unsupported" && "不支持",
        signalText(network.signal),
      ].filter(Boolean).join("，");
      button.append(name, note);
      button.disabled = network.active || network.security === "unsupported";
      button.addEventListener("click", () => showWifiForm(network));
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
  getJSON("/api/wifi/scan", { method: "POST" }).catch(() => {});
  update();
  clearInterval(wifiTimer);
  wifiTimer = setInterval(update, 3000);
}

function showWifiList() {
  wifiChoice = null;
  $("wifiTitle").textContent = "设置 WiFi";
  // 用 WiFi 的 IP 打开时，换网络后 IP 可能会变，页面连不回来就会自动恢复，等于换不了
  const byWifiIP = nics.some((nic) => nic.wifi && nic.ips.includes(location.hostname));
  $("wifiHelp").textContent =
    `切换时主机的 WiFi 会断开一会儿。如果连不上，2 分钟内会自动恢复现在的网络。${wifi.note}` +
    (byWifiIP ? "你现在用的是主机的 WiFi IP，换网络后它可能会变。请先改用主机名、有线网络的 IP 或 Tailscale 地址打开。" : "");
  $("wifiForm").classList.add("hidden");
  $("wifiList").classList.remove("hidden");
  $("wifiListActions").classList.remove("hidden");
}

function showWifiForm(network) {
  wifiChoice = network;
  const manual = network.ssid === "";
  const needsPassword = network.security !== "open";
  $("wifiTitle").textContent = manual ? "其他网络" : `连接 ${network.ssid}`;
  $("wifiList").classList.add("hidden");
  $("wifiListActions").classList.add("hidden");
  $("wifiForm").classList.remove("hidden");
  $("wifiNameField").classList.toggle("hidden", !manual);
  $("wifiPasswordField").classList.toggle("hidden", !needsPassword);
  $("wifiShowField").classList.toggle("hidden", !needsPassword);
  $("wifiPasswordLabel").textContent =
    manual ? "WiFi 密码（没有就留空）" : network.saved ? "WiFi 密码（留空就用已保存的）" : "WiFi 密码";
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
    showWifiError("请输入面板密码");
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
    showNotice(`正在切换到 ${ssid}，暂时连不上是正常的，请不要关闭页面`);
  } catch (err) {
    showWifiError(err instanceof TypeError || err.name === "TimeoutError" ? "连不上主机，请稍后再试" : err.message);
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
      showNotice("主机一直没有恢复连接，请到机器旁边检查", "error");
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
  if (wifi.last?.ok) showNotice(`已连上 ${wifi.last.ssid}${wifi.last.note && `。${wifi.last.note}`}`, "info", !wifi.last.note);
  else showNotice(`没有切换到 ${current.ssid}：${wifi.last?.error ?? "主机重新启动过，请检查现在的网络"}`, "error");
  loadNetwork();
}

/* ---------- 事件 ---------- */

$("wifiBtn").addEventListener("click", openWifi);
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
