// 设置页面里的电池：INA226 的开关、电池种类和电压校正。

// 每节电池用完和充满的电压，和 battery.go 的曲线两头一样，只用来提示默认值
const BATTERY_CELLS = { "li-ion": [3, 4.2], lifepo4: [2.5, 3.4], "lead-acid": [1.75, 2.122] };

let battery = null; // 主机上的电池设置和现在的读数

const batteryNumber = (id) => Number($(id).value) || 0;

function renderBattery() {
  $("batteryFields").classList.toggle("hidden", !$("batteryEnabled").checked);
  const [empty, full] = BATTERY_CELLS[$("batteryType").value].map((v) => (v * batteryNumber("batteryCells")).toFixed(2));
  $("batteryEmpty").placeholder = empty;
  $("batteryFull").placeholder = full;
  // 要先保存、读到电压，才能校正
  const raw = battery?.raw ?? null;
  $("batteryActual").disabled = raw === null;
  $("batteryActual").placeholder = raw === null ? "" : (raw * (batteryNumber("batteryCorrection") || 1)).toFixed(2);

  let state = "off";
  let text = t("Save to start reading");
  if (battery === null) text = t("Loading…");
  else if (battery.enabled) {
    const values = battery.voltage === null ? "" : joinText([voltageText(battery.voltage), percentText(battery.percent).join("")]);
    if (battery.error) [state, text] = ["error", joinText([values, pick(battery.error)])];
    else [state, text] = values ? ["on", values] : ["off", t("Loading…")];
  }
  $("batteryState").dataset.state = state;
  if ($("batteryState").textContent !== text) $("batteryState").textContent = text;
}

async function loadBattery(fill = false) {
  try {
    battery = await getJSON("/api/battery");
  } catch {
    return; // 下次再取
  }
  if (fill) {
    $("batteryEnabled").checked = battery.enabled;
    $("batteryType").value = battery.type;
    $("batteryCells").value = battery.cells;
    $("batteryFull").value = battery.full || "";
    $("batteryEmpty").value = battery.empty || "";
    $("batteryActual").value = "";
    $("batteryCorrection").value = battery.correction;
    $("batteryAddress").value = `0x${battery.address.toString(16)}`;
  }
  renderBattery();
}

async function saveBattery() {
  if (battery === null) return;
  const next = {
    enabled: $("batteryEnabled").checked,
    address: parseInt($("batteryAddress").value.trim().replace(/^0x/i, ""), 16) || 0,
    type: $("batteryType").value,
    cells: Math.round(batteryNumber("batteryCells")),
    full: batteryNumber("batteryFull"),
    empty: batteryNumber("batteryEmpty"),
    correction: batteryNumber("batteryCorrection") || 1,
  };
  if (Object.keys(next).every((key) => next[key] === battery[key])) return;
  if (!next.enabled && !battery.enabled) return; // 没有打开，不用管其他内容
  await postJSON("/api/battery", next);
  await loadBattery(true);
}

$("batteryActual").addEventListener("input", () => {
  const actual = batteryNumber("batteryActual");
  if (battery?.raw && actual) $("batteryCorrection").value = (actual / battery.raw).toFixed(4);
  else $("batteryCorrection").value = battery?.correction ?? 1;
});
for (const id of ["batteryEnabled", "batteryType", "batteryCells", "batteryCorrection"]) {
  $(id).addEventListener("input", renderBattery);
}
