// 界面语言。代码里写英文，中文对照都在这里。默认英文，选择记在浏览器里。

const ZH = {
  // 顶部和设置页面
  "Host Panel": "主机面板",
  "Other tools": "其他工具",
  "Settings": "设置",
  "Switch to dark": "切换到深色",
  "Switch to light": "切换到浅色",
  "Back": "返回",
  "Save": "保存",
  "Saved": "已保存",
  "Language": "语言",
  "Colors": "配色",
  "Theme": "主题",
  "Dark": "深色",
  "Light": "浅色",
  "Color presets": "预设配色",
  "Default": "默认",
  "Teal": "青绿",
  "Forest": "森林",
  "Violet": "紫藤",
  "Rose": "玫瑰",
  "Graphite": "石墨",
  "Accent": "主色",
  "Background": "背景色",
  "Pick accent color": "选择主色",
  "Pick background color": "选择背景色",
  "Background too light, text is hard to read": "深色背景过亮，文字对比度不足",
  "Background too dark, text is hard to read": "浅色背景过暗，文字对比度不足",
  "Accent too close to the background": "主色与背景对比度不足",
  "Service ports": "服务端口",
  "Leave empty to hide the link": "留空则隐藏链接",
  "Server": "服务器",
  "Username (optional)": "用户名（可选）",
  "Password (optional)": "密码（可选）",
  "Saved, leave empty to keep": "已保存，留空则不变",
  "Add to Home Assistant automatically": "自动加入 Home Assistant",
  "Not used": "未启用",
  "Loading…": "读取中…",
  "Connecting…": "连接中…",
  "Connected": "已连接",
  "Topic": "主题",

  // 主机状态
  "Connecting…": "连接中…",
  "Can't connect": "无法连接",
  "Online": "在线",
  "Offline": "离线",
  "Test mode": "测试模式",
  "Reboot required": "需要重启以完成系统更新",
  "Low supply voltage": "供电电压过低",
  "Actions disabled: {reason}": "操作已禁用：{reason}",
  "Can't reach the host": "无法连接主机",
  "Request failed ({code})": "请求失败（{code}）",

  // 关机和重启
  "Reboot": "重启",
  "Shut down": "关机",
  "Reboot {host}?": "重启 {host}？",
  "Shut down {host}?": "关闭 {host}？",
  "Affected services: {services}": "受影响的服务：{services}",
  "Services will be interrupted": "重启期间服务中断",
  "Can't be powered on remotely": "关机后无法远程开机",
  "Panel password": "面板密码",
  "sudo password": "sudo 密码",
  "Enter the panel password": "请输入面板密码",
  "Enter the sudo password": "请输入 sudo 密码",
  "Cancel": "取消",
  "Rebooting {host}": "即将重启 {host}",
  "Shutting down {host}": "即将关闭 {host}",
  "Reboot now": "立即重启",
  "Shut down now": "立即关机",
  "Leaving this page cancels it": "离开页面将自动取消",
  "Canceled": "已取消",
  "Canceled, countdown was interrupted": "倒计时中断，已取消",
  "Canceled, you left the page": "已离开页面，操作已取消",
  "Rebooting…": "正在重启…",
  "Shutting down…": "正在关机…",
  "Reboot complete": "重启完成",
  "Host is back up": "主机已启动",
  "Host offline, cut power only after it fully stops": "主机已离线，完全停止后再断电",
  "Reboot had no effect, host is still running": "重启未生效，主机仍在运行",
  "Shutdown had no effect, host is still running": "关机未生效，主机仍在运行",
  "Reboot failed: {reason}": "重启失败：{reason}",
  "Shutdown failed: {reason}": "关机失败：{reason}",
  "Reboot unavailable: {reason}": "重启不可用：{reason}",
  "Shutdown unavailable: {reason}": "关机不可用：{reason}",
  "Test mode: reboot not executed": "测试模式：重启未执行",
  "Test mode: shutdown not executed": "测试模式：关机未执行",

  // 运行状态
  "Status": "运行状态",
  "Status, use the left and right arrow keys to see past values": "运行状态，左右方向键查看历史数值",
  "Time range": "时间范围",
  "1 h": "1 小时",
  "24 h": "24 小时",
  "7 d": "7 天",
  "Earlier": "往前",
  "Later": "往后",
  "Zoom in": "放大",
  "Zoom out": "缩小",
  "CPU": "CPU",
  "GPU": "显卡",
  "Memory": "内存",
  "Temp": "温度",
  "Download": "下载",
  "Upload": "上传",
  "Disk": "硬盘",
  "High": "偏高",
  "Critical": "过高",
  "Low": "偏低",
  "Very low": "过低",
  "1 core": "1 核",
  "{count} cores": "{count} 核",
  "Load {load}": "负载 {load}",
  "Swap {usage}": "交换分区 {usage}",
  "Fan {speed} RPM": "风扇 {speed} RPM",
  "Fan stopped": "风扇停转",
  "Total {size}": "累计 {size}",
  "Max {value}": "最高 {value}",
  "Avg {value}": "平均 {value}",
  "{name} trend: {summary}": "{name}走势：{summary}",
  "No data": "无数据",
  "Collecting data": "正在收集数据",

  // 电池
  "Battery": "电池",
  "Read INA226": "读取 INA226",
  "Battery type": "电池类型",
  "Li-ion / LiPo": "锂电池",
  "LiFePO4": "磷酸铁锂",
  "Lead-acid": "铅酸",
  "Cells in series": "串联节数",
  "100% voltage": "充满电压（100%）",
  "0% voltage": "用完电压（0%）",
  "Measured voltage": "实测电压",
  "Correction factor": "校正系数",
  "I2C address": "I2C 地址",
  "Enter a multimeter reading as the measured voltage to set the correction factor": "在实测电压填入万用表读数，即可算出校正系数",
  "Save to start reading": "保存后开始读取",

  // 系统和更新
  "System": "系统",
  "Model": "机型",
  "OS": "系统",
  "Kernel": "内核",
  "Uptime": "运行时间",
  "{days}d {hours}h": "{days} 天 {hours} 小时",
  "{hours}h {minutes}m": "{hours} 小时 {minutes} 分钟",
  "{minutes}m": "{minutes} 分钟",
  "Power": "供电",
  "Normal": "正常",
  "Undervoltage": "欠压",
  "Panel version": "面板版本",
  "{version} (latest)": "{version}（最新）",
  "Check for updates": "检查更新",
  "Checking…": "检查中…",
  "Check failed": "检查失败",
  "Update": "更新",
  "Update to {version}": "更新到 {version}",
  "Update to {version}?": "更新到 {version}？",
  "The panel will restart, other services are not affected": "面板将重启，其他服务不受影响",
  "Updating…": "更新中…",
  "Updating to {version}…": "正在更新到 {version}…",
  "Updated to {version}": "已更新到 {version}",
  "Update failed: {reason}": "更新失败：{reason}",
  "Timed out": "超时",
  "Version did not change": "版本未变化",

  // 网络和 WiFi
  "Network": "网络",
  "Ethernet ({name})": "有线（{name}）",
  "WiFi ({name})": "WiFi（{name}）",
  "Not connected": "未连接",
  "No IP": "无 IP",
  "Gateway": "网关",
  "strong": "信号强",
  "fair": "信号中等",
  "weak": "信号弱",
  "connected": "已连接",
  "saved": "已保存",
  "open": "开放",
  "not supported": "不支持",
  "WiFi settings": "WiFi 设置",
  "WiFi settings unavailable: {reason}": "WiFi 设置不可用：{reason}",
  "Searching…": "搜索中…",
  "Scan": "扫描",
  "Scanning…": "扫描中…",
  "Scan failed: {reason}": "扫描失败：{reason}",
  "Reverts within 2 minutes if connecting fails": "连接失败时，2 分钟内自动恢复原网络",
  "This WiFi IP may change after switching. Use the host name, Ethernet IP or Tailscale":
    "当前通过 WiFi IP 访问，切换后可能失效，请改用主机名、有线 IP 或 Tailscale",
  "Other": "其他网络",
  "Other network": "其他网络",
  "Close": "关闭",
  "Connect": "连接",
  "Connect to {ssid}": "连接 {ssid}",
  "Network name": "网络名称",
  "WiFi password": "WiFi 密码",
  "WiFi password (optional)": "WiFi 密码（可留空）",
  "WiFi password (empty to use the saved one)": "WiFi 密码（留空则沿用）",
  "Show password": "显示密码",
  "Switching to {ssid}, keep this page open": "正在切换到 {ssid}，请勿关闭页面",
  "Connected to {ssid}": "已连接 {ssid}",
  "Switch to {ssid} failed: {reason}": "切换到 {ssid} 失败：{reason}",
  "Host did not reconnect, check it on site": "主机未恢复连接，请在本地检查",
  "Host restarted, check the current network": "主机已重启，请检查当前网络",
};

