// Only a real click in the loopback console may request a new window. This
// script never reads login inputs, API tokens or other page text.
if (location.pathname === "/" && document.querySelector('meta[name="kea-console"]')) {
  document.documentElement.dataset.keaExtension = "ready";
  document.addEventListener("click", async (event) => {
    const button = event.target.closest("#kea-open-tab");
    if (!event.isTrusted || !button || button.disabled) return;
    if (!(Number(button.dataset.deadline) > Date.now())) {
      button.textContent = "配对已过期，请重新配对";
      button.disabled = true;
      return;
    }
    button.disabled = true;
    try {
      const result = await chrome.runtime.sendMessage({
        op: "open",
        site: button.dataset.site,
        key: button.dataset.code,
        deadline: Number(button.dataset.deadline),
      });
      button.textContent = result?.opened ? "已打开 · 请在新窗口点击 Kea 图标" : "未打开，请重新配对";
      if (!result?.opened) button.disabled = false;
    } catch {
      button.textContent = "扩展连接已断开，请刷新控制台";
    }
  });
}
