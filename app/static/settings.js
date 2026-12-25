// 设置页面：配色，以及 Dockge 和 Cockpit 的端口。

const PRESETS = [
  { name: () => t("Default"), ...NO_COLORS },
  { name: () => t("Teal"), dark: { accent: "#2bb8a6", background: "#0d1414" }, light: { accent: "#0f766e", background: "#f0f5f4" } },
  { name: () => t("Forest"), dark: { accent: "#5bb974", background: "#0f1410" }, light: { accent: "#2f7d32", background: "#f2f5f0" } },
  { name: () => t("Violet"), dark: { accent: "#9d8cff", background: "#12101b" }, light: { accent: "#6d45d9", background: "#f5f3fa" } },
  { name: () => t("Rose"), dark: { accent: "#f07aa5", background: "#160f13" }, light: { accent: "#be185d", background: "#faf3f6" } },
  { name: () => t("Graphite"), dark: { accent: "#b4bcc8", background: "#101214" }, light: { accent: "#475569", background: "#f3f4f5" } },
];
const COLOR_FIELDS = ["accent", "background"];

let draft = structuredClone(NO_COLORS); // 正在编辑的配色，还没有保存
let settingsChanged = false;
let settingsError = () => "";

const settingsOpen = () => location.hash === "#settings";
const currentTheme = () => document.documentElement.getAttribute("data-theme");
const sameColors = (a, b) =>
  ["dark", "light"].every((theme) => COLOR_FIELDS.every((field) => a[theme][field] === b[theme][field]));

function showSettingsError(text = () => "") {
  settingsError = text;
  $("settingsError").textContent = text();
  $("settingsError").classList.toggle("hidden", !text());
}

function renderPresets() {
  const theme = currentTheme();
  $("presets").replaceChildren(
    ...PRESETS.map((preset) => {
      const button = document.createElement("button");
      const swatch = document.createElement("span");
      const { accent, background } = preset[theme];
      button.type = "button";
      swatch.className = "swatch";
      swatch.style.setProperty("--swatch-accent", accent || DEFAULT_COLORS[theme].accent);
      swatch.style.setProperty("--swatch-back", background || DEFAULT_COLORS[theme].background);
      button.append(swatch, preset.name());
      button.setAttribute("aria-pressed", String(sameColors(preset, draft)));
      button.addEventListener("click", () => {
        draft = structuredClone({ dark: preset.dark, light: preset.light });
        changeColors();
        [...$("presets").children].find((b) => b.getAttribute("aria-pressed") === "true")?.focus();
      });
      return button;
    }),
  );
}

function renderColorFields() {
  const theme = currentTheme();
  for (const field of COLOR_FIELDS) {
    const value = draft[theme][field] || DEFAULT_COLORS[theme][field];
    $(`${field}Picker`).value = value;
    if (document.activeElement !== $(`${field}Text`)) $(`${field}Text`).value = value;
  }
  for (const button of document.querySelectorAll("[data-theme-choice]")) {
    button.setAttribute("aria-pressed", String(button.dataset.themeChoice === theme));
  }
  renderPresets();
}

function changeColors() {
  settingsChanged = true;
  showColors(draft);
  renderColorFields();
  showSettingsError(() => colorProblem(currentTheme(), draft[currentTheme()]));
}

function setColor(field, value) {
  const theme = currentTheme();
  draft[theme][field] = value === DEFAULT_COLORS[theme][field] ? "" : value;
  changeColors();
}

// 打开设置，或者主机上的设置重新读到时，填入现在的值
function fillSettings() {
  draft = structuredClone(info.settings.colors);
  settingsChanged = false;
  for (const { key } of SERVICES) $(key).value = servicePort(key) || "";
  $("settingsSave").disabled = !infoLoaded;
  showSettingsError();
  renderColorFields();
}

function showView() {
  const open = settingsOpen();
  document.body.dataset.view = open ? "settings" : "home";
  $("settings").classList.toggle("hidden", !open);
  if (open) {
    fillSettings();
    window.scrollTo(0, 0);
  } else {
    showColors(info.settings.colors); // 没有保存的配色不保留
  }
}

async function saveSettings(event) {
  event.preventDefault();
  for (const theme of ["dark", "light"]) {
    if (colorProblem(theme, draft[theme])) {
      showSettingsError(() => colorProblem(theme, draft[theme]));
      return;
    }
  }
  const next = { colors: draft };
  for (const { key } of SERVICES) next[key] = Number($(key).value) || 0;
  $("settingsSave").disabled = true;
  showSettingsError();
  try {
    await getJSON("/api/settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(next),
    });
    info.settings = structuredClone(next);
    settingsChanged = false;
    renderInfo();
    showNotice(() => t("Saved"), "info", true);
  } catch (err) {
    showSettingsError(() => pick(reasonOf(err)));
  } finally {
    $("settingsSave").disabled = false;
  }
}

$("settingsBtn").addEventListener("click", () => { location.hash = settingsOpen() ? "" : "settings"; });
$("settingsBack").addEventListener("click", () => { location.hash = ""; });
$("settingsForm").addEventListener("submit", saveSettings);
$("settingsForm").addEventListener("input", () => { settingsChanged = true; });
for (const button of document.querySelectorAll("[data-theme-choice]")) {
  button.addEventListener("click", () => chooseTheme(button.dataset.themeChoice));
}
for (const field of COLOR_FIELDS) {
  $(`${field}Picker`).addEventListener("input", (event) => setColor(field, event.target.value));
  $(`${field}Text`).addEventListener("input", (event) => {
    const value = event.target.value.trim().toLowerCase();
    if (/^#[0-9a-f]{6}$/.test(value)) setColor(field, value);
  });
  // 没填完就离开时，恢复成现在的颜色
  $(`${field}Text`).addEventListener("blur", renderColorFields);
}
document.addEventListener("themechange", () => { if (settingsOpen()) renderColorFields(); });
document.addEventListener("langchange", () => {
  if (!settingsOpen()) return;
  renderColorFields();
  showSettingsError(settingsError);
});
window.addEventListener("hashchange", showView);
showView();
