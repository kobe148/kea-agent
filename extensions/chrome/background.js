// The new window is normal, in the user's current Chrome profile. A group
// title is a visual boundary only. It never grants access to any page.
const sitePattern = /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}$/;
const keyFor = (id) => "tab-" + id;

async function openWindow(site, code, origin, deadline) {
  if (
    typeof site !== "string" ||
    site.length > 128 ||
    (!sitePattern.test(site) && site !== "local-tab") ||
    typeof code !== "string" ||
    !/^[a-zA-Z0-9_-]{24,96}$/.test(code)
  )
    return false;
  if (!Number.isSafeInteger(deadline) || deadline <= Date.now() || deadline > Date.now() + 120000) return false;
  const url = site === "local-tab" ? origin + "/browser-lab" : "https://" + site + "/";
  // Open the authorization UI directly in the callback for the user's
  // trusted click. Awaiting window creation first can lose the gesture.
  // This does not grant activeTab or authorize a diagnostic action.
  const win = await new Promise((resolve) => {
    chrome.windows.create({ type: "normal", focused: true, url, incognito: false }, (created) => {
      if (chrome.runtime.lastError || !created?.tabs?.[0]?.id) return resolve(null);
      chrome.sidePanel.open({ tabId: created.tabs[0].id }).catch(() => {});
      resolve(created);
    });
  });
  const tab = win?.tabs?.[0];
  if (!tab?.id) return false;
  const id = tab.id;
  const groupId = await chrome.tabs.group({ tabIds: [id], createProperties: { windowId: win.id } });
  await chrome.tabGroups.update(groupId, { title: "Kea 排查", color: "green", collapsed: false });
  // Session storage is memory-only. The pending capability is scoped to
  // this new tab. The server enforces expiry even if the panel closes.
  await chrome.storage.session.set({ [keyFor(id)]: { site, code, origin, expires: deadline } });
  await chrome.action.setBadgeText({ tabId: id, text: "授权" });
  notify(id);
  await chrome.action.setBadgeBackgroundColor({ tabId: id, color: "#12654f" });
  return true;
}

chrome.runtime.onMessage.addListener((message, sender, respond) => {
  if (
    message.op !== "open" ||
    sender.id !== chrome.runtime.id ||
    !sender.tab ||
    sender.tab.incognito ||
    sender.frameId !== 0 ||
    !/^http:\/\/127\.0\.0\.1:\d+\/$/.test(sender.url)
  )
    return;
  openWindow(message.site, message.key, new URL(sender.url).origin, message.deadline).then(
    (opened) => respond({ opened }),
    () => respond({ opened: false }),
  );
  return true;
});
chrome.tabs.onRemoved.addListener((id) => chrome.storage.session.remove(keyFor(id)));
// When the panel was already visible, request a fresh lookup of the active
// tab. No one-time capability is sent over this notification channel.
function notify(tabId) {
  chrome.runtime.sendMessage({ op: "refresh", tabId }).catch(() => {});
}
// Only clicking the toolbar action (or its keyboard shortcut) grants
// activeTab. Creating a window or clicking a button on a website cannot.
chrome.action.onClicked.addListener((tab) => {
  if (!tab.id || tab.incognito) return;
  chrome.sidePanel.open({ tabId: tab.id }).then(
    () => notify(tab.id),
    () => {},
  );
});