let lang = localStorage.getItem("lang") === "zh" ? "zh" : "en";

const fill = (text, values) => text.replace(/\{(\w+)\}/g, (_, name) => values[name]);

// 一句话的中英文，格式和后端返回的错误一样
function both(text, values = {}) {
  if (!(text in ZH)) console.error(`lang.js 里没有：${text}`);
  return { en: fill(text, values), zh: fill(ZH[text] ?? text, values) };
}

const pick = (message) => message?.[lang] ?? "";
const t = (text, values) => pick(both(text, values));
const joinText = (parts, zh = "，", en = ", ") => parts.filter(Boolean).join(lang === "zh" ? zh : en);

// 页面里带 data-t 的文字和带 data-t-label 的 aria-label，原文就写在 HTML 里
function applyLanguage() {
  document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
  for (const el of document.querySelectorAll("[data-t]")) {
    el.dataset.t ||= el.textContent;
    el.textContent = t(el.dataset.t);
  }
  for (const el of document.querySelectorAll("[data-t-label]")) {
    el.dataset.tLabel ||= el.getAttribute("aria-label");
    el.setAttribute("aria-label", t(el.dataset.tLabel));
    if (el.title) el.title = t(el.dataset.tLabel);
  }
  for (const button of document.querySelectorAll("[data-lang-choice]")) {
    button.setAttribute("aria-pressed", String(button.dataset.langChoice === lang));
  }
}

for (const button of document.querySelectorAll("[data-lang-choice]")) {
  button.addEventListener("click", () => {
    lang = button.dataset.langChoice;
    localStorage.setItem("lang", lang);
    applyLanguage();
    document.dispatchEvent(new Event("langchange")); // 其他文件更新自己写出来的文字
  });
}
applyLanguage();
