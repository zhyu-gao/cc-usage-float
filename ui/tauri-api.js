'use strict';
/**
 * Tauri 版的 window.api：把界面交互映射到 Tauri invoke / event。
 */
(function () {
  if (!window.__TAURI__ || !window.__TAURI__.core) return;

  const invoke = window.__TAURI__.core.invoke;
  const listen = window.__TAURI__.event.listen;
  const handlers = new Set();

  listen('state', (event) => {
    for (const cb of handlers) {
      try {
        cb(event.payload);
      } catch (e) {
        console.error(e);
      }
    }
  });

  window.api = {
    getInitialState: () => invoke('state_get'),
    getUsage: (preset) => invoke('usage_get', { preset }),
    refresh: () => invoke('usage_refresh'),
    toggle: () => invoke('window_toggle'),
    setRange: (preset) => invoke('range_set', { preset }),
    setTheme: (theme) => invoke('theme_set', { theme }),
    setOpacity: (v) => invoke('opacity_set', { v }),
    setAlwaysOnTop: (v) => invoke('ontop_set', { v }),
    setRefreshSeconds: (sec) => invoke('refresh_interval_set', { sec }),
    dragStart: () => invoke('drag_start'),
    dragEnd: () => invoke('drag_end'),
    showMenu: () => invoke('menu_show'),
    onState: (cb) => {
      handlers.add(cb);
      return () => handlers.delete(cb);
    },
  };
})();
