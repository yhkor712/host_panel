// 配色：把设置里的主色和背景色换成 CSS 变量。其他颜色由这两个算出来，保证文字看得清楚。

// 和 style.css 里的默认值一致
const DEFAULT_COLORS = {
  dark: { accent: "#4f8cff", background: "#0f1117", surface: "#171a23", texts: ["#a3a9b8", "#ff7b7f"] },
  light: { accent: "#2563eb", background: "#f3f4f6", surface: "#ffffff", texts: ["#4b5565", "#c81e1e"] },
};
const COLOR_VARIABLES = ["--accent", "--accent-fill", "--accent-fill-hover", "--bg", "--surface", "--raised"];
const NO_COLORS = { dark: { accent: "", background: "" }, light: { accent: "", background: "" } };

const toRGB = (hex) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
const toHex = (rgb) => `#${rgb.map((n) => Math.round(n).toString(16).padStart(2, "0")).join("")}`;

// 在 a 里混入一部分 b
function mix(a, b, part) {
  const [x, y] = [toRGB(a), toRGB(b)];
  return toHex(x.map((n, i) => n + (y[i] - n) * part));
}

function luminance(hex) {
  const [r, g, b] = toRGB(hex).map((n) => {
    const c = n / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

// WCAG 对比度，1 到 21
function contrast(a, b) {
  const [x, y] = [luminance(a), luminance(b)];
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

const surfaceOf = (theme, background) =>
  background ? mix(background, "#ffffff", theme === "dark" ? 0.04 : 0.75) : DEFAULT_COLORS[theme].surface;

function colorVariables(theme, { accent, background }) {
  const variables = {};
  if (accent) {
    // 按钮上是白字，主色太亮时把按钮调暗
    let fill = accent;
    for (let part = 0.04; contrast(fill, "#ffffff") < 4.5; part += 0.04) fill = mix(accent, "#000000", part);
    variables["--accent"] = accent;
    variables["--accent-fill"] = fill;
    variables["--accent-fill-hover"] = mix(fill, "#000000", 0.12);
  }
  if (background) {
    variables["--bg"] = background;
    variables["--surface"] = surfaceOf(theme, background);
    variables["--raised"] = theme === "dark" ? mix(background, "#ffffff", 0.08) : mix(background, "#000000", 0.03);
  }
  return variables;
}

// 看不清楚时返回原因
function colorProblem(theme, { accent, background }) {
  const base = DEFAULT_COLORS[theme];
  const surface = surfaceOf(theme, background);
  const backs = [background || base.background, surface];
  if (base.texts.some((text) => backs.some((back) => contrast(text, back) < 4.5))) {
    return theme === "dark" ? t("Background too light, text is hard to read") : t("Background too dark, text is hard to read");
  }
  return contrast(accent || base.accent, surface) < 3 ? t("Accent too close to the background") : "";
}

// 记在浏览器里，下次打开时不会先闪一下默认配色
function cachedColors() {
  try {
    const saved = JSON.parse(localStorage.getItem("colors"));
    return saved?.dark && saved?.light ? saved : NO_COLORS;
  } catch {
    return NO_COLORS;
  }
}

let colors = cachedColors();

function applyColors() {
  const root = document.documentElement;
  const theme = root.getAttribute("data-theme");
  for (const name of COLOR_VARIABLES) root.style.removeProperty(name);
  for (const [name, value] of Object.entries(colorVariables(theme, colors[theme]))) root.style.setProperty(name, value);
}

function showColors(next) {
  colors = next;
  applyColors();
}
