/**
 * MV3 service worker (stub). Opens the side panel when the toolbar icon is clicked. Later: telemetry batching,
 * login state, badge with the lookup result.
 */
chrome.runtime.onInstalled.addListener(() => {
  void chrome.sidePanel.setPanelBehavior({ openPanelOnActionClick: true });
});
