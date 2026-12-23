'use strict';
/**
 * Go 版的 window.api：将界面交互映射到 WebView2 原生消息桥（window.external.invoke / chrome.webview.postMessage）。
 * Go 端通过 window.__ccufResolve / __ccufReject 兑现 Promise，通过 window.__ccufState 推送 state 事件。
 */
(function () {
  const pending = new Map();
  const handlers = new Set();
  let seq = 1;

  window.__ccufResolve = (id, value) => {
    const p = pending.get(id);
    if (p) {
      pending.delete(id);
      p.resolve(value);
    }
  };

  window.__ccufReject = (id, message) => {
    const p = pending.get(id);
    if (p) {
      pending.delete(id);
      p.reject(new Error(String(message)));
    }
  };

  window.__ccufState = (payload) => {
    for (const cb of handlers) {
      try {
        cb(payload);
      } catch (e) {
        console.error(e);
      }
    }
  };

  function postToHost(payload) {
    if (window.external && typeof window.external.invoke === 'function') {
      window.external.invoke(payload);
    } else if (window.chrome && window.chrome.webview) {
      window.chrome.webview.postMessage(payload);
    } else {
      throw new Error('WebView2 host bridge is unavailable');
    }
  }

  function invoke(method, params = []) {
    return new Promise((resolve, reject) => {
      const id = seq++;
      pending.set(id, { resolve, reject });
      try {
        postToHost(JSON.stringify({ id, method, params }));
      } catch (e) {
        pending.delete(id);
        reject(e);
      }
    });
  }

  window.api = {
    getInitialState: () => invoke('state_get'),
    getUsage: (preset) => invoke('usage_get', [preset]),
    refresh: () => invoke('usage_refresh'),
    toggle: () => invoke('window_toggle'),
    setExpanded: (v) => invoke('window_set_expanded', [v]),
    setRange: (preset) => invoke('range_set', [preset]),
    setTheme: (theme) => invoke('theme_set', [theme]),
    setOpacity: (v) => invoke('opacity_set', [v]),
    setAlwaysOnTop: (v) => invoke('ontop_set', [v]),
    setRefreshSeconds: (sec) => invoke('refresh_interval_set', [sec]),
    dragStart: () => invoke('drag_start'),
    dragEnd: () => invoke('drag_end'),
    showMenu: () => invoke('menu_show'),
    onState: (cb) => {
      handlers.add(cb);
      return () => handlers.delete(cb);
    },
  };
})();
