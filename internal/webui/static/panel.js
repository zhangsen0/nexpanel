/*
 * NexPanel Shell (UI ABI 1).
 * Vanilla ES2020, no build step, no external dependencies.
 *
 * Responsibilities:
 *  - authentication UI (cookie session + CSRF header for writes)
 *  - dynamic navigation, tabs, breadcrumbs, command palette, theme
 *  - built-in Shell pages: market, settings, task center, users
 *  - sandboxed plugin iframe host + nonce handshake + invoke proxy
 *  - <np-*> Web Components used by Shell pages
 *
 * Plugin pages never receive the session cookie contents or CSRF token; they
 * only get structured invoke access through the Shell.
 */
(function () {
  "use strict";

  var API_BASE = "/api/v1";
  var APP_NAME = "NexPanel";
  var PROTOCOL = 1;
  var PLUGIN_ID_RE = /^[a-z0-9][a-z0-9._-]{1,127}$/;
  var SHELL_ROUTE_SET = new Set(["/", "/home", "/market", "/settings", "/tasks", "/users"]);
  var SHELL_PAGES = {
    "/": { title: "首页", icon: "home" },
    "/home": { title: "首页", icon: "home" },
    "/market": { title: "插件市场", icon: "store" },
    "/settings": { title: "系统设置", icon: "settings" },
    "/tasks": { title: "任务中心", icon: "task" },
    "/users": { title: "用户管理", icon: "users" }
  };
  var TASK_STATE_INFO = {
    QUEUED: { label: "排队中", tone: "neutral" },
    RUNNING: { label: "运行中", tone: "primary" },
    WAITING_CONFIRMATION: { label: "待确认", tone: "warning" },
    SUCCEEDED: { label: "已完成", tone: "success" },
    FAILED: { label: "失败", tone: "danger" },
    CANCELLED: { label: "已取消", tone: "neutral" },
    ROLLING_BACK: { label: "回滚中", tone: "warning" },
    ROLLED_BACK: { label: "已回滚", tone: "info" }
  };
  var ACTIVE_TASK_STATES = new Set(["QUEUED", "RUNNING", "WAITING_CONFIRMATION", "ROLLING_BACK"]);
  var STORAGE_KEYS = {
    theme: "np.theme",
    sidebar: "np.sidebar",
    groups: "np.groups",
    tabs: "np.tabs",
    route: "np.route",
    notifications: "np.notifications"
  };
  var MAX_TABS = 12;
  var MAX_PLUGIN_ARGS_BYTES = 512 * 1024;
  var MAX_NOTIFICATIONS = 30;

  var state = {
    view: "boot",
    authenticated: false,
    loggingIn: false,
    loggingOut: false,
    user: null,
    session: null,
    csrf: "",
    bootstrap: null,
    identity: null,
    nav: null,
    navSource: "fallback",
    routeIndex: new Map(),
    homeTarget: null,
    tabs: [],
    activeRoute: "/",
    routeToken: 0,
    pageCleanup: null,
    theme: "light",
    sidebarCollapsed: false,
    openGroups: new Set(),
    notifications: [],
    sse: null,
    sseConnected: false,
    taskSummaryTimer: null,
    taskRefreshTimer: null,
    taskSummaryLoaded: false,
    activeFrame: null,
    paletteItems: [],
    paletteIndex: 0,
    jobStates: new Map(),
    seenNotificationKeys: new Set(),
    lastPublicVersion: ""
  };

  /* ======================================================================
   * Small utilities
   * ==================================================================== */

  function $(selector, root) {
    return (root || document).querySelector(selector);
  }

  function clear(node) {
    if (!node) return;
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function append(parent, children) {
    var list = Array.prototype.slice.call(arguments, 1);
    (function walk(items) {
      for (var i = 0; i < items.length; i++) {
        var child = items[i];
        if (child === null || child === undefined || child === false || child === true) continue;
        if (Array.isArray(child)) {
          walk(child);
        } else if (child instanceof Node) {
          parent.appendChild(child);
        } else {
          parent.appendChild(document.createTextNode(String(child)));
        }
      }
    })(list);
  }

  /**
   * Tiny DOM builder. Only trusted constant strings (icons/templates) should
   * ever be passed through `html`; all server data must go through `text` or
   * textContent on the returned node.
   */
  function h(tag, props) {
    var node = document.createElement(tag);
    if (props) {
      var keys = Object.keys(props);
      for (var i = 0; i < keys.length; i++) {
        var key = keys[i];
        var value = props[key];
        if (value === undefined || value === null || value === false) continue;
        if (key === "class") {
          node.className = value;
        } else if (key === "text") {
          node.textContent = value === undefined || value === null ? "" : String(value);
        } else if (key === "html") {
          node.innerHTML = value;
        } else if (key === "dataset") {
          Object.keys(value).forEach(function (dk) {
            if (value[dk] !== undefined && value[dk] !== null) node.dataset[dk] = String(value[dk]);
          });
        } else if (key === "attrs") {
          Object.keys(value).forEach(function (ak) {
            var av = value[ak];
            if (av === undefined || av === null || av === false) return;
            node.setAttribute(ak, av === true ? "" : String(av));
          });
        } else if (key === "on") {
          Object.keys(value).forEach(function (ev) {
            if (typeof value[ev] === "function") node.addEventListener(ev, value[ev]);
          });
        } else if (key === "style" && typeof value === "object") {
          Object.keys(value).forEach(function (sk) {
            node.style[sk] = value[sk];
          });
        } else {
          try {
            node[key] = value;
          } catch (e) {
            node.setAttribute(key, String(value));
          }
        }
      }
    }
    for (var a = 2; a < arguments.length; a++) {
      append(node, arguments[a]);
    }
    return node;
  }

  function setText(node, text) {
    if (node) node.textContent = text === undefined || text === null ? "" : String(text);
  }

  function storageGet(key) {
    try {
      return window.localStorage.getItem(key);
    } catch (e) {
      return null;
    }
  }

  function storageSet(key, value) {
    try {
      if (value === null || value === undefined) window.localStorage.removeItem(key);
      else window.localStorage.setItem(key, String(value));
    } catch (e) {
      /* storage may be unavailable (private mode); preferences are optional */
    }
  }

  function jsonGet(key, fallback) {
    var raw = storageGet(key);
    if (!raw) return fallback;
    try {
      var value = JSON.parse(raw);
      return value === null || value === undefined ? fallback : value;
    } catch (e) {
      return fallback;
    }
  }

  function jsonSet(key, value) {
    try {
      storageSet(key, JSON.stringify(value));
    } catch (e) {
      /* ignore */
    }
  }

  function str(value) {
    if (value === undefined || value === null) return "";
    if (typeof value === "string") return value;
    if (typeof value === "number" || typeof value === "boolean") return String(value);
    return "";
  }

  function numOr(value, fallback) {
    if (typeof value === "number" && Number.isFinite(value)) return value;
    if (typeof value === "string" && value.trim() !== "") {
      var n = Number(value);
      if (Number.isFinite(n)) return n;
    }
    return fallback;
  }

  function pick(obj, keys) {
    if (!obj || typeof obj !== "object") return undefined;
    for (var i = 0; i < keys.length; i++) {
      var key = keys[i];
      if (!Object.prototype.hasOwnProperty.call(obj, key)) continue;
      var value = obj[key];
      if (value === undefined || value === null) continue;
      if (typeof value === "string" && value === "") continue;
      return value;
    }
    return undefined;
  }

  function firstString(obj, keys, fallback) {
    var value = pick(obj, keys);
    if (typeof value === "string" && value) return value;
    if (typeof value === "number") return String(value);
    return fallback === undefined ? "" : fallback;
  }

  /**
   * Accept an array, an object wrapping an array under a known key, or a
   * nested `data` object. Returns [] when nothing usable is found.
   */
  function asArray(data, keys) {
    var candidates = keys || ["items"];
    function walk(value, depth) {
      if (depth > 3 || value === null || value === undefined) return null;
      if (Array.isArray(value)) return value;
      if (typeof value !== "object") return null;
      for (var i = 0; i < candidates.length; i++) {
        var k = candidates[i];
        if (Array.isArray(value[k])) return value[k];
      }
      if (value.data && value.data !== value) {
        var nested = walk(value.data, depth + 1);
        if (nested) return nested;
      }
      if (value.result && value.result !== value) {
        var nested2 = walk(value.result, depth + 1);
        if (nested2) return nested2;
      }
      return null;
    }
    var found = walk(data, 0);
    return found || [];
  }

  function toBool(value) {
    if (typeof value === "boolean") return value;
    if (typeof value === "number") return value !== 0;
    if (typeof value === "string") {
      var v = value.trim().toLowerCase();
      return v === "true" || v === "1" || v === "yes" || v === "on" || v === "enabled" || v === "active";
    }
    return false;
  }

  function toSet(list) {
    var set = new Set();
    if (Array.isArray(list)) {
      list.forEach(function (item) {
        if (typeof item === "string" && item) set.add(item);
      });
    }
    return set;
  }

  function stringList(value) {
    if (!Array.isArray(value)) {
      if (typeof value === "string" && value) return [value];
      return [];
    }
    var out = [];
    value.forEach(function (item) {
      if (typeof item === "string" && item) out.push(item);
      else if (item && typeof item === "object") {
        var s = str(item.name || item.id || item.capability || item.value);
        if (s) out.push(s);
      }
    });
    return out;
  }

  function truncate(text, max) {
    var s = String(text === undefined || text === null ? "" : text);
    if (s.length <= max) return s;
    return s.slice(0, Math.max(0, max - 1)) + "…";
  }

  function formatBytes(value) {
    var n = numOr(value, NaN);
    if (!Number.isFinite(n) || n < 0) return "—";
    if (n < 1024) return n + " B";
    var units = ["KiB", "MiB", "GiB", "TiB", "PiB"];
    var v = n / 1024;
    var i = 0;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i++;
    }
    return (v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)) + " " + units[i];
  }

  function formatNumber(value, digits) {
    var n = numOr(value, NaN);
    if (!Number.isFinite(n)) return "—";
    var d = typeof digits === "number" ? digits : 0;
    try {
      return n.toLocaleString("zh-CN", { minimumFractionDigits: d, maximumFractionDigits: d });
    } catch (e) {
      return d ? n.toFixed(d) : String(n);
    }
  }

  function formatPercent(value, digits) {
    var n = numOr(value, NaN);
    if (!Number.isFinite(n)) return "—";
    var d = typeof digits === "number" ? digits : 1;
    return n.toFixed(d) + "%";
  }

  function formatDuration(seconds) {
    var n = numOr(seconds, NaN);
    if (!Number.isFinite(n) || n < 0) return "—";
    n = Math.floor(n);
    var days = Math.floor(n / 86400);
    var hours = Math.floor((n % 86400) / 3600);
    var minutes = Math.floor((n % 3600) / 60);
    var secs = n % 60;
    if (days > 0) return days + " 天 " + hours + " 小时";
    if (hours > 0) return hours + " 小时 " + minutes + " 分钟";
    if (minutes > 0) return minutes + " 分钟 " + secs + " 秒";
    return secs + " 秒";
  }

  function parseDate(value) {
    if (value === undefined || value === null || value === "") return null;
    if (value instanceof Date) return isNaN(value.getTime()) ? null : value;
    if (typeof value === "number") {
      var ms = value < 1e12 ? value * 1000 : value;
      var d = new Date(ms);
      return isNaN(d.getTime()) ? null : d;
    }
    if (typeof value === "string") {
      var date = new Date(value);
      if (!isNaN(date.getTime())) return date;
    }
    return null;
  }

  function formatTime(value) {
    var date = parseDate(value);
    if (!date) return "—";
    function pad(n) { return n < 10 ? "0" + n : String(n); }
    return date.getFullYear() + "-" + pad(date.getMonth() + 1) + "-" + pad(date.getDate()) + " " + pad(date.getHours()) + ":" + pad(date.getMinutes()) + ":" + pad(date.getSeconds());
  }

  function formatTimeShort(value) {
    var date = parseDate(value);
    if (!date) return "—";
    function pad(n) { return n < 10 ? "0" + n : String(n); }
    return pad(date.getMonth() + 1) + "-" + pad(date.getDate()) + " " + pad(date.getHours()) + ":" + pad(date.getMinutes());
  }

  function formatRelative(value) {
    var date = parseDate(value);
    if (!date) return "";
    var diff = Math.round((Date.now() - date.getTime()) / 1000);
    if (diff < 5) return "刚刚";
    if (diff < 60) return diff + " 秒前";
    if (diff < 3600) return Math.floor(diff / 60) + " 分钟前";
    if (diff < 86400) return Math.floor(diff / 3600) + " 小时前";
    if (diff < 86400 * 30) return Math.floor(diff / 86400) + " 天前";
    return formatTime(date);
  }

  function spinner() {
    return h("span", { class: "spinner", attrs: { "aria-hidden": "true" } });
  }

  function setButtonBusy(btn, busy, busyText) {
    if (!btn) return;
    if (busy) {
      if (!btn._npIdleNodes) btn._npIdleNodes = Array.prototype.slice.call(btn.childNodes);
      btn.disabled = true;
      btn.setAttribute("aria-busy", "true");
      clear(btn);
      append(btn, spinner(), document.createTextNode(busyText || "处理中…"));
    } else {
      btn.disabled = false;
      btn.removeAttribute("aria-busy");
      if (btn._npIdleNodes) {
        clear(btn);
        append(btn, btn._npIdleNodes);
        btn._npIdleNodes = null;
      }
    }
  }

  function isAbort(err) {
    return !!err && (err.name === "AbortError" || err.name === "TimeoutError");
  }

  function displayError(err) {
    if (!err) return { message: "操作失败", code: "" };
    if (err.name === "ApiError") {
      return { message: err.message || "请求失败", code: err.code || "" };
    }
    if (err.name === "AbortError") return { message: "请求已取消", code: "" };
    return { message: err.message || "操作失败", code: "" };
  }

  function errorText(err) {
    var info = displayError(err);
    return info.code && info.code !== "HTTP_ERROR" ? info.message + "（" + info.code + "）" : info.message;
  }

  /* ======================================================================
   * Icons (original, minimal line icons; names follow the manifest whitelist)
   * ==================================================================== */

  var ICONS = {
    home: '<path d="M3 10.5 12 3l9 7.5"/><path d="M5 9.5V21h14V9.5"/><path d="M9.5 21v-6h5v6"/>',
    activity: '<path d="M3 12h4l2.5 7 5-14L17 12h4"/>',
    alert: '<path d="M12 3 2.5 20h19L12 3Z"/><path d="M12 9v5"/><path d="M12 17h.01"/>',
    archive: '<rect x="3" y="4" width="18" height="5" rx="1.5"/><path d="M5 9v10a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V9"/><path d="M10 13h4"/>',
    backup: '<path d="M4 12a8 8 0 0 1 14-5.3L20 9"/><path d="M20 4v5h-5"/><path d="M20 12a8 8 0 0 1-14 5.3L4 15"/><path d="M4 20v-5h5"/>',
    bell: '<path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9"/><path d="M10.3 21a2 2 0 0 0 3.4 0"/>',
    box: '<path d="M12 3 3.5 7.5v9L12 21l8.5-4.5v-9L12 3Z"/><path d="m3.5 7.5 8.5 4.6 8.5-4.6M12 12.1V21"/>',
    boxes: '<rect x="3" y="3" width="8" height="8" rx="1.5"/><rect x="13" y="3" width="8" height="8" rx="1.5"/><rect x="3" y="13" width="8" height="8" rx="1.5"/><rect x="13" y="13" width="8" height="8" rx="1.5"/>',
    clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3.5 2"/>',
    cloud: '<path d="M7 18a4.5 4.5 0 0 1-.8-8.9 6 6 0 0 1 11.6 1A4 4 0 0 1 17.5 18H7Z"/>',
    code: '<path d="m8 7-5 5 5 5M16 7l5 5-5 5M14 4l-4 16"/>',
    container: '<rect x="4" y="8" width="16" height="11" rx="2"/><path d="M4 12h16M8 8V5h8v3"/>',
    cpu: '<rect x="6" y="6" width="12" height="12" rx="2"/><rect x="9.5" y="9.5" width="5" height="5" rx="1"/><path d="M9 2v4M15 2v4M9 18v4M15 18v4M2 9h4M2 15h4M18 9h4M18 15h4"/>',
    database: '<ellipse cx="12" cy="5.5" rx="8" ry="3"/><path d="M4 5.5v6c0 1.7 3.6 3 8 3s8-1.3 8-3v-6"/><path d="M4 11.5v6c0 1.7 3.6 3 8 3s8-1.3 8-3v-6"/>',
    disk: '<rect x="3" y="5" width="18" height="14" rx="3"/><circle cx="12" cy="12" r="3"/><path d="M7 12h.01"/>',
    download: '<path d="M12 3v12"/><path d="m7 10 5 5 5-5"/><path d="M5 21h14"/>',
    file: '<path d="M6 3h8l4 4v14H6V3Z"/><path d="M14 3v4h4"/>',
    folder: '<path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7Z"/>',
    globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18"/><path d="M12 3a14 14 0 0 1 0 18 14 14 0 0 1 0-18Z"/>',
    "hard-drive": '<rect x="3" y="6" width="18" height="12" rx="2"/><path d="M7 15h.01M11 15h.01M15 15h.01"/><path d="M3 11h18"/>',
    history: '<path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l3.5 2"/>',
    layers: '<path d="m12 3 9 5-9 5-9-5 9-5Z"/><path d="m3 13 9 5 9-5"/><path d="m3 17 9 5 9-5"/>',
    lock: '<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V8a4 4 0 0 1 8 0v3"/>',
    logs: '<path d="M5 4h14v16H5z"/><path d="M8 8h8M8 12h8M8 16h5"/>',
    mail: '<rect x="3" y="5" width="18" height="14" rx="2"/><path d="m3.5 7 8.5 6 8.5-6"/>',
    network: '<rect x="9" y="3" width="6" height="5" rx="1.5"/><rect x="3" y="16" width="6" height="5" rx="1.5"/><rect x="15" y="16" width="6" height="5" rx="1.5"/><path d="M12 8v4M6 16v-2h12v2"/>',
    package: '<path d="M12 3 3.5 7.5v9L12 21l8.5-4.5v-9L12 3Z"/><path d="m3.5 7.5 8.5 4.6 8.5-4.6M12 12.1V21"/>',
    play: '<path d="M7 4.5v15l12-7.5-12-7.5Z"/>',
    plug: '<path d="M9 3v4M15 3v4M7 7h10v4a5 5 0 0 1-10 0V7Z"/><path d="M12 16v5"/>',
    refresh: '<path d="M20 11a8 8 0 0 0-14.3-4.9L4 8"/><path d="M4 4v4h4"/><path d="M4 13a8 8 0 0 0 14.3 4.9L20 16"/><path d="M20 20v-4h-4"/>',
    rocket: '<path d="M12 3c3 2 5 5.5 5 9.5 0 2-.7 3.8-2 5.2L12 21l-3-3.3a7.5 7.5 0 0 1-2-5.2C7 8.5 9 5 12 3Z"/><circle cx="12" cy="10" r="1.7"/><path d="M8.5 17.5 6 20M15.5 17.5 18 20"/>',
    search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.2-3.2"/>',
    server: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>',
    settings: '<circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M4.2 4.2l2.1 2.1M17.7 17.7l2.1 2.1M2 12h3M19 12h3M4.2 19.8l2.1-2.1M17.7 6.3l2.1-2.1"/>',
    shield: '<path d="M12 3 4.5 6v5.5c0 4.5 3 7.5 7.5 9.5 4.5-2 7.5-5 7.5-9.5V6L12 3Z"/>',
    square: '<rect x="4" y="4" width="16" height="16" rx="3"/>',
    store: '<path d="M4 9.5 5.5 4h13L20 9.5"/><path d="M4 9.5h16V20H4z"/><path d="M9 20v-5h6v5"/>',
    task: '<rect x="4" y="4" width="16" height="16" rx="3"/><path d="m8 12 3 3 5-6"/>',
    terminal: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="m7 9 3 3-3 3M13 15h4"/>',
    trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/><path d="M10 11v5M14 11v5"/>',
    upload: '<path d="M12 21V9"/><path d="m7 14 5-5 5 5"/><path d="M5 3h14"/>',
    user: '<circle cx="12" cy="8" r="4"/><path d="M4 21a8 8 0 0 1 16 0"/>',
    users: '<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20a6.5 6.5 0 0 1 13 0"/><path d="M16 5a3.5 3.5 0 0 1 0 6.9"/><path d="M18 14.5a5.5 5.5 0 0 1 3.5 5"/>',
    wifi: '<path d="M2.5 9a15 15 0 0 1 19 0M5.5 12.5a10.5 10.5 0 0 1 13 0M8.5 16a6 6 0 0 1 7 0"/><path d="M12 19.5h.01"/>',
    menu: '<path d="M4 6h16M4 12h16M4 18h16"/>',
    close: '<path d="M6 6l12 12M18 6 6 18"/>',
    x: '<path d="M6 6l12 12M18 6 6 18"/>',
    "chevron-down": '<path d="m6 9 6 6 6-6"/>',
    "chevron-right": '<path d="m9 6 6 6-6 6"/>',
    "arrow-left": '<path d="M19 12H5"/><path d="m11 18-6-6 6-6"/>',
    "arrow-right": '<path d="M5 12h14"/><path d="m13 6 6 6-6 6"/>',
    "chevrons-left": '<path d="m11 17-5-5 5-5M18 17l-5-5 5-5"/>',
    plus: '<path d="M12 5v14M5 12h14"/>',
    minus: '<path d="M5 12h14"/>',
    check: '<path d="m5 12.5 4.5 4.5L19 7.5"/>',
    info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v6"/><path d="M12 7.5h.01"/>',
    warning: '<path d="M12 3 2.5 20h19L12 3Z"/><path d="M12 9v5"/><path d="M12 17h.01"/>',
    more: '<circle cx="5" cy="12" r="1.5"/><circle cx="12" cy="12" r="1.5"/><circle cx="19" cy="12" r="1.5"/>',
    eye: '<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>',
    "eye-off": '<path d="M3 3l18 18"/><path d="M10.6 5.2A10.8 10.8 0 0 1 12 5c6.5 0 10 7 10 7a17.6 17.6 0 0 1-3.2 4.1M6.3 6.6C3.7 8.4 2 12 2 12s3.5 7 10 7c1.6 0 3-.4 4.2-1"/><path d="M9.9 9.9a3 3 0 0 0 4.2 4.2"/>',
    edit: '<path d="M4 20h4L19 9l-4-4L4 16v4Z"/><path d="m13.5 6.5 4 4"/>',
    copy: '<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/>',
    external: '<path d="M14 4h6v6"/><path d="M20 4 10 14"/><path d="M9 5H5a1 1 0 0 0-1 1v13a1 1 0 0 0 1 1h13a1 1 0 0 0 1-1v-4"/>',
    logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/>',
    sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>',
    moon: '<path d="M20 14.5A8.5 8.5 0 0 1 9.5 4a8.5 8.5 0 1 0 10.5 10.5Z"/>',
    filter: '<path d="M3 5h18l-7 8v6l-4 2v-8L3 5Z"/>',
    "arrow-up": '<path d="M12 19V5"/><path d="m6 11 6-6 6 6"/>',
    "arrow-down": '<path d="M12 5v14"/><path d="m6 13 6 6 6-6"/>',
    sort: '<path d="m8 9 4-4 4 4M8 15l4 4 4-4"/>',
    save: '<path d="M5 3h11l3 3v15H5V3Z"/><path d="M8 3v6h8V3M8 21v-6h8v6"/>',
    "file-text": '<path d="M6 3h8l4 4v14H6V3Z"/><path d="M14 3v4h4M9 12h6M9 16h6M9 8h2"/>',
    "play-circle": '<circle cx="12" cy="12" r="9"/><path d="M10 8.5v7l6-3.5-6-3.5Z"/>',
    stop: '<rect x="6" y="6" width="12" height="12" rx="2"/>',
    rotate: '<path d="M4 12a8 8 0 1 1 2.4 5.7L4 15"/><path d="M4 20v-5h5"/>',
    key: '<circle cx="8" cy="15" r="4"/><path d="m11 12 9-9M17 6l3 3M14 9l2 2"/>',
    power: '<path d="M12 3v9"/><path d="M6.5 6.5a8 8 0 1 0 11 0"/>',
    send: '<path d="M21 3 3 10.5l7 2.5 2.5 7L21 3Z"/>',
    tag: '<path d="M3 12V4h8l10 10-8 8L3 12Z"/><circle cx="7.5" cy="7.5" r="1.2"/>',
    link: '<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1.5 1.5"/><path d="M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1.5-1.5"/>',
    cpu2: '<rect x="6" y="6" width="12" height="12" rx="2"/>'
  };

  var SVG_NS = "http://www.w3.org/2000/svg";

  function icon(name, size) {
    var svg = document.createElementNS(SVG_NS, "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("width", String(size || 18));
    svg.setAttribute("height", String(size || 18));
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.8");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");
    svg.setAttribute("focusable", "false");
    svg.innerHTML = ICONS[name] || ICONS.square;
    return svg;
  }

  /* ======================================================================
   * API client
   * ==================================================================== */

  class ApiError extends Error {
    constructor(message, opts) {
      super(message || "请求失败");
      this.name = "ApiError";
      opts = opts || {};
      this.code = opts.code || "HTTP_ERROR";
      this.status = opts.status || 0;
      this.retryable = !!opts.retryable;
      this.requestId = opts.requestId || "";
    }
  }

  var ERROR_MESSAGES = {
    AUTH_REQUIRED: "需要登录后继续操作。",
    AUTH_INVALID: "用户名或密码不正确。",
    AUTH_RATE_LIMITED: "登录尝试过于频繁，请稍后再试。",
    RATE_LIMITED: "请求过于频繁，请稍后再试。",
    CSRF_INVALID: "安全校验失败，请重试。",
    PERMISSION_DENIED: "当前账户无权执行此操作。",
    CAPABILITY_DENIED: "当前插件未获得此操作权限。",
    UNSUPPORTED: "当前平台不支持此操作。",
    INVALID_ARGUMENT: "请求参数不正确。",
    NOT_FOUND: "请求的资源不存在。",
    CONFLICT: "操作冲突，请刷新后重试。",
    TASK_TIMEOUT: "任务执行超时。",
    TASK_CANCELLED: "任务已取消。",
    PLUGIN_INVALID: "插件包无效。",
    PLUGIN_SIGNATURE_INVALID: "插件签名校验失败。",
    PLUGIN_INCOMPATIBLE: "插件与当前面板版本不兼容。",
    DOWNLOAD_FAILED: "下载失败，请检查网络或下载源。",
    CHECKSUM_MISMATCH: "文件校验和不一致。",
    UPDATE_FAILED: "更新失败。",
    ROLLBACK_FAILED: "回滚失败。",
    OS_OPERATION_FAILED: "系统操作失败。",
    STORAGE_CORRUPTED: "存储数据损坏。",
    REQUEST_TOO_LARGE: "请求数据超过大小限制。",
    NETWORK_ERROR: "无法连接服务器，请检查网络或服务状态。",
    TIMEOUT: "请求超时，请稍后重试。",
    HTTP_ERROR: "请求失败，请稍后重试。",
    SERVER_ERROR: "服务器内部错误，请稍后重试。"
  };

  function errorMessageFor(code, fallback) {
    if (fallback) return fallback;
    return ERROR_MESSAGES[code] || "请求失败，请稍后重试。";
  }

  function normalizeApiError(raw, status) {
    var code = "";
    var message = "";
    var retryable = false;
    var requestId = "";
    if (raw && typeof raw === "object") {
      if (typeof raw.code === "string") code = raw.code;
      if (typeof raw.message === "string") message = raw.message;
      if (typeof raw.retryable === "boolean") retryable = raw.retryable;
      if (typeof raw.request_id === "string") requestId = raw.request_id;
      else if (typeof raw.requestId === "string") requestId = raw.requestId;
    } else if (typeof raw === "string") {
      message = raw.slice(0, 300);
    }
    if (!code) {
      if (status === 401) code = "AUTH_REQUIRED";
      else if (status === 403) code = "PERMISSION_DENIED";
      else if (status === 404) code = "NOT_FOUND";
      else if (status === 409) code = "CONFLICT";
      else if (status === 413) code = "REQUEST_TOO_LARGE";
      else if (status === 429) code = "RATE_LIMITED";
      else if (status >= 500) code = "SERVER_ERROR";
      else code = "HTTP_ERROR";
    }
    if (!message) {
      message = errorMessageFor(code, status ? "请求失败（HTTP " + status + "）" : "");
    }
    return { code: code, message: message, retryable: retryable, requestId: requestId };
  }

  async function apiRequest(method, path, options) {
    options = options || {};
    var body = options.body;
    var auth = options.auth !== false;
    var csrf = options.csrf !== false;
    var signal = options.signal;
    var retryCsrf = options.retryCsrf !== false;
    var headers = { Accept: "application/json" };
    var payload;
    if (options.formData) {
      payload = options.formData;
    } else if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      try {
        payload = JSON.stringify(body);
      } catch (e) {
        throw new ApiError("请求参数无法序列化", { code: "INVALID_ARGUMENT" });
      }
    }
    var isWrite = method !== "GET" && method !== "HEAD";
    if (isWrite && csrf && state.csrf) headers["X-CSRF-Token"] = state.csrf;

    var response;
    try {
      response = await fetch(API_BASE + path, {
        method: method,
        headers: headers,
        body: payload,
        credentials: "same-origin",
        cache: "no-store",
        signal: signal
      });
    } catch (err) {
      if (isAbort(err)) throw err;
      throw new ApiError(errorMessageFor("NETWORK_ERROR"), { code: "NETWORK_ERROR", retryable: true });
    }

    var text = "";
    try {
      text = await response.text();
    } catch (e) {
      text = "";
    }
    var json = null;
    if (text) {
      try {
        json = JSON.parse(text);
      } catch (e) {
        json = null;
      }
    }

    var envelope = null;
    if (json && typeof json === "object" && !Array.isArray(json)) {
      if (json.ok === false) {
        envelope = { error: json.error || json, requestId: json.request_id };
      } else if (json.ok === true) {
        envelope = { data: Object.prototype.hasOwnProperty.call(json, "data") ? json.data : null, requestId: json.request_id };
      } else if (json.error && typeof json.error === "object" && !Object.prototype.hasOwnProperty.call(json, "data")) {
        envelope = { error: json.error, requestId: json.request_id };
      } else if (Object.prototype.hasOwnProperty.call(json, "data") && Object.prototype.hasOwnProperty.call(json, "request_id")) {
        envelope = { data: json.data, requestId: json.request_id };
      }
    }

    if (response.ok && (!envelope || !envelope.error)) {
      if (envelope) return envelope.data;
      return text ? json : null;
    }

    var errSource;
    if (envelope && envelope.error) errSource = envelope.error;
    else if (json && typeof json === "object") errSource = json.error || json;
    else if (text) errSource = text;
    else errSource = null;
    var info = normalizeApiError(errSource, response.status);
    if (!info.requestId && envelope && envelope.requestId) info.requestId = envelope.requestId;
    var apiErr = new ApiError(info.message, {
      code: info.code,
      status: response.status,
      retryable: info.retryable,
      requestId: info.requestId
    });

    if (response.status === 401 && auth) {
      handleAuthFailure(info.message, info.code);
      throw apiErr;
    }
    if (isWrite && response.status === 403 && info.code === "CSRF_INVALID" && retryCsrf) {
      try {
        await refreshSession();
        var retryOptions = {};
        Object.keys(options).forEach(function (k) { retryOptions[k] = options[k]; });
        retryOptions.retryCsrf = false;
        return await apiRequest(method, path, retryOptions);
      } catch (refreshErr) {
        if (refreshErr && refreshErr.name === "ApiError" && refreshErr.status === 401) {
          handleAuthFailure(refreshErr.message, refreshErr.code);
          throw refreshErr;
        }
        throw apiErr;
      }
    }
    throw apiErr;
  }

  function apiGet(path, opts) {
    opts = opts || {};
    return apiRequest("GET", path, { auth: opts.auth, signal: opts.signal });
  }

  function apiPost(path, body, opts) {
    opts = opts || {};
    return apiRequest("POST", path, { body: body, auth: opts.auth, csrf: opts.csrf, signal: opts.signal });
  }

  function apiUpload(path, formData, opts) {
    opts = opts || {};
    return apiRequest("POST", path, { formData: formData, auth: opts.auth, csrf: opts.csrf, signal: opts.signal });
  }

  /* ======================================================================
   * Web Components (<np-*>)
   * ==================================================================== */

  var SHADOW_HIDDEN = "[hidden]{display:none!important}";

  /* ------------------------------ np-card ------------------------------ */

  var CARD_CSS = SHADOW_HIDDEN + `
    :host{display:block;min-width:0}
    .card{background:var(--surface);border:1px solid var(--border);border-radius:var(--radius-lg);box-shadow:var(--shadow-xs);overflow:hidden}
    .head{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;padding:13px 18px;border-bottom:1px solid var(--border)}
    .title-wrap{display:flex;align-items:center;gap:10px;min-width:0}
    .icon{display:inline-grid;place-items:center;width:30px;height:30px;border-radius:9px;background:var(--primary-soft);color:var(--primary);flex:0 0 auto}
    .title{font-size:14px;font-weight:700;color:var(--text);overflow-wrap:anywhere}
    .sub{font-size:12px;color:var(--text-3);margin-top:2px;line-height:1.45;overflow-wrap:anywhere}
    .actions{display:flex;align-items:center;gap:6px;flex-wrap:wrap}
    .body{padding:16px 18px}
    :host([flush]) .body{padding:0}
  `;

  class NpCard extends HTMLElement {
    static get observedAttributes() { return ["heading", "subheading", "icon"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + CARD_CSS + "</style>" +
        '<div class="card" part="card">' +
        '<div class="head" part="head"><div class="title-wrap"><span class="icon" hidden></span><div><div class="title"></div><div class="sub" hidden></div></div></div><div class="actions"><slot name="actions"></slot></div></div>' +
        '<div class="body" part="body"><slot></slot></div>' +
        "</div>";
      this._head = this.shadowRoot.querySelector(".head");
      this._title = this.shadowRoot.querySelector(".title");
      this._sub = this.shadowRoot.querySelector(".sub");
      this._icon = this.shadowRoot.querySelector(".icon");
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    _sync() {
      var heading = this.getAttribute("heading") || "";
      var sub = this.getAttribute("subheading") || "";
      var iconName = this.getAttribute("icon") || "";
      setText(this._title, heading);
      setText(this._sub, sub);
      this._sub.hidden = !sub;
      clear(this._icon);
      if (iconName) {
        this._icon.hidden = false;
        this._icon.appendChild(icon(iconName, 17));
      } else {
        this._icon.hidden = true;
      }
      this._head.hidden = !heading && !sub && !iconName;
    }
  }

  /* ------------------------------ np-badge ----------------------------- */

  var BADGE_CSS = `
    :host{display:inline-flex;vertical-align:middle}
    .badge{display:inline-flex;align-items:center;gap:4px;padding:2px 8px;border-radius:999px;border:1px solid transparent;font-size:11.5px;font-weight:600;line-height:1.55;white-space:nowrap;background:var(--surface-3);color:var(--text-2)}
    :host([tone="primary"]) .badge{background:var(--primary-soft);color:var(--primary)}
    :host([tone="success"]) .badge{background:var(--success-soft);color:var(--success);border-color:var(--success-border)}
    :host([tone="warning"]) .badge{background:var(--warning-soft);color:var(--warning);border-color:var(--warning-border)}
    :host([tone="danger"]) .badge{background:var(--danger-soft);color:var(--danger);border-color:var(--danger-border)}
    :host([tone="info"]) .badge{background:var(--info-soft);color:var(--info);border-color:var(--info-border)}
  `;

  class NpBadge extends HTMLElement {
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML = "<style>" + BADGE_CSS + '</style><span class="badge" part="badge"><slot></slot></span>';
    }
  }

  /* ------------------------------ np-alert ----------------------------- */

  var ALERT_CSS = SHADOW_HIDDEN + `
    :host{display:block}
    .alert{display:flex;gap:10px;padding:11px 13px;border-radius:12px;border:1px solid var(--info-border);background:var(--info-soft);color:var(--text);font-size:13px;line-height:1.55}
    .icon{flex:0 0 auto;margin-top:1px;display:inline-grid;place-items:center;color:var(--info)}
    .content{flex:1 1 auto;min-width:0}
    .title{font-weight:700;margin-bottom:2px;overflow-wrap:anywhere}
    .msg{overflow-wrap:anywhere}
    .close{flex:0 0 auto;width:24px;height:24px;border:0;border-radius:6px;background:transparent;color:var(--text-3);cursor:pointer;display:inline-grid;place-items:center}
    .close:hover{background:var(--surface-3);color:var(--text)}
    :host([tone="success"]) .alert{border-color:var(--success-border);background:var(--success-soft)}
    :host([tone="success"]) .icon{color:var(--success)}
    :host([tone="warning"]) .alert{border-color:var(--warning-border);background:var(--warning-soft)}
    :host([tone="warning"]) .icon{color:var(--warning)}
    :host([tone="danger"]) .alert{border-color:var(--danger-border);background:var(--danger-soft)}
    :host([tone="danger"]) .icon{color:var(--danger)}
  `;

  class NpAlert extends HTMLElement {
    static get observedAttributes() { return ["tone", "title", "dismissible"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + ALERT_CSS + "</style>" +
        '<div class="alert" part="alert"><span class="icon" part="icon"></span><div class="content"><div class="title" hidden></div><div class="msg"><slot></slot></div></div><button type="button" class="close" part="close" aria-label="关闭提示" hidden>✕</button></div>';
      this._alert = this.shadowRoot.querySelector(".alert");
      this._icon = this.shadowRoot.querySelector(".icon");
      this._title = this.shadowRoot.querySelector(".title");
      this._close = this.shadowRoot.querySelector(".close");
      this._close.addEventListener("click", () => {
        this.hidden = true;
        this.dispatchEvent(new CustomEvent("np-dismiss", { bubbles: true, composed: true }));
      });
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    _sync() {
      var tone = this.getAttribute("tone") || "info";
      var title = this.getAttribute("title") || "";
      setText(this._title, title);
      this._title.hidden = !title;
      var iconName = "info";
      if (tone === "success") iconName = "check";
      else if (tone === "warning") iconName = "warning";
      else if (tone === "danger") iconName = "alert";
      clear(this._icon);
      this._icon.appendChild(icon(iconName, 18));
      this._alert.setAttribute("role", tone === "danger" || tone === "warning" ? "alert" : "status");
      this._close.hidden = !this.hasAttribute("dismissible");
    }
  }

  /* ------------------------------ np-empty ----------------------------- */

  var EMPTY_CSS = SHADOW_HIDDEN + `
    :host{display:block}
    .empty{display:flex;flex-direction:column;align-items:center;justify-content:center;gap:8px;padding:34px 16px;text-align:center;color:var(--text-3)}
    .icon{width:46px;height:46px;border-radius:14px;display:grid;place-items:center;background:var(--surface-3);color:var(--text-3);margin-bottom:2px}
    .title{font-size:14px;font-weight:700;color:var(--text-2)}
    .desc{font-size:12.5px;line-height:1.6;max-width:420px;overflow-wrap:anywhere}
    .actions{display:flex;align-items:center;justify-content:center;gap:8px;flex-wrap:wrap;margin-top:6px}
  `;

  class NpEmpty extends HTMLElement {
    static get observedAttributes() { return ["heading", "description", "icon"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + EMPTY_CSS + "</style>" +
        '<div class="empty" part="empty"><span class="icon" part="icon"></span><div class="title" part="title"></div><div class="desc" part="description"></div><div class="actions"><slot name="actions"></slot></div></div>';
      this._icon = this.shadowRoot.querySelector(".icon");
      this._title = this.shadowRoot.querySelector(".title");
      this._desc = this.shadowRoot.querySelector(".desc");
      this._actions = this.shadowRoot.querySelector(".actions");
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    _sync() {
      var heading = this.getAttribute("heading") || "暂无数据";
      var desc = this.getAttribute("description") || "";
      var iconName = this.getAttribute("icon") || "box";
      setText(this._title, heading);
      setText(this._desc, desc);
      this._desc.hidden = !desc;
      clear(this._icon);
      this._icon.appendChild(icon(iconName, 22));
    }
  }

  /* ------------------------------ np-progress -------------------------- */

  var PROGRESS_CSS = `
    :host{display:block;min-width:0}
    .track{height:8px;border-radius:999px;background:var(--surface-3);overflow:hidden;position:relative}
    .bar{height:100%;width:0;border-radius:999px;background:linear-gradient(90deg,var(--primary),var(--accent));transition:width .25s ease}
    :host([tone="success"]) .bar{background:var(--success)}
    :host([tone="warning"]) .bar{background:var(--warning)}
    :host([tone="danger"]) .bar{background:var(--danger)}
    :host([indeterminate]) .bar{width:35%!important;animation:np-indeterminate .95s ease-in-out infinite}
    @keyframes np-indeterminate{0%{transform:translateX(-120%)}100%{transform:translateX(360%)}}
  `;

  class NpProgress extends HTMLElement {
    static get observedAttributes() { return ["value", "max", "tone", "indeterminate"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML = "<style>" + PROGRESS_CSS + "</style>" + '<div class="track" part="track" role="progressbar"><div class="bar" part="bar"></div></div>';
      this._track = this.shadowRoot.querySelector(".track");
      this._bar = this.shadowRoot.querySelector(".bar");
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    _sync() {
      var max = numOr(this.getAttribute("max"), 100);
      if (!(max > 0)) max = 100;
      var raw = this.getAttribute("value");
      var indeterminate = this.hasAttribute("indeterminate") || raw === null;
      this._track.setAttribute("aria-valuemin", "0");
      this._track.setAttribute("aria-valuemax", String(max));
      if (indeterminate) {
        this._track.removeAttribute("aria-valuenow");
        this._track.setAttribute("aria-valuetext", "处理中");
        this._track.setAttribute("aria-busy", "true");
        this._bar.style.width = "35%";
      } else {
        var value = numOr(raw, 0);
        if (value < 0) value = 0;
        if (value > max) value = max;
        var pct = (value / max) * 100;
        this._track.setAttribute("aria-valuenow", String(value));
        this._track.removeAttribute("aria-valuetext");
        this._track.removeAttribute("aria-busy");
        this._bar.style.width = pct + "%";
      }
    }
  }

  /* ------------------------------ np-tabs ------------------------------ */

  var TABS_CSS = SHADOW_HIDDEN + `
    :host{display:block}
    .tabs{display:flex;align-items:center;gap:4px;flex-wrap:wrap;border-bottom:1px solid var(--border);margin-bottom:14px}
    button{appearance:none;border:0;background:transparent;padding:9px 12px;font:inherit;font-size:13px;font-weight:500;color:var(--text-3);cursor:pointer;border-bottom:2px solid transparent;margin-bottom:-1px;border-radius:6px 6px 0 0}
    button:hover{color:var(--text);background:var(--surface-2)}
    button[aria-selected="true"]{color:var(--primary);border-bottom-color:var(--primary);font-weight:600}
  `;

  class NpTabs extends HTMLElement {
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML = "<style>" + TABS_CSS + '</style><div class="tabs" role="tablist" part="tablist"></div>';
      this._tabs = this.shadowRoot.querySelector(".tabs");
      this._items = [];
      this._activeId = "";
    }
    set tabs(value) {
      this._items = Array.isArray(value) ? value.filter(function (t) { return t && typeof t === "object"; }) : [];
      this._render();
    }
    get tabs() { return this._items; }
    set active(value) {
      this._activeId = String(value || "");
      this._render();
    }
    get active() { return this._activeId; }
    _render() {
      clear(this._tabs);
      var self = this;
      if (!this._activeId && this._items.length) this._activeId = str(this._items[0].id);
      this._items.forEach(function (item, index) {
        var id = str(item.id) || String(index);
        var button = h("button", {
          type: "button",
          text: str(item.label) || id,
          attrs: {
            role: "tab",
            "aria-selected": id === self._activeId ? "true" : "false",
            tabindex: id === self._activeId ? "0" : "-1"
          },
          dataset: { id: id }
        });
        button.addEventListener("click", function () {
          self._select(id);
        });
        button.addEventListener("keydown", function (ev) {
          var idx = Array.prototype.indexOf.call(self._tabs.children, button);
          var next = -1;
          if (ev.key === "ArrowRight") next = (idx + 1) % self._items.length;
          else if (ev.key === "ArrowLeft") next = (idx - 1 + self._items.length) % self._items.length;
          else if (ev.key === "Home") next = 0;
          else if (ev.key === "End") next = self._items.length - 1;
          if (next >= 0) {
            ev.preventDefault();
            var target = self._tabs.children[next];
            if (target) {
              target.focus();
              self._select(target.dataset.id);
            }
          }
        });
        self._tabs.appendChild(button);
      });
    }
    _select(id) {
      if (id === this._activeId) return;
      this._activeId = id;
      this._render();
      this.dispatchEvent(new CustomEvent("np-tab-change", { detail: { id: id }, bubbles: true, composed: true }));
    }
  }

  /* ------------------------------ np-dialog ---------------------------- */

  var DIALOG_CSS = SHADOW_HIDDEN + `
    :host{display:block}
    dialog{width:min(560px,calc(100vw - 28px));max-height:min(88vh,900px);margin:auto;padding:0;border:1px solid var(--border);border-radius:16px;background:var(--surface);color:var(--text);box-shadow:var(--shadow-lg);overflow:hidden}
    dialog[open]{display:flex;flex-direction:column;animation:np-dialog-in .18s ease}
    dialog::backdrop{background:rgba(2,8,23,.5);backdrop-filter:blur(3px)}
    header{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:14px 18px;border-bottom:1px solid var(--border);flex:0 0 auto}
    .title{margin:0;font-size:15px;font-weight:700;line-height:1.4;overflow-wrap:anywhere}
    .close{width:30px;height:30px;flex:0 0 auto;border:0;border-radius:8px;background:transparent;color:var(--text-3);font-size:18px;line-height:1;cursor:pointer;display:inline-grid;place-items:center}
    .close:hover{background:var(--surface-3);color:var(--text)}
    .body{padding:16px 18px;overflow:auto;flex:1 1 auto;min-height:0;color:var(--text-2);font-size:13px;line-height:1.55}
    footer{display:flex;align-items:center;justify-content:flex-end;gap:8px;padding:12px 18px;border-top:1px solid var(--border);flex:0 0 auto;flex-wrap:wrap}
    :host([size="sm"]) dialog{width:min(420px,calc(100vw - 28px))}
    :host([size="lg"]) dialog{width:min(780px,calc(100vw - 28px))}
    :host([size="xl"]) dialog{width:min(980px,calc(100vw - 28px))}
    @keyframes np-dialog-in{from{opacity:0;transform:translateY(10px) scale(.98)}to{opacity:1;transform:none}}
  `;

  class NpDialog extends HTMLElement {
    static get observedAttributes() { return ["heading", "size"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + DIALOG_CSS + "</style>" +
        '<dialog part="dialog" aria-modal="true" aria-labelledby="np-dialog-title">' +
        '<header><h2 class="title" id="np-dialog-title"></h2><button type="button" class="close" aria-label="关闭对话框">✕</button></header>' +
        '<div class="body" part="body"><slot></slot></div>' +
        '<footer part="footer"><slot name="footer"></slot></footer>' +
        "</dialog>";
      this._dialog = this.shadowRoot.querySelector("dialog");
      this._title = this.shadowRoot.querySelector(".title");
      this._footer = this.shadowRoot.querySelector("footer");
      this._footerSlot = this.shadowRoot.querySelector('slot[name="footer"]');
      var self = this;
      this.shadowRoot.querySelector(".close").addEventListener("click", function () { self.close(); });
      this._dialog.addEventListener("click", function (ev) {
        if (ev.target === self._dialog) self.close();
      });
      this._dialog.addEventListener("close", function () {
        self.removeAttribute("open");
        self.dispatchEvent(new CustomEvent("np-close", { bubbles: true, composed: true }));
      });
      this._footerSlot.addEventListener("slotchange", function () {
        var nodes = self._footerSlot.assignedNodes({ flatten: true });
        self._footer.hidden = !nodes.length;
      });
      this._footer.hidden = true;
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    _sync() { setText(this._title, this.getAttribute("heading") || ""); }
    open() {
      if (this._dialog.open) return;
      if (typeof this._dialog.showModal === "function") {
        try {
          this._dialog.showModal();
          this.setAttribute("open", "");
        } catch (e) {
          this._dialog.setAttribute("open", "");
        }
      } else {
        this._dialog.setAttribute("open", "");
      }
    }
    close() {
      if (typeof this._dialog.close === "function" && this._dialog.open) {
        this._dialog.close();
      } else {
        this._dialog.removeAttribute("open");
        this.removeAttribute("open");
        this.dispatchEvent(new CustomEvent("np-close", { bubbles: true, composed: true }));
      }
    }
    get isOpen() { return !!this._dialog.open; }
  }

  /* ------------------------------ np-drawer ---------------------------- */

  var DRAWER_CSS = SHADOW_HIDDEN + `
    :host{display:block}
    dialog{position:fixed;inset:0 0 0 auto;margin:0 0 0 auto;height:100dvh;max-height:100dvh;width:min(540px,100vw);max-width:100vw;padding:0;border:0;border-left:1px solid var(--border);border-radius:0;background:var(--surface);color:var(--text);box-shadow:var(--shadow-lg);overflow:hidden}
    dialog[open]{display:flex;flex-direction:column;animation:np-drawer-in .22s cubic-bezier(.2,.8,.2,1)}
    dialog::backdrop{background:rgba(2,8,23,.46);backdrop-filter:blur(2px)}
    header{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:14px 18px;border-bottom:1px solid var(--border);flex:0 0 auto}
    .title{margin:0;font-size:15px;font-weight:700;line-height:1.4;overflow-wrap:anywhere}
    .close{width:32px;height:32px;flex:0 0 auto;border:0;border-radius:8px;background:transparent;color:var(--text-3);font-size:18px;line-height:1;cursor:pointer;display:inline-grid;place-items:center}
    .close:hover{background:var(--surface-3);color:var(--text)}
    .body{padding:16px 18px;overflow:auto;flex:1 1 auto;min-height:0;color:var(--text-2);font-size:13px;line-height:1.55}
    footer{display:flex;align-items:center;justify-content:flex-end;gap:8px;padding:12px 18px;border-top:1px solid var(--border);flex:0 0 auto;flex-wrap:wrap}
    :host([size="sm"]) dialog{width:min(400px,100vw)}
    :host([size="lg"]) dialog{width:min(720px,100vw)}
    @keyframes np-drawer-in{from{transform:translateX(28px);opacity:.6}to{transform:none;opacity:1}}
  `;

  class NpDrawer extends HTMLElement {
    static get observedAttributes() { return ["heading", "size"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + DRAWER_CSS + "</style>" +
        '<dialog part="dialog" aria-modal="true" aria-labelledby="np-drawer-title">' +
        '<header><h2 class="title" id="np-drawer-title"></h2><button type="button" class="close" aria-label="关闭侧边栏">✕</button></header>' +
        '<div class="body" part="body"><slot></slot></div>' +
        '<footer part="footer"><slot name="footer"></slot></footer>' +
        "</dialog>";
      this._dialog = this.shadowRoot.querySelector("dialog");
      this._title = this.shadowRoot.querySelector(".title");
      this._footer = this.shadowRoot.querySelector("footer");
      this._footerSlot = this.shadowRoot.querySelector('slot[name="footer"]');
      var self = this;
      this.shadowRoot.querySelector(".close").addEventListener("click", function () { self.close(); });
      this._dialog.addEventListener("click", function (ev) {
        if (ev.target === self._dialog) self.close();
      });
      this._dialog.addEventListener("close", function () {
        self.removeAttribute("open");
        self.dispatchEvent(new CustomEvent("np-close", { bubbles: true, composed: true }));
      });
      this._footerSlot.addEventListener("slotchange", function () {
        var nodes = self._footerSlot.assignedNodes({ flatten: true });
        self._footer.hidden = !nodes.length;
      });
      this._footer.hidden = true;
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    _sync() { setText(this._title, this.getAttribute("heading") || ""); }
    open() {
      if (this._dialog.open) return;
      if (typeof this._dialog.showModal === "function") {
        try {
          this._dialog.showModal();
          this.setAttribute("open", "");
        } catch (e) {
          this._dialog.setAttribute("open", "");
        }
      } else {
        this._dialog.setAttribute("open", "");
      }
    }
    close() {
      if (typeof this._dialog.close === "function" && this._dialog.open) {
        this._dialog.close();
      } else {
        this._dialog.removeAttribute("open");
        this.removeAttribute("open");
        this.dispatchEvent(new CustomEvent("np-close", { bubbles: true, composed: true }));
      }
    }
    get isOpen() { return !!this._dialog.open; }
  }

  /* ------------------------------ np-form ------------------------------ */

  var FORM_CSS = SHADOW_HIDDEN + `
    :host{display:block}
    *{box-sizing:border-box}
    form{display:flex;flex-direction:column;gap:14px}
    .fields{display:grid;grid-template-columns:1fr;gap:12px}
    .field{display:flex;flex-direction:column;gap:6px;min-width:0}
    .field.span-2{grid-column:1/-1}
    .label{font-size:12.5px;font-weight:600;color:var(--text-2);display:flex;align-items:center;gap:4px}
    .req{color:var(--danger)}
    .input,select,textarea{width:100%;height:38px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--surface);color:var(--text);font:inherit;font-size:13.5px;outline:none;transition:border-color .15s,box-shadow .15s}
    textarea{height:auto;min-height:90px;padding:9px 11px;resize:vertical;line-height:1.55}
    select{padding-right:8px}
    .input:focus,select:focus,textarea:focus{border-color:var(--primary);box-shadow:var(--focus)}
    .input.invalid,select.invalid,textarea.invalid{border-color:var(--danger)}
    .help{font-size:12px;color:var(--text-3);line-height:1.45}
    .error-text{font-size:12px;color:var(--danger);line-height:1.45}
    .check-row{display:flex;align-items:flex-start;gap:9px;padding:8px 10px;border:1px solid var(--border);border-radius:9px;background:var(--surface-2)}
    .check-row.invalid{border-color:var(--danger)}
    .check-row input{width:16px;height:16px;margin:2px 0 0;accent-color:var(--primary);flex:0 0 auto}
    .check-label{font-size:13px;color:var(--text-2);line-height:1.5;overflow-wrap:anywhere}
    .form-error{padding:9px 11px;border-radius:9px;border:1px solid var(--danger-border);background:var(--danger-soft);color:var(--text);font-size:12.5px;line-height:1.5;overflow-wrap:anywhere}
    .actions{display:flex;justify-content:flex-end;align-items:center;gap:8px;flex-wrap:wrap}
    .btn{display:inline-flex;align-items:center;justify-content:center;gap:6px;height:36px;padding:0 14px;border-radius:8px;border:1px solid var(--border);background:var(--surface);color:var(--text);font:inherit;font-size:13px;font-weight:500;cursor:pointer}
    .btn:hover{background:var(--surface-2);border-color:var(--border-strong)}
    .btn:disabled{opacity:.55;cursor:not-allowed}
    .btn.primary{background:linear-gradient(180deg,var(--primary),var(--primary-600));border-color:transparent;color:#fff}
    .btn.ghost{background:transparent;border-color:transparent;color:var(--text-2)}
    .btn.ghost:hover{background:var(--surface-3)}
    @media (max-width:560px){.fields{grid-template-columns:1fr!important}}
  `;

  var npFormSeq = 0;

  class NpForm extends HTMLElement {
    static get observedAttributes() { return ["submit-label", "cancel-label", "columns", "busy"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this._fields = [];
      this._controls = new Map();
      this._values = {};
      this._seq = ++npFormSeq;
      this.shadowRoot.innerHTML =
        "<style>" + FORM_CSS + "</style>" +
        '<form novalidate part="form" autocomplete="off">' +
        '<div class="fields" part="fields"></div>' +
        '<div class="form-error" role="alert" hidden></div>' +
        '<div class="actions"><button type="button" class="btn ghost cancel" part="cancel" hidden></button><button type="submit" class="btn primary submit" part="submit"></button></div>' +
        "</form>";
      this._form = this.shadowRoot.querySelector("form");
      this._fieldsEl = this.shadowRoot.querySelector(".fields");
      this._errorEl = this.shadowRoot.querySelector(".form-error");
      this._submitBtn = this.shadowRoot.querySelector(".submit");
      this._cancelBtn = this.shadowRoot.querySelector(".cancel");
      var self = this;
      this._form.addEventListener("submit", function (ev) {
        ev.preventDefault();
        self._submit();
      });
      this._cancelBtn.addEventListener("click", function () {
        if (self.hasAttribute("busy")) return;
        self.dispatchEvent(new CustomEvent("np-cancel", { bubbles: true, composed: true }));
      });
    }
    connectedCallback() {
      this._applyColumns();
      this._syncActions();
    }
    attributeChangedCallback(name) {
      if (name === "columns") this._applyColumns();
      else if (name === "busy") this._applyBusy();
      else this._syncActions();
    }
    set fields(value) {
      this._fields = Array.isArray(value) ? value.filter(function (f) { return f && typeof f === "object" && f.name; }) : [];
      this._renderFields();
    }
    get fields() { return this._fields; }
    get values() { return this._collect(); }
    set busy(value) {
      if (value) this.setAttribute("busy", "");
      else this.removeAttribute("busy");
    }
    get busy() { return this.hasAttribute("busy"); }
    _applyColumns() {
      var columns = this.getAttribute("columns");
      if (this._fieldsEl) this._fieldsEl.style.gridTemplateColumns = columns === "2" ? "repeat(2,minmax(0,1fr))" : "1fr";
    }
    _syncActions() {
      var busy = this.hasAttribute("busy");
      this._submitBtn.textContent = busy ? "处理中…" : (this.getAttribute("submit-label") || "提交");
      if (this.hasAttribute("cancel-label")) {
        this._cancelBtn.hidden = false;
        this._cancelBtn.textContent = this.getAttribute("cancel-label") || "取消";
      } else {
        this._cancelBtn.hidden = true;
      }
    }
    _applyBusy() {
      var busy = this.hasAttribute("busy");
      this._submitBtn.disabled = busy;
      this._cancelBtn.disabled = busy;
      if (busy) this._submitBtn.setAttribute("aria-busy", "true");
      else this._submitBtn.removeAttribute("aria-busy");
      this._syncActions();
    }
    _initialValue(field) {
      if (Object.prototype.hasOwnProperty.call(this._values, field.name)) return this._values[field.name];
      return field.value;
    }
    _renderFields() {
      clear(this._fieldsEl);
      this._controls = new Map();
      this._errorEl.hidden = true;
      var self = this;
      this._fields.forEach(function (field) {
        var name = String(field.name);
        var type = String(field.type || "text").toLowerCase();
        var id = "npf-" + self._seq + "-" + name.replace(/[^A-Za-z0-9_-]/g, "_");
        var initial = self._initialValue(field);
        var errorEl = document.createElement("div");
        errorEl.className = "error-text";
        errorEl.id = id + "-error";
        errorEl.hidden = true;

        if (type === "hidden") {
          var hiddenInput = document.createElement("input");
          hiddenInput.type = "hidden";
          hiddenInput.name = name;
          hiddenInput.value = initial === undefined || initial === null ? "" : String(initial);
          self._fieldsEl.appendChild(hiddenInput);
          self._controls.set(name, { field: field, control: hiddenInput, wrap: null, errorEl: errorEl, type: "hidden", checkRow: null });
          return;
        }

        var wrap = document.createElement("div");
        wrap.className = "field" + ((field.span === 2 || field.span === "2") ? " span-2" : "");
        var labelText = field.label ? String(field.label) : name;
        var control;

        if (type === "checkbox") {
          var checkRow = document.createElement("label");
          checkRow.className = "check-row";
          checkRow.htmlFor = id;
          control = document.createElement("input");
          control.type = "checkbox";
          control.id = id;
          control.name = name;
          control.checked = toBool(initial);
          control.addEventListener("change", function () { self._clearFieldError(name); });
          var checkLabel = document.createElement("span");
          checkLabel.className = "check-label";
          checkLabel.textContent = labelText;
          checkRow.appendChild(control);
          checkRow.appendChild(checkLabel);
          wrap.appendChild(checkRow);
          wrap.appendChild(errorEl);
          if (field.help) {
            var checkHelp = document.createElement("div");
            checkHelp.className = "help";
            checkHelp.textContent = String(field.help);
            wrap.appendChild(checkHelp);
          }
          self._fieldsEl.appendChild(wrap);
          self._controls.set(name, { field: field, control: control, wrap: wrap, errorEl: errorEl, type: type, checkRow: checkRow });
          return;
        }

        var label = document.createElement("label");
        label.className = "label";
        label.htmlFor = id;
        label.appendChild(document.createTextNode(labelText));
        if (field.required) {
          var req = document.createElement("span");
          req.className = "req";
          req.setAttribute("aria-hidden", "true");
          req.textContent = "*";
          label.appendChild(req);
        }
        wrap.appendChild(label);

        var helpEl = null;
        if (type === "select") {
          control = document.createElement("select");
          control.id = id;
          control.name = name;
          var options = Array.isArray(field.options) ? field.options : [];
          if (field.placeholder) {
            var placeholder = document.createElement("option");
            placeholder.value = "";
            placeholder.textContent = String(field.placeholder);
            control.appendChild(placeholder);
          }
          options.forEach(function (opt) {
            var option = document.createElement("option");
            if (opt && typeof opt === "object") {
              option.value = opt.value === undefined || opt.value === null ? "" : String(opt.value);
              option.textContent = opt.label === undefined || opt.label === null ? option.value : String(opt.label);
              if (opt.disabled) option.disabled = true;
            } else {
              option.value = String(opt);
              option.textContent = String(opt);
            }
            control.appendChild(option);
          });
          control.value = initial === undefined || initial === null ? "" : String(initial);
          if (control.value === "" && initial !== undefined && initial !== null && String(initial) !== "") {
            /* value not in options; keep placeholder selection */
          }
        } else if (type === "textarea") {
          control = document.createElement("textarea");
          control.id = id;
          control.name = name;
          control.rows = numOr(field.rows, 4);
          control.placeholder = field.placeholder ? String(field.placeholder) : "";
          control.value = initial === undefined || initial === null ? "" : String(initial);
        } else {
          control = document.createElement("input");
          control.id = id;
          control.name = name;
          control.type = ["text", "password", "email", "url", "number", "date", "time", "search", "tel"].indexOf(type) >= 0 ? type : "text";
          control.placeholder = field.placeholder ? String(field.placeholder) : "";
          control.autocomplete = field.autocomplete ? String(field.autocomplete) : "off";
          if (field.min !== undefined && field.min !== null) control.min = String(field.min);
          if (field.max !== undefined && field.max !== null) control.max = String(field.max);
          if (field.step !== undefined && field.step !== null) control.step = String(field.step);
          if (field.maxLength) control.maxLength = Number(field.maxLength);
          control.value = initial === undefined || initial === null ? "" : String(initial);
        }
        control.className = "input";
        if (type === "select") control.className = "input";
        if (field.required) {
          control.required = true;
          control.setAttribute("aria-required", "true");
        }
        if (field.disabled) control.disabled = true;
        if (field.pattern) control.setAttribute("pattern", String(field.pattern));
        control.setAttribute("aria-describedby", id + (field.help ? "-help" : "") + " " + id + "-error");
        control.addEventListener("input", function () { self._clearFieldError(name); });
        control.addEventListener("change", function () { self._clearFieldError(name); });
        wrap.appendChild(control);
        if (field.help) {
          helpEl = document.createElement("div");
          helpEl.className = "help";
          helpEl.id = id + "-help";
          helpEl.textContent = String(field.help);
          wrap.appendChild(helpEl);
        }
        wrap.appendChild(errorEl);
        self._fieldsEl.appendChild(wrap);
        self._controls.set(name, { field: field, control: control, wrap: wrap, errorEl: errorEl, type: type, checkRow: null });
      });
    }
    _collect() {
      var values = {};
      this._controls.forEach(function (rec, name) {
        var field = rec.field;
        if (rec.type === "checkbox") {
          values[name] = !!rec.control.checked;
        } else if (rec.type === "hidden") {
          values[name] = rec.control.value;
        } else {
          var raw = rec.control.value;
          if (field.type === "number" && typeof raw === "string" && raw.trim() !== "") {
            var n = Number(raw);
            values[name] = Number.isFinite(n) ? n : raw;
          } else {
            values[name] = raw;
          }
        }
      });
      return values;
    }
    _validate(rec, value) {
      var field = rec.field;
      var label = field.label ? String(field.label) : String(field.name);
      var type = rec.type;
      if (field.disabled) return "";
      if (type === "checkbox") {
        if (field.required && !value) return "请勾选「" + label + "」";
      } else {
        var textValue = typeof value === "string" ? value.trim() : (value === null || value === undefined ? "" : String(value));
        if (field.required && !textValue) return "请填写「" + label + "」";
        if (textValue) {
          if (type === "email" && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(textValue)) return "请输入有效的邮箱地址";
          if (type === "url") {
            try {
              var u = new URL(textValue);
              if (u.protocol !== "http:" && u.protocol !== "https:") return "请输入 http 或 https 链接";
            } catch (e) {
              return "请输入有效的链接地址";
            }
          }
          if (type === "number") {
            var n = Number(textValue);
            if (!Number.isFinite(n)) return "请输入有效的数字";
            if (field.min !== undefined && field.min !== null && n < Number(field.min)) return "数值不能小于 " + field.min;
            if (field.max !== undefined && field.max !== null && n > Number(field.max)) return "数值不能大于 " + field.max;
          }
          if (field.pattern) {
            try {
              if (!new RegExp(String(field.pattern)).test(textValue)) return field.patternMessage ? String(field.patternMessage) : "格式不正确";
            } catch (e) { /* invalid pattern is ignored */ }
          }
          if (typeof field.validate === "function") {
            try {
              var custom = field.validate(textValue, this._collect());
              if (typeof custom === "string" && custom) return custom;
            } catch (e) { /* ignore custom validator failures */ }
          }
        }
      }
      return "";
    }
    _setFieldError(name, message) {
      var rec = this._controls.get(name);
      if (!rec) return;
      if (rec.errorEl) {
        rec.errorEl.textContent = message || "";
        rec.errorEl.hidden = !message;
      }
      if (rec.control) {
        if (message) rec.control.setAttribute("aria-invalid", "true");
        else rec.control.removeAttribute("aria-invalid");
        if (rec.type !== "checkbox" && rec.type !== "hidden") rec.control.classList.toggle("invalid", !!message);
      }
      if (rec.checkRow) rec.checkRow.classList.toggle("invalid", !!message);
    }
    _clearFieldError(name) {
      var rec = this._controls.get(name);
      if (!rec) return;
      if (rec.errorEl && !rec.errorEl.hidden) {
        rec.errorEl.hidden = true;
        rec.errorEl.textContent = "";
      }
      if (rec.control) {
        rec.control.removeAttribute("aria-invalid");
        if (rec.type !== "checkbox" && rec.type !== "hidden") rec.control.classList.remove("invalid");
      }
      if (rec.checkRow) rec.checkRow.classList.remove("invalid");
    }
    clearErrors() {
      var self = this;
      this._controls.forEach(function (_rec, name) { self._clearFieldError(name); });
      this._errorEl.hidden = true;
      this._errorEl.textContent = "";
    }
    setErrors(errors) {
      var self = this;
      this._errorEl.hidden = true;
      if (!errors || typeof errors !== "object") return;
      Object.keys(errors).forEach(function (name) {
        var message = errors[name];
        if (message) self._setFieldError(name, String(message));
      });
    }
    setError(name, message) {
      var rec = this._controls.get(name);
      if (rec) {
        this._setFieldError(name, message || "");
      } else if (message) {
        this._errorEl.textContent = String(message);
        this._errorEl.hidden = false;
      }
    }
    setFormError(message) {
      this._errorEl.textContent = message ? String(message) : "";
      this._errorEl.hidden = !message;
    }
    setBusy(value) {
      this.busy = !!value;
    }
    setValues(values) {
      if (!values || typeof values !== "object") return;
      var self = this;
      Object.keys(values).forEach(function (name) {
        var value = values[name];
        self._values[name] = value;
        var rec = self._controls.get(name);
        if (!rec) return;
        if (rec.type === "checkbox") rec.control.checked = toBool(value);
        else rec.control.value = value === undefined || value === null ? "" : String(value);
        self._clearFieldError(name);
      });
    }
    reset() {
      this._values = {};
      this._renderFields();
    }
    _submit() {
      if (this.hasAttribute("busy")) return;
      this.clearErrors();
      var self = this;
      var values = {};
      var firstInvalid = null;
      this._controls.forEach(function (rec, name) {
        var value;
        if (rec.type === "checkbox") value = !!rec.control.checked;
        else value = rec.control.value;
        var message = self._validate(rec, value);
        if (message) {
          self._setFieldError(name, message);
          if (!firstInvalid) firstInvalid = rec;
        }
        if (rec.type === "checkbox") values[name] = !!value;
        else if (rec.field.type === "number" && typeof value === "string" && value.trim() !== "" && Number.isFinite(Number(value))) values[name] = Number(value);
        else values[name] = value;
      });
      if (firstInvalid) {
        this._errorEl.textContent = "请检查标记的字段后重试。";
        this._errorEl.hidden = false;
        try {
          if (firstInvalid.control && typeof firstInvalid.control.focus === "function") firstInvalid.control.focus();
        } catch (e) { /* ignore */ }
        return;
      }
      this._errorEl.hidden = true;
      this.dispatchEvent(new CustomEvent("np-submit", {
        detail: { values: values, form: this },
        bubbles: true,
        composed: true
      }));
    }
  }

  /* ------------------------------ np-input ----------------------------- */

  var INPUT_CSS = SHADOW_HIDDEN + `
    :host{display:block;min-width:0}
    *{box-sizing:border-box}
    .wrap{display:flex;flex-direction:column;gap:6px;min-width:0}
    .label{font-size:12.5px;font-weight:600;color:var(--text-2);display:flex;align-items:center;gap:4px}
    .req{color:var(--danger)}
    .input{width:100%;height:38px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--surface);color:var(--text);font:inherit;font-size:13.5px;outline:none;transition:border-color .15s,box-shadow .15s}
    .input:focus{border-color:var(--primary);box-shadow:var(--focus)}
    .input.invalid{border-color:var(--danger)}
    textarea.input{height:auto;min-height:90px;padding:9px 11px;resize:vertical;line-height:1.55}
    .hint{font-size:12px;color:var(--text-3);line-height:1.45}
    .err{font-size:12px;color:var(--danger);line-height:1.45}
  `;

  class NpInput extends HTMLElement {
    static get observedAttributes() {
      return ["label", "type", "placeholder", "value", "required", "hint", "error", "disabled", "name", "autocomplete", "min", "max", "step", "maxlength", "rows"];
    }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + INPUT_CSS + "</style>" +
        '<label class="wrap"><span class="label" hidden></span><input class="input" part="input"><textarea class="input" part="input" hidden></textarea><span class="hint" hidden></span><span class="err" role="alert" hidden></span></label>';
      this._label = this.shadowRoot.querySelector(".label");
      this._input = this.shadowRoot.querySelector("input");
      this._textarea = this.shadowRoot.querySelector("textarea");
      this._hint = this.shadowRoot.querySelector(".hint");
      this._err = this.shadowRoot.querySelector(".err");
      var self = this;
      function forward(ev) {
        self._syncOwnError();
        self.dispatchEvent(new Event(ev.type, { bubbles: true, composed: true }));
        self.dispatchEvent(new CustomEvent("np-change", { detail: { value: self.value, name: self.getAttribute("name") || "" }, bubbles: true, composed: true }));
      }
      this._input.addEventListener("input", forward);
      this._input.addEventListener("change", forward);
      this._textarea.addEventListener("input", forward);
      this._textarea.addEventListener("change", forward);
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback(name) {
      if (name === "value") {
        var active = this._activeControl();
        if (active && document.activeElement !== this) active.value = this.getAttribute("value") || "";
        else this._sync();
      } else {
        this._sync();
      }
    }
    _activeControl() {
      var type = (this.getAttribute("type") || "text").toLowerCase();
      return type === "textarea" ? this._textarea : this._input;
    }
    _sync() {
      var type = (this.getAttribute("type") || "text").toLowerCase();
      var isTextarea = type === "textarea";
      var input = this._input;
      var textarea = this._textarea;
      input.hidden = isTextarea;
      textarea.hidden = !isTextarea;
      var label = this.getAttribute("label") || "";
      setText(this._label, label);
      this._label.hidden = !label;
      clear(this._label);
      if (label) {
        this._label.appendChild(document.createTextNode(label));
        if (this.hasAttribute("required")) {
          var req = document.createElement("span");
          req.className = "req";
          req.setAttribute("aria-hidden", "true");
          req.textContent = "*";
          this._label.appendChild(req);
        }
      }
      var control = isTextarea ? textarea : input;
      if (isTextarea) {
        control.rows = numOr(this.getAttribute("rows"), 4);
        control.placeholder = this.getAttribute("placeholder") || "";
        control.disabled = this.hasAttribute("disabled");
        if (this.hasAttribute("required")) control.setAttribute("aria-required", "true");
        else control.removeAttribute("aria-required");
        if (!control.dataset.touched) control.value = this.getAttribute("value") || "";
      } else {
        input.type = ["text", "password", "email", "url", "number", "date", "time", "search", "tel"].indexOf(type) >= 0 ? type : "text";
        input.placeholder = this.getAttribute("placeholder") || "";
        input.name = this.getAttribute("name") || "";
        input.autocomplete = this.getAttribute("autocomplete") || "off";
        input.disabled = this.hasAttribute("disabled");
        if (this.hasAttribute("required")) input.setAttribute("aria-required", "true");
        else input.removeAttribute("aria-required");
        ["min", "max", "step", "maxlength"].forEach(function (attr) {
          if (this.hasAttribute(attr)) input.setAttribute(attr, this.getAttribute(attr));
          else input.removeAttribute(attr);
        }, this);
        if (!input.dataset.touched) input.value = this.getAttribute("value") || "";
      }
      var hint = this.getAttribute("hint") || "";
      setText(this._hint, hint);
      this._hint.hidden = !hint;
      var error = this.getAttribute("error") || "";
      setText(this._err, error);
      this._err.hidden = !error;
      if (error && control) control.classList.add("invalid");
      else if (control) control.classList.remove("invalid");
      if (control) {
        if (error) control.setAttribute("aria-invalid", "true");
        else control.removeAttribute("aria-invalid");
        if (hint) control.setAttribute("aria-describedby", "np-input-hint");
        else control.removeAttribute("aria-describedby");
      }
      if (control) {
        control.addEventListener("input", function once() {
          control.dataset.touched = "1";
        }, { once: true });
      }
    }
    _syncOwnError() {
      var control = this._activeControl();
      if (!control) return;
      var error = this.getAttribute("error") || "";
      // Clearing a field clears a previously shown error until it is set again.
      if (error) {
        this.removeAttribute("error");
        this._err.hidden = true;
        control.classList.remove("invalid");
        control.removeAttribute("aria-invalid");
      }
      this._syncHintState();
    }
    _syncHintState() {
      var hasLabel = !!this.getAttribute("label");
      var hintVisible = !this._hint.hidden;
      this._label.hidden = !hasLabel;
      this._hint.hidden = !hintVisible;
    }
    get value() { return this._activeControl().value; }
    set value(v) {
      var control = this._activeControl();
      control.value = v === undefined || v === null ? "" : String(v);
      control.dataset.touched = "1";
      if (this._err && !this._err.hidden) {
        this._err.hidden = true;
        control.classList.remove("invalid");
      }
    }
    setError(message) {
      setText(this._err, message || "");
      this._err.hidden = !message;
      this._activeControl().classList.toggle("invalid", !!message);
    }
    focus() { this._activeControl().focus(); }
  }

  /* ------------------------------ np-select ---------------------------- */

  var SELECT_CSS = SHADOW_HIDDEN + `
    :host{display:block;min-width:0}
    *{box-sizing:border-box}
    .wrap{display:flex;flex-direction:column;gap:6px;min-width:0}
    .label{font-size:12.5px;font-weight:600;color:var(--text-2);display:flex;align-items:center;gap:4px}
    .req{color:var(--danger)}
    select{width:100%;height:38px;padding:0 9px;border-radius:8px;border:1px solid var(--border-strong);background:var(--surface);color:var(--text);font:inherit;font-size:13.5px;outline:none}
    select:focus{border-color:var(--primary);box-shadow:var(--focus)}
    select.invalid{border-color:var(--danger)}
    .hint{font-size:12px;color:var(--text-3);line-height:1.45}
    .err{font-size:12px;color:var(--danger);line-height:1.45}
  `;

  class NpSelect extends HTMLElement {
    static get observedAttributes() { return ["label", "value", "required", "hint", "error", "disabled", "name", "placeholder"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + SELECT_CSS + "</style>" +
        '<label class="wrap"><span class="label" hidden></span><select part="select"></select><span class="hint" hidden></span><span class="err" role="alert" hidden></span></label>';
      this._label = this.shadowRoot.querySelector(".label");
      this._select = this.shadowRoot.querySelector("select");
      this._hint = this.shadowRoot.querySelector(".hint");
      this._err = this.shadowRoot.querySelector(".err");
      this._options = [];
      var self = this;
      this._select.addEventListener("change", function () {
        self.dispatchEvent(new Event("change", { bubbles: true, composed: true }));
        self.dispatchEvent(new CustomEvent("np-change", { detail: { value: self.value, name: self.getAttribute("name") || "" }, bubbles: true, composed: true }));
      });
    }
    connectedCallback() { this._sync(); }
    attributeChangedCallback() { this._sync(); }
    set options(value) {
      this._options = Array.isArray(value) ? value : [];
      this._renderOptions();
    }
    get options() { return this._options; }
    _renderOptions() {
      var select = this._select;
      clear(select);
      var placeholder = this.getAttribute("placeholder");
      if (placeholder) {
        var ph = document.createElement("option");
        ph.value = "";
        ph.textContent = placeholder;
        select.appendChild(ph);
      }
      var self = this;
      this._options.forEach(function (opt) {
        var option = document.createElement("option");
        if (opt && typeof opt === "object") {
          option.value = opt.value === undefined || opt.value === null ? "" : String(opt.value);
          option.textContent = opt.label === undefined || opt.label === null ? option.value : String(opt.label);
          if (opt.disabled) option.disabled = true;
        } else {
          option.value = String(opt);
          option.textContent = String(opt);
        }
        select.appendChild(option);
      });
      var value = self.getAttribute("value");
      if (value !== null) select.value = value;
    }
    _sync() {
      var label = this.getAttribute("label") || "";
      clear(this._label);
      this._label.hidden = !label;
      if (label) {
        this._label.appendChild(document.createTextNode(label));
        if (this.hasAttribute("required")) {
          var req = document.createElement("span");
          req.className = "req";
          req.setAttribute("aria-hidden", "true");
          req.textContent = "*";
          this._label.appendChild(req);
        }
      }
      var hint = this.getAttribute("hint") || "";
      setText(this._hint, hint);
      this._hint.hidden = !hint;
      var error = this.getAttribute("error") || "";
      setText(this._err, error);
      this._err.hidden = !error;
      this._select.classList.toggle("invalid", !!error);
      this._select.disabled = this.hasAttribute("disabled");
      this._select.name = this.getAttribute("name") || "";
      if (this.hasAttribute("required")) this._select.setAttribute("aria-required", "true");
      else this._select.removeAttribute("aria-required");
      var valueAttr = this.getAttribute("value");
      if (valueAttr !== null) this._select.value = valueAttr;
    }
    get value() { return this._select.value; }
    set value(v) {
      this._select.value = v === undefined || v === null ? "" : String(v);
      this.setAttribute("value", this._select.value);
    }
    setError(message) {
      setText(this._err, message || "");
      this._err.hidden = !message;
      this._select.classList.toggle("invalid", !!message);
    }
    focus() { this._select.focus(); }
  }

  /* ------------------------------ np-log-viewer ------------------------ */

  var LOG_CSS = SHADOW_HIDDEN + `
    :host{display:block;min-width:0}
    .wrap{border:1px solid var(--border);border-radius:12px;background:var(--surface);overflow:hidden}
    .head{display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;padding:9px 12px;border-bottom:1px solid var(--border);background:var(--surface-2)}
    .title{font-size:12.5px;font-weight:700;color:var(--text-2)}
    .actions{display:flex;align-items:center;gap:6px;flex-wrap:wrap}
    pre{margin:0;padding:12px 14px;max-height:var(--np-log-height,320px);overflow:auto;background:#0a1220;color:#dbe7f5;font-family:ui-monospace,SFMono-Regular,"SF Mono",Menlo,Consolas,"Liberation Mono",monospace;font-size:12px;line-height:1.6;white-space:pre;tab-size:2}
    :host([wrap]) pre{white-space:pre-wrap;overflow-wrap:anywhere}
    .empty{padding:24px 14px;text-align:center;color:var(--text-3);font-size:12.5px;background:var(--surface)}
  `;

  class NpLogViewer extends HTMLElement {
    static get observedAttributes() { return ["heading", "height", "empty-text", "wrap"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this.shadowRoot.innerHTML =
        "<style>" + LOG_CSS + "</style>" +
        '<div class="wrap" part="wrap">' +
        '<div class="head" part="head"><span class="title"></span><span class="actions"><slot name="actions"></slot></span></div>' +
        '<pre part="log" role="log" tabindex="0"></pre>' +
        '<div class="empty" part="empty"></div>' +
        "</div>";
      this._head = this.shadowRoot.querySelector(".head");
      this._title = this.shadowRoot.querySelector(".title");
      this._actions = this.shadowRoot.querySelector(".actions");
      this._slot = this.shadowRoot.querySelector('slot[name="actions"]');
      this._pre = this.shadowRoot.querySelector("pre");
      this._empty = this.shadowRoot.querySelector(".empty");
      this._lines = [];
      var self = this;
      this._slot.addEventListener("slotchange", function () { self._syncHead(); });
    }
    connectedCallback() { this._sync(); this._render(); }
    attributeChangedCallback() { this._sync(); }
    _sync() {
      var heading = this.getAttribute("heading") || "";
      setText(this._title, heading);
      var height = this.getAttribute("height") || "320px";
      if (/^\d+(px|vh|rem|em|%)$/.test(height)) this.style.setProperty("--np-log-height", height);
      this._syncHead();
      this._empty.textContent = this.getAttribute("empty-text") || "暂无日志";
      this._pre.setAttribute("aria-label", heading || "日志内容");
    }
    _syncHead() {
      var heading = this.getAttribute("heading") || "";
      var hasActions = this._slot.assignedNodes({ flatten: true }).length > 0;
      this._head.hidden = !heading && !hasActions;
      this._title.hidden = !heading;
    }
    _render() {
      var hasLines = this._lines.length > 0;
      this._pre.hidden = !hasLines;
      this._empty.hidden = hasLines;
      this._pre.textContent = this._lines.join("\n");
    }
    set lines(value) {
      this._lines = Array.isArray(value) ? value.map(function (line) { return String(line === undefined || line === null ? "" : line); }) : [];
      this._render();
    }
    get lines() { return this._lines.slice(); }
    setLines(lines) { this.lines = lines; }
    clear() { this._lines = []; this._render(); }
    append(text) {
      if (text === undefined || text === null) return;
      var pieces = String(text).split(/\r?\n/);
      for (var i = 0; i < pieces.length; i++) {
        if (pieces[i] === "" && i === pieces.length - 1) continue;
        this._lines.push(pieces[i]);
      }
      if (this._lines.length > 6000) this._lines = this._lines.slice(this._lines.length - 6000);
      var nearBottom = true;
      try {
        nearBottom = this._pre.scrollHeight - this._pre.scrollTop - this._pre.clientHeight < 80;
      } catch (e) { /* ignore */ }
      this._render();
      if (this.hasAttribute("autoscroll") || nearBottom) {
        try { this._pre.scrollTop = this._pre.scrollHeight; } catch (e) { /* ignore */ }
      }
    }
  }

  /* ------------------------------ np-table ----------------------------- */

  var TABLE_CSS = SHADOW_HIDDEN + `
    :host{display:block;min-width:0}
    .frame{border:1px solid var(--border);border-radius:var(--radius-lg);background:var(--surface);box-shadow:var(--shadow-xs);overflow:hidden}
    .toolbar{display:flex;align-items:center;gap:8px;flex-wrap:wrap;padding:12px 14px;border-bottom:1px solid var(--border)}
    :host(:not([searchable])) .search{display:none}
    .search{position:relative;flex:0 1 280px;min-width:160px}
    .search svg{position:absolute;left:10px;top:50%;transform:translateY(-50%);color:var(--text-3);pointer-events:none}
    .search input{width:100%;height:34px;padding:0 10px 0 32px;border-radius:8px;border:1px solid var(--border-strong);background:var(--surface);color:var(--text);font:inherit;font-size:13px;outline:none}
    .search input:focus{border-color:var(--primary);box-shadow:var(--focus)}
    .tools{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
    .count{margin-left:auto;font-size:12px;color:var(--text-3);white-space:nowrap}
    .table-wrap{overflow-x:auto}
    table{width:100%;border-collapse:collapse;font-size:13px}
    th,td{padding:10px 12px;border-bottom:1px solid var(--border);text-align:left;vertical-align:middle}
    th{background:var(--surface-2);color:var(--text-3);font-size:12px;font-weight:600;white-space:nowrap;user-select:none}
    th .sort{display:inline-flex;align-items:center;gap:4px;border:0;background:transparent;padding:0;margin:0;color:inherit;font:inherit;cursor:pointer;text-align:left}
    th .sort:hover{color:var(--text)}
    th[aria-sort="ascending"] .sort,th[aria-sort="descending"] .sort{color:var(--primary)}
    th .arrow{font-size:10px;opacity:.9}
    tbody tr{transition:background .12s ease}
    tbody tr:hover{background:var(--surface-2)}
    tbody tr.clickable{cursor:pointer}
    tbody tr:last-child td{border-bottom:0}
    td.actions-cell{white-space:nowrap;text-align:right}
    :host([dense]) th,:host([dense]) td{padding:7px 10px}
    .state{display:flex;flex-direction:column;align-items:center;justify-content:center;gap:8px;padding:34px 16px;text-align:center;color:var(--text-3)}
    .state .icon{width:42px;height:42px;border-radius:13px;display:grid;place-items:center;background:var(--surface-3);color:var(--text-3)}
    .state .title{font-size:13.5px;font-weight:600;color:var(--text-2)}
    .state .desc{font-size:12.5px;max-width:440px;line-height:1.55;overflow-wrap:anywhere}
    .state.error .icon{background:var(--danger-soft);color:var(--danger)}
    .state.error .title{color:var(--text)}
    .spinner{width:16px;height:16px;border:2px solid var(--border);border-top-color:var(--primary);border-radius:50%;animation:np-spin .7s linear infinite}
    .footer{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;padding:10px 14px;border-top:1px solid var(--border)}
    .info{font-size:12px;color:var(--text-3)}
    .pager{display:flex;align-items:center;gap:6px;flex-wrap:wrap}
    .pager button{height:30px;min-width:30px;padding:0 9px;border:1px solid var(--border);border-radius:7px;background:var(--surface);color:var(--text-2);font:inherit;font-size:12px;cursor:pointer}
    .pager button:hover:not(:disabled){background:var(--surface-3);border-color:var(--border-strong)}
    .pager button:disabled{opacity:.45;cursor:not-allowed}
    .pager .page-indicator{font-size:12px;color:var(--text-3);min-width:64px;text-align:center}
    .pager select{height:30px;padding:0 6px;border-radius:7px;border:1px solid var(--border);background:var(--surface);color:var(--text-2);font:inherit;font-size:12px}
    .btn-mini{height:30px;padding:0 10px;border-radius:7px;border:1px solid var(--border);background:var(--surface);color:var(--text-2);font:inherit;font-size:12px;cursor:pointer}
    .btn-mini:hover{background:var(--surface-3);color:var(--text)}
    .action-row{display:inline-flex;align-items:center;justify-content:flex-end;gap:6px;white-space:nowrap}
    .btn{display:inline-flex;align-items:center;justify-content:center;gap:5px;height:30px;padding:0 10px;border-radius:7px;border:1px solid var(--border-strong);background:var(--surface);color:var(--text);font:inherit;font-size:12px;font-weight:500;cursor:pointer;white-space:nowrap;text-decoration:none}
    .btn:hover{border-color:var(--primary);color:var(--primary);background:var(--surface)}
    .btn:disabled,.btn[aria-disabled="true"]{opacity:.5;cursor:not-allowed}
    .btn.sm{height:30px;padding:0 10px;font-size:12px}
    .btn.ghost{background:transparent;border-color:transparent;color:var(--text-2)}
    .btn.ghost:hover{background:var(--surface-3);color:var(--text);border-color:transparent}
    .btn.primary{background:linear-gradient(180deg,var(--primary),var(--primary-600));border-color:transparent;color:#fff}
    .btn.primary:hover{filter:brightness(1.06);color:#fff;background:linear-gradient(180deg,var(--primary),var(--primary-600))}
    .btn.danger{background:var(--danger);border-color:var(--danger);color:#fff}
    .btn.danger:hover{filter:brightness(1.06);color:#fff}
    .plugin-name-cell{display:flex;flex-direction:column;gap:2px;min-width:190px}
    .plugin-name{display:flex;align-items:center;gap:6px;flex-wrap:wrap;font-weight:600;color:var(--text)}
    .plugin-id{font-family:var(--font-mono);font-size:11.5px;color:var(--text-3);overflow-wrap:anywhere}
    .plugin-desc{max-width:420px;font-size:12px;line-height:1.45;color:var(--text-3);display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden;overflow-wrap:anywhere}
    .stack{display:flex;flex-direction:column;min-width:0}
    .stack.tight{gap:3px}
    .row{display:flex;align-items:center;gap:6px;min-width:0}
    .chip-list{display:flex;flex-wrap:wrap;gap:4px}
    .chip{display:inline-flex;align-items:center;max-width:120px;padding:1px 6px;border-radius:6px;border:1px solid var(--border);background:var(--surface-2);color:var(--text-3);font-size:11px;line-height:1.6;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .text-sm{font-size:12px}
    .muted{color:var(--text-3)}
    @keyframes np-spin{to{transform:rotate(360deg)}}
    @media (max-width:560px){.search{flex-basis:100%}.count{margin-left:0}}
  `;

  class NpTable extends HTMLElement {
    static get observedAttributes() { return ["searchable", "search-placeholder", "page-size", "empty-text", "dense", "row-click"]; }
    constructor() {
      super();
      this.attachShadow({ mode: "open" });
      this._columns = [];
      this._rows = [];
      this._loading = false;
      this._error = "";
      this._query = "";
      this._sortKey = null;
      this._sortDir = 1;
      this._page = 1;
      this._pageSize = 10;
      this._visibleRows = [];
      this._emptyTextOverride = null;
      this._rowSearchText = null;
      this.shadowRoot.innerHTML =
        "<style>" + TABLE_CSS + "</style>" +
        '<div class="frame" part="frame">' +
        '<div class="toolbar" part="toolbar">' +
        '<div class="search"><svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.2-3.2"/></svg><input type="search" aria-label="搜索表格" autocomplete="off"></div>' +
        '<div class="tools"><slot name="tools"></slot></div>' +
        '<span class="count" aria-live="polite"></span>' +
        "</div>" +
        '<div class="table-wrap" part="table-wrap"><table><thead><tr></tr></thead><tbody></tbody></table></div>' +
        '<div class="state" part="state" hidden></div>' +
        '<div class="footer" part="footer"><span class="info"></span><div class="pager"><select class="page-size" aria-label="每页条数"><option value="10">10 条/页</option><option value="20">20 条/页</option><option value="50">50 条/页</option><option value="100">100 条/页</option></select><button type="button" class="prev" aria-label="上一页">上一页</button><span class="page-indicator"></span><button type="button" class="next" aria-label="下一页">下一页</button></div></div>' +
        "</div>";
      this._frame = this.shadowRoot.querySelector(".frame");
      this._searchInput = this.shadowRoot.querySelector(".search input");
      this._count = this.shadowRoot.querySelector(".count");
      this._theadRow = this.shadowRoot.querySelector("thead tr");
      this._tbody = this.shadowRoot.querySelector("tbody");
      this._tableWrap = this.shadowRoot.querySelector(".table-wrap");
      this._state = this.shadowRoot.querySelector(".state");
      this._footer = this.shadowRoot.querySelector(".footer");
      this._info = this.shadowRoot.querySelector(".info");
      this._prev = this.shadowRoot.querySelector(".prev");
      this._next = this.shadowRoot.querySelector(".next");
      this._indicator = this.shadowRoot.querySelector(".page-indicator");
      this._pageSizeSelect = this.shadowRoot.querySelector(".page-size");
      var self = this;

      this._searchInput.addEventListener("input", function () {
        self._query = self._searchInput.value.trim().toLowerCase();
        self._page = 1;
        self._renderBody();
      });
      this._prev.addEventListener("click", function () {
        if (self._page > 1) {
          self._page--;
          self._renderBody();
        }
      });
      this._next.addEventListener("click", function () {
        self._page++;
        self._renderBody();
      });
      this._pageSizeSelect.addEventListener("change", function () {
        var n = parseInt(self._pageSizeSelect.value, 10);
        if (n > 0) self._pageSize = n;
        self._page = 1;
        self._renderBody();
      });
      this._tbody.addEventListener("click", function (ev) {
        if (!self.hasAttribute("row-click")) return;
        var target = ev.target;
        if (target && target.closest && target.closest("button,a,input,select,textarea,label")) return;
        var tr = target && target.closest ? target.closest("tr") : null;
        if (!tr) return;
        var idx = Number(tr.dataset.rowIndex);
        var row = self._visibleRows[idx];
        if (row === undefined) return;
        self.dispatchEvent(new CustomEvent("np-row-click", { detail: { row: row, index: idx }, bubbles: true, composed: true }));
      });
    }
    connectedCallback() {
      this._applyAttrs();
      this._render();
    }
    attributeChangedCallback(name) {
      if (name === "page-size") {
        var n = parseInt(this.getAttribute("page-size") || "", 10);
        if (n > 0) {
          this._pageSize = n;
          this._page = 1;
          this._syncPageSizeSelect();
        }
        this._renderBody();
      } else if (name === "search-placeholder") {
        this._searchInput.placeholder = this.getAttribute("search-placeholder") || "搜索…";
      } else {
        this._renderBody();
      }
    }
    _applyAttrs() {
      var n = parseInt(this.getAttribute("page-size") || "", 10);
      if (n > 0) this._pageSize = n;
      this._searchInput.placeholder = this.getAttribute("search-placeholder") || "搜索…";
      this._syncPageSizeSelect();
    }
    _syncPageSizeSelect() {
      var select = this._pageSizeSelect;
      var exists = false;
      for (var i = 0; i < select.options.length; i++) {
        if (Number(select.options[i].value) === this._pageSize) { exists = true; break; }
      }
      if (!exists) {
        var option = document.createElement("option");
        option.value = String(this._pageSize);
        option.textContent = this._pageSize + " 条/页";
        select.appendChild(option);
      }
      select.value = String(this._pageSize);
    }
    set columns(value) {
      this._columns = Array.isArray(value) ? value.filter(function (c) { return c && typeof c === "object"; }) : [];
      var keys = this._columns.map(function (c) { return c.key; });
      if (this._sortKey && keys.indexOf(this._sortKey) < 0) this._sortKey = null;
      this._render();
    }
    get columns() { return this._columns; }
    set rows(value) {
      this._rows = Array.isArray(value) ? value : [];
      this._renderBody();
    }
    get rows() { return this._rows; }
    set loading(value) {
      this._loading = !!value;
      this._renderBody();
    }
    get loading() { return this._loading; }
    set error(value) {
      this._error = value ? String(value) : "";
      this._renderBody();
    }
    get error() { return this._error; }
    set emptyText(value) { this._emptyTextOverride = value === undefined || value === null ? null : String(value); this._renderBody(); }
    set rowSearchText(fn) { this._rowSearchText = typeof fn === "function" ? fn : null; }
    setSearch(value) {
      this._query = String(value || "").trim().toLowerCase();
      this._searchInput.value = String(value || "");
      this._page = 1;
      this._renderBody();
    }
    _cellValue(row, col) {
      if (typeof col.get === "function") {
        try { return col.get(row); } catch (e) { return undefined; }
      }
      if (row !== null && typeof row === "object") return row[col.key];
      return undefined;
    }
    _searchText(row) {
      var text = "";
      if (this._rowSearchText) {
        try {
          var custom = this._rowSearchText(row);
          if (custom) text += " " + String(custom);
        } catch (e) { /* ignore */ }
      }
      if (row !== null && typeof row === "object") {
        for (var i = 0; i < this._columns.length; i++) {
          var col = this._columns[i];
          if (col.search === false) continue;
          var value = this._cellValue(row, col);
          if (value === undefined || value === null) continue;
          if (typeof value === "string") text += " " + value;
          else if (typeof value === "number" || typeof value === "boolean") text += " " + String(value);
          else {
            try { text += " " + JSON.stringify(value); } catch (e) { /* ignore */ }
          }
        }
      } else if (row !== undefined && row !== null) {
        text += " " + String(row);
      }
      return text.toLowerCase();
    }
    _render() {
      this._renderHead();
      this._renderBody();
    }
    _renderHead() {
      clear(this._theadRow);
      var self = this;
      this._columns.forEach(function (col) {
        var th = document.createElement("th");
        th.scope = "col";
        var label = col.label !== undefined ? col.label : (col.title !== undefined ? col.title : (col.key || ""));
        if (col.width) th.style.width = String(col.width);
        if (col.sortable) {
          var state = self._sortKey === col.key ? (self._sortDir > 0 ? "ascending" : "descending") : "none";
          th.setAttribute("aria-sort", state);
          var button = document.createElement("button");
          button.type = "button";
          button.className = "sort";
          button.title = "按「" + label + "」排序";
          button.appendChild(document.createTextNode(String(label)));
          var arrow = document.createElement("span");
          arrow.className = "arrow";
          arrow.setAttribute("aria-hidden", "true");
          arrow.textContent = self._sortKey === col.key ? (self._sortDir > 0 ? "▲" : "▼") : "◆";
          button.appendChild(arrow);
          button.addEventListener("click", function () {
            if (self._sortKey === col.key) self._sortDir = -self._sortDir;
            else {
              self._sortKey = col.key;
              self._sortDir = 1;
            }
            self._page = 1;
            self._render();
          });
          th.appendChild(button);
        } else {
          th.textContent = String(label);
        }
        self._theadRow.appendChild(th);
      });
    }
    _sortedFiltered() {
      var self = this;
      var rows = this._rows.slice();
      if (this._query) {
        rows = rows.filter(function (row) { return self._searchText(row).indexOf(self._query) >= 0; });
      }
      if (this._sortKey) {
        var col = null;
        for (var i = 0; i < this._columns.length; i++) {
          if (this._columns[i].key === this._sortKey) { col = this._columns[i]; break; }
        }
        if (col) {
          var dir = this._sortDir;
          rows.sort(function (a, b) {
            var av = self._cellValue(a, col);
            var bv = self._cellValue(b, col);
            if (typeof av === "number" && typeof bv === "number") return (av - bv) * dir;
            var as = av === undefined || av === null ? "" : String(av);
            var bs = bv === undefined || bv === null ? "" : String(bv);
            return as.localeCompare(bs, "zh-CN", { numeric: true, sensitivity: "base" }) * dir;
          });
        }
      }
      return rows;
    }
    _renderBody() {
      var self = this;
      var rows = this._sortedFiltered();
      var total = rows.length;
      var pages = Math.max(1, Math.ceil(total / this._pageSize));
      if (this._page > pages) this._page = pages;
      if (this._page < 1) this._page = 1;
      var start = (this._page - 1) * this._pageSize;
      var visible = rows.slice(start, start + this._pageSize);
      this._visibleRows = visible;

      this._frame.setAttribute("aria-busy", this._loading ? "true" : "false");
      this._count.textContent = this._query ? total + " 条结果" : "共 " + total + " 条";

      if (this._error) {
        this._showState("error", "加载失败", this._error, true);
        return;
      }
      if (this._loading && this._rows.length === 0) {
        this._showState("loading", "加载中…", "", false);
        return;
      }

      if (total === 0) {
        this._tableWrap.hidden = true;
        this._footer.hidden = true;
        var emptyTitle = this._emptyTextOverride || this.getAttribute("empty-text") || "暂无数据";
        var desc = this._query ? "没有找到匹配「" + this._searchInput.value.trim() + "」的结果，请尝试其他关键词。" : "";
        this._showState("empty", emptyTitle, desc, false);
        return;
      }

      this._state.hidden = true;
      clear(this._state);
      this._tableWrap.hidden = false;
      this._footer.hidden = false;
      clear(this._tbody);
      visible.forEach(function (row, index) {
        var tr = document.createElement("tr");
        tr.dataset.rowIndex = String(index);
        if (self.hasAttribute("row-click")) tr.className = "clickable";
        self._columns.forEach(function (col) {
          var td = document.createElement("td");
          if (col.key === "actions" || col.actions) td.className = "actions-cell";
          var value = self._cellValue(row, col);
          if (typeof col.render === "function") {
            var rendered;
            try {
              rendered = col.render(value, row, td);
            } catch (err) {
              rendered = "—";
            }
            if (rendered instanceof Node) td.appendChild(rendered);
            else if (Array.isArray(rendered)) append(td, rendered);
            else if (rendered !== undefined && rendered !== null && rendered !== false) td.textContent = String(rendered);
          } else {
            var display = value;
            if (typeof col.format === "function") {
              try { display = col.format(value, row); } catch (e) { display = ""; }
            }
            if (display === undefined || display === null) display = "";
            if (typeof display === "object") {
              try { display = JSON.stringify(display); } catch (e) { display = String(display); }
            }
            td.textContent = String(display);
          }
          tr.appendChild(td);
        });
        self._tbody.appendChild(tr);
      });

      this._info.textContent = "共 " + total + " 条" + (this._query ? "（已筛选）" : "");
      this._indicator.textContent = "第 " + this._page + " / " + pages + " 页";
      this._prev.disabled = this._page <= 1;
      this._next.disabled = this._page >= pages;
      this._syncPageSizeSelect();
    }
    _showState(kind, title, desc, retry) {
      var self = this;
      this._tableWrap.hidden = true;
      this._footer.hidden = true;
      this._state.hidden = false;
      this._state.className = "state" + (kind === "error" ? " error" : "");
      clear(this._state);
      if (kind === "loading") {
        var spinnerEl = document.createElement("span");
        spinnerEl.className = "spinner";
        spinnerEl.setAttribute("aria-hidden", "true");
        this._state.appendChild(spinnerEl);
      } else {
        var iconWrap = document.createElement("span");
        iconWrap.className = "icon";
        iconWrap.appendChild(icon(kind === "error" ? "alert" : "search", 20));
        this._state.appendChild(iconWrap);
      }
      var titleEl = document.createElement("div");
      titleEl.className = "title";
      titleEl.textContent = title;
      this._state.appendChild(titleEl);
      if (desc) {
        var descEl = document.createElement("div");
        descEl.className = "desc";
        descEl.textContent = desc;
        this._state.appendChild(descEl);
      }
      if (retry) {
        var button = document.createElement("button");
        button.type = "button";
        button.className = "btn-mini";
        button.textContent = "重试";
        button.addEventListener("click", function () {
          self.dispatchEvent(new CustomEvent("np-retry", { bubbles: true, composed: true }));
        });
        this._state.appendChild(button);
      }
    }
  }

  var NP_COMPONENTS = [
    ["np-card", NpCard],
    ["np-badge", NpBadge],
    ["np-alert", NpAlert],
    ["np-empty", NpEmpty],
    ["np-progress", NpProgress],
    ["np-tabs", NpTabs],
    ["np-dialog", NpDialog],
    ["np-drawer", NpDrawer],
    ["np-form", NpForm],
    ["np-input", NpInput],
    ["np-select", NpSelect],
    ["np-log-viewer", NpLogViewer],
    ["np-table", NpTable]
  ];

  function defineComponents() {
    if (typeof customElements === "undefined") return;
    NP_COMPONENTS.forEach(function (pair) {
      if (!customElements.get(pair[0])) customElements.define(pair[0], pair[1]);
    });
  }

  /* ======================================================================
   * Theme
   * ==================================================================== */

  function preferredTheme() {
    try {
      return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
    } catch (e) {
      return "light";
    }
  }

  function initTheme() {
    var saved = storageGet(STORAGE_KEYS.theme);
    var theme = saved === "dark" || saved === "light" ? saved : preferredTheme();
    applyTheme(theme, false, false);
  }

  function applyTheme(theme, persist, broadcast) {
    state.theme = theme === "dark" ? "dark" : "light";
    document.documentElement.setAttribute("data-theme", state.theme);
    var btn = $("#btn-theme");
    if (btn) {
      clear(btn);
      btn.appendChild(icon(state.theme === "dark" ? "sun" : "moon", 20));
      var label = state.theme === "dark" ? "切换到浅色模式" : "切换到深色模式";
      btn.setAttribute("aria-label", label);
      btn.title = label;
    }
    if (persist !== false) storageSet(STORAGE_KEYS.theme, state.theme);
    if (broadcast !== false) {
      postToActiveFrame({ protocol: PROTOCOL, type: "shell.theme", theme: state.theme });
    }
  }

  function toggleTheme() {
    applyTheme(state.theme === "dark" ? "light" : "dark", true, true);
  }

  /* ======================================================================
   * Session / authentication
   * ==================================================================== */

  function roleLabel(role) {
    var r = String(role || "").toLowerCase();
    if (r === "owner") return "所有者";
    if (r === "admin") return "管理员";
    if (r === "operator") return "操作员";
    if (r === "auditor") return "审计员";
    if (r === "readonly" || r === "read_only" || r === "read-only") return "只读";
    return role ? String(role) : "未知角色";
  }

  function normalizeUser(raw) {
    var u = raw && typeof raw === "object" ? raw : {};
    var username = firstString(u, ["username", "name", "login"]);
    var display = firstString(u, ["display_name", "displayName", "full_name", "name"]);
    if (!display) display = username;
    var roleRaw = pick(u, ["role"]);
    var role = "";
    if (typeof roleRaw === "string") role = roleRaw;
    else if (Array.isArray(roleRaw)) role = stringList(roleRaw).join(", ");
    else if (Array.isArray(u.roles)) role = stringList(u.roles).join(", ");
    return {
      id: firstString(u, ["id", "user_id", "uid"]),
      username: username || "user",
      display_name: display || "用户",
      role: role,
      disabled: toBool(pick(u, ["disabled", "is_disabled"])),
      extra_capabilities: stringList(pick(u, ["extra_capabilities", "extraCapabilities"]))
    };
  }

  function csrfFrom(data) {
    if (!data || typeof data !== "object") return "";
    var direct = pick(data, ["csrf_token", "csrfToken", "csrf"]);
    if (typeof direct === "string" && direct) return direct;
    if (data.session && typeof data.session === "object") {
      var nested = pick(data.session, ["csrf_token", "csrfToken", "csrf"]);
      if (typeof nested === "string" && nested) return nested;
    }
    return "";
  }

  async function refreshSession() {
    var data = await apiGet("/auth/session", { auth: false });
    var raw = data && typeof data === "object" && !Array.isArray(data) ? data : {};
    var userRaw = pick(raw, ["user", "account"]);
    if (!userRaw || typeof userRaw !== "object") userRaw = raw;
    var hasIdentity = !!firstString(userRaw, ["username", "name", "login", "id", "user_id", "uid"]);
    if (!hasIdentity) {
      throw new ApiError("会话无效或已过期，请重新登录。", { code: "AUTH_REQUIRED", status: 401 });
    }
    var csrf = csrfFrom(raw);
    if (csrf) state.csrf = csrf;
    state.session = raw;
    state.user = normalizeUser(userRaw);
    return raw;
  }

  function firstRunFlag(data) {
    if (!data || typeof data !== "object") return false;
    var explicit = pick(data, [
      "first_run", "firstRun", "needs_setup", "needsSetup", "setup_required", "setupRequired",
      "bootstrap_required", "bootstrapRequired", "uninitialized", "needs_bootstrap"
    ]);
    if (toBool(explicit)) return true;
    if (data.initialized === false || data.setup_complete === false || data.has_users === false) return true;
    var count = pick(data, ["user_count", "users_count", "admin_count", "owner_count"]);
    if (typeof count === "number" && count === 0) return true;
    return false;
  }

  async function loadBootstrap() {
    try {
      var data = await apiGet("/bootstrap", { auth: false });
      if (data && typeof data === "object") {
        state.bootstrap = data;
        if (firstRunFlag(data)) state.firstRunDetected = true;
        var message = firstString(data, ["first_run_message", "bootstrap_message", "setup_message"]);
        if (!message && (state.firstRunDetected || toBool(pick(data, ["uninitialized", "needs_setup"])))) {
          message = firstString(data, ["message", "notice"]);
        }
        if (message) state.firstRunMessage = message;
        var host = firstString(data, ["hostname", "host"]);
        var version = firstString(data, ["panel_version", "core_version", "version"]);
        if (host) setHostChip(host);
        if (version) setVersionLabel(version);
        if (state.view === "login" && (state.firstRunDetected || state.firstRunMessage)) {
          showBootstrapHint(true);
        }
      }
    } catch (err) {
      if (isAbort(err)) return;
      /* /bootstrap is optional for older cores; ignore failures */
    }
  }

  function setHostChip(hostname) {
    if (!hostname) return;
    var chip = $("#host-chip");
    if (!chip) return;
    setText($("#host-name"), hostname);
    chip.hidden = false;
  }

  function setVersionLabel(version) {
    if (!version) return;
    state.lastPublicVersion = version;
    var label = $("#sidebar-version");
    if (label) label.textContent = APP_NAME + " v" + version;
  }

  function showBootstrapHint(force) {
    var hint = $("#bootstrap-hint");
    if (!hint) return;
    if (!force && !state.firstRunDetected) {
      hint.hidden = true;
      return;
    }
    var message = state.firstRunMessage;
    var dyn = hint.querySelector("#bootstrap-hint-message");
    if (message) {
      if (!dyn) {
        dyn = document.createElement("p");
        dyn.id = "bootstrap-hint-message";
        var codeEl = hint.querySelector("code");
        if (codeEl && codeEl.parentNode) codeEl.parentNode.insertBefore(dyn, codeEl);
        else hint.appendChild(dyn);
      }
      dyn.textContent = message;
      dyn.hidden = false;
    } else if (dyn) {
      dyn.hidden = true;
    }
    hint.hidden = false;
  }

  function showLoginAlert(message, code, tone) {
    var box = $("#login-alert");
    if (!box) return;
    clear(box);
    if (!message && !code) {
      box.hidden = true;
      return;
    }
    box.className = "login-alert" + (tone === "warning" ? " is-warning" : tone === "info" ? " is-info" : "");
    if (message) {
      var msg = document.createElement("div");
      msg.textContent = message;
      box.appendChild(msg);
    }
    if (code && code !== "HTTP_ERROR") {
      var codeEl = document.createElement("span");
      codeEl.className = "login-alert-code";
      codeEl.textContent = code;
      box.appendChild(codeEl);
    }
    box.hidden = false;
  }

  function hideLoginAlert() {
    var box = $("#login-alert");
    if (!box) return;
    clear(box);
    box.hidden = true;
    box.className = "login-alert";
  }

  function setLoginBusy(busy) {
    state.loggingIn = !!busy;
    var btn = $("#login-submit");
    if (!btn) return;
    btn.disabled = !!busy;
    btn.setAttribute("aria-busy", busy ? "true" : "false");
    var label = btn.querySelector(".btn-label");
    if (label) label.textContent = busy ? "正在登录…" : "登录";
    var sp = btn.querySelector(".spinner");
    if (busy && !sp) {
      sp = spinner();
      btn.insertBefore(sp, btn.firstChild);
    } else if (!busy && sp) {
      sp.remove();
    }
  }

  function setView(view) {
    state.view = view;
    var splash = $("#boot-splash");
    if (splash) splash.hidden = true;
    var login = $("#login-view");
    var app = $("#app-view");
    if (login) login.classList.toggle("hidden", view !== "login");
    if (app) app.classList.toggle("hidden", view !== "app");
  }

  function focusLoginField(preferPassword) {
    setTimeout(function () {
      if (state.view !== "login") return;
      var username = $("#login-username");
      var password = $("#login-password");
      try {
        if (preferPassword && password) password.focus();
        else if (username && !username.value) username.focus();
        else if (password) password.focus();
      } catch (e) { /* ignore */ }
    }, 30);
  }

  function showLoginView(options) {
    options = options || {};
    closeSSE();
    stopTaskSummaryLoop();
    unmountPage();
    closeMobileNav();
    closeUserMenu();
    closeNotifications();
    state.authenticated = false;
    setView("login");
    hideLoginAlert();
    if (options.message) showLoginAlert(options.message, options.code || "", options.tone || "error");
    showBootstrapHint(!!options.bootstrapHint);
    setLoginBusy(false);
    if (options.clearPassword !== false) {
      var p = $("#login-password");
      if (p) p.value = "";
    }
    document.title = "登录 · " + APP_NAME;
    focusLoginField(!!options.focusPassword);
  }

  function handleAuthFailure(message, code) {
    if (state.loggingOut) return;
    if (state.view === "login" && !state.authenticated) return;
    var wasAuthenticated = state.authenticated;
    closeSSE();
    stopTaskSummaryLoop();
    unmountPage();
    closeUserMenu();
    closeNotifications();
    state.authenticated = false;
    state.csrf = "";
    state.user = null;
    state.session = null;
    state.tabs = [];
    state.nav = null;
    state.routeIndex = new Map();
    state.homeTarget = null;
    state.activeFrame = null;
    storageSet(STORAGE_KEYS.tabs, null);
    storageSet(STORAGE_KEYS.route, null);
    setView("login");
    showLoginAlert(message || "登录状态已失效，请重新登录。", code || "AUTH_REQUIRED", "warning");
    showBootstrapHint(true);
    setLoginBusy(false);
    document.title = "登录 · " + APP_NAME;
    focusLoginField(true);
    if (wasAuthenticated) toast("登录状态已失效，请重新登录。", "warning");
  }

  function resetSession(message, tone) {
    closeSSE();
    stopTaskSummaryLoop();
    unmountPage();
    closeMobileNav();
    closeUserMenu();
    closeNotifications();
    state.loggingOut = false;
    state.authenticated = false;
    state.csrf = "";
    state.user = null;
    state.session = null;
    state.tabs = [];
    state.nav = null;
    state.routeIndex = new Map();
    state.homeTarget = null;
    state.activeFrame = null;
    state.notifications = [];
    state.jobStates.clear();
    state.seenNotificationKeys.clear();
    state.taskSummaryLoaded = false;
    state.identity = null;
    storageSet(STORAGE_KEYS.tabs, null);
    storageSet(STORAGE_KEYS.route, null);
    storageSet(STORAGE_KEYS.notifications, null);
    renderNotifications();
    updateNotificationCount();
    updateTaskIndicator();
    updateSSEIndicator(false);
    setView("login");
    hideLoginAlert();
    showBootstrapHint(false);
    setLoginBusy(false);
    if (message) showLoginAlert(message, "", tone || "info");
    document.title = "登录 · " + APP_NAME;
    var p = $("#login-password");
    if (p) p.value = "";
    focusLoginField(false);
  }

  async function doLogout() {
    if (state.loggingOut) return;
    state.loggingOut = true;
    closeUserMenu();
    closePalette();
    try {
      await apiPost("/auth/logout", {});
    } catch (err) {
      /* Even if the server session already expired, clear local state below. */
    }
    state.loggingOut = false;
    resetSession("已退出登录。", "info");
    toast("已退出登录", "info");
  }

  function renderUserChrome() {
    var user = state.user || {};
    var display = user.display_name || user.username || "用户";
    var initial = String(display).trim().charAt(0) || "N";
    initial = initial.toUpperCase();
    setText($("#user-name"), display);
    setText($("#user-name-lg"), display);
    setText($("#user-avatar"), initial);
    setText($("#user-avatar-lg"), initial);
    var roleText = roleLabel(user.role);
    if (user.username && user.username !== display) roleText += " · " + user.username;
    setText($("#user-role"), roleText || "已登录");
  }

  function hostChipFromIdentity(identity) {
    if (!identity || typeof identity !== "object") return;
    var host = firstString(identity, ["hostname", "host", "host_name"]);
    if (host) setHostChip(host);
    // Do not read identity.version here: it is the OS distribution version,
    // not the panel version. The sidebar version comes from /bootstrap.
  }

  async function loadHostIdentity() {
    try {
      var data = await apiGet("/system/identity");
      state.identity = data;
      hostChipFromIdentity(data);
    } catch (err) {
      if (isAbort(err)) return;
      if (state.identity) hostChipFromIdentity(state.identity);
    }
  }

  /* ======================================================================
   * Navigation model
   * ==================================================================== */

  function parsePluginRoute(route) {
    if (typeof route !== "string" || route.indexOf("/plugins/") !== 0) return null;
    var rest = route.slice("/plugins/".length);
    var slash = rest.indexOf("/");
    if (slash <= 0) return null;
    var pluginId;
    var routeId;
    try {
      pluginId = decodeURIComponent(rest.slice(0, slash));
      routeId = decodeURIComponent(rest.slice(slash + 1));
    } catch (e) {
      return null;
    }
    if (!PLUGIN_ID_RE.test(pluginId)) return null;
    routeId = routeId.replace(/\/+$/, "");
    if (!routeId || routeId.length > 256) return null;
    var segments = routeId.split("/");
    for (var i = 0; i < segments.length; i++) {
      var seg = segments[i];
      if (!seg || seg === "." || seg === ".." || !/^[A-Za-z0-9._~-]+$/.test(seg)) return null;
    }
    return { pluginId: pluginId, routeId: segments.join("/") };
  }

  function pluginRoute(pluginId, routeId) {
    if (typeof pluginId !== "string" || !PLUGIN_ID_RE.test(pluginId)) return null;
    if (typeof routeId !== "string") return null;
    var r = routeId.trim();
    if (!r || r.length > 256) return null;
    if (r.charAt(0) === "/") r = r.slice(1);
    r = r.replace(/\/+$/, "");
    if (!r || r.indexOf("..") >= 0 || r.indexOf("\\") >= 0 || /[?#\s\u0000-\u001f\u007f]/.test(r)) return null;
    var segments = r.split("/");
    for (var i = 0; i < segments.length; i++) {
      if (!/^[A-Za-z0-9._~-]+$/.test(segments[i]) || segments[i] === "." || segments[i] === "..") return null;
    }
    return "/plugins/" + pluginId + "/" + segments.join("/");
  }

  function canonicalizeRoute(value) {
    if (typeof value !== "string") return null;
    var r = value.trim();
    if (r.charAt(0) === "#") r = r.slice(1);
    if (!r) return "/";
    if (r.charAt(0) !== "/") r = "/" + r;
    if (r.length > 1024) return null;
    var hashPos = r.indexOf("#");
    if (hashPos >= 0) r = r.slice(0, hashPos);
    var queryPos = r.indexOf("?");
    if (queryPos >= 0) r = r.slice(0, queryPos);
    r = r.replace(/\/+$/, "");
    if (!r) r = "/";
    if (r.indexOf("//") === 0) return null;
    if (r.indexOf("\\") >= 0 || r.indexOf("..") >= 0) return null;
    if (/[\s\u0000-\u001f\u007f]/.test(r)) return null;
    if (SHELL_ROUTE_SET.has(r)) return r;
    var pr = parsePluginRoute(r);
    if (pr) return "/plugins/" + pr.pluginId + "/" + pr.routeId;
    if (/^\/[A-Za-z0-9._~\-/]+$/.test(r)) return r;
    return null;
  }

  function fallbackHomeRoute() {
    // Built-in shell dashboard. An installed core.dashboard plugin can still
    // override the home target through navigation metadata.
    return "/home";
  }

  function fallbackNavigation() {
    return {
      groups: [],
      fixed: [
        { id: "home", title: "首页", icon: "home", route: fallbackHomeRoute(), order: 0 },
        { id: "market", title: "插件市场", icon: "store", route: "/market", order: 900 },
        { id: "settings", title: "系统设置", icon: "settings", route: "/settings", order: 910 },
        { id: "tasks", title: "任务中心", icon: "task", route: "/tasks", order: 920 },
        { id: "users", title: "用户管理", icon: "users", route: "/users", order: 930 }
      ]
    };
  }

  function compareOrderTitle(a, b) {
    if (a.order !== b.order) return a.order - b.order;
    var t = String(a.title || "").localeCompare(String(b.title || ""), "zh-CN");
    if (t !== 0) return t;
    return String(a.id || "").localeCompare(String(b.id || ""));
  }

  function normalizeNavItem(raw, group, groupTitle, fallbackRoute) {
    if (typeof raw === "string") raw = { route: raw };
    if (!raw || typeof raw !== "object") return null;
    var pluginId = firstString(raw, ["plugin_id", "pluginId"]);
    var routeId = str(pick(raw, ["route", "route_id", "routeId", "page"]));
    var route = null;
    var rawRoute = pick(raw, ["route_path", "routePath", "path", "href"]);
    if (rawRoute !== undefined) {
      var candidate = canonicalizeRoute(str(rawRoute));
      if (candidate) route = candidate;
    }
    if (!route && fallbackRoute) {
      var fb = canonicalizeRoute(fallbackRoute);
      if (fb) route = fb;
    }
    if (!route && pluginId && routeId) route = pluginRoute(pluginId, routeId);
    if (!route && routeId && routeId.charAt(0) === "/") route = canonicalizeRoute(routeId);
    if (!route) return null;
    var pr = parsePluginRoute(route);
    if (!pr && !SHELL_ROUTE_SET.has(route)) return null;
    if (route === "/" && fallbackRoute) {
      route = canonicalizeRoute(fallbackRoute) || route;
      pr = parsePluginRoute(route);
    }
    if (pr) {
      if (!pluginId) pluginId = pr.pluginId;
      if (!routeId) routeId = pr.routeId;
    }
    var title = firstString(raw, ["title", "name", "label"]);
    if (!title) {
      if (pr) title = routeId || pr.routeId;
      else if (SHELL_PAGES[route]) title = SHELL_PAGES[route].title;
      else title = route;
    }
    var iconName = firstString(raw, ["icon"]);
    if (!iconName) {
      if (SHELL_PAGES[route]) iconName = SHELL_PAGES[route].icon;
      else iconName = pr ? "plug" : "file";
    }
    return {
      id: firstString(raw, ["id", "item_id", "key"]) || route,
      key: firstString(raw, ["key", "id"]) || route,
      title: title,
      titleKey: firstString(raw, ["title_key", "titleKey"]),
      icon: iconName,
      route: route,
      pluginId: pluginId || "",
      pluginVersion: firstString(raw, ["plugin_version", "pluginVersion"]),
      routeId: routeId || (pr ? pr.routeId : ""),
      order: numOr(pick(raw, ["order", "sort"]), 1000),
      requiredCapabilities: stringList(pick(raw, ["capabilities", "required_capabilities", "requiredCapabilities"])),
      groupId: group ? group.id : "",
      groupTitle: groupTitle || "",
      home: false
    };
  }

  function normalizeFixedEntry(raw, dashboardRoute) {
    if (typeof raw === "string") raw = { route: raw };
    if (!raw || typeof raw !== "object") return null;
    var id = firstString(raw, ["id", "key", "item_id"]);
    var lower = id.toLowerCase();
    var fallbackRoute = null;
    if (!pick(raw, ["route_path", "routePath", "route", "path", "href"])) {
      if (lower === "home") fallbackRoute = dashboardRoute || fallbackHomeRoute();
      else if (lower === "market" || lower === "store") fallbackRoute = "/market";
      else if (lower === "settings" || lower === "system") fallbackRoute = "/settings";
      else if (lower === "tasks" || lower === "task") fallbackRoute = "/tasks";
      else if (lower === "users" || lower === "user") fallbackRoute = "/users";
    }
    var entry = normalizeNavItem(raw, null, "", fallbackRoute);
    if (!entry) return null;
    var isHome = raw.home === true || lower === "home" || entry.route === "/" || entry.title === "首页";
    if (isHome) {
      if (!parsePluginRoute(entry.route)) {
        entry.route = canonicalizeRoute(dashboardRoute || fallbackHomeRoute()) || fallbackHomeRoute();
        var pr = parsePluginRoute(entry.route);
        if (pr) {
          entry.pluginId = pr.pluginId;
          entry.routeId = pr.routeId;
        }
      }
      entry.home = true;
      entry.title = "首页";
      entry.icon = "home";
    }
    if (!entry.title) entry.title = routeTitle(entry.route);
    if (!entry.icon) entry.icon = "file";
    return entry;
  }

  function routeTitle(route) {
    if (SHELL_PAGES[route]) return SHELL_PAGES[route].title;
    var pr = parsePluginRoute(route);
    if (pr) return pr.routeId;
    return route;
  }

  function normalizeNavigation(raw, options) {
    options = options || {};
    var src = raw && typeof raw === "object" ? raw : {};
    if (src.navigation && typeof src.navigation === "object" && !Array.isArray(src)) src = src.navigation;
    var groupsRaw = Array.isArray(src.groups) ? src.groups : (Array.isArray(src) ? src : []);
    var fixedRaw = Array.isArray(src.fixed) ? src.fixed : (options.fallbackFixed ? fallbackNavigation().fixed : []);
    var hadFixed = Array.isArray(src.fixed);
    var groups = [];
    var dashboardRoute = null;

    groupsRaw.forEach(function (rg, gi) {
      if (!rg || typeof rg !== "object") return;
      var gid = firstString(rg, ["id", "group_id", "groupId"]) || "group-" + gi;
      var gtitle = firstString(rg, ["title", "name", "label"]) || gid;
      var gicon = firstString(rg, ["icon"]) || "folder";
      var gmeta = { id: gid };
      var items = [];
      var seenRoutes = new Set();
      (Array.isArray(rg.items) ? rg.items : []).forEach(function (ri) {
        var item = normalizeNavItem(ri, gmeta, gtitle);
        if (!item) return;
        if (seenRoutes.has(item.route)) return;
        seenRoutes.add(item.route);
        if (item.pluginId === "core.dashboard" && !dashboardRoute) dashboardRoute = item.route;
        items.push(item);
      });
      items.sort(compareOrderTitle);
      var directRaw = pick(rg, ["direct_route", "directRoute", "direct_route_path", "directRoutePath"]);
      var directRoute = null;
      if (typeof directRaw === "string") {
        var cand = canonicalizeRoute(directRaw);
        if (cand && (parsePluginRoute(cand) || SHELL_ROUTE_SET.has(cand))) directRoute = cand;
      }
      if (!directRoute) {
        var groupRoute = pick(rg, ["route_path", "routePath", "route"]);
        if (typeof groupRoute === "string") {
          var c2 = canonicalizeRoute(groupRoute);
          if (c2 && (parsePluginRoute(c2) || SHELL_ROUTE_SET.has(c2))) directRoute = c2;
          else if (firstString(rg, ["plugin_id", "pluginId"]) && groupRoute) {
            var c3 = pluginRoute(firstString(rg, ["plugin_id", "pluginId"]), groupRoute);
            if (c3) directRoute = c3;
          }
        }
      }
      var isDirect = toBool(pick(rg, ["direct", "is_direct", "isDirect"]));
      if (isDirect && !directRoute && items.length) directRoute = items[0].route;
      if (!items.length && !directRoute) return;
      groups.push({
        id: gid,
        title: gtitle,
        icon: gicon,
        order: numOr(pick(rg, ["order", "sort"]), 1000),
        direct: isDirect && !!directRoute,
        directRoute: directRoute,
        items: items
      });
    });
    groups.sort(function (a, b) {
      if (a.order !== b.order) return a.order - b.order;
      var t = String(a.title).localeCompare(String(b.title), "zh-CN");
      if (t !== 0) return t;
      return String(a.id).localeCompare(String(b.id));
    });

    var fixed = [];
    var seenFixed = new Set();
    fixedRaw.forEach(function (rf) {
      var entry = normalizeFixedEntry(rf, dashboardRoute);
      if (!entry) return;
      if (seenFixed.has(entry.route)) return;
      seenFixed.add(entry.route);
      fixed.push(entry);
    });

    var homeEntry = null;
    for (var i = 0; i < fixed.length; i++) {
      if (fixed[i].home) {
        homeEntry = fixed[i];
        break;
      }
    }
    if (!homeEntry) {
      if (!dashboardRoute) {
        for (var gi2 = 0; gi2 < groups.length && !dashboardRoute; gi2++) {
          for (var ii = 0; ii < groups[gi2].items.length; ii++) {
            if (groups[gi2].items[ii].pluginId === "core.dashboard") {
              dashboardRoute = groups[gi2].items[ii].route;
              break;
            }
          }
        }
      }
      var homeRoute = canonicalizeRoute(dashboardRoute || fallbackHomeRoute()) || fallbackHomeRoute();
      homeEntry = {
        id: "home",
        key: "home",
        title: "首页",
        titleKey: "",
        icon: "home",
        route: homeRoute,
        pluginId: (parsePluginRoute(homeRoute) || {}).pluginId || "",
        pluginVersion: "",
        routeId: (parsePluginRoute(homeRoute) || {}).routeId || "",
        order: -1,
        requiredCapabilities: [],
        groupId: "",
        groupTitle: "",
        home: true
      };
      fixed.unshift(homeEntry);
    }
    var homeTarget = homeEntry.route;
    fixed.sort(function (a, b) {
      if (a.home && !b.home) return -1;
      if (b.home && !a.home) return 1;
      return compareOrderTitle(a, b);
    });

    var routeIndex = new Map();
    groups.forEach(function (group) {
      group.items.forEach(function (item) {
        if (!routeIndex.has(item.route)) routeIndex.set(item.route, { item: item, groupId: group.id, groupTitle: group.title });
      });
    });
    fixed.forEach(function (entry) {
      if (!routeIndex.has(entry.route)) routeIndex.set(entry.route, { item: entry, groupId: "", groupTitle: "" });
    });

    return {
      groups: groups,
      fixed: fixed,
      hadFixed: hadFixed,
      homeTarget: homeTarget,
      homeEntry: homeEntry,
      routeIndex: routeIndex
    };
  }

  async function loadNavigation() {
    var raw = null;
    var failed = false;
    try {
      raw = await apiGet("/navigation");
    } catch (err) {
      if (isAbort(err)) throw err;
      if (err && err.name === "ApiError" && err.status === 401) throw err;
      failed = true;
    }
    var nav = null;
    var hasGroups = raw && typeof raw === "object" && !Array.isArray(raw) &&
      (Array.isArray(raw.groups) || (raw.navigation && Array.isArray(raw.navigation.groups)));
    if (!failed && hasGroups) {
      var source = raw.navigation && typeof raw.navigation === "object" ? raw.navigation : raw;
      nav = normalizeNavigation(raw, { fallbackFixed: !Array.isArray(source.fixed) });
    }
    if (!nav || (!nav.groups.length && !nav.fixed.length)) {
      nav = normalizeNavigation(fallbackNavigation(), { fallbackFixed: true });
      nav.usedFallback = true;
    }
    state.nav = nav;
    state.navSource = nav.usedFallback ? "fallback" : "server";
    state.routeIndex = nav.routeIndex;
    state.homeTarget = nav.homeTarget;
    /* After the home target resolves, refresh cached tab titles lazily. */
    if (state.tabs.length) {
      state.tabs.forEach(function (tab) {
        if (tab.home) {
          tab.route = nav.homeTarget;
          tab.title = "首页";
          tab.icon = "home";
        }
      });
    }
  }

  function buildTabsFromState() {
    var homeRoute = state.homeTarget || fallbackHomeRoute();
    var homeIndex = -1;
    for (var i = 0; i < state.tabs.length; i++) {
      if (state.tabs[i].home) {
        homeIndex = i;
        break;
      }
    }
    if (homeIndex < 0) {
      state.tabs.unshift({ route: homeRoute, title: "首页", icon: "home", home: true });
    } else {
      var homeTab = state.tabs.splice(homeIndex, 1)[0];
      homeTab.route = homeRoute;
      homeTab.title = "首页";
      homeTab.icon = "home";
      homeTab.home = true;
      state.tabs.unshift(homeTab);
    }
    state.tabs = state.tabs.filter(function (tab, index) {
      if (tab.home && index !== 0) return false;
      if (!tab.home && tab.route === homeRoute) return false;
      return true;
    });
    while (state.tabs.length > MAX_TABS) {
      var removable = -1;
      for (var j = state.tabs.length - 1; j >= 1; j--) {
        if (!state.tabs[j].home) {
          removable = j;
          break;
        }
      }
      if (removable < 0) break;
      state.tabs.splice(removable, 1);
    }
    persistTabs();
  }

  function persistTabs() {
    jsonSet(STORAGE_KEYS.tabs, state.tabs.map(function (tab) {
      return { route: tab.route, title: tab.title, icon: tab.icon, home: !!tab.home };
    }));
  }

  function loadSavedTabs() {
    var saved = jsonGet(STORAGE_KEYS.tabs, []);
    if (!Array.isArray(saved)) return [];
    var tabs = [];
    var seen = new Set();
    saved.forEach(function (raw) {
      if (!raw || typeof raw !== "object") return;
      var route = canonicalizeRoute(str(raw.route));
      if (!route || route === "/") return;
      if (seen.has(route)) return;
      seen.add(route);
      var home = raw.home === true;
      tabs.push({
        route: route,
        title: home ? "首页" : (str(raw.title) || routeTitle(route)),
        icon: home ? "home" : (str(raw.icon) || "file"),
        home: home
      });
    });
    return tabs;
  }

  function addTab(route, info) {
    if (!route) return;
    if (state.homeTarget && route === state.homeTarget) {
      buildTabsFromState();
      return;
    }
    var existing = null;
    for (var i = 0; i < state.tabs.length; i++) {
      if (!state.tabs[i].home && state.tabs[i].route === route) {
        existing = state.tabs[i];
        break;
      }
    }
    if (existing) {
      existing.title = info.title || existing.title;
      existing.icon = info.icon || existing.icon;
      persistTabs();
      return;
    }
    state.tabs.push({ route: route, title: info.title || routeTitle(route), icon: info.icon || "file", home: false });
    while (state.tabs.length > MAX_TABS) {
      var removable = -1;
      for (var j = 1; j < state.tabs.length; j++) {
        if (state.tabs[j].route !== route) {
          removable = j;
          break;
        }
      }
      if (removable < 0) break;
      state.tabs.splice(removable, 1);
    }
    persistTabs();
  }

  function tabLabel(tab) {
    if (tab.home) return "首页";
    var info = state.routeIndex.get(tab.route);
    if (info) return info.item.title;
    if (SHELL_PAGES[tab.route]) return SHELL_PAGES[tab.route].title;
    return tab.title || routeTitle(tab.route);
  }

  function renderTabs() {
    var bar = $("#tabs-bar");
    if (!bar) return;
    clear(bar);
    var homeRoute = state.homeTarget || fallbackHomeRoute();
    state.tabs.forEach(function (tab) {
      var isActive = tab.home ? state.activeRoute === homeRoute : state.activeRoute === tab.route;
      var tabEl = h("div", { class: "tab" + (isActive ? " active" : "") });
      var label = tabLabel(tab);
      var iconName = tab.home ? "home" : (state.routeIndex.get(tab.route) ? state.routeIndex.get(tab.route).item.icon : (tab.icon || "file"));
      var link = h("a", {
        class: "tab-link",
        href: "#" + tab.route,
        attrs: { role: "tab", "aria-selected": isActive ? "true" : "false", title: label },
        dataset: { route: tab.route }
      });
      link.appendChild(icon(iconName, 15));
      link.appendChild(h("span", { class: "tab-label", text: label }));
      link.addEventListener("click", function () { closeMobileNav(); });
      tabEl.appendChild(link);
      if (!tab.home) {
        var closeBtn = h("button", {
          type: "button",
          class: "tab-close",
          attrs: { "aria-label": "关闭 " + label, title: "关闭标签页" },
          html: '<svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18"/></svg>'
        });
        closeBtn.addEventListener("click", function (ev) {
          ev.preventDefault();
          ev.stopPropagation();
          closeTab(tab.route);
        });
        tabEl.appendChild(closeBtn);
      }
      tabEl.addEventListener("contextmenu", function (ev) {
        ev.preventDefault();
        ev.stopPropagation();
        openTabContextMenu(ev.clientX, ev.clientY, tab);
      });
      bar.appendChild(tabEl);
    });
  }

  var tabContextMenuEl = null;
  var tabContextMenuBound = false;

  function closeTabContextMenu() {
    if (!tabContextMenuEl) return;
    var current = tabContextMenuEl;
    tabContextMenuEl = null;
    if (current.parentNode) current.parentNode.removeChild(current);
  }

  function bindTabContextMenuEvents() {
    if (tabContextMenuBound) return;
    tabContextMenuBound = true;
    document.addEventListener("pointerdown", function (ev) {
      if (tabContextMenuEl && !tabContextMenuEl.contains(ev.target)) closeTabContextMenu();
    }, true);
    document.addEventListener("keydown", function (ev) {
      if (!tabContextMenuEl) return;
      var key = ev.key || "";
      if (key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        closeTabContextMenu();
        return;
      }
      if (key !== "ArrowDown" && key !== "ArrowUp" && key !== "Home" && key !== "End") return;
      var items = Array.prototype.slice.call(tabContextMenuEl.querySelectorAll(".tab-menu-item:not(:disabled)"));
      if (!items.length) return;
      ev.preventDefault();
      ev.stopPropagation();
      var idx = items.indexOf(document.activeElement);
      if (key === "Home") idx = 0;
      else if (key === "End") idx = items.length - 1;
      else if (key === "ArrowDown") idx = idx < 0 ? 0 : (idx + 1) % items.length;
      else idx = idx <= 0 ? items.length - 1 : idx - 1;
      items[idx].focus();
    }, true);
    window.addEventListener("resize", closeTabContextMenu);
    window.addEventListener("blur", closeTabContextMenu);
    document.addEventListener("scroll", closeTabContextMenu, true);
  }

  function openTabContextMenu(x, y, tab) {
    if (!tab) return;
    bindTabContextMenuEvents();
    closeTabContextMenu();
    var closableCount = state.tabs.filter(function (t) { return !t.home; }).length;
    var otherCount = closableCount - (tab.home ? 0 : 1);
    var menu = h("div", { class: "tab-menu", attrs: { role: "menu", "aria-label": "标签页操作" } });
    function addItem(label, iconName, options, action) {
      options = options || {};
      var attrs = { role: "menuitem" };
      if (options.disabled) attrs.disabled = true;
      var btn = h("button", {
        type: "button",
        class: "tab-menu-item" + (options.danger ? " danger" : ""),
        attrs: attrs
      });
      btn.appendChild(icon(iconName, 15));
      btn.appendChild(h("span", { class: "tab-menu-label", text: label }));
      btn.addEventListener("click", function () {
        closeTabContextMenu();
        action();
      });
      menu.appendChild(btn);
    }
    addItem("关闭", "x", { disabled: !!tab.home }, function () { closeTab(tab.route); });
    addItem("关闭其他", "boxes", { disabled: otherCount <= 0 }, function () {
      closeTabsExcept(tab.home ? "" : tab.route);
    });
    if (menu.children.length) menu.appendChild(h("div", { class: "tab-menu-sep", attrs: { role: "separator" } }));
    addItem("关闭所有", "trash", { disabled: closableCount <= 0, danger: true }, function () {
      closeTabsExcept("");
    });
    document.body.appendChild(menu);
    menu.style.left = "0px";
    menu.style.top = "0px";
    var rect = menu.getBoundingClientRect();
    var left = Math.max(8, Math.min(x, window.innerWidth - rect.width - 8));
    var top = y;
    if (top + rect.height > window.innerHeight - 8) top = Math.max(8, y - rect.height);
    menu.style.left = left + "px";
    menu.style.top = top + "px";
    tabContextMenuEl = menu;
    var first = menu.querySelector(".tab-menu-item:not(:disabled)");
    if (first) {
      try { first.focus({ preventScroll: true }); } catch (e) { /* ignore */ }
    }
  }

  function closeTabsExcept(keepRoute) {
    var homeRoute = state.homeTarget || fallbackHomeRoute();
    var hasKeep = !!keepRoute && keepRoute !== homeRoute;
    state.tabs = state.tabs.filter(function (tab) {
      return tab.home || (hasKeep && tab.route === keepRoute);
    });
    var hadHome = state.tabs.some(function (tab) { return tab.home; });
    if (!hadHome) {
      state.tabs.unshift({ route: homeRoute, title: "首页", icon: "home", home: true });
    }
    persistTabs();
    var activeStillOpen = state.tabs.some(function (tab) {
      return tab.home ? state.activeRoute === homeRoute : tab.route === state.activeRoute;
    });
    renderTabs();
    if (!activeStillOpen) go(hasKeep ? keepRoute : homeRoute);
  }

  function closeTab(route) {
    closeTabContextMenu();
    var index = -1;
    for (var i = 0; i < state.tabs.length; i++) {
      if (!state.tabs[i].home && state.tabs[i].route === route) {
        index = i;
        break;
      }
    }
    if (index < 0) return;
    var wasActive = state.activeRoute === route;
    state.tabs.splice(index, 1);
    persistTabs();
    if (!wasActive) {
      renderTabs();
      return;
    }
    var next = state.tabs[index] || state.tabs[index - 1] || state.tabs[0];
    renderTabs();
    if (next) go(next.route);
    else go("/");
  }

  function ensureHomeTabReady() {
    var homeRoute = state.homeTarget || fallbackHomeRoute();
    var home = state.tabs.find(function (tab) { return tab.home; });
    if (!home) {
      state.tabs.unshift({ route: homeRoute, title: "首页", icon: "home", home: true });
    } else {
      home.route = homeRoute;
    }
    state.tabs = state.tabs.filter(function (tab) { return tab.home || tab.route !== homeRoute; });
    persistTabs();
  }

  function restoreTabsAndRoute() {
    state.tabs = loadSavedTabs();
    ensureHomeTabReady();
    renderTabs();
    var raw = location.hash && location.hash.charAt(0) === "#" ? location.hash.slice(1) : "";
    var route = raw ? canonicalizeRoute(raw) : null;
    if (!route) {
      var saved = canonicalizeRoute(storageGet(STORAGE_KEYS.route) || "");
      route = saved || state.homeTarget || fallbackHomeRoute();
    }
    if (route === "/") route = state.homeTarget || fallbackHomeRoute();
    if (location.hash !== "#" + route) {
      try {
        history.replaceState(null, "", "#" + route);
      } catch (e) {
        location.hash = "#" + route;
      }
    }
    handleRoute();
  }

  function ensureActiveGroupOpen(route) {
    if (!state.nav) return;
    var changed = false;
    state.nav.groups.forEach(function (group) {
      var hasActive = group.items.some(function (item) { return item.route === route; });
      if (hasActive && !state.openGroups.has(group.id)) {
        state.openGroups.add(group.id);
        changed = true;
      }
    });
    if (changed) saveOpenGroups();
    if (!state.nav) return;
    state.nav.groups.forEach(function (group) {
      var hasActive = group.items.some(function (item) { return item.route === route; });
      if (!hasActive) return;
      var root = $("#nav-root");
      if (!root) return;
      var els = root.querySelectorAll(".nav-group");
      for (var i = 0; i < els.length; i++) {
        if (els[i].dataset.groupId === group.id) {
          setGroupOpen(els[i], true);
          break;
        }
      }
    });
  }

  function saveOpenGroups() {
    jsonSet(STORAGE_KEYS.groups, Array.from(state.openGroups));
  }

  function setGroupOpen(groupEl, open) {
    if (!groupEl) return;
    groupEl.classList.toggle("open", !!open);
    var sub = groupEl.querySelector(".nav-sub");
    if (sub) sub.hidden = !open;
    var buttons = groupEl.querySelectorAll(".nav-group-head, .nav-group-toggle");
    for (var i = 0; i < buttons.length; i++) buttons[i].setAttribute("aria-expanded", open ? "true" : "false");
  }

  function toggleGroup(groupId) {
    var root = $("#nav-root");
    var target = null;
    if (root) {
      var els = root.querySelectorAll(".nav-group");
      for (var i = 0; i < els.length; i++) {
        if (els[i].dataset.groupId === groupId) {
          target = els[i];
          break;
        }
      }
    }
    var currentlyOpen = state.openGroups.has(groupId);
    if (currentlyOpen) state.openGroups.delete(groupId);
    else state.openGroups.add(groupId);
    saveOpenGroups();
    if (target) setGroupOpen(target, !currentlyOpen);
  }

  function isRailCollapsed() {
    return state.sidebarCollapsed && !(window.matchMedia && window.matchMedia("(max-width: 900px)").matches);
  }

  function navLink(entry, topLevel, groupId) {
    var a = h("a", {
      class: "nav-item" + (topLevel ? " nav-top" : ""),
      href: "#" + entry.route,
      title: entry.title,
      dataset: { route: entry.route, groupId: groupId || "" }
    });
    if (topLevel) a.dataset.top = "1";
    a.appendChild(icon(entry.icon || "file", topLevel ? 18 : 17));
    a.appendChild(h("span", { class: "nav-label", text: entry.title }));
    a.addEventListener("click", function () {
      closeMobileNav();
    });
    return a;
  }

  function renderSidebar() {
    var root = $("#nav-root");
    if (!root) return;
    clear(root);
    if (!state.nav) return;
    var fixed = state.nav.fixed.slice().sort(function (a, b) {
      if (a.home && !b.home) return -1;
      if (b.home && !a.home) return 1;
      return compareOrderTitle(a, b);
    });
    var homeEntries = fixed.filter(function (e) { return e.home; });
    var bottomEntries = fixed.filter(function (e) { return !e.home; });
    var fixedRoutes = new Set(fixed.map(function (e) { return e.route; }));

    homeEntries.forEach(function (entry) {
      root.appendChild(navLink(entry, true, ""));
    });

    state.nav.groups.forEach(function (group) {
      var items = group.items.filter(function (item) {
        if (item.route === state.homeTarget) return false;
        return !fixedRoutes.has(item.route);
      });
      if (!items.length && !group.direct) return;
      if (!items.length && group.direct) {
        var single = {
          id: group.id,
          title: group.title,
          icon: group.icon,
          route: group.directRoute
        };
        root.appendChild(navLink(single, true, group.id));
        return;
      }
      var groupEl = h("div", { class: "nav-group", dataset: { groupId: group.id } });
      var hasActive = items.some(function (item) { return item.route === state.activeRoute; });
      var isOpen = state.openGroups.has(group.id) || hasActive;
      var sub = h("div", { class: "nav-sub", attrs: { role: "group", "aria-label": group.title } });
      if (!isOpen) sub.hidden = true;
      items.forEach(function (item) {
        sub.appendChild(navLink(item, false, group.id));
      });

      if (group.direct) {
        var row = h("div", { class: "nav-group-head-row" });
        var directLink = h("a", {
          class: "nav-group-head direct",
          href: "#" + group.directRoute,
          title: group.title,
          dataset: { route: group.directRoute }
        });
        directLink.appendChild(icon(group.icon || "folder", 18));
        directLink.appendChild(h("span", { class: "nav-label", text: group.title }));
        directLink.addEventListener("click", function () { closeMobileNav(); });
        var toggleBtn = h("button", {
          type: "button",
          class: "nav-group-toggle",
          attrs: { "aria-expanded": isOpen ? "true" : "false", "aria-label": "展开或收起「" + group.title + "」", title: "展开/收起" },
          html: '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>'
        });
        toggleBtn.addEventListener("click", function () { toggleGroup(group.id); });
        row.appendChild(directLink);
        row.appendChild(toggleBtn);
        groupEl.appendChild(row);
      } else {
        var head = h("button", {
          type: "button",
          class: "nav-group-head",
          title: group.title,
          attrs: { "aria-expanded": isOpen ? "true" : "false" }
        });
        head.appendChild(icon(group.icon || "folder", 18));
        head.appendChild(h("span", { class: "nav-label", text: group.title }));
        head.appendChild(h("span", { class: "nav-chevron", html: '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>' }));
        head.addEventListener("click", function () {
          if (isRailCollapsed()) {
            setSidebarCollapsed(false);
            state.openGroups.add(group.id);
            saveOpenGroups();
            setGroupOpen(groupEl, true);
            return;
          }
          toggleGroup(group.id);
        });
        groupEl.appendChild(head);
      }
      groupEl.appendChild(sub);
      if (isOpen) groupEl.classList.add("open");
      root.appendChild(groupEl);
    });

    if (bottomEntries.length) {
      if (root.childNodes.length) root.appendChild(h("div", { class: "nav-sep" }));
      bottomEntries.forEach(function (entry) {
        root.appendChild(navLink(entry, true, ""));
      });
    }
    updateActiveNav();
  }

  function updateActiveNav() {
    var root = $("#nav-root");
    if (!root) return;
    var active = state.activeRoute;
    var anchors = root.querySelectorAll("a[data-route]");
    for (var i = 0; i < anchors.length; i++) {
      var a = anchors[i];
      var isActive = a.dataset.route === active;
      a.classList.toggle("active", isActive);
      if (isActive) a.setAttribute("aria-current", "page");
      else a.removeAttribute("aria-current");
    }
    var groups = root.querySelectorAll(".nav-group");
    for (var g = 0; g < groups.length; g++) {
      var groupEl = groups[g];
      var groupLinks = groupEl.querySelectorAll("a.nav-item[data-route]");
      var groupActive = false;
      for (var k = 0; k < groupLinks.length; k++) {
        if (groupLinks[k].dataset.route === active) {
          groupActive = true;
          break;
        }
      }
      var head = groupEl.querySelector(".nav-group-head");
      if (head) head.classList.toggle("active", groupActive);
    }
  }

  function setSidebarCollapsed(collapsed) {
    state.sidebarCollapsed = !!collapsed;
    storageSet(STORAGE_KEYS.sidebar, state.sidebarCollapsed ? "1" : "0");
    var sidebar = $("#sidebar");
    if (sidebar) sidebar.classList.toggle("collapsed", state.sidebarCollapsed);
    var btn = $("#btn-collapse-sidebar");
    if (btn) {
      var label = state.sidebarCollapsed ? "展开侧边栏" : "收起侧边栏";
      btn.setAttribute("aria-label", label);
      btn.setAttribute("aria-pressed", state.sidebarCollapsed ? "true" : "false");
      btn.title = label;
    }
  }

  function openMobileNav() {
    var sidebar = $("#sidebar");
    var backdrop = $("#sidebar-backdrop");
    var btn = $("#btn-mobile-nav");
    if (!sidebar) return;
    sidebar.classList.add("open");
    if (backdrop) backdrop.hidden = false;
    if (btn) btn.setAttribute("aria-expanded", "true");
    var first = sidebar.querySelector("a[data-route], button");
    if (first) {
      try { first.focus({ preventScroll: true }); } catch (e) { /* ignore */ }
    }
  }

  function closeMobileNav() {
    var sidebar = $("#sidebar");
    var backdrop = $("#sidebar-backdrop");
    var btn = $("#btn-mobile-nav");
    if (sidebar) sidebar.classList.remove("open");
    if (backdrop) backdrop.hidden = true;
    if (btn) btn.setAttribute("aria-expanded", "false");
  }

  /* ======================================================================
   * Routing / pages
   * ==================================================================== */

  function resolvePageInfo(route) {
    if (route === "/") return { kind: "shell", title: "首页", icon: "home", home: true };
    if (state.homeTarget && route === state.homeTarget) {
      var prHome = parsePluginRoute(route);
      var homeInfo = state.routeIndex.get(route);
      return {
        kind: prHome ? "plugin" : "shell",
        title: homeInfo ? homeInfo.item.title : (SHELL_PAGES[route] ? SHELL_PAGES[route].title : "首页"),
        icon: homeInfo ? homeInfo.item.icon : "home",
        home: true,
        groupTitle: homeInfo ? homeInfo.groupTitle : "",
        pluginId: prHome ? prHome.pluginId : "",
        routeId: prHome ? prHome.routeId : "",
        pluginVersion: homeInfo ? homeInfo.item.pluginVersion : "",
        navItem: homeInfo ? homeInfo.item : null
      };
    }
    var shell = SHELL_PAGES[route];
    if (shell && SHELL_ROUTE_SET.has(route)) {
      return { kind: "shell", title: shell.title, icon: shell.icon };
    }
    var pr = parsePluginRoute(route);
    if (pr) {
      var entry = state.routeIndex.get(route);
      return {
        kind: "plugin",
        title: entry ? entry.item.title : "插件页面",
        icon: entry ? entry.item.icon : "plug",
        groupTitle: entry ? entry.groupTitle : "",
        pluginId: pr.pluginId,
        routeId: pr.routeId,
        pluginVersion: entry ? entry.item.pluginVersion : "",
        navItem: entry ? entry.item : null
      };
    }
    return { kind: "notfound", title: "页面不存在", icon: "alert" };
  }

  function renderCrumbs(route, info) {
    var nav = $("#crumbs");
    if (!nav) return;
    clear(nav);
    var homeRoute = state.homeTarget || fallbackHomeRoute();
    var home = h("a", { class: "crumb crumb-home", href: "#" + homeRoute, attrs: { "aria-label": "首页", title: "首页" } });
    home.appendChild(icon("home", 14));
    nav.appendChild(home);
    function sep() {
      var s = document.createElement("span");
      s.className = "crumb-sep";
      s.setAttribute("aria-hidden", "true");
      s.textContent = "/";
      return s;
    }
    if (route === homeRoute || route === "/") {
      nav.appendChild(sep());
      nav.appendChild(h("span", { class: "crumb current", text: "首页", attrs: { "aria-current": "page" } }));
      return;
    }
    nav.appendChild(sep());
    if (info.kind === "plugin" && info.groupTitle && info.groupTitle !== info.title) {
      nav.appendChild(h("span", { class: "crumb", text: info.groupTitle }));
      nav.appendChild(sep());
    }
    var text = info.title;
    if (info.kind === "plugin" && !info.navItem) text = (info.title || "插件页面") + " · " + info.pluginId;
    nav.appendChild(h("span", { class: "crumb current", text: text, attrs: { "aria-current": "page" } }));
  }

  function go(route, options) {
    options = options || {};
    var target = canonicalizeRoute(route);
    if (!target) return false;
    if (target === "/") target = state.homeTarget || fallbackHomeRoute();
    var current = location.hash && location.hash.charAt(0) === "#" ? location.hash.slice(1) : "";
    if (options.replace) {
      if (current === target) {
        handleRoute();
      } else {
        try {
          history.replaceState(null, "", "#" + target);
        } catch (e) {
          location.hash = "#" + target;
        }
        handleRoute();
      }
    } else if (current === target) {
      handleRoute();
    } else {
      location.hash = "#" + target;
    }
    return true;
  }

  function unmountPage() {
    state.activeFrame = null;
    closeTrackedDialogs();
    if (typeof state.pageCleanup === "function") {
      try {
        state.pageCleanup();
      } catch (err) {
        console.error("page cleanup failed", err);
      }
      state.pageCleanup = null;
    }
  }

  function handleRoute() {
    if (!state.authenticated) return;
    var raw = location.hash && location.hash.charAt(0) === "#" ? location.hash.slice(1) : "";
    var route = raw ? canonicalizeRoute(raw) : null;
    if (!route || route === "/") {
      var target = state.homeTarget || fallbackHomeRoute();
      go(target, { replace: true });
      return;
    }
    state.routeToken++;
    closeTabContextMenu();
    unmountPage();
    state.activeRoute = route;
    var info = resolvePageInfo(route);
    addTab(route, info);
    renderTabs();
    ensureActiveGroupOpen(route);
    renderCrumbs(route, info);
    updateActiveNav();
    storageSet(STORAGE_KEYS.route, route);
    var pageTitle = route === state.homeTarget ? "首页" : info.title;
    document.title = (pageTitle || APP_NAME) + " · " + APP_NAME;
    closeMobileNav();
    closeUserMenu();
    closeNotifications();
    closePalette();
    var pageRoot = $("#page-root");
    var main = $("#main");
    if (!pageRoot || !main) return;
    clear(pageRoot);
    main.classList.toggle("is-plugin", info.kind === "plugin");
    try {
      main.scrollTop = 0;
    } catch (e) { /* ignore */ }

    var cleanup = null;
    try {
      if (info.kind === "plugin") cleanup = mountPluginPage(pageRoot, info, route);
      else if (info.kind === "notfound") cleanup = mountNotFoundPage(pageRoot, route);
      else if (route === "/home") cleanup = mountHomePage(pageRoot);
      else if (route === "/market") cleanup = mountMarketPage(pageRoot);
      else if (route === "/settings") cleanup = mountSettingsPage(pageRoot);
      else if (route === "/tasks") cleanup = mountTaskCenterPage(pageRoot);
      else if (route === "/users") cleanup = mountUsersPage(pageRoot);
      else if (route === "/") cleanup = mountNotFoundPage(pageRoot, route);
      else cleanup = mountNotFoundPage(pageRoot, route);
    } catch (err) {
      console.error("page render failed", err);
      cleanup = mountPageError(pageRoot, err);
    }
    state.pageCleanup = typeof cleanup === "function" ? cleanup : null;
  }

  /* ======================================================================
   * Shared events, toasts, small page helpers
   * ==================================================================== */

  var bus = new EventTarget();

  function toast(message, tone, options) {
    var host = $("#toasts");
    if (!host) return;
    var tones = ["info", "success", "warning", "danger"];
    tone = tones.indexOf(tone) >= 0 ? tone : "info";
    var iconName = tone === "success" ? "check" : tone === "warning" ? "warning" : tone === "danger" ? "alert" : "info";
    var el = h("div", {
      class: "toast " + tone,
      attrs: { role: tone === "danger" || tone === "warning" ? "alert" : "status" }
    });
    var iconWrap = h("span", { class: "toast-icon" });
    iconWrap.appendChild(icon(iconName, 16));
    el.appendChild(iconWrap);
    el.appendChild(h("div", { class: "toast-msg", text: message === undefined || message === null ? "" : String(message) }));
    var close = h("button", {
      type: "button",
      class: "toast-close",
      attrs: { "aria-label": "关闭通知" },
      html: '<svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18"/></svg>'
    });
    var removed = false;
    function remove() {
      if (removed) return;
      removed = true;
      if (!el.isConnected) return;
      el.classList.add("leaving");
      setTimeout(function () { el.remove(); }, 200);
    }
    close.addEventListener("click", remove);
    el.appendChild(close);
    host.appendChild(el);
    while (host.children.length > 4) host.removeChild(host.firstChild);
    var timeout = options && typeof options.timeout === "number" ? options.timeout : (tone === "danger" ? 8000 : 4500);
    setTimeout(remove, timeout);
  }

  function alertEl(tone, title, message) {
    var a = document.createElement("np-alert");
    a.setAttribute("tone", tone || "info");
    if (title) a.setAttribute("title", title);
    if (message) a.textContent = message;
    return a;
  }

  function loadingBlock(text) {
    var div = h("div", { class: "loading-block" });
    div.appendChild(spinner());
    div.appendChild(h("span", { text: text || "加载中…" }));
    return div;
  }

  function npCard(heading, options) {
    options = options || {};
    var card = document.createElement("np-card");
    if (heading) card.setAttribute("heading", heading);
    if (options.subheading) card.setAttribute("subheading", options.subheading);
    if (options.icon) card.setAttribute("icon", options.icon);
    if (options.flush) card.setAttribute("flush", "");
    return card;
  }

  function makeBtn(label, options) {
    options = options || {};
    var btn = h("button", {
      type: options.type || "button",
      class: "btn" + (options.tone ? " " + options.tone : "") + (options.small ? " sm" : "") + (options.block ? " block" : ""),
      attrs: { "aria-label": options.ariaLabel || undefined }
    });
    if (options.icon) btn.appendChild(icon(options.icon, options.small ? 14 : 15));
    btn.appendChild(h("span", { text: label }));
    if (options.title) btn.title = options.title;
    if (options.disabled) btn.disabled = true;
    if (typeof options.onClick === "function") btn.addEventListener("click", options.onClick);
    return btn;
  }

  function pageHead(title, subtitle, actions) {
    var head = h("div", { class: "page-head" });
    var wrap = h("div", { class: "page-title-wrap" });
    var h1 = h("h1", { class: "page-title" });
    if (title instanceof Node) h1.appendChild(title);
    else setText(h1, title || "");
    wrap.appendChild(h1);
    if (subtitle) {
      var p = h("p", { class: "page-sub" });
      if (subtitle instanceof Node) p.appendChild(subtitle);
      else setText(p, subtitle);
      wrap.appendChild(p);
    }
    head.appendChild(wrap);
    if (actions && actions.length) {
      var act = h("div", { class: "page-actions" });
      append(act, actions);
      head.appendChild(act);
    }
    return head;
  }

  function stateBadge(stateName) {
    var info = TASK_STATE_INFO[String(stateName || "").toUpperCase()];
    var badge = document.createElement("np-badge");
    badge.setAttribute("tone", info ? info.tone : "neutral");
    badge.textContent = info ? info.label : (stateName ? String(stateName) : "未知");
    return badge;
  }

  function fillCardError(card, title, err, onRetry) {
    clear(card);
    var box = alertEl("danger", title || "加载失败", errorText(err));
    card.appendChild(box);
    if (typeof onRetry === "function") {
      var row = h("div", { class: "row", style: { marginTop: "10px" } });
      row.appendChild(makeBtn("重试", { icon: "refresh", small: true, onClick: onRetry }));
      card.appendChild(row);
    }
  }

  function confirmDialog(options) {
    options = options || {};
    return new Promise(function (resolve) {
      var settled = false;
      var dlg = document.createElement("np-dialog");
      dlg.setAttribute("heading", options.heading || "请确认");
      if (options.size) dlg.setAttribute("size", options.size);
      if (options.message) dlg.appendChild(h("p", { class: "detail-desc", text: options.message }));
      if (options.extraNodes) append(dlg, options.extraNodes);
      var cancel = makeBtn(options.cancelText || "取消", { tone: "ghost" });
      var ok = makeBtn(options.confirmText || "确认", { tone: options.danger ? "danger" : "primary" });
      cancel.setAttribute("slot", "footer");
      ok.setAttribute("slot", "footer");
      dlg.appendChild(cancel);
      dlg.appendChild(ok);
      trackDialog(dlg);
      function finish(result) {
        if (settled) return;
        settled = true;
        resolve(result);
        try { dlg.close(); } catch (e) { /* ignore */ }
      }
      cancel.addEventListener("click", function () { finish(false); });
      ok.addEventListener("click", function () { finish(true); });
      dlg.addEventListener("np-close", function () {
        if (!settled) {
          settled = true;
          resolve(false);
        }
        dlg.remove();
      });
      document.body.appendChild(dlg);
      dlg.open();
      requestAnimationFrame(function () {
        try { (options.danger ? cancel : ok).focus(); } catch (e) { /* ignore */ }
      });
    });
  }

  function parseJsonSafe(text) {
    if (typeof text !== "string") return text;
    try {
      return JSON.parse(text);
    } catch (e) {
      return null;
    }
  }

  function unwrapJob(raw) {
    var obj = raw;
    if (typeof obj === "string") obj = parseJsonSafe(obj);
    if (!obj || typeof obj !== "object") return null;
    if (obj.job && typeof obj.job === "object") obj = obj.job;
    else if (obj.data && typeof obj.data === "object" && (obj.data.id || obj.data.job_id) && !(obj.id || obj.job_id)) obj = obj.data;
    var id = firstString(obj, ["id", "job_id", "jobId"]);
    if (!id) return null;
    return {
      id: id,
      plugin_id: firstString(obj, ["plugin_id", "pluginId"]),
      handler: firstString(obj, ["handler", "entrypoint", "name"]),
      state: firstString(obj, ["state", "status"]).toUpperCase(),
      progress: numOr(pick(obj, ["progress"]), 0),
      created_at: pick(obj, ["created_at", "createdAt"]),
      updated_at: pick(obj, ["updated_at", "updatedAt"]),
      request_id: firstString(obj, ["request_id", "requestId"]),
      error: pick(obj, ["error", "last_error", "error_message"]),
      raw: obj
    };
  }

  async function copyText(text) {
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(String(text));
        return true;
      }
    } catch (e) { /* fall through */ }
    try {
      var ta = document.createElement("textarea");
      ta.value = String(text);
      ta.setAttribute("readonly", "readonly");
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      var ok = document.execCommand("copy");
      ta.remove();
      return ok;
    } catch (e) {
      return false;
    }
  }

  /* ======================================================================
   * Notifications
   * ==================================================================== */

  function notificationsFromStorage() {
    var saved = jsonGet(STORAGE_KEYS.notifications, []);
    if (!Array.isArray(saved)) return [];
    return saved.filter(function (n) { return n && typeof n === "object" && (n.title || n.message); }).slice(0, MAX_NOTIFICATIONS).map(function (n) {
      return {
        id: str(n.id),
        title: str(n.title) || "系统通知",
        message: str(n.message),
        level: str(n.level).toLowerCase(),
        time: n.time || new Date().toISOString(),
        read: n.read !== false
      };
    });
  }

  function persistNotifications() {
    jsonSet(STORAGE_KEYS.notifications, state.notifications.map(function (n) {
      return { id: n.id, title: n.title, message: n.message, level: n.level, time: n.time, read: n.read };
    }));
  }

  function notificationTone(level) {
    var l = String(level || "").toLowerCase();
    if (l === "error" || l === "danger" || l === "critical" || l === "fatal") return "danger";
    if (l === "warn" || l === "warning") return "warning";
    if (l === "success" || l === "ok") return "success";
    return "info";
  }

  function normalizeNotification(raw, fallbackTime) {
    var obj = raw;
    if (typeof obj === "string") obj = parseJsonSafe(obj);
    if (!obj || typeof obj !== "object") return null;
    if (obj.notification && typeof obj.notification === "object") obj = obj.notification;
    else if (obj.data && typeof obj.data === "object" && (obj.data.title || obj.data.message) && !(obj.title || obj.message)) obj = obj.data;
    var title = firstString(obj, ["title", "subject", "name"]) || "系统通知";
    var message = firstString(obj, ["message", "body", "text", "content"]);
    if (!message && !firstString(obj, ["title", "subject", "name"])) return null;
    return {
      id: firstString(obj, ["id", "notification_id", "notificationId"]),
      title: title,
      message: message,
      level: firstString(obj, ["level", "severity", "tone"]).toLowerCase(),
      time: pick(obj, ["time", "timestamp", "created_at", "createdAt", "at"]) || fallbackTime || new Date().toISOString(),
      read: false
    };
  }

  function notificationKey(n) {
    return n.id ? "id:" + n.id : [n.title, n.message, String(n.time)].join("|");
  }

  function addNotification(n, options) {
    if (!n) return;
    var key = notificationKey(n);
    if (state.seenNotificationKeys.has(key)) return;
    state.seenNotificationKeys.add(key);
    state.notifications.unshift(n);
    while (state.notifications.length > MAX_NOTIFICATIONS) state.notifications.pop();
    persistNotifications();
    renderNotifications();
    updateNotificationCount();
    var tone = notificationTone(n.level);
    if (!options || options.toast !== false) {
      var text = n.title && n.message ? n.title + "：" + n.message : (n.title || n.message);
      toast(text, tone);
    }
  }

  function renderNotifications() {
    var list = $("#notifications-list");
    if (!list) return;
    clear(list);
    if (!state.notifications.length) {
      list.appendChild(h("div", { class: "notifications-empty", text: "暂无通知" }));
      return;
    }
    state.notifications.forEach(function (n) {
      var item = h("div", { class: "notification-item" + (n.read ? " read" : "") });
      var dot = h("span", { class: "notification-dot", attrs: { "aria-hidden": "true" } });
      var body = h("div", { class: "notification-body" });
      body.appendChild(h("div", { class: "notification-title", text: n.title || "系统通知" }));
      if (n.message) body.appendChild(h("div", { class: "notification-msg", text: n.message }));
      body.appendChild(h("div", { class: "notification-time", text: formatRelative(n.time) || formatTime(n.time) }));
      item.appendChild(dot);
      item.appendChild(body);
      list.appendChild(item);
    });
  }

  function unreadNotifications() {
    return state.notifications.filter(function (n) { return !n.read; }).length;
  }

  function updateNotificationCount() {
    var badge = $("#notif-count");
    var btn = $("#btn-notifications");
    if (!badge) return;
    var unread = unreadNotifications();
    badge.hidden = unread <= 0;
    badge.textContent = unread > 99 ? "99+" : String(unread);
    if (btn) {
      btn.setAttribute("aria-label", unread > 0 ? "通知（" + unread + " 条未读）" : "通知");
    }
  }

  function openNotifications() {
    var panel = $("#notifications-panel");
    var btn = $("#btn-notifications");
    if (!panel) return;
    closeUserMenu();
    panel.hidden = false;
    if (btn) btn.setAttribute("aria-expanded", "true");
    var changed = false;
    state.notifications.forEach(function (n) {
      if (!n.read) {
        n.read = true;
        changed = true;
      }
    });
    if (changed) {
      persistNotifications();
      renderNotifications();
      updateNotificationCount();
    }
  }

  function closeNotifications() {
    var panel = $("#notifications-panel");
    var btn = $("#btn-notifications");
    if (!panel) return;
    panel.hidden = true;
    if (btn) btn.setAttribute("aria-expanded", "false");
  }

  function toggleNotifications() {
    var panel = $("#notifications-panel");
    if (!panel) return;
    if (panel.hidden) openNotifications();
    else closeNotifications();
  }

  function clearNotifications() {
    state.notifications = [];
    state.seenNotificationKeys.clear();
    persistNotifications();
    renderNotifications();
    updateNotificationCount();
  }

  /* ======================================================================
   * SSE + task summary
   * ==================================================================== */

  function updateSSEIndicator(connected) {
    var dot = $("#sse-dot");
    if (!dot) return;
    dot.classList.toggle("online", !!connected);
    dot.classList.toggle("offline", !connected);
    dot.title = connected ? "事件流已连接" : "事件流未连接，正在重试";
  }

  function setupSSE() {
    closeSSE();
    if (typeof EventSource === "undefined") {
      updateSSEIndicator(false);
      return;
    }
    var es;
    try {
      es = new EventSource(API_BASE + "/events/stream");
    } catch (e) {
      updateSSEIndicator(false);
      return;
    }
    state.sse = es;
    es.onopen = function () {
      state.sseConnected = true;
      updateSSEIndicator(true);
    };
    es.onerror = function () {
      state.sseConnected = false;
      updateSSEIndicator(false);
    };
    es.addEventListener("ready", function () {
      state.sseConnected = true;
      updateSSEIndicator(true);
    });
    es.addEventListener("job", function (ev) { handleSseJob(ev.data); });
    es.addEventListener("notification", function (ev) { handleSseNotification(ev.data); });
    es.addEventListener("audit", function () { /* reserved for future UI */ });
    es.addEventListener("message", function (ev) {
      var data = parseJsonSafe(ev.data);
      if (!data || typeof data !== "object") return;
      var type = str(data.type || data.event).toLowerCase();
      if (type === "job" || data.job) handleSseJob(data.job || data.data || data);
      else if (type === "notification" || data.notification) handleSseNotification(data.notification || data.data || data);
    });
  }

  function closeSSE() {
    if (state.sse) {
      try { state.sse.close(); } catch (e) { /* ignore */ }
      state.sse = null;
    }
    state.sseConnected = false;
    updateSSEIndicator(false);
  }

  function handleSseJob(raw) {
    var job = unwrapJob(raw);
    if (!job) return;
    var previous = state.jobStates.get(job.id);
    state.jobStates.set(job.id, job.state);
    if (previous && previous !== job.state && ACTIVE_TASK_STATES.has(previous) && !ACTIVE_TASK_STATES.has(job.state)) {
      var info = TASK_STATE_INFO[job.state];
      var label = info ? info.label : job.state;
      var tone = job.state === "SUCCEEDED" ? "success" : job.state === "FAILED" ? "danger" : "info";
      toast("任务 " + job.id + " " + label, tone);
    }
    try {
      bus.dispatchEvent(new CustomEvent("job", { detail: job }));
    } catch (e) { /* ignore */ }
    if (state.taskRefreshTimer) clearTimeout(state.taskRefreshTimer);
    state.taskRefreshTimer = setTimeout(function () {
      state.taskRefreshTimer = null;
      refreshTaskSummary();
    }, 700);
  }

  function handleSseNotification(raw) {
    var n = normalizeNotification(raw);
    if (n) addNotification(n);
  }

  function updateTaskIndicator() {
    var badge = $("#task-count");
    var btn = $("#btn-tasks");
    if (!badge || !btn) return;
    var active = state.taskSummaryActive || 0;
    if (state.authenticated && active > 0) {
      badge.hidden = false;
      badge.textContent = active > 99 ? "99+" : String(active);
      btn.setAttribute("aria-label", "任务中心，" + active + " 个活动任务");
      btn.title = "任务中心 · " + active + " 个活动任务";
    } else {
      badge.hidden = true;
      btn.setAttribute("aria-label", "任务中心");
      btn.title = "任务中心";
    }
  }

  async function refreshTaskSummary() {
    if (!state.authenticated) return;
    try {
      var data = await apiGet("/tasks");
      if (!state.authenticated) return;
      var list = asArray(data, ["tasks", "items", "jobs"]);
      var active = 0;
      list.forEach(function (item) {
        var job = unwrapJob(item);
        if (job && ACTIVE_TASK_STATES.has(job.state)) active++;
      });
      state.taskSummaryActive = active;
      state.taskSummaryError = false;
      state.taskSummaryLoaded = true;
    } catch (err) {
      if (isAbort(err)) return;
      if (err && err.name === "ApiError" && err.status === 401) return;
      state.taskSummaryError = true;
      state.taskSummaryLoaded = true;
      state.taskSummaryActive = 0;
    }
    updateTaskIndicator();
  }

  function startTaskSummaryLoop() {
    stopTaskSummaryLoop();
    refreshTaskSummary();
    state.taskSummaryTimer = setInterval(function () {
      if (document.visibilityState === "visible") refreshTaskSummary();
    }, 30000);
  }

  function stopTaskSummaryLoop() {
    if (state.taskSummaryTimer) {
      clearInterval(state.taskSummaryTimer);
      state.taskSummaryTimer = null;
    }
    if (state.taskRefreshTimer) {
      clearTimeout(state.taskRefreshTimer);
      state.taskRefreshTimer = null;
    }
    state.taskSummaryActive = 0;
    state.taskSummaryError = false;
    state.taskSummaryLoaded = false;
  }

  /* ======================================================================
   * Command palette / menu search
   * ==================================================================== */

  function collectPaletteItems() {
    var items = [];
    var seen = new Set();
    function add(entry, groupTitle) {
      if (!entry || !entry.route || seen.has(entry.route)) return;
      seen.add(entry.route);
      var isHome = state.homeTarget && entry.route === state.homeTarget;
      items.push({
        title: isHome ? "首页" : entry.title,
        group: isHome ? "快捷入口" : (groupTitle || (SHELL_PAGES[entry.route] ? "快捷入口" : "插件页面")),
        route: entry.route,
        icon: entry.icon || "file"
      });
    }
    if (!state.nav) return items;
    state.nav.fixed.forEach(function (entry) {
      if (entry.home) add(entry, "");
    });
    state.nav.groups.forEach(function (group) {
      group.items.forEach(function (entry) { add(entry, group.title); });
    });
    state.nav.fixed.forEach(function (entry) {
      if (!entry.home) add(entry, "快捷入口");
    });
    return items;
  }

  function openPalette() {
    if (!state.authenticated) return;
    var dialog = $("#palette");
    if (!dialog) return;
    closeUserMenu();
    closeNotifications();
    state.paletteItems = collectPaletteItems();
    state.paletteIndex = 0;
    var input = $("#palette-input");
    if (input) input.value = "";
    renderPalette();
    if (typeof dialog.showModal === "function") {
      try {
        if (!dialog.open) dialog.showModal();
      } catch (e) { /* ignore */ }
    } else {
      dialog.setAttribute("open", "");
    }
    if (input) {
      input.focus();
      input.select();
    }
  }

  function closePalette() {
    var dialog = $("#palette");
    if (!dialog) return;
    if (dialog.open) {
      try { dialog.close(); } catch (e) { /* ignore */ }
    } else if (dialog.hasAttribute("open")) {
      dialog.removeAttribute("open");
    }
  }

  function paletteQuery() {
    var input = $("#palette-input");
    return input ? input.value.trim().toLowerCase() : "";
  }

  function renderPalette() {
    var list = $("#palette-list");
    var input = $("#palette-input");
    if (!list) return;
    var q = paletteQuery();
    var items = state.paletteItems.filter(function (item) {
      if (!q) return true;
      return (item.title + " " + item.group + " " + item.route).toLowerCase().indexOf(q) >= 0;
    });
    state.paletteVisible = items;
    if (state.paletteIndex >= items.length) state.paletteIndex = Math.max(0, items.length - 1);
    clear(list);
    if (!items.length) {
      list.appendChild(h("div", { class: "palette-empty", text: q ? "没有找到匹配的菜单或页面" : "暂无可导航的页面" }));
      if (input) input.removeAttribute("aria-activedescendant");
      return;
    }
    var lastGroup = null;
    items.forEach(function (item, index) {
      if (item.group !== lastGroup) {
        lastGroup = item.group;
        list.appendChild(h("div", { class: "palette-group-label", text: item.group || "导航" }));
      }
      var button = h("button", {
        type: "button",
        class: "palette-item" + (index === state.paletteIndex ? " active" : ""),
        attrs: { role: "option", id: "palette-item-" + index, "aria-selected": index === state.paletteIndex ? "true" : "false" },
        dataset: { index: String(index) }
      });
      var iconWrap = h("span", { class: "palette-item-icon" });
      iconWrap.appendChild(icon(item.icon || "file", 17));
      button.appendChild(iconWrap);
      button.appendChild(h("span", { class: "palette-item-title", text: item.title }));
      button.appendChild(h("span", { class: "palette-item-hint", text: item.group || "" }));
      button.addEventListener("mouseenter", function () {
        state.paletteIndex = index;
        updatePaletteActive(false);
      });
      button.addEventListener("click", function () { choosePalette(index); });
      list.appendChild(button);
    });
    if (input) input.setAttribute("aria-activedescendant", "palette-item-" + state.paletteIndex);
  }

  function updatePaletteActive(scroll) {
    var list = $("#palette-list");
    if (!list) return;
    var buttons = list.querySelectorAll(".palette-item");
    for (var i = 0; i < buttons.length; i++) {
      var active = i === state.paletteIndex;
      buttons[i].classList.toggle("active", active);
      buttons[i].setAttribute("aria-selected", active ? "true" : "false");
    }
    var input = $("#palette-input");
    if (input) input.setAttribute("aria-activedescendant", "palette-item-" + state.paletteIndex);
    if (scroll) {
      var el = buttons[state.paletteIndex];
      if (el && typeof el.scrollIntoView === "function") {
        try { el.scrollIntoView({ block: "nearest" }); } catch (e) { /* ignore */ }
      }
    }
  }

  function choosePalette(index) {
    var items = state.paletteVisible || [];
    var item = items[index];
    if (!item) return;
    closePalette();
    go(item.route);
  }

  /* ======================================================================
   * Notification / user menu dropdown helpers
   * ==================================================================== */

  function openUserMenu() {
    var menu = $("#user-dropdown");
    var btn = $("#btn-user-menu");
    if (!menu) return;
    closeNotifications();
    menu.hidden = false;
    if (btn) btn.setAttribute("aria-expanded", "true");
  }

  function closeUserMenu() {
    var menu = $("#user-dropdown");
    var btn = $("#btn-user-menu");
    if (!menu) return;
    menu.hidden = true;
    if (btn) btn.setAttribute("aria-expanded", "false");
  }

  function toggleUserMenu() {
    var menu = $("#user-dropdown");
    if (!menu) return;
    if (menu.hidden) openUserMenu();
    else closeUserMenu();
  }

  /* ======================================================================
   * Plugin iframe host + bridge proxy
   * ==================================================================== */

  function randomHex(bytes) {
    var arr = new Uint8Array(bytes);
    if (window.crypto && typeof window.crypto.getRandomValues === "function") {
      window.crypto.getRandomValues(arr);
    } else {
      for (var i = 0; i < arr.length; i++) arr[i] = Math.floor(Math.random() * 256);
    }
    var out = "";
    for (var j = 0; j < arr.length; j++) out += (arr[j] < 16 ? "0" : "") + arr[j].toString(16);
    return out;
  }

  function makeNonce() {
    return randomHex(24);
  }

  function safeUserForFrame() {
    var u = state.user || {};
    return {
      id: u.id || "",
      username: u.username || "",
      display_name: u.display_name || u.username || "",
      role: u.role || ""
    };
  }

  function postToActiveFrame(message) {
    var rec = state.activeFrame;
    if (!rec || rec.destroyed) return;
    try {
      rec.iframe.contentWindow.postMessage(message, "*");
    } catch (e) { /* iframe may already be gone */ }
  }

  function jsonByteLength(text) {
    try {
      if (typeof TextEncoder === "function") return new TextEncoder().encode(text).length;
    } catch (e) { /* fall through */ }
    return text.length;
  }

  function respondToFrame(rec, requestId, ok, data, error, nonceAtRequest) {
    if (!rec || rec.destroyed || state.activeFrame !== rec) return;
    if (nonceAtRequest && rec.nonce !== nonceAtRequest) return;
    var message = {
      protocol: PROTOCOL,
      type: "plugin.result",
      nonce: rec.nonce,
      request_id: requestId,
      ok: !!ok,
      data: ok ? data : null,
      error: ok ? null : (error || { code: "PLUGIN_ERROR", message: "插件调用失败", retryable: false })
    };
    try {
      rec.iframe.contentWindow.postMessage(message, "*");
    } catch (e) { /* ignore */ }
  }

  async function invokePluginForFrame(rec, requestId, method, args, nonceAtRequest) {
    try {
      var data = await apiPost(
        "/plugins/" + encodeURIComponent(rec.pluginId) + "/invoke/" + encodeURIComponent(method),
        args
      );
      respondToFrame(rec, requestId, true, data, null, nonceAtRequest);
    } catch (err) {
      if (isAbort(err)) return;
      var info = displayError(err);
      var apiErr = err && err.name === "ApiError" ? err : null;
      respondToFrame(rec, requestId, false, null, {
        code: info.code || "PLUGIN_ERROR",
        message: info.message || "插件调用失败",
        retryable: apiErr ? !!apiErr.retryable : false
      }, nonceAtRequest);
    }
  }

  function handleFrameMessage(event) {
    var rec = state.activeFrame;
    if (!rec || rec.destroyed) return;
    if (!rec.iframe || event.source !== rec.iframe.contentWindow) return;
    var data = event.data;
    if (!data || typeof data !== "object" || data.protocol !== PROTOCOL) return;
    if (data.type !== "plugin.invoke") return;
    if (data.nonce !== rec.nonce) return;
    if (data.plugin_id !== rec.pluginId) return;
    var requestId = data.request_id;
    if (typeof requestId !== "string" || requestId.length < 4 || requestId.length > 128) return;
    var method = data.method;
    if (typeof method !== "string" || method.length > 64 || !/^[A-Za-z0-9_.-]+$/.test(method)) {
      respondToFrame(rec, requestId, false, null, { code: "INVALID_ARGUMENT", message: "非法的插件方法名", retryable: false }, rec.nonce);
      return;
    }
    var args = data.args === undefined ? {} : data.args;
    if (args === null || typeof args !== "object") {
      respondToFrame(rec, requestId, false, null, { code: "INVALID_ARGUMENT", message: "插件请求参数必须是对象", retryable: false }, rec.nonce);
      return;
    }
    var json;
    try {
      json = JSON.stringify(args);
    } catch (e) {
      respondToFrame(rec, requestId, false, null, { code: "INVALID_ARGUMENT", message: "插件请求参数无法序列化", retryable: false }, rec.nonce);
      return;
    }
    if (typeof json !== "string") {
      respondToFrame(rec, requestId, false, null, { code: "INVALID_ARGUMENT", message: "插件请求参数无效", retryable: false }, rec.nonce);
      return;
    }
    if (jsonByteLength(json) > MAX_PLUGIN_ARGS_BYTES) {
      respondToFrame(rec, requestId, false, null, { code: "REQUEST_TOO_LARGE", message: "插件请求参数超过 512 KiB 限制", retryable: false }, rec.nonce);
      return;
    }
    var nonce = rec.nonce;
    invokePluginForFrame(rec, requestId, method, args, nonce);
  }

  function mountPluginPage(pageRoot, info, route) {
    var page = h("div", { class: "page plugin-page" });
    var head = h("div", { class: "plugin-page-head" });
    head.appendChild(h("h1", { class: "plugin-page-title", text: info.title || "插件页面" }));
    head.appendChild(h("span", { class: "plugin-id", text: info.pluginId }));
    if (info.pluginVersion) {
      var versionBadge = document.createElement("np-badge");
      versionBadge.setAttribute("tone", "neutral");
      versionBadge.textContent = "v" + info.pluginVersion;
      head.appendChild(versionBadge);
    }
    head.appendChild(h("span", { class: "spacer" }));
    var openBtn = makeBtn("新窗口打开", {
      icon: "external",
      small: true,
      title: "在新标签页中打开插件页面",
      onClick: function () {
        // Open the full panel shell on the plugin route so the iframe bridge,
        // session, theme and navigation are available in the new window.
        var url = "/#/plugins/" + encodeURIComponent(info.pluginId) + "/" + encodeURIComponent(info.routeId);
        window.open(url, "_blank", "noopener,noreferrer");
      }
    });
    var refreshBtn = makeBtn("刷新页面", {
      icon: "refresh",
      small: true,
      title: "重新加载插件页面",
      onClick: function () { reloadFrame(true); }
    });
    head.appendChild(openBtn);
    head.appendChild(refreshBtn);
    page.appendChild(head);

    var wrap = h("div", { class: "plugin-frame-wrap" });
    var loading = h("div", { class: "plugin-frame-loading", attrs: { role: "status" } });
    loading.appendChild(spinner());
    loading.appendChild(h("span", { text: "正在加载插件页面…" }));
    var frame = document.createElement("iframe");
    frame.className = "plugin-frame";
    frame.setAttribute("sandbox", "allow-scripts");
    frame.setAttribute("referrerpolicy", "no-referrer");
    frame.setAttribute("title", (info.title || "插件页面") + "（" + info.pluginId + "）");
    wrap.appendChild(frame);
    wrap.appendChild(loading);
    page.appendChild(wrap);
    pageRoot.appendChild(page);

    var record = {
      iframe: frame,
      pluginId: info.pluginId,
      routeId: info.routeId,
      nonce: "",
      loaded: false,
      destroyed: false
    };

    function buildSrc(bust) {
      var src = "/plugins/" + encodeURIComponent(info.pluginId) + "/ui/index.html?route=" + encodeURIComponent(info.routeId);
      if (bust) src += "&_np=" + Date.now().toString(36);
      return src;
    }

    function postInit() {
      if (!record || record.destroyed || state.activeFrame !== record) return;
      record.nonce = makeNonce();
      try {
        frame.contentWindow.postMessage({
          protocol: PROTOCOL,
          type: "shell.init",
          nonce: record.nonce,
          plugin_id: info.pluginId,
          route: info.routeId,
          user: safeUserForFrame(),
          theme: state.theme
        }, "*");
      } catch (e) { /* frame may not be ready */ }
    }

    function onFrameLoad() {
      if (!record || record.destroyed || state.activeFrame !== record) return;
      record.loaded = true;
      loading.classList.add("done");
      postInit();
    }

    function reloadFrame(bust) {
      if (record) {
        record.destroyed = true;
        record.nonce = "";
      }
      loading.classList.remove("done");
      record = {
        iframe: frame,
        pluginId: info.pluginId,
        routeId: info.routeId,
        nonce: "",
        loaded: false,
        destroyed: false
      };
      state.activeFrame = record;
      frame.src = buildSrc(bust);
    }

    frame.addEventListener("load", onFrameLoad);
    state.activeFrame = record;
    frame.src = buildSrc(true);

    return function cleanup() {
      if (state.activeFrame === record) state.activeFrame = null;
      if (state.activeFrame && state.activeFrame.iframe === frame) state.activeFrame = null;
      record.destroyed = true;
      record.nonce = "";
      try { frame.removeEventListener("load", onFrameLoad); } catch (e) { /* ignore */ }
      try { frame.remove(); } catch (e) { /* ignore */ }
    };
  }

  function mountPageError(pageRoot, err) {
    var page = h("div", { class: "page" });
    var box = alertEl("danger", "页面加载失败", errorText(err));
    page.appendChild(box);
    pageRoot.appendChild(page);
    return null;
  }

  function mountNotFoundPage(pageRoot, route) {
    var page = h("div", { class: "page" });
    var empty = document.createElement("np-empty");
    empty.setAttribute("heading", "页面不存在");
    empty.setAttribute("description", "找不到页面「" + route + "」。它可能已被移除，或当前账户没有访问权限。");
    empty.setAttribute("icon", "search");
    var action = makeBtn("返回首页", { tone: "primary", icon: "home", onClick: function () { go("/"); } });
    action.setAttribute("slot", "actions");
    empty.appendChild(action);
    page.appendChild(empty);
    pageRoot.appendChild(page);
    return null;
  }

  /* ======================================================================
   * Tracked dialogs (closed automatically when the page is unmounted)
   * ==================================================================== */

  var trackedDialogs = new Set();

  function trackDialog(dlg) {
    if (!dlg) return dlg;
    trackedDialogs.add(dlg);
    dlg.addEventListener("np-close", function () {
      trackedDialogs.delete(dlg);
      try { dlg.remove(); } catch (e) { /* ignore */ }
    });
    return dlg;
  }

  function closeTrackedDialogs() {
    var list = Array.from(trackedDialogs);
    trackedDialogs.clear();
    list.forEach(function (dlg) {
      try { if (dlg.isOpen && typeof dlg.close === "function") dlg.close(); } catch (e) { /* ignore */ }
      try { dlg.remove(); } catch (e) { /* ignore */ }
    });
  }

  /* ======================================================================
   * Market page
   * ==================================================================== */

  function normalizeMarketVersion(raw) {
    if (typeof raw === "string") {
      return { version: raw, channel: "", platforms: [], size_bytes: 0, sha256: "", signature_url: "", key_id: "", min_core_version: "", archive_url: "" };
    }
    if (!raw || typeof raw !== "object") return null;
    var version = firstString(raw, ["version", "tag", "name"]);
    if (!version) return null;
    return {
      version: version,
      channel: firstString(raw, ["channel", "release_channel", "releaseChannel"]),
      platforms: stringList(pick(raw, ["platforms"])),
      size_bytes: numOr(pick(raw, ["size_bytes", "sizeBytes", "size", "bytes"]), 0),
      sha256: firstString(raw, ["sha256", "digest", "checksum"]),
      signature_url: firstString(raw, ["signature_url", "signatureUrl", "signature", "sig"]),
      key_id: firstString(raw, ["key_id", "keyId", "signer_key_id"]),
      min_core_version: firstString(raw, ["min_core_version", "minCoreVersion"]),
      archive_url: firstString(raw, ["archive_url", "archiveUrl", "download_url", "url"]),
      yanked: toBool(pick(raw, ["yanked", "deprecated"]))
    };
  }

  function analyzeSignature(raw, versions) {
    var rawSig = pick(raw, ["signature_status", "signatureStatus", "signature", "signature_verified", "signatureVerified", "verified", "signed"]);
    var status = "unknown";
    if (typeof rawSig === "boolean") status = rawSig ? "verified" : "unverified";
    else if (typeof rawSig === "string") {
      var s = rawSig.toLowerCase();
      if (s === "verified" || s === "valid" || s === "trusted" || s === "ok" || s === "true") status = "verified";
      else if (s.indexOf("invalid") >= 0 || s.indexOf("fail") >= 0 || s.indexOf("bad") >= 0 || s === "false") status = "invalid";
      else if (s.indexOf("pending") >= 0) status = "pending";
      else if (s.indexOf("unverified") >= 0 || s.indexOf("unsigned") >= 0 || s.indexOf("unknown") >= 0 || s.indexOf("none") >= 0 || s.indexOf("missing") >= 0) status = "unverified";
    }
    if (status === "unknown") {
      if (versions.length) {
        var signed = versions.filter(function (v) { return !!v.signature_url || !!v.key_id; }).length;
        if (signed === versions.length) status = "declared";
        else if (signed === 0) status = "unsigned";
        else status = "partial";
      } else {
        status = "unknown";
      }
    }
    var table = {
      verified: { label: "签名有效", tone: "success" },
      invalid: { label: "签名无效", tone: "danger" },
      unverified: { label: "签名未验证", tone: "warning" },
      unsigned: { label: "未签名", tone: "warning" },
      partial: { label: "部分版本已签名", tone: "warning" },
      pending: { label: "待验证", tone: "neutral" },
      declared: { label: "已声明签名", tone: "info" },
      unknown: { label: "签名未知", tone: "neutral" }
    };
    var info = table[status] || table.unknown;
    var keyId = firstString(raw, ["key_id", "keyId", "signer_key_id"]);
    if (!keyId) {
      for (var i = 0; i < versions.length; i++) {
        if (versions[i].key_id) { keyId = versions[i].key_id; break; }
      }
    }
    return { status: status, label: info.label, tone: info.tone, keyId: keyId };
  }

  function normalizeMarketPlugin(raw, fallbackSource) {
    if (typeof raw === "string") raw = { id: raw };
    if (!raw || typeof raw !== "object") return null;
    var id = firstString(raw, ["id", "plugin_id", "pluginId", "slug"]);
    if (!id) return null;
    var versionsRaw = [];
    if (Array.isArray(raw.versions)) versionsRaw = raw.versions;
    else if (Array.isArray(raw.releases)) versionsRaw = raw.releases;
    var versions = versionsRaw.map(normalizeMarketVersion).filter(Boolean);
    if (versions.length) {
      versions.sort(function (a, b) {
        if (a.version === b.version) return 0;
        return a.version.localeCompare(b.version, "en", { numeric: true });
      });
    }
    var latest = firstString(raw, ["latest_stable", "latestStable", "latest_beta", "latestBeta", "latest", "latest_version", "version"]);
    if (!latest && versions.length) latest = versions[versions.length - 1].version;
    var latestVersion = null;
    for (var i = 0; i < versions.length; i++) {
      if (versions[i].version === latest) { latestVersion = versions[i]; break; }
    }
    if (!latestVersion && versions.length) latestVersion = versions[versions.length - 1];
    var platforms = stringList(pick(raw, ["platforms"]));
    if (!platforms.length && latestVersion) platforms = latestVersion.platforms.slice();
    if (!platforms.length) {
      versions.forEach(function (v) {
        v.platforms.forEach(function (p) {
          if (platforms.indexOf(p) < 0) platforms.push(p);
        });
      });
    }
    var capabilities = stringList(pick(raw, ["capabilities", "required_capabilities", "requiredCapabilities", "permissions", "permission"]));
    var size = numOr(pick(raw, ["size_bytes", "sizeBytes", "size"]), 0);
    if (!size && latestVersion) size = latestVersion.size_bytes;
    var installedVersion = firstString(raw, ["installed_version", "installedVersion", "current_version", "currentVersion"]);
    var signature = analyzeSignature(raw, versions);
    return {
      id: id,
      name: firstString(raw, ["name", "title", "display_name", "displayName"]) || id,
      description: firstString(raw, ["description", "summary"]),
      author: firstString(raw, ["author", "vendor", "publisher"]),
      category: firstString(raw, ["category"]),
      repository: firstString(raw, ["repository", "repo_url", "repository_url", "homepage"]),
      source_id: firstString(raw, ["source_id", "sourceId", "source", "market_id", "marketId"]) || fallbackSource || "",
      source_name: firstString(raw, ["source_name", "sourceName"]),
      latest: latest,
      versions: versions,
      latestVersion: latestVersion,
      platforms: platforms,
      size_bytes: size,
      capabilities: capabilities,
      signature: signature,
      installed_version: installedVersion,
      installed: toBool(pick(raw, ["installed"])) || !!installedVersion,
      channel: firstString(raw, ["channel"]),
      license: firstString(raw, ["license"]),
      raw: raw
    };
  }

  function normalizeMarketSource(raw) {
    if (!raw || typeof raw !== "object") return null;
    var repo = firstString(raw, ["repo_url", "repoUrl", "url"]);
    var id = firstString(raw, ["id", "source_id", "sourceId"]) || repo;
    if (!id) return null;
    return {
      id: id,
      name: firstString(raw, ["name", "title", "label"]) || id,
      repo_url: repo,
      ref: firstString(raw, ["ref", "branch", "revision"]),
      index_path: firstString(raw, ["index_path", "indexPath", "index"]) || "index.json",
      enabled: raw.enabled === undefined ? true : toBool(raw.enabled),
      trust_key_id: firstString(raw, ["trust_key_id", "trustKeyId", "key_id", "keyId"]),
      trust_fingerprint: firstString(raw, ["trust_fingerprint", "trustFingerprint", "trust_public_key_fingerprint", "public_key_fingerprint", "key_fingerprint", "fingerprint", "trust_key_fingerprint"]),
      public_key: firstString(raw, ["public_key", "publicKey"]),
      refresh_interval_minutes: numOr(pick(raw, ["refresh_interval_minutes", "refreshIntervalMinutes"]), null),
      status: firstString(raw, ["status", "state"]),
      updated_at: pick(raw, ["updated_at", "updatedAt", "last_refresh", "last_refresh_at", "lastRefreshAt"]),
      last_error: firstString(raw, ["last_error", "lastError"]),
      cached: toBool(pick(raw, ["cached"])),
      official: toBool(pick(raw, ["official"])),
      raw: raw
    };
  }

  function platformSummary(platforms) {
    if (!platforms || !platforms.length) return "—";
    if (platforms.length <= 2) return platforms.join("、");
    return platforms.slice(0, 2).join("、") + " 等 " + platforms.length + " 项";
  }

  function openMarketInstallDialog(plugin, preselectVersion, onInstalled) {
    var dlg = document.createElement("np-dialog");
    dlg.setAttribute("heading", "安装 " + (plugin.name || plugin.id));
    dlg.setAttribute("size", "lg");
    trackDialog(dlg);
    var body = h("div", { class: "detail-block" });
    dlg.appendChild(body);
    var summary = h("div", { class: "meta-line" });
    summary.appendChild(h("span", { class: "plugin-id", text: plugin.id }));
    if (plugin.author) summary.appendChild(h("span", { text: "作者 " + plugin.author }));
    if (plugin.category) summary.appendChild(h("span", { text: "分类 " + plugin.category }));
    body.appendChild(summary);
    if (plugin.description) body.appendChild(h("p", { class: "detail-desc", text: plugin.description }));

    var signatureTone = plugin.signature.tone;
    if (signatureTone === "danger") {
      body.appendChild(alertEl("danger", "签名无效", "该插件记录的签名校验失败，不能安装。请更换可信市场源或联系插件作者。"));
    } else if (signatureTone === "warning" || signatureTone === "neutral") {
      body.appendChild(alertEl("warning", "签名状态：" + plugin.signature.label, "安装时核心仍会校验插件包签名与摘要；如签名不被信任，安装将被拒绝。"));
    } else {
      body.appendChild(alertEl(signatureTone === "success" ? "success" : "info", "签名状态：" + plugin.signature.label + (plugin.signature.keyId ? " · 密钥 " + plugin.signature.keyId : ""), ""));
    }

    var versionOptions = plugin.versions.map(function (v) {
      return { version: v.version, label: v.version + (v.channel ? "（" + v.channel + "）" : "") + (v.yanked ? " · 已撤回" : "") };
    });
    if (!versionOptions.length && plugin.latest) versionOptions.push({ version: plugin.latest, label: plugin.latest });
    if (!versionOptions.length) {
      body.appendChild(alertEl("info", "缺少版本信息", "市场记录没有提供可安装的版本，请先刷新市场索引或检查市场源。"));
    }
    var versionField = h("label", { class: "field" });
    versionField.appendChild(h("span", { class: "field-label", text: "安装版本" }));
    var select = h("select", { class: "select" });
    versionOptions.forEach(function (option) {
      select.appendChild(h("option", { value: option.version, text: option.label }));
    });
    if (preselectVersion) select.value = preselectVersion;
    if (!select.value && plugin.latest) select.value = plugin.latest;
    versionField.appendChild(select);
    body.appendChild(versionField);

    var versionInfo = h("div", { class: "version-card" });
    body.appendChild(versionInfo);
    function selectedVersion() {
      for (var i = 0; i < plugin.versions.length; i++) {
        if (plugin.versions[i].version === select.value) return plugin.versions[i];
      }
      return null;
    }
    function renderVersionInfo() {
      clear(versionInfo);
      var v = selectedVersion();
      if (!v) {
        versionInfo.appendChild(h("div", { class: "version-meta", text: "版本详情不可用，安装时将使用核心校验结果。" }));
        return;
      }
      var head = h("div", { class: "version-head" });
      head.appendChild(h("span", { class: "version-name", text: v.version }));
      if (v.channel) {
        var ch = document.createElement("np-badge");
        ch.setAttribute("tone", "neutral");
        ch.textContent = v.channel;
        head.appendChild(ch);
      }
      if (v.yanked) {
        var yanked = document.createElement("np-badge");
        yanked.setAttribute("tone", "warning");
        yanked.textContent = "已撤回";
        head.appendChild(yanked);
      }
      versionInfo.appendChild(head);
      var meta = h("div", { class: "version-meta" });
      meta.textContent = "平台：" + platformSummary(v.platforms) + " · 大小：" + formatBytes(v.size_bytes) + " · 签名：" + (v.signature_url || v.key_id ? "已声明" : "未声明") + (v.key_id ? "（" + v.key_id + "）" : "");
      versionInfo.appendChild(meta);
      if (v.sha256) versionInfo.appendChild(h("div", { class: "version-meta break", text: "SHA-256：" + v.sha256 }));
      if (v.min_core_version) versionInfo.appendChild(h("div", { class: "version-meta", text: "最低核心版本：" + v.min_core_version }));
    }
    select.addEventListener("change", renderVersionInfo);
    renderVersionInfo();

    var sectionTitle = h("h3", { class: "detail-section-title", text: "申请的权限" });
    body.appendChild(sectionTitle);
    var caps = plugin.capabilities || [];
    if (caps.length) {
      var chipList = h("div", { class: "chip-list" });
      caps.forEach(function (cap) { chipList.appendChild(h("span", { class: "chip", text: cap, title: cap })); });
      body.appendChild(chipList);
    } else {
      body.appendChild(h("div", { class: "version-meta", text: "市场记录未声明额外权限；实际权限以插件包内 manifest 为准。" }));
    }
    var approveCheck = null;
    if (caps.length) {
      var checkLabel = h("label", { class: "check-line" });
      approveCheck = h("input", { type: "checkbox" });
      checkLabel.appendChild(approveCheck);
      checkLabel.appendChild(h("span", { text: "我已核对以上权限，并同意为该插件授予这些能力。" }));
      body.appendChild(checkLabel);
    }
    var errorBox = h("div", { class: "form-error", attrs: { role: "alert" }, hidden: true });
    body.appendChild(errorBox);
    function showError(message) {
      errorBox.textContent = message || "";
      errorBox.hidden = !message;
    }

    var cancelBtn = makeBtn("取消", { tone: "ghost" });
    var installBtn = makeBtn("安装", { tone: "primary", icon: "download" });
    cancelBtn.setAttribute("slot", "footer");
    installBtn.setAttribute("slot", "footer");
    if (!versionOptions.length || plugin.signature.tone === "danger") installBtn.disabled = true;
    dlg.appendChild(cancelBtn);
    dlg.appendChild(installBtn);
    cancelBtn.addEventListener("click", function () { dlg.close(); });
    installBtn.addEventListener("click", async function () {
      if (installBtn.disabled) return;
      var version = select.value;
      if (!version) {
        showError("请选择要安装的版本。");
        return;
      }
      if (approveCheck && !approveCheck.checked) {
        showError("请先核对并勾选同意申请权限。");
        return;
      }
      showError("");
      setButtonBusy(installBtn, true, "安装中…");
      cancelBtn.disabled = true;
      try {
        var result = await apiPost("/market/plugins/" + encodeURIComponent(plugin.id) + "/install", {
          version: version,
          approve_capabilities: true
        });
        if (!dlg.isConnected) return;
        var jobId = result && typeof result === "object" ? firstString(result, ["job_id", "jobId", "task_id", "taskId", "id"]) : "";
        toast("已提交安装：" + (plugin.name || plugin.id) + " " + version + (jobId ? "（任务 " + jobId + "）" : ""), "success");
        try { dlg.close(); } catch (e) { /* ignore */ }
        if (typeof onInstalled === "function") onInstalled(result);
      } catch (err) {
        if (!dlg.isConnected) return;
        setButtonBusy(installBtn, false);
        cancelBtn.disabled = false;
        showError(errorText(err));
      }
    });
    document.body.appendChild(dlg);
    dlg.open();
    return dlg;
  }

  function mountHomePage(pageRoot) {
    var controller = new AbortController();
    var disposed = false;
    var local = { seq: 0, loading: false, lastUpdated: null, metrics: null, identity: null, plugins: null, tasks: null, timer: null };

    function greetingText() {
      var hour = new Date().getHours();
      if (hour < 6) return "夜深了";
      if (hour < 11) return "上午好";
      if (hour < 14) return "中午好";
      if (hour < 18) return "下午好";
      return "晚上好";
    }
    function safeGet(path) {
      return apiGet(path, { signal: controller.signal }).catch(function (err) {
        if (isAbort(err)) throw err;
        if (err && err.name === "ApiError" && err.status === 401) throw err;
        return null;
      });
    }
    function pctTone(pct) {
      if (!Number.isFinite(pct)) return { tone: "neutral", label: "不可用" };
      if (pct >= 90) return { tone: "danger", label: "告警" };
      if (pct >= 75) return { tone: "warning", label: "偏高" };
      return { tone: "success", label: "正常" };
    }
    function ringColor(key, pct) {
      if (Number.isFinite(pct) && pct >= 90) return "var(--danger)";
      if (Number.isFinite(pct) && pct >= 75) return "#f59e0b";
      if (key === "mem") return "#8b5cf6";
      if (key === "disk") return "#f59e0b";
      return "#3b82f6";
    }
    function pillClass(tone) {
      if (tone === "danger") return "home-pill danger";
      if (tone === "warning") return "home-pill warning";
      if (tone === "success") return "home-pill success";
      return "home-pill neutral";
    }

    var page = h("div", { class: "page home-page" });

    /* ------------------------------ hero ------------------------------ */
    var user = state.user || {};
    var displayName = firstString(user, ["display_name", "displayName", "username"]) || "管理员";
    var heroTitle = h("h1", { class: "home-hero-title", text: greetingText() + "，" + displayName });
    var heroSub = h("p", { class: "home-hero-sub", text: "正在读取主机信息…" });
    var heroChips = h("div", { class: "home-hero-chips" });
    var heroStatusText = h("span", { class: "home-status-text", text: "主机在线" });
    var refreshBtn = makeBtn("刷新数据", { icon: "refresh", onClick: function () { loadAll(true); } });
    refreshBtn.classList.add("home-hero-btn");
    refreshBtn.classList.add("light");
    var settingsLink = h("a", { class: "btn home-hero-btn light ghost", href: "#/settings" });
    settingsLink.appendChild(icon("settings", 15));
    settingsLink.appendChild(h("span", { text: "系统设置" }));
    var heroActions = h("div", { class: "home-hero-actions" }, refreshBtn, settingsLink);
    var orbitMain = h("div", { class: "home-orbit-core" });
    orbitMain.appendChild(icon("server", 34));
    var orbitDays = h("span", { class: "home-orbit-caption", text: "运行状态" });
    var orbit = h("div", { class: "home-orbit", attrs: { "aria-hidden": "true" } },
      h("span", { class: "home-orbit-ring r1" }),
      h("span", { class: "home-orbit-ring r2" }),
      orbitMain,
      orbitDays
    );
    var heroLeft = h("div", { class: "home-hero-left" },
      h("div", { class: "home-hero-badge" },
        h("span", { class: "home-status-dot" }),
        h("span", { text: "NEXPANEL · 主机总览" })
      ),
      heroTitle,
      heroSub,
      heroChips,
      heroActions
    );
    var hero = h("section", { class: "home-hero" },
      h("div", { class: "home-hero-mesh" }),
      h("div", { class: "home-hero-glow g1" }),
      h("div", { class: "home-hero-glow g2" }),
      heroLeft,
      orbit
    );
    page.appendChild(hero);

    /* ------------------------------ metrics ------------------------------ */
    function makeMetricCard(key, label, iconName) {
      var ring = h("div", { class: "home-ring" });
      var ringVal = h("span", { class: "home-ring-value", text: "—" });
      ring.appendChild(ringVal);
      var iconWrap = h("span", { class: "home-metric-icon " + key });
      iconWrap.appendChild(icon(iconName, 16));
      var pill = h("span", { class: "home-pill neutral", text: "读取中" });
      var strong = h("strong", { class: "home-metric-main", text: "—" });
      var small = h("span", { class: "home-metric-sub", text: "等待数据" });
      var card = h("section", { class: "home-metric-card" },
        h("div", { class: "home-metric-top" }, iconWrap, h("span", { class: "home-metric-label", text: label }), pill),
        h("div", { class: "home-metric-body" }, ring, h("div", { class: "home-metric-detail" }, strong, small))
      );
      return { card: card, ring: ring, ringVal: ringVal, pill: pill, strong: strong, small: small, key: key };
    }
    var metricCPU = makeMetricCard("cpu", "CPU 使用率", "cpu");
    var metricMem = makeMetricCard("mem", "内存使用率", "memory");
    var metricDisk = makeMetricCard("disk", "磁盘使用率", "disk");
    var uptimeStrong = h("strong", { class: "home-metric-main", text: "—" });
    var uptimeSmall = h("span", { class: "home-metric-sub", text: "等待数据" });
    var uptimePill = h("span", { class: "home-pill neutral", text: "读取中" });
    var uptimeIcon = h("span", { class: "home-metric-icon uptime" });
    uptimeIcon.appendChild(icon("clock", 16));
    var uptimeCard = h("section", { class: "home-metric-card" },
      h("div", { class: "home-metric-top" }, uptimeIcon, h("span", { class: "home-metric-label", text: "运行时间" }), uptimePill),
      h("div", { class: "home-metric-body" },
        h("div", { class: "home-kpi-orb" }, icon("activity", 28)),
        h("div", { class: "home-metric-detail" }, uptimeStrong, uptimeSmall)
      )
    );
    page.appendChild(h("div", { class: "home-metrics" }, metricCPU.card, metricMem.card, metricDisk.card, uptimeCard));

    /* ------------------------------ body layout ------------------------------ */
    var quickGrid = h("div", { class: "home-quick-grid" });
    var quickCard = h("section", { class: "home-panel" },
      h("div", { class: "home-panel-head" },
        h("div", { class: "home-panel-title-wrap" },
          h("span", { class: "home-panel-icon blue" }, icon("rocket", 16)),
          h("h2", { class: "home-panel-title", text: "快捷入口" })
        ),
        h("span", { class: "home-panel-note", text: "常用功能一键直达" })
      ),
      quickGrid
    );

    var taskList = h("div", { class: "home-task-list" });
    var taskCount = h("span", { class: "home-panel-note", text: "加载中" });
    var tasksLink = h("a", { class: "home-panel-link", href: "#/tasks", text: "查看全部" });
    var taskCard = h("section", { class: "home-panel" },
      h("div", { class: "home-panel-head" },
        h("div", { class: "home-panel-title-wrap" },
          h("span", { class: "home-panel-icon green" }, icon("task", 16)),
          h("h2", { class: "home-panel-title", text: "最近任务" }),
          taskCount
        ),
        tasksLink
      ),
      taskList
    );

    function infoRow(label) {
      var dd = h("dd", { class: "home-info-value", text: "—" });
      var row = h("div", { class: "home-info-row" }, h("dt", { class: "home-info-label", text: label }), dd);
      return { row: row, value: dd };
    }
    var infoHost = infoRow("主机名");
    var infoOS = infoRow("操作系统");
    var infoKernel = infoRow("内核版本");
    var infoArch = infoRow("系统架构");
    var infoCPU = infoRow("CPU 核心");
    var infoLoad = infoRow("平均负载");
    var infoProc = infoRow("进程数量");
    var infoNet = infoRow("网络收发");
    var infoCard = h("section", { class: "home-panel" },
      h("div", { class: "home-panel-head" },
        h("div", { class: "home-panel-title-wrap" },
          h("span", { class: "home-panel-icon violet" }, icon("server", 16)),
          h("h2", { class: "home-panel-title", text: "系统信息" })
        ),
        h("span", { class: "home-panel-tag", text: "实时" })
      ),
      h("dl", { class: "home-info-list" }, infoHost.row, infoOS.row, infoKernel.row, infoArch.row, infoCPU.row, infoLoad.row, infoProc.row, infoNet.row)
    );

    var pluginBig = h("strong", { class: "home-plugin-count", text: "—" });
    var pluginActive = h("span", { class: "home-plugin-active", text: "等待数据" });
    var pluginBarFill = h("i", { class: "home-plugin-bar-fill" });
    var pluginBar = h("div", { class: "home-plugin-bar" }, pluginBarFill);
    var pluginList = h("div", { class: "home-plugin-list" });
    var pluginLink = h("a", { class: "btn sm home-plugin-btn", href: "#/plugins/core.plugin-center/installed" });
    pluginLink.appendChild(icon("plug", 14));
    pluginLink.appendChild(h("span", { text: "打开插件中心" }));
    var pluginCard = h("section", { class: "home-panel" },
      h("div", { class: "home-panel-head" },
        h("div", { class: "home-panel-title-wrap" },
          h("span", { class: "home-panel-icon cyan" }, icon("package", 16)),
          h("h2", { class: "home-panel-title", text: "插件概览" })
        ),
        h("span", { class: "home-panel-tag", text: "已安装" })
      ),
      h("div", { class: "home-plugin-summary" }, pluginBig, pluginActive),
      pluginBar,
      pluginList,
      pluginLink
    );

    var leftCol = h("div", { class: "home-col" }, quickCard, taskCard);
    var rightCol = h("div", { class: "home-col" }, infoCard, pluginCard);
    page.appendChild(h("div", { class: "home-layout" }, leftCol, rightCol));
    pageRoot.appendChild(page);

    /* ------------------------------ renderers ------------------------------ */
    function collectShortcuts() {
      var list = [];
      var seenRoutes = new Set();
      var seenTitles = new Set();
      if (state.nav && Array.isArray(state.nav.groups)) {
        state.nav.groups.forEach(function (group) {
          (group.items || []).forEach(function (item) {
            if (!item || !item.route || seenRoutes.has(item.route)) return;
            if (item.route === (state.homeTarget || fallbackHomeRoute())) return;
            if (item.route === "/" || item.route === "/settings" || item.route === "/tasks" || item.route === "/users") return;
            if (seenTitles.has(item.title) && item.title !== "插件市场") return;
            seenRoutes.add(item.route);
            seenTitles.add(item.title);
            list.push({ route: item.route, title: item.title, icon: item.icon || "plug", group: group.title || "功能" });
          });
        });
      }
      var priority = [
        /\/files/i, /easytier/i, /\/sites/i, /\/terminal/i, /metrics|monitor/i,
        /\/containers/i, /firewall/i, /\/backup/i, /\/logs/i, /\/services/i,
        /database|\/db/i, /deploy/i, /\/certs/i, /\/proxy/i, /\/store/i, /\/dns/i
      ];
      function rank(route) {
        for (var i = 0; i < priority.length; i++) if (priority[i].test(route)) return i;
        return 100;
      }
      list.sort(function (a, b) { return rank(a.route) - rank(b.route); });
      if (list.length < 8) {
        if (seenRoutes.has("/market") === false) list.push({ route: "/market", title: "插件市场", icon: "store", group: "系统" });
      }
      return list.slice(0, 8);
    }

    function renderShortcuts() {
      clear(quickGrid);
      var items = collectShortcuts();
      if (!items.length) {
        quickGrid.appendChild(h("div", { class: "home-empty" }, "暂无可用入口"));
        return;
      }
      items.forEach(function (item) {
        var tile = h("a", { class: "home-quick", href: "#" + item.route });
        var ic = h("span", { class: "home-quick-icon" });
        ic.appendChild(icon(item.icon || "plug", 18));
        var txt = h("span", { class: "home-quick-text" },
          h("strong", { text: item.title }),
          h("small", { text: item.group || "功能" })
        );
        var arrow = h("span", { class: "home-quick-arrow" });
        arrow.appendChild(icon("chevron-right", 15));
        tile.appendChild(ic);
        tile.appendChild(txt);
        tile.appendChild(arrow);
        quickGrid.appendChild(tile);
      });
    }

    function renderHero() {
      renderShortcuts();
      var ident = local.identity || state.identity || null;
      var m = local.metrics;
      var bits = [];
      if (ident) {
        var host = firstString(ident, ["hostname", "host", "host_name"]);
        var osParts = [ident.os, ident.distro, ident.version].filter(Boolean);
        if (host) bits.push(host);
        if (osParts.length) bits.push(osParts.join(" "));
        if (ident.arch) bits.push(ident.arch);
      }
      heroSub.textContent = bits.length ? bits.join(" · ") : "轻量、跨平台的主机管理面板";
      clear(heroChips);
      function chip(text, iconName) {
        var c = h("span", { class: "home-hero-chip" });
        if (iconName) c.appendChild(icon(iconName, 13));
        c.appendChild(h("span", { text: text }));
        heroChips.appendChild(c);
      }
      if (ident) {
        if (ident.kernel) chip("内核 " + ident.kernel, "terminal");
        chip(ident.is_admin ? "管理员权限" : "普通权限", "shield");
      }
      if (m) {
        if (m.process_count) chip("进程 " + formatNumber(m.process_count), "activity");
        if (m.cpu_count) chip(m.cpu_count + " 核心", "cpu");
        if (m.uptime_seconds !== undefined) chip("已运行 " + formatDuration(m.uptime_seconds), "clock");
      }
      if (local.lastUpdated) chip("更新于 " + formatTime(local.lastUpdated).slice(11), "refresh");
      heroStatusText.textContent = local.metrics ? "主机在线" : "等待数据";
      /* update orbit caption */
      if (m && Number.isFinite(numOr(m.uptime_seconds, NaN))) {
        var secs = numOr(m.uptime_seconds, 0);
        var days = Math.floor(secs / 86400);
        orbitDays.textContent = days > 0 ? "已稳定运行 " + days + " 天" : "已稳定运行 " + formatDuration(secs);
      } else {
        orbitDays.textContent = "运行状态";
      }
      /* update resource cards */
      function applyMetric(entry, pct, mainText, subText, available) {
        var tone = pctTone(pct);
        entry.pill.className = pillClass(tone.tone);
        entry.pill.textContent = available ? tone.label : "不可用";
        entry.strong.textContent = mainText;
        entry.small.textContent = subText;
        if (Number.isFinite(pct)) {
          var clamped = Math.max(0, Math.min(100, pct));
          entry.ring.style.setProperty("--pct", clamped.toFixed(1));
          entry.ring.style.setProperty("--ring-color", ringColor(entry.key, pct));
          entry.ringVal.textContent = Math.round(clamped) + "%";
        } else {
          entry.ring.style.setProperty("--pct", "0");
          entry.ringVal.textContent = "—";
        }
      }
      if (m) {
        var cpuPct = numOr(m.cpu_percent, NaN);
        applyMetric(metricCPU, cpuPct, (m.cpu_count || "—") + " 核心",
          "负载 " + formatNumber(numOr(m.load1, 0), 2) + " / " + formatNumber(numOr(m.load5, 0), 2) + " / " + formatNumber(numOr(m.load15, 0), 2), true);
        var memPct = numOr(m.mem_percent, NaN);
        applyMetric(metricMem, memPct, formatBytes(m.mem_used_bytes) + " / " + formatBytes(m.mem_total_bytes),
          "可用 " + formatBytes(m.mem_available_bytes), true);
        var diskPct = numOr(m.disk_percent, NaN);
        var diskTotal = numOr(m.disk_total_bytes, NaN);
        var diskUsed = numOr(m.disk_used_bytes, NaN);
        var diskFree = Number.isFinite(diskTotal) && Number.isFinite(diskUsed) ? diskTotal - diskUsed : NaN;
        applyMetric(metricDisk, diskPct, formatBytes(diskUsed) + " / " + formatBytes(diskTotal),
          Number.isFinite(diskFree) ? "可用 " + formatBytes(diskFree) : "磁盘容量", true);
        uptimePill.className = "home-pill success";
        uptimePill.textContent = "在线";
        uptimeStrong.textContent = formatDuration(m.uptime_seconds);
        uptimeSmall.textContent = "进程 " + formatNumber(m.process_count) + " 个 · 负载 " + formatNumber(numOr(m.load1, 0), 2);
      } else {
        applyMetric(metricCPU, NaN, "—", "指标接口不可用或当前账户无权限", false);
        applyMetric(metricMem, NaN, "—", "指标接口不可用或当前账户无权限", false);
        applyMetric(metricDisk, NaN, "—", "指标接口不可用或当前账户无权限", false);
        uptimePill.className = "home-pill neutral";
        uptimePill.textContent = "不可用";
        uptimeStrong.textContent = "—";
        uptimeSmall.textContent = "指标接口不可用";
      }
      /* system info */
      if (ident) {
        infoHost.value.textContent = firstString(ident, ["hostname", "host", "host_name"]) || "—";
        infoOS.value.textContent = [ident.os, ident.distro, ident.version].filter(Boolean).join(" ") || "—";
        infoKernel.value.textContent = ident.kernel || "—";
        infoArch.value.textContent = ident.arch || ident.architecture || "—";
      }
      if (m) {
        infoCPU.value.textContent = m.cpu_count ? m.cpu_count + " 核心" : "—";
        infoLoad.value.textContent = ["load1", "load5", "load15"].map(function (k) {
          return formatNumber(numOr(m[k], 0), 2);
        }).join(" / ");
        infoProc.value.textContent = formatNumber(m.process_count) + " 个";
        infoNet.value.textContent = "↓ " + formatBytes(m.net_rx_bytes) + "  ↑ " + formatBytes(m.net_tx_bytes);
      }
    }

    function renderTasks() {
      clear(taskList);
      var jobs = Array.isArray(local.tasks) ? local.tasks.slice() : [];
      jobs.sort(function (a, b) {
        var ta = timeValue(a.created_at || a.updated_at);
        var tb = timeValue(b.created_at || b.updated_at);
        if (ta !== tb) return tb - ta;
        return String(b.id).localeCompare(String(a.id));
      });
      if (local.tasks === null) {
        taskCount.textContent = "暂不可用";
        taskList.appendChild(h("div", { class: "home-empty" }, "当前账户暂无任务查看权限或任务接口不可用。"));
        return;
      }
      taskCount.textContent = jobs.length ? "共 " + jobs.length + " 项" : "";
      if (!jobs.length) {
        taskList.appendChild(h("div", { class: "home-empty" },
          h("span", { class: "home-empty-icon" }, icon("task", 20)),
          h("span", { text: "暂无任务记录，后台任务会显示在这里。" })
        ));
        return;
      }
      jobs.slice(0, 5).forEach(function (job) {
        var row = h("a", { class: "home-task", href: "#/tasks" });
        var dot = h("span", { class: "home-task-dot " + String(job.state || "").toLowerCase().replace(/[^a-z_]/g, "") });
        var main = h("span", { class: "home-task-main" },
          h("strong", { text: job.handler || job.plugin_id || "任务" }),
          h("small", { text: [job.plugin_id || "", shortJobId(job.id) || ""].filter(Boolean).join(" · ") })
        );
        var badge = stateBadge(job.state);
        var when = h("span", { class: "home-task-time", text: formatRelative(job.updated_at || job.created_at) || "—" });
        row.appendChild(dot);
        row.appendChild(main);
        row.appendChild(badge);
        row.appendChild(when);
        taskList.appendChild(row);
      });
    }

    function normalizeInstalledPlugins(raw) {
      var arr = asArray(raw, ["plugins", "items", "list"]);
      if (!Array.isArray(raw) && !arr.length && raw && typeof raw === "object" && raw.id) arr = [raw];
      var out = [];
      arr.forEach(function (item) {
        if (!item || typeof item !== "object") return;
        var m = item.manifest && typeof item.manifest === "object" ? item.manifest : item;
        var id = firstString(m, ["id"]) || firstString(item, ["id"]);
        if (!id) return;
        out.push({
          id: id,
          name: firstString(m, ["name"]) || id,
          version: firstString(m, ["version"]),
          state: String(item.state || "").toUpperCase(),
          updated_at: pick(item, ["updated_at", "updatedAt", "installed_at", "installedAt"]) || pick(m, ["updated_at"])
        });
      });
      return out;
    }

    function renderPlugins() {
      clear(pluginList);
      if (local.plugins === null) {
        pluginBig.textContent = "—";
        pluginActive.textContent = "插件数据不可用";
        pluginBarFill.style.width = "0%";
        pluginList.appendChild(h("div", { class: "home-empty" }, "当前账户暂无插件查看权限或插件接口不可用。"));
        return;
      }
      var installed = local.plugins;
      var active = installed.filter(function (p) { return p.state === "ACTIVE"; }).length;
      pluginBig.textContent = installed.length + " 个插件";
      pluginActive.textContent = active + " 个运行中" + (installed.length - active > 0 ? " · " + (installed.length - active) + " 个未启用" : "");
      pluginBarFill.style.width = installed.length ? Math.round((active / installed.length) * 100) + "%" : "0%";
      var recent = installed.slice();
      recent.sort(function (a, b) { return timeValue(b.updated_at) - timeValue(a.updated_at); });
      recent.slice(0, 3).forEach(function (p) {
        var row = h("div", { class: "home-plugin-row" },
          h("span", { class: "home-plugin-dot" + (p.state === "ACTIVE" ? " active" : "") }),
          h("span", { class: "home-plugin-name", text: p.name }),
          h("span", { class: "home-plugin-version", text: p.version ? "v" + p.version : p.id })
        );
        pluginList.appendChild(row);
      });
    }

    async function loadAll(manual) {
      if (disposed) return;
      if (local.loading) return;
      local.loading = true;
      var seq = ++local.seq;
      if (manual) {
        setButtonBusy(refreshBtn, true, "刷新中…");
      }
      try {
        var results = await Promise.all([
          safeGet("/system/metrics"),
          safeGet("/system/identity"),
          safeGet("/plugins"),
          safeGet("/tasks")
        ]);
        if (disposed || seq !== local.seq) return;
        local.metrics = results[0] && typeof results[0] === "object" ? results[0] : null;
        local.identity = results[1] && typeof results[1] === "object" ? results[1] : (state.identity || null);
        local.plugins = results[2] !== null ? normalizeInstalledPlugins(results[2]) : null;
        if (results[3] !== null) {
          var rawJobs = asArray(results[3], ["tasks", "items", "jobs"]);
          local.tasks = [];
          rawJobs.forEach(function (raw) {
            var job = unwrapJob(raw);
            if (job) local.tasks.push(job);
          });
        } else {
          local.tasks = null;
        }
        if (local.identity) state.identity = local.identity;
        local.lastUpdated = new Date();
        renderHero();
        renderTasks();
        renderPlugins();
        if (manual) toast("首页数据已刷新", "success", { timeout: 2200 });
      } catch (err) {
        if (isAbort(err)) return;
        if (err && err.name === "ApiError" && err.status === 401) return;
        if (manual) toast(errorText(err), "danger");
      } finally {
        local.loading = false;
        if (manual) setButtonBusy(refreshBtn, false);
        if (!disposed && local.lastUpdated) refreshBtn.title = "上次刷新：" + formatTime(local.lastUpdated);
      }
    }

    renderShortcuts();
    renderHero();
    loadAll(false);
    local.timer = setInterval(function () {
      if (!disposed && document.visibilityState === "visible") loadAll(false);
    }, 15000);
    return function cleanup() {
      disposed = true;
      try { controller.abort(); } catch (e) { /* ignore */ }
      if (local.timer) clearInterval(local.timer);
    };
  }

  function mountMarketPage(pageRoot) {
    var controller = new AbortController();
    var disposed = false;
    var local = {
      plugins: [],
      sources: [],
      pluginsLoading: true,
      pluginsError: null,
      sourcesLoading: true,
      sourcesError: null,
      sourceFilter: "",
      pluginsSeq: 0,
      sourcesSeq: 0
    };
    var timers = [];
    function later(fn, ms) {
      var id = setTimeout(function () {
        if (!disposed) fn();
      }, ms);
      timers.push(id);
      return id;
    }

    var page = h("div", { class: "page" });
    var refreshBtn = makeBtn("刷新市场", {
      icon: "refresh",
      onClick: function () { refreshMarket(null, refreshBtn); }
    });
    var addSourceBtn = makeBtn("添加市场源", {
      icon: "plus",
      onClick: function () {
        switchTab("sources");
        setTimeout(function () {
          if (disposed || !form.shadowRoot) return;
          var input = form.shadowRoot.querySelector("input, select, textarea");
          if (input) {
            try { input.focus(); } catch (e) { /* ignore */ }
          }
        }, 30);
      }
    });
    var uploadBtn = makeBtn("上传安装插件", {
      tone: "primary",
      icon: "upload",
      onClick: function () { openPluginUploadDialog(); }
    });
    page.appendChild(pageHead(
      "插件市场",
      "浏览受信任的市场源，核对签名、版本与权限后安装插件；管理员也可上传本地 .nxp 插件包离线安装。",
      [refreshBtn, addSourceBtn, uploadBtn]
    ));

    function openPluginUploadDialog() {
      var dlg = document.createElement("np-dialog");
      dlg.setAttribute("heading", "上传安装自定义插件");
      dlg.setAttribute("size", "lg");
      trackDialog(dlg);
      var body = h("div", { class: "detail-block" });
      dlg.appendChild(body);
      body.appendChild(alertEl("info", "本地插件包安装说明", "支持 .nxp（ZIP 容器）插件包。核心会校验压缩包安全、module.nvm、manifest、平台兼容性与权限声明；core.* 命名空间仍仅允许从官方市场安装。相同插件 ID 将按版本升级并保留回滚。"));
      var fileField = h("div", { class: "field upload-field" });
      var fileLabel = h("span", { class: "field-label", text: "选择插件包（.nxp）" });
      fileField.appendChild(fileLabel);
      var fileInput = h("input", { type: "file", class: "upload-file-input", accept: ".nxp", attrs: { "aria-label": "选择 .nxp 插件包" } });
      var dropzone = h("div", {
        class: "upload-dropzone", tabindex: "0", attrs: { role: "button", "aria-label": "选择或拖入 .nxp 插件包" }
      },
        h("span", { class: "upload-dropzone-icon" }, icon("upload", 22)),
        h("div", { class: "upload-dropzone-text" },
          h("strong", { text: "点击选择或拖拽 .nxp 插件包到这里" }),
          h("span", { class: "hint", text: "仅支持 .nxp（ZIP 容器）插件包，最大 128 MiB" })),
        h("span", { class: "btn sm", text: "选择文件" }));
      var fileMeta = h("div", { class: "upload-file-meta", hidden: true });
      var fileMetaName = h("span", { class: "upload-file-name" });
      var fileMetaSize = h("span", { class: "upload-file-size" });
      fileMeta.appendChild(icon("package", 14));
      fileMeta.appendChild(fileMetaName);
      fileMeta.appendChild(fileMetaSize);
      fileField.appendChild(fileInput);
      fileField.appendChild(dropzone);
      fileField.appendChild(fileMeta);
      body.appendChild(fileField);
      var selectedFile = null;
      function selectFile(f) {
        if (!f) return;
        if (!/\.nxp$/i.test(f.name)) {
          selectedFile = null;
          fileMeta.hidden = true;
          dropzone.classList.remove("has-file");
          fileNameFallback("");
          showError("仅支持上传 .nxp 插件包。");
          return;
        }
        selectedFile = f;
        showError("");
        fileMetaName.textContent = f.name;
        fileMetaSize.textContent = formatBytes(f.size);
        fileMeta.hidden = false;
        dropzone.classList.add("has-file");
      }
      function fileNameFallback() { /* reserved for validation cleanup */ }
      dropzone.addEventListener("click", function () { fileInput.click(); });
      dropzone.addEventListener("keydown", function (ev) {
        if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); fileInput.click(); }
      });
      dropzone.addEventListener("dragover", function (ev) { ev.preventDefault(); dropzone.classList.add("dragging"); });
      dropzone.addEventListener("dragleave", function () { dropzone.classList.remove("dragging"); });
      dropzone.addEventListener("drop", function (ev) {
        ev.preventDefault();
        dropzone.classList.remove("dragging");
        var files = ev.dataTransfer && ev.dataTransfer.files;
        if (files && files.length) selectFile(files[0]);
      });
      fileInput.addEventListener("change", function () {
        if (fileInput.files && fileInput.files[0]) selectFile(fileInput.files[0]);
      });
      var checkLabel = h("label", { class: "check-line" });
      var approveCheck = h("input", { type: "checkbox" });
      checkLabel.appendChild(approveCheck);
      checkLabel.appendChild(h("span", { text: "我确认该插件包来源可信，并同意授予插件清单中声明的全部权限。" }));
      body.appendChild(checkLabel);
      var errorBox = h("div", { class: "form-error", attrs: { role: "alert" }, hidden: true });
      body.appendChild(errorBox);
      function showError(message) {
        errorBox.textContent = message || "";
        errorBox.hidden = !message;
      }
      var cancelBtn = makeBtn("取消", { tone: "ghost" });
      var installBtn = makeBtn("上传并安装", { tone: "primary", icon: "upload" });
      cancelBtn.setAttribute("slot", "footer");
      installBtn.setAttribute("slot", "footer");
      dlg.appendChild(cancelBtn);
      dlg.appendChild(installBtn);
      cancelBtn.addEventListener("click", function () { dlg.close(); });
      installBtn.addEventListener("click", async function () {
        if (installBtn.disabled) return;
        var f = selectedFile;
        if (!f) { showError("请先选择 .nxp 插件包。"); return; }
        if (!/\.nxp$/i.test(f.name)) { showError("仅支持上传 .nxp 插件包。"); return; }
        if (!approveCheck.checked) { showError("请先确认插件包来源可信并同意授予所需权限。"); return; }
        showError("");
        setButtonBusy(installBtn, true, "安装中…");
        var fd = new FormData();
        fd.append("file", f, f.name);
        fd.append("approve_all", "true");
        try {
          var result = await apiUpload("/plugins/upload", fd, { signal: controller.signal });
          if (disposed) return;
          var pid = result && typeof result === "object" ? firstString(result, ["id", "plugin_id"]) : "";
          var ver = result && typeof result === "object" ? firstString(result, ["version"]) : "";
          toast("插件已上传安装" + (pid ? "：" + pid + (ver ? " v" + ver : "") : ""), "success");
          dlg.close();
          loadPlugins();
          refreshTaskSummary();
        } catch (err) {
          if (disposed || isAbort(err)) return;
          showError(errorText(err));
        } finally {
          if (installBtn) setButtonBusy(installBtn, false);
        }
      });
      document.body.appendChild(dlg);
      dlg.open();
    }

    var tabBar = document.createElement("np-tabs");
    tabBar.tabs = [{ id: "catalog", label: "插件目录" }, { id: "sources", label: "市场源" }];
    var catalogPanel = h("div", { class: "stack" });
    var sourcesPanel = h("div", { class: "grid-2" });
    page.appendChild(tabBar);
    page.appendChild(catalogPanel);
    page.appendChild(sourcesPanel);

    function switchTab(id) {
      tabBar.active = id;
      catalogPanel.hidden = id !== "catalog";
      sourcesPanel.hidden = id !== "sources";
    }
    switchTab("catalog");
    tabBar.addEventListener("np-tab-change", function (ev) {
      switchTab(ev.detail && ev.detail.id ? ev.detail.id : "catalog");
    });

    /* ------------------------------ catalog ------------------------------ */

    var table = document.createElement("np-table");
    table.setAttribute("searchable", "");
    table.setAttribute("search-placeholder", "搜索插件名称、ID、描述或作者…");
    table.setAttribute("page-size", "10");
    table.setAttribute("empty-text", "暂无市场插件");
    table.setAttribute("row-click", "");
    var filterSelect = h("select", { class: "select", attrs: { "aria-label": "按市场源筛选" } });
    filterSelect.style.width = "auto";
    filterSelect.style.height = "34px";
    filterSelect.style.fontSize = "13px";
    filterSelect.setAttribute("slot", "tools");
    filterSelect.addEventListener("change", function () {
      local.sourceFilter = filterSelect.value;
      applyTableRows();
    });
    table.appendChild(filterSelect);
    table.rowSearchText = function (plugin) {
      return [plugin.name, plugin.id, plugin.description, plugin.author, plugin.category, plugin.source_id, plugin.source_name, plugin.signature.label].join(" ");
    };
    table.columns = [
      {
        key: "name",
        label: "插件",
        sortable: true,
        render: function (_value, plugin) {
          var cell = h("div", { class: "plugin-name-cell" });
          var nameRow = h("div", { class: "plugin-name" });
          nameRow.appendChild(h("span", { text: plugin.name }));
          if (plugin.installed) {
            var installedBadge = document.createElement("np-badge");
            installedBadge.setAttribute("tone", "success");
            installedBadge.textContent = "已安装" + (plugin.installed_version ? " " + plugin.installed_version : "");
            nameRow.appendChild(installedBadge);
          }
          cell.appendChild(nameRow);
          cell.appendChild(h("span", { class: "plugin-id", text: plugin.id }));
          if (plugin.description) cell.appendChild(h("span", { class: "plugin-desc", text: plugin.description }));
          return cell;
        }
      },
      {
        key: "source_id",
        label: "来源",
        sortable: true,
        format: function (value, plugin) {
          return sourceLabel(plugin.source_id) || plugin.source_name || value || "—";
        }
      },
      {
        key: "latest",
        label: "版本",
        sortable: true,
        format: function (value) { return value || "—"; }
      },
      {
        key: "signature",
        label: "签名",
        render: function (_value, plugin) {
          var wrap = h("div", { class: "stack tight", style: { gap: "3px" } });
          wrap.appendChild(signatureBadge(plugin.signature));
          if (plugin.signature.keyId) wrap.appendChild(h("span", { class: "plugin-id", text: plugin.signature.keyId }));
          return wrap;
        }
      },
      {
        key: "platforms",
        label: "平台 / 大小",
        render: function (_value, plugin) {
          var wrap = h("div", { class: "stack tight", style: { gap: "2px" } });
          wrap.appendChild(h("span", { class: "text-sm", text: platformSummary(plugin.platforms) }));
          wrap.appendChild(h("span", { class: "plugin-id", text: formatBytes(plugin.size_bytes) }));
          return wrap;
        }
      },
      {
        key: "capabilities",
        label: "权限",
        render: function (_value, plugin) {
          if (!plugin.capabilities.length) return h("span", { class: "muted", text: "—" });
          var wrap = h("div", { class: "chip-list" });
          plugin.capabilities.slice(0, 2).forEach(function (cap) {
            wrap.appendChild(h("span", { class: "chip", text: cap, title: cap }));
          });
          if (plugin.capabilities.length > 2) {
            wrap.appendChild(h("span", { class: "chip", text: "+" + (plugin.capabilities.length - 2), title: plugin.capabilities.slice(2).join("\n") }));
          }
          return wrap;
        }
      },
      {
        key: "actions",
        label: "操作",
        actions: true,
        render: function (_value, plugin) {
          var row = h("div", { class: "action-row" });
          row.appendChild(makeBtn("详情", {
            small: true,
            onClick: function () { openPluginDetail(plugin); }
          }));
          if (plugin.signature.tone === "danger") {
            var bad = makeBtn("签名无效", { small: true, disabled: true, title: "签名无效，无法安装" });
            row.appendChild(bad);
          } else {
            row.appendChild(makeBtn(plugin.installed ? "重新安装" : "安装", {
              small: true,
              tone: "primary",
              onClick: function () {
                openMarketInstallDialog(plugin, plugin.latest, function () {
                  refreshTaskSummary();
                  later(function () { loadPlugins(); }, 800);
                  later(function () { loadPlugins(); }, 3000);
                });
              }
            }));
          }
          return row;
        }
      }
    ];
    table.addEventListener("np-retry", function () { loadPlugins(); });
    table.addEventListener("np-row-click", function (ev) {
      var plugin = ev.detail && ev.detail.row;
      if (plugin) openPluginDetail(plugin);
    });
    catalogPanel.appendChild(table);

    function sourceLabel(id) {
      if (!id) return "";
      for (var i = 0; i < local.sources.length; i++) {
        if (local.sources[i].id === id) return local.sources[i].name || local.sources[i].id;
      }
      return id;
    }

    function signatureBadge(sig) {
      var badge = document.createElement("np-badge");
      badge.setAttribute("tone", sig.tone || "neutral");
      badge.textContent = sig.label;
      return badge;
    }

    function updateSourceOptions() {
      var options = [{ value: "", label: "全部来源" }];
      var seen = new Set();
      local.sources.forEach(function (s) {
        if (seen.has(s.id)) return;
        seen.add(s.id);
        options.push({ value: s.id, label: s.name || s.id });
      });
      local.plugins.forEach(function (p) {
        if (p.source_id && !seen.has(p.source_id)) {
          seen.add(p.source_id);
          options.push({ value: p.source_id, label: p.source_name || p.source_id });
        }
      });
      clear(filterSelect);
      options.forEach(function (o) {
        var opt = document.createElement("option");
        opt.value = o.value;
        opt.textContent = o.label;
        filterSelect.appendChild(opt);
      });
      if (local.sourceFilter && !seen.has(local.sourceFilter)) local.sourceFilter = "";
      filterSelect.value = local.sourceFilter;
      filterSelect.hidden = options.length <= 1;
    }

    function applyTableRows() {
      var rows = local.plugins;
      if (local.sourceFilter) {
        rows = rows.filter(function (p) { return p.source_id === local.sourceFilter; });
      }
      table.rows = rows;
    }

    async function loadPlugins() {
      var seq = ++local.pluginsSeq;
      local.pluginsLoading = true;
      table.error = "";
      table.loading = true;
      try {
        var data = await apiGet("/market/plugins", { signal: controller.signal });
        if (disposed || seq !== local.pluginsSeq) return;
        var rawList = asArray(data, ["plugins", "items", "list", "records"]);
        if (!rawList.length && data && typeof data === "object" && Array.isArray(data.sources)) {
          data.sources.forEach(function (src) {
            if (!src || typeof src !== "object") return;
            asArray(src, ["plugins", "items"]).forEach(function (item) {
              if (item && typeof item === "object") {
                rawList.push(Object.assign({ source_id: src.source_id || src.id }, item));
              }
            });
          });
        }
        var list = [];
        rawList.forEach(function (raw) {
          var p = normalizeMarketPlugin(raw);
          if (p) list.push(p);
        });
        local.plugins = list;
        local.pluginsError = null;
        local.pluginsLoading = false;
        table.loading = false;
        updateSourceOptions();
        applyTableRows();
      } catch (err) {
        if (disposed || seq !== local.pluginsSeq) return;
        if (isAbort(err)) return;
        local.pluginsLoading = false;
        local.pluginsError = err;
        table.loading = false;
        table.error = errorText(err);
      }
    }

    function openPluginDetail(plugin) {
      var dlg = document.createElement("np-dialog");
      dlg.setAttribute("heading", plugin.name || plugin.id);
      dlg.setAttribute("size", "lg");
      trackDialog(dlg);
      var body = h("div", { class: "detail-block" });
      dlg.appendChild(body);
      var meta = h("div", { class: "meta-line" });
      meta.appendChild(h("span", { class: "plugin-id", text: plugin.id }));
      if (plugin.author) meta.appendChild(h("span", { text: "作者 " + plugin.author }));
      if (plugin.category) meta.appendChild(h("span", { text: "分类 " + plugin.category }));
      if (plugin.license) meta.appendChild(h("span", { text: "许可证 " + plugin.license }));
      body.appendChild(meta);
      if (plugin.description) body.appendChild(h("p", { class: "detail-desc", text: plugin.description }));
      if (plugin.repository) {
        var repoLine = h("div", { class: "version-meta break", text: "仓库：" + plugin.repository });
        body.appendChild(repoLine);
      }
      var sigLine = h("div", { class: "row" });
      sigLine.appendChild(signatureBadge(plugin.signature));
      if (plugin.signature.keyId) sigLine.appendChild(h("span", { class: "plugin-id", text: "密钥 " + plugin.signature.keyId }));
      body.appendChild(sigLine);
      body.appendChild(h("h3", { class: "detail-section-title", text: "版本" }));
      if (!plugin.versions.length) {
        body.appendChild(h("div", { class: "version-meta", text: plugin.latest ? "最新版本：" + plugin.latest : "暂无版本信息" }));
      } else {
        plugin.versions.slice().reverse().forEach(function (v) {
          var card = h("div", { class: "version-card" });
          var head = h("div", { class: "version-head" });
          head.appendChild(h("span", { class: "version-name", text: v.version }));
          if (v.channel) {
            var b = document.createElement("np-badge");
            b.setAttribute("tone", "neutral");
            b.textContent = v.channel;
            head.appendChild(b);
          }
          if (v.version === plugin.latest) {
            var lb = document.createElement("np-badge");
            lb.setAttribute("tone", "primary");
            lb.textContent = "最新";
            head.appendChild(lb);
          }
          if (v.yanked) {
            var yb = document.createElement("np-badge");
            yb.setAttribute("tone", "warning");
            yb.textContent = "已撤回";
            head.appendChild(yb);
          }
          card.appendChild(head);
          card.appendChild(h("div", { class: "version-meta", text: "平台：" + platformSummary(v.platforms) + " · 大小：" + formatBytes(v.size_bytes) + " · 签名：" + (v.signature_url || v.key_id ? "已声明" : "未声明") + (v.key_id ? "（" + v.key_id + "）" : "") }));
          if (v.sha256) card.appendChild(h("div", { class: "version-meta break", text: "SHA-256：" + v.sha256 }));
          body.appendChild(card);
        });
      }
      body.appendChild(h("h3", { class: "detail-section-title", text: "申请权限" }));
      if (plugin.capabilities.length) {
        var chips = h("div", { class: "chip-list" });
        plugin.capabilities.forEach(function (cap) { chips.appendChild(h("span", { class: "chip", text: cap, title: cap })); });
        body.appendChild(chips);
      } else {
        body.appendChild(h("div", { class: "version-meta", text: "市场记录未声明额外权限。" }));
      }
      var closeBtn = makeBtn("关闭", { tone: "ghost" });
      closeBtn.setAttribute("slot", "footer");
      var installBtn = makeBtn("安装", {
        tone: "primary",
        icon: "download",
        onClick: function () {
          dlg.close();
          openMarketInstallDialog(plugin, plugin.latest, function () {
            refreshTaskSummary();
            later(function () { loadPlugins(); }, 800);
            later(function () { loadPlugins(); }, 3000);
          });
        }
      });
      installBtn.setAttribute("slot", "footer");
      if (plugin.signature.tone === "danger") installBtn.disabled = true;
      closeBtn.addEventListener("click", function () { dlg.close(); });
      dlg.appendChild(closeBtn);
      dlg.appendChild(installBtn);
      document.body.appendChild(dlg);
      dlg.open();
    }

    /* ------------------------------ sources ------------------------------ */

    var sourcesCard = npCard("已配置市场源", { icon: "store" });
    var sourcesRefreshBtn = makeBtn("重新加载", { tone: "ghost", small: true, icon: "refresh", onClick: function () { loadSources(); } });
    sourcesRefreshBtn.setAttribute("slot", "actions");
    sourcesCard.appendChild(sourcesRefreshBtn);
    var formCard = npCard("添加市场源", { icon: "plus", subheading: "市场源使用 HTTPS 读取索引，并通过固定的信任密钥校验签名。" });
    sourcesPanel.appendChild(sourcesCard);
    sourcesPanel.appendChild(formCard);

    function renderSources() {
      clear(sourcesCard);
      sourcesCard.appendChild(sourcesRefreshBtn);
      if (local.sourcesLoading && !local.sources.length) {
        sourcesCard.appendChild(loadingBlock("正在读取市场源…"));
        return;
      }
      if (local.sourcesError) {
        sourcesCard.appendChild(alertEl("danger", "市场源加载失败", errorText(local.sourcesError)));
        var retryRow = h("div", { class: "row", style: { marginTop: "10px" } });
        retryRow.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { loadSources(); } }));
        sourcesCard.appendChild(retryRow);
        return;
      }
      if (!local.sources.length) {
        var empty = document.createElement("np-empty");
        empty.setAttribute("heading", "尚未配置市场源");
        empty.setAttribute("description", "添加一个受信任的市场仓库后，即可浏览并安装其中的插件。");
        empty.setAttribute("icon", "store");
        sourcesCard.appendChild(empty);
        return;
      }
      local.sources.forEach(function (src) {
        var card = h("div", { class: "source-card" });
        var head = h("div", { class: "source-head" });
        head.appendChild(h("span", { class: "source-title", text: src.name || src.id }));
        if (src.official) {
          var officialBadge = document.createElement("np-badge");
          officialBadge.setAttribute("tone", "primary");
          officialBadge.textContent = "官方";
          head.appendChild(officialBadge);
        }
        var enabledBadge = document.createElement("np-badge");
        enabledBadge.setAttribute("tone", src.enabled ? "success" : "neutral");
        enabledBadge.textContent = src.enabled ? "已启用" : "已停用";
        head.appendChild(enabledBadge);
        if (src.status) {
          var statusBadge = document.createElement("np-badge");
          statusBadge.setAttribute("tone", "info");
          statusBadge.textContent = src.status;
          head.appendChild(statusBadge);
        }
        head.appendChild(h("span", { class: "spacer" }));
        var srcRefreshBtn = makeBtn("刷新", {
          small: true,
          tone: "ghost",
          icon: "refresh",
          onClick: function () { refreshMarket(src.id, srcRefreshBtn); }
        });
        head.appendChild(srcRefreshBtn);
        card.appendChild(head);
        if (src.repo_url) card.appendChild(h("div", { class: "source-url", text: src.repo_url }));
        var meta = h("div", { class: "meta-line" });
        meta.appendChild(h("span", { text: "引用 " + (src.ref || "—") }));
        meta.appendChild(h("span", { text: "索引 " + (src.index_path || "index.json") }));
        meta.appendChild(h("span", { text: "信任密钥 " + (src.trust_key_id || "—") }));
        if (src.refresh_interval_minutes) meta.appendChild(h("span", { text: "刷新间隔 " + src.refresh_interval_minutes + " 分钟" }));
        card.appendChild(meta);
        if (src.trust_fingerprint) card.appendChild(h("div", { class: "version-meta break", text: "公钥指纹：" + src.trust_fingerprint }));
        if (src.updated_at) card.appendChild(h("div", { class: "version-meta", text: "上次更新：" + formatTime(src.updated_at) }));
        if (src.last_error) card.appendChild(h("div", { class: "form-error", text: "上次刷新错误：" + src.last_error }));
        sourcesCard.appendChild(card);
      });
    }

    async function loadSources() {
      var seq = ++local.sourcesSeq;
      local.sourcesLoading = true;
      local.sourcesError = null;
      renderSources();
      try {
        var data = await apiGet("/market/sources", { signal: controller.signal });
        if (disposed || seq !== local.sourcesSeq) return;
        var list = [];
        asArray(data, ["sources", "items", "list"]).forEach(function (raw) {
          var s = normalizeMarketSource(raw);
          if (s) list.push(s);
        });
        local.sources = list;
        local.sourcesLoading = false;
        local.sourcesError = null;
        renderSources();
        updateSourceOptions();
        applyTableRows();
      } catch (err) {
        if (disposed || seq !== local.sourcesSeq) return;
        if (isAbort(err)) return;
        local.sourcesLoading = false;
        local.sourcesError = err;
        renderSources();
      }
    }

    async function refreshMarket(sourceId, btn) {
      if (btn && btn.disabled) return;
      setButtonBusy(btn, true, "刷新中…");
      try {
        var body = {};
        if (sourceId) body.source_id = sourceId;
        var result = await apiPost("/market/refresh", body);
        if (disposed) return;
        var jobId = result && typeof result === "object" ? firstString(result, ["job_id", "jobId", "task_id", "taskId"]) : "";
        toast(jobId ? "市场刷新任务已提交（" + jobId + "）" : "市场索引已刷新", jobId ? "info" : "success");
        loadSources();
        loadPlugins();
        if (jobId) {
          later(function () { loadPlugins(); loadSources(); }, 2500);
          later(function () { loadPlugins(); }, 6000);
        }
        refreshTaskSummary();
      } catch (err) {
        if (disposed) return;
        toast(errorText(err), "danger");
      } finally {
        if (btn) setButtonBusy(btn, false);
      }
    }

    /* ------------------------------ add source form ---------------------- */

    var form = document.createElement("np-form");
    form.setAttribute("columns", "2");
    form.setAttribute("submit-label", "添加市场源");
    form.fields = [
      {
        name: "repo_url",
        label: "仓库地址",
        type: "url",
        required: true,
        span: 2,
        placeholder: "https://github.com/owner/nexpanel-plugins",
        autocomplete: "off",
        help: "HTTPS 市场仓库地址；面板通过仓库的 Raw 或 Release 地址读取索引与插件包。",
        validate: function (value) {
          try {
            var u = new URL(value);
            if (u.protocol !== "https:") return "市场源地址必须使用 HTTPS。";
          } catch (e) {
            return "请输入有效的 HTTPS 地址。";
          }
          return "";
        }
      },
      { name: "ref", label: "引用（分支 / 标签 / 提交）", type: "text", required: true, placeholder: "main", help: "固定为分支、标签或完整提交 SHA，避免索引漂移。" },
      { name: "index_path", label: "索引文件路径", type: "text", required: true, value: "index.json", placeholder: "index.json" },
      { name: "trust_key_id", label: "信任密钥 ID", type: "text", required: true, placeholder: "official-2026", help: "内置密钥 ID，或与下方公钥对应的自定义 ID。" },
      {
        name: "trust_public_key",
        label: "信任公钥（Base64，可选）",
        type: "textarea",
        span: 2,
        rows: 3,
        placeholder: "使用内置密钥 ID 时可留空",
        help: "自建市场请填写 Ed25519 公钥；首次配置后密钥变更需要管理员重新确认。",
        validate: function (value) {
          if (!value) return "";
          if (!/^[A-Za-z0-9+/=\s]+$/.test(value)) return "公钥应为 Base64 编码文本。";
          return "";
        }
      }
    ];
    form.addEventListener("np-submit", async function (ev) {
      var values = ev.detail && ev.detail.values ? ev.detail.values : {};
      var body = {
        repo_url: values.repo_url,
        ref: values.ref,
        index_path: values.index_path || "index.json",
        trust_key_id: values.trust_key_id,
        enabled: true
      };
      if (values.trust_public_key) body.trust_public_key = String(values.trust_public_key).replace(/\s+/g, "");
      form.setFormError("");
      form.setBusy(true);
      try {
        await apiPost("/market/sources", body);
        if (disposed) return;
        form.setBusy(false);
        form.reset();
        toast("市场源已添加", "success");
        loadSources();
        later(function () { loadPlugins(); }, 1000);
      } catch (err) {
        if (disposed) return;
        form.setBusy(false);
        form.setFormError(errorText(err));
      }
    });
    formCard.appendChild(form);

    pageRoot.appendChild(page);
    loadSources();
    loadPlugins();

    return function cleanup() {
      disposed = true;
      controller.abort();
      timers.forEach(function (id) { clearTimeout(id); });
      timers = [];
    };
  }

  /* ======================================================================
   * Users helpers
   * ==================================================================== */

  function normalizeUserRow(raw) {
    if (!raw || typeof raw !== "object") return null;
    var username = firstString(raw, ["username", "name", "login"]);
    if (!username) return null;
    var role = firstString(raw, ["role"]);
    if (!role) {
      var roles = stringList(pick(raw, ["roles"]));
      role = roles.length ? roles[0] : "";
    }
    return {
      username: username,
      display_name: firstString(raw, ["display_name", "displayName", "full_name"]),
      role: role,
      disabled: toBool(pick(raw, ["disabled", "is_disabled", "isDisabled"])),
      created_at: pick(raw, ["created_at", "createdAt"]),
      updated_at: pick(raw, ["updated_at", "updatedAt"]),
      raw: raw
    };
  }

  function roleTone(role) {
    var r = String(role || "").toLowerCase();
    if (r === "owner" || r === "admin") return "primary";
    if (r === "operator") return "info";
    return "neutral";
  }

  function createUsersTable(opts) {
    opts = opts || {};
    var table = document.createElement("np-table");
    table.setAttribute("searchable", "");
    table.setAttribute("search-placeholder", "搜索用户名、显示名或角色…");
    table.setAttribute("empty-text", "暂无用户");
    table.setAttribute("page-size", "10");
    table.rowSearchText = function (user) {
      return [user.username, user.display_name, user.role].join(" ");
    };
    table.columns = [
      {
        key: "username",
        label: "用户",
        sortable: true,
        render: function (_value, user) {
          var cell = h("div", { class: "plugin-name-cell" });
          cell.appendChild(h("div", { class: "plugin-name", text: user.username }));
          if (user.display_name && user.display_name !== user.username) {
            cell.appendChild(h("span", { class: "plugin-id", text: user.display_name }));
          }
          return cell;
        }
      },
      {
        key: "role",
        label: "角色",
        render: function (role) {
          var badge = document.createElement("np-badge");
          badge.setAttribute("tone", roleTone(role));
          badge.textContent = roleLabel(role) || "—";
          return badge;
        }
      },
      {
        key: "disabled",
        label: "状态",
        render: function (disabled) {
          var badge = document.createElement("np-badge");
          badge.setAttribute("tone", disabled ? "warning" : "success");
          badge.textContent = disabled ? "已禁用" : "正常";
          return badge;
        }
      },
      {
        key: "created_at",
        label: "创建时间",
        sortable: true,
        format: function (value) { return formatTime(value); }
      },
      {
        key: "updated_at",
        label: "更新时间",
        format: function (value) { return formatTime(value); }
      }
    ];
    if (typeof opts.onEdit === "function") {
      table.columns.push({
        key: "actions",
        label: "操作",
        actions: true,
        render: function (_value, user) {
          var row = h("div", { class: "action-row" });
          row.appendChild(makeBtn("编辑", {
            small: true,
            onClick: function (ev) {
              ev.stopPropagation();
              opts.onEdit(user);
            }
          }));
          if (typeof opts.onDelete === "function" && (!state.user || user.username !== state.user.username)) {
            row.appendChild(makeBtn("删除", {
              small: true,
              tone: "danger",
              onClick: function (ev) {
                ev.stopPropagation();
                opts.onDelete(user);
              }
            }));
          }
          return row;
        }
      });
    }
    return table;
  }

  function isNotFoundError(err) {
    return !!err && err.name === "ApiError" && (err.status === 404 || err.code === "NOT_FOUND");
  }

  function isForbiddenError(err) {
    return !!err && err.name === "ApiError" && (err.status === 403 || err.code === "PERMISSION_DENIED" || err.code === "CAPABILITY_DENIED");
  }

  /* ======================================================================
   * Settings page
   * ==================================================================== */

  var IDENTITY_LABELS = {
    hostname: "主机名",
    host: "主机名",
    os: "操作系统",
    distro: "发行版",
    os_version: "系统版本",
    version: "系统版本",
    kernel: "内核",
    arch: "架构",
    platform: "平台",
    is_admin: "管理员权限",
    panel_version: "面板版本",
    core_version: "核心版本",
    go_version: "Go 版本",
    build: "构建",
    started_at: "启动时间",
    data_dir: "数据目录",
    listen: "监听地址",
    instance_id: "实例 ID"
  };
  var IDENTITY_ORDER = ["hostname", "host", "os", "distro", "os_version", "version", "kernel", "arch", "platform", "is_admin", "panel_version", "core_version", "go_version", "build", "started_at", "data_dir", "listen", "instance_id"];

  function formatIdentityValue(key, value) {
    if (typeof value === "boolean") return value ? "是" : "否";
    if (value === null || value === undefined || value === "") return "—";
    if (key === "started_at" || key === "start_time" || key === "startTime") return formatTime(value);
    if (typeof value === "object") {
      try { return JSON.stringify(value); } catch (e) { return "—"; }
    }
    return String(value);
  }

  function normalizeCapabilitiesData(data) {
    var rows = [];
    if (!data) return rows;
    if (typeof data === "object" && data.capabilities && typeof data.capabilities === "object" && !Array.isArray(data.capabilities)) {
      Object.keys(data.capabilities).forEach(function (name) {
        var cap = data.capabilities[name];
        if (cap && typeof cap === "object") {
          rows.push({
            name: name,
            supported: toBool(cap.supported !== undefined ? cap.supported : cap.available),
            reason: str(cap.reason || cap.message || cap.unsupported_reason || "")
          });
        } else {
          rows.push({ name: name, supported: !!cap, reason: "" });
        }
      });
    } else if (Array.isArray(data.capabilities)) {
      data.capabilities.forEach(function (item) {
        if (typeof item === "string") rows.push({ name: item, supported: true, reason: "" });
        else if (item && typeof item === "object") {
          var name = firstString(item, ["name", "capability", "id", "key"]);
          if (!name) return;
          var supportedRaw = pick(item, ["supported", "available", "ok", "enabled"]);
          rows.push({
            name: name,
            supported: supportedRaw === undefined ? true : toBool(supportedRaw),
            reason: firstString(item, ["reason", "message", "unsupported_reason", "detail"])
          });
        }
      });
    } else if (typeof data === "object") {
      var top = Array.isArray(data.items) ? data.items : Array.isArray(data.capabilities) ? data.capabilities : null;
      if (top) {
        top.forEach(function (item) {
          if (typeof item === "string") rows.push({ name: item, supported: true, reason: "" });
          else if (item && typeof item === "object") {
            var nm = firstString(item, ["name", "capability", "id", "key"]);
            if (!nm) return;
            var sr = pick(item, ["supported", "available", "ok", "enabled"]);
            rows.push({ name: nm, supported: sr === undefined ? true : toBool(sr), reason: firstString(item, ["reason", "message", "unsupported_reason", "detail"]) });
          }
        });
      }
      if (!rows.length) {
        Object.keys(data).forEach(function (name) {
          var value = data[name];
          if (!value || typeof value !== "object" || Array.isArray(value)) return;
          if (!("supported" in value) && !("available" in value)) return;
          rows.push({
            name: name,
            supported: toBool(value.supported !== undefined ? value.supported : value.available),
            reason: str(value.reason || value.message || "")
          });
        });
      }
    }
    rows.sort(function (a, b) { return a.name.localeCompare(b.name); });
    return rows;
  }

  function mountSettingsPage(pageRoot) {
    var controller = new AbortController();
    var disposed = false;
    var timers = [];
    function later(fn, ms) {
      var id = setTimeout(function () { if (!disposed) fn(); }, ms);
      timers.push(id);
      return id;
    }
    var page = h("div", { class: "page" });
    var refreshAllBtn = makeBtn("刷新全部", { icon: "refresh", onClick: function () { refreshAll(); } });
    page.appendChild(pageHead(
      "系统设置",
      "查看主机与面板信息、系统能力矩阵、更新状态和用户列表。危险操作会在提交前要求确认。",
      [refreshAllBtn]
    ));

    var identityCard = npCard("主机信息", { icon: "server" });
    var updateCard = npCard("面板更新", { icon: "rocket" });
    var downloadCard = npCard("下载代理", { icon: "settings", subheading: "统一配置面板更新、插件市场与插件安装等下载使用的代理，支持前缀代理与 HTTP 代理。" });
    var capsCard = npCard("系统能力", { icon: "shield", subheading: "由系统适配器上报的能力清单；不支持的能力会附带原因。" });
    var usersCard = npCard("用户管理", { icon: "users" });
    var openUsersBtn = makeBtn("打开用户管理", { tone: "ghost", small: true, onClick: function () { go("/users"); } });
    openUsersBtn.setAttribute("slot", "actions");
    usersCard.appendChild(openUsersBtn);
    var topRow = h("div", { class: "grid-2" });
    topRow.appendChild(identityCard);
    topRow.appendChild(updateCard);
    var lower = h("div", { class: "stack", style: { marginTop: "14px" } });
    lower.appendChild(capsCard);
    lower.appendChild(usersCard);
    page.appendChild(topRow);
    page.appendChild(downloadCard);
    page.appendChild(lower);

    var identityState = { loading: true, error: null, data: null };
    var updateState = { loading: true, error: null, data: null };
    var downloadState = { loading: true, error: null, data: null, saving: false };
    var capsState = { loading: true, error: null, data: null };
    var usersState = { loading: true, error: null, data: null };

    var capsTable = document.createElement("np-table");
    capsTable.setAttribute("searchable", "");
    capsTable.setAttribute("search-placeholder", "搜索能力名称或原因…");
    capsTable.setAttribute("empty-text", "暂无能力数据");
    capsTable.setAttribute("page-size", "20");
    capsTable.rowSearchText = function (row) { return row.name + " " + row.reason; };
    capsTable.columns = [
      {
        key: "name",
        label: "能力",
        sortable: true,
        render: function (value) { return h("span", { class: "mono", text: value }); }
      },
      {
        key: "supported",
        label: "状态",
        render: function (supported) {
          var badge = document.createElement("np-badge");
          badge.setAttribute("tone", supported ? "success" : "warning");
          badge.textContent = supported ? "支持" : "不支持";
          return badge;
        }
      },
      {
        key: "reason",
        label: "说明 / 不支持原因",
        format: function (value, row) {
          if (value) return value;
          return row.supported ? "—" : "未提供原因";
        }
      }
    ];
    var usersTable = createUsersTable();

    function renderIdentity() {
      clear(identityCard);
      if (identityState.loading && !identityState.data) {
        identityCard.appendChild(loadingBlock("正在读取主机信息…"));
        return;
      }
      if (identityState.error) {
        clear(identityCard);
        identityCard.appendChild(alertEl("danger", "主机信息加载失败", errorText(identityState.error)));
        var retryRow = h("div", { class: "row", style: { marginTop: "10px" } });
        retryRow.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { loadIdentity(); } }));
        identityCard.appendChild(retryRow);
        return;
      }
      var data = identityState.data;
      if (!data || typeof data !== "object" || Array.isArray(data)) {
        identityCard.appendChild(alertEl("info", "暂无主机信息", "接口未返回可显示的数据。"));
        return;
      }
      var entries = [];
      var seen = new Set();
      IDENTITY_ORDER.forEach(function (key) {
        if (!Object.prototype.hasOwnProperty.call(data, key)) return;
        var value = data[key];
        if (value === null || value === undefined || typeof value === "object") return;
        seen.add(key);
        entries.push({ key: key, label: IDENTITY_LABELS[key] || key, value: value });
      });
      Object.keys(data).forEach(function (key) {
        if (seen.has(key)) return;
        var value = data[key];
        if (value === null || value === undefined) return;
        if (typeof value === "object") return;
        entries.push({ key: key, label: IDENTITY_LABELS[key] || key, value: value });
      });
      if (!entries.length) {
        identityCard.appendChild(alertEl("info", "暂无主机信息", "接口未返回可显示的主机字段。"));
        return;
      }
      var dl = h("dl", { class: "kv-grid" });
      entries.forEach(function (entry) {
        var cell = h("div", { class: "kv" });
        cell.appendChild(h("dt", { text: entry.label }));
        cell.appendChild(h("dd", { text: formatIdentityValue(entry.key, entry.value) }));
        dl.appendChild(cell);
      });
      identityCard.appendChild(dl);
    }

    async function loadIdentity() {
      identityState.loading = true;
      identityState.error = null;
      if (!identityState.data) renderIdentity();
      try {
        var data = await apiGet("/system/identity", { signal: controller.signal });
        if (disposed) return;
        identityState.data = data;
        identityState.error = null;
        identityState.loading = false;
        if (data && typeof data === "object") {
          state.identity = data;
          hostChipFromIdentity(data);
        }
      } catch (err) {
        if (disposed || isAbort(err)) return;
        identityState.error = err;
        identityState.loading = false;
      }
      if (!disposed) renderIdentity();
    }

    function renderUpdate() {
      clear(updateCard);
      if (updateState.loading && !updateState.data) {
        updateCard.appendChild(loadingBlock("正在检查面板更新…"));
        return;
      }
      if (updateState.error) {
        var err = updateState.error;
        var tone = isNotFoundError(err) || (err && err.code === "UNSUPPORTED") ? "info" : "danger";
        var title = isNotFoundError(err) ? "更新检查接口不可用" : (err && err.code === "UNSUPPORTED" ? "当前平台不支持在线更新" : "更新检查失败");
        updateCard.appendChild(alertEl(tone, title, errorText(err)));
        var retryRow = h("div", { class: "row", style: { marginTop: "10px" } });
        retryRow.appendChild(makeBtn("重新检查", { small: true, icon: "refresh", onClick: function () { loadUpdate(); } }));
        updateCard.appendChild(retryRow);
        return;
      }
      var data = updateState.data;
      if (!data || typeof data !== "object") {
        updateCard.appendChild(alertEl("info", "暂无更新信息", "更新检查接口未返回数据。"));
        return;
      }
      var release = data.release && typeof data.release === "object" ? data.release : {};
      var metaInfo = data.metadata && typeof data.metadata === "object" ? data.metadata : {};
      var current = firstString(data, ["current_version", "currentVersion", "current", "installed_version", "version"]);
      var latest = firstString(data, ["latest_version", "latestVersion", "latest", "available_version", "availableVersion"]);
      if (!latest) latest = firstString(metaInfo, ["version", "tag", "name"]);
      if (!latest) latest = firstString(release, ["version", "tag", "name"]);
      var availableRaw = pick(data, ["update_available", "updateAvailable", "available", "has_update", "hasUpdate"]);
      var available = typeof availableRaw === "boolean" ? availableRaw : (!!latest && !!current && latest !== current);
      if (data.up_to_date === true || data.upToDate === true) available = false;
      var notes = pick(data, ["release_notes", "releaseNotes", "notes", "changelog"]);
      if (!notes) notes = pick(metaInfo, ["release_notes", "releaseNotes", "notes", "changelog"]);
      if (!notes) notes = pick(release, ["notes", "changelog", "body"]);
      if (Array.isArray(notes)) notes = notes.join("\n");
      var publishedAt = pick(data, ["published_at", "publishedAt", "checked_at", "checkedAt", "release_date"]);
      if (!publishedAt) publishedAt = pick(metaInfo, ["published_at", "publishedAt", "date"]);
      if (!publishedAt) publishedAt = pick(release, ["published_at", "publishedAt", "date"]);
      var channel = firstString(data, ["channel", "track", "branch"]) || firstString(release, ["channel"]);
      if (!channel) channel = firstString(metaInfo, ["channel"]);

      var wrap = h("div", { class: "update-card" });
      var head = h("div", { class: "update-head" });
      head.appendChild(h("span", { class: "update-version", text: current || "未知版本" }));
      var statusBadge = document.createElement("np-badge");
      statusBadge.setAttribute("tone", available ? "warning" : "success");
      statusBadge.textContent = available ? "可更新至 " + (latest || "新版本") : "已是最新";
      head.appendChild(statusBadge);
      if (channel) head.appendChild(h("span", { class: "version-meta", text: "通道 " + channel }));
      wrap.appendChild(head);
      var meta = h("div", { class: "meta-line" });
      if (latest) meta.appendChild(h("span", { text: "最新版本：" + latest }));
      if (publishedAt) meta.appendChild(h("span", { text: "检查时间：" + formatTime(publishedAt) }));
      if (meta.childNodes.length) wrap.appendChild(meta);
      if (available) {
        var notesTitle = h("h3", { class: "detail-section-title", text: "更新说明" });
        wrap.appendChild(notesTitle);
        var notesEl = h("p", { class: "release-notes", text: notes ? String(notes) : "发布方未提供更新说明。" });
        wrap.appendChild(notesEl);
        wrap.appendChild(alertEl("warning", "更新会重启面板服务", "更新将替换程序文件并重启服务，期间管理面板会短暂不可用。请确认已完成备份，并避免在业务高峰期操作。"));
        var actions = h("div", { class: "row between" });
        var applyBtn = makeBtn("应用更新", {
          tone: "primary",
          icon: "rocket",
          onClick: async function () {
            var confirmed = await confirmDialog({
              heading: "应用面板更新",
              message: "确定将面板 " + (current || "当前版本") + " 更新到 " + (latest || "新版本") + " 吗？更新会替换程序文件并重启服务，期间管理面板会短暂不可用。",
              confirmText: "确认更新",
              cancelText: "取消",
              danger: true
            });
            if (!confirmed) return;
            setButtonBusy(applyBtn, true, "更新中…");
            try {
              var body = { version: latest || "" };
              if (!body.version) delete body.version;
              var result = await apiPost("/system/update/apply", body);
              if (disposed) return;
              var jobId = result && typeof result === "object" ? firstString(result, ["job_id", "jobId", "task_id", "taskId", "version"]) : "";
              toast(jobId ? "更新任务已提交（" + jobId + "）" : "更新任务已提交", "success");
              refreshTaskSummary();
              later(function () { loadUpdate(); }, 2000);
              later(function () { loadUpdate(); }, 6000);
            } catch (err) {
              if (disposed) return;
              toast(errorText(err), "danger");
            } finally {
              if (!disposed) setButtonBusy(applyBtn, false);
            }
          }
        });
        actions.appendChild(applyBtn);
        actions.appendChild(makeBtn("重新检查", { small: true, tone: "ghost", icon: "refresh", onClick: function () { loadUpdate(); } }));
        wrap.appendChild(actions);
      } else {
        wrap.appendChild(alertEl("success", "已是最新版本", current ? "当前版本 " + current + " 已是可用通道中的最新版本。" : "当前已是最新版本。"));
        var checkRow = h("div", { class: "row" });
        checkRow.appendChild(makeBtn("重新检查", { small: true, icon: "refresh", onClick: function () { loadUpdate(); } }));
        wrap.appendChild(checkRow);
      }
      updateCard.appendChild(wrap);
    }

    async function loadUpdate() {
      updateState.loading = true;
      updateState.error = null;
      if (!updateState.data) renderUpdate();
      try {
        var data = await apiGet("/system/update/check", { signal: controller.signal });
        if (disposed) return;
        updateState.data = data;
        updateState.error = null;
        updateState.loading = false;
      } catch (err) {
        if (disposed || isAbort(err)) return;
        updateState.error = err;
        updateState.loading = false;
      }
      if (!disposed) renderUpdate();
    }

    function renderDownloadSettings() {
      clear(downloadCard);
      if (downloadState.loading && !downloadState.data) {
        downloadCard.appendChild(loadingBlock("正在读取下载代理配置…"));
        return;
      }
      if (downloadState.error) {
        downloadCard.appendChild(alertEl("danger", "下载代理配置加载失败", errorText(downloadState.error)));
        var retryRow = h("div", { class: "row", style: { marginTop: "10px" } });
        retryRow.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { loadDownloadSettings(); } }));
        downloadCard.appendChild(retryRow);
        return;
      }
      var d = downloadState.data && typeof downloadState.data === "object" ? downloadState.data : {};
      var defaultPrefix = d.default_prefix || "https://v4.gh-proxy.org/${url}";
      var prefixInput = h("input", { class: "input", type: "text", value: d.prefix || "", placeholder: defaultPrefix, autocomplete: "off", spellcheck: false });
      var prefixUserInput = h("input", { class: "input", type: "text", value: d.prefix_username || "", placeholder: "可选，前缀代理使用 Basic 认证时填写", autocomplete: "off" });
      var prefixPassInput = h("input", { class: "input", type: "password", value: d.prefix_password || "", placeholder: "可选，前缀代理密码", autocomplete: "new-password" });
      var httpProxyInput = h("input", { class: "input", type: "text", value: d.http_proxy || "", placeholder: "可选，例如 http://1.2.3.4:7890 或 https://proxy.example.com:8443", autocomplete: "off", spellcheck: false });
      var httpUserInput = h("input", { class: "input", type: "text", value: d.http_proxy_username || "", placeholder: "可选，HTTP 代理用户名", autocomplete: "off" });
      var httpPassInput = h("input", { class: "input", type: "password", value: d.http_proxy_password || "", placeholder: "可选，HTTP 代理密码", autocomplete: "new-password" });
      var directInput = h("input", { type: "checkbox", checked: d.allow_direct_fallback !== false });
      var directLabel = h("label", { class: "row", style: { gap: "6px", cursor: "pointer" } }, directInput, h("span", { text: "代理失败时允许直连回退" }));

      function field(labelText, input, helpText, span2) {
        var wrap = h("label", { class: "field" + (span2 ? " span-2" : "") });
        wrap.appendChild(h("span", { class: "field-label", text: labelText }));
        wrap.appendChild(input);
        if (helpText) wrap.appendChild(h("span", { class: "field-help", text: helpText }));
        return wrap;
      }
      var form = h("div", { class: "form-grid" },
        field("前缀代理地址（GitHub 下载加速）", prefixInput, "默认 " + defaultPrefix + "，其中 ${url} 会被替换为真实下载地址；留空表示不使用前缀代理。", true),
        field("前缀代理用户名", prefixUserInput, "没有账号密码时留空。"),
        field("前缀代理密码", prefixPassInput, "没有账号密码时留空。"),
        field("HTTP 代理地址", httpProxyInput, "可选的标准 HTTP/HTTPS CONNECT 代理，例如 http://host:port；没有则留空。", true),
        field("HTTP 代理用户名", httpUserInput, "没有账号密码时留空。"),
        field("HTTP 代理密码", httpPassInput, "没有账号密码时留空。"),
        h("div", { class: "field span-2" }, directLabel)
      );
      downloadCard.appendChild(form);
      var note = alertEl("info", "统一生效范围", "以上代理配置同时用于面板自身更新（更新说明与程序包）、插件市场刷新、插件安装/升级以及核心插件自动更新，保存后立即生效，无需重启面板。");
      note.style.marginTop = "10px";
      downloadCard.appendChild(note);
      var actions = h("div", { class: "row", style: { marginTop: "10px" } });
      var saveBtn = makeBtn("保存代理设置", {
        tone: "primary",
        icon: "check",
        onClick: async function () {
          if (downloadState.saving) return;
          var body = {
            prefix: prefixInput.value.trim(),
            prefix_username: prefixUserInput.value.trim(),
            prefix_password: prefixPassInput.value,
            http_proxy: httpProxyInput.value.trim(),
            http_proxy_username: httpUserInput.value.trim(),
            http_proxy_password: httpPassInput.value,
            allow_direct_fallback: !!directInput.checked
          };
          downloadState.saving = true;
          setButtonBusy(saveBtn, true, "保存中…");
          try {
            var saved = await apiPost("/system/download-settings", body);
            if (disposed) return;
            downloadState.data = saved && typeof saved === "object" ? saved : body;
            toast("下载代理设置已保存并生效", "success");
            renderDownloadSettings();
          } catch (err) {
            if (disposed) return;
            toast(errorText(err), "danger");
          } finally {
            downloadState.saving = false;
            if (!disposed) setButtonBusy(saveBtn, false);
          }
        }
      });
      actions.appendChild(saveBtn);
      actions.appendChild(makeBtn("恢复默认前缀", {
        small: true,
        tone: "ghost",
        icon: "refresh",
        onClick: function () {
          prefixInput.value = defaultPrefix;
          prefixUserInput.value = "";
          prefixPassInput.value = "";
          toast("已填入默认前缀，点击“保存代理设置”才会生效", "info");
        }
      }));
      downloadCard.appendChild(actions);
    }

    async function loadDownloadSettings() {
      downloadState.loading = true;
      downloadState.error = null;
      if (!downloadState.data) renderDownloadSettings();
      try {
        var data = await apiGet("/system/download-settings", { signal: controller.signal });
        if (disposed) return;
        downloadState.data = data;
        downloadState.error = null;
        downloadState.loading = false;
      } catch (err) {
        if (disposed || isAbort(err)) return;
        downloadState.error = err;
        downloadState.loading = false;
      }
      if (!disposed) renderDownloadSettings();
    }

    function renderCapabilities() {
      clear(capsCard);
      if (capsState.loading && !capsState.data) {
        capsCard.appendChild(loadingBlock("正在读取系统能力清单…"));
        return;
      }
      if (capsState.error) {
        var err = capsState.error;
        var tone = isNotFoundError(err) ? "info" : "danger";
        capsCard.appendChild(alertEl(tone, isNotFoundError(err) ? "能力清单接口不可用" : "系统能力加载失败", errorText(err)));
        var retryRow = h("div", { class: "row", style: { marginTop: "10px" } });
        retryRow.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { loadCapabilities(); } }));
        capsCard.appendChild(retryRow);
        return;
      }
      var data = capsState.data;
      if (!data) {
        capsCard.appendChild(alertEl("info", "暂无系统能力信息", "接口未返回能力清单。"));
        return;
      }
      var rows = normalizeCapabilitiesData(data);
      var metaParts = [];
      if (data && typeof data === "object" && !Array.isArray(data)) {
        var osName = firstString(data, ["os", "platform"]);
        if (osName) metaParts.push(osName);
        var distro = firstString(data, ["distro", "distribution"]);
        if (distro) metaParts.push(distro);
        var ver = firstString(data, ["version", "os_version"]);
        if (ver) metaParts.push(ver);
        var arch = firstString(data, ["arch", "architecture"]);
        if (arch) metaParts.push(arch);
      }
      if (metaParts.length) capsCard.appendChild(h("div", { class: "meta-line", style: { marginBottom: "10px" }, text: metaParts.join(" · ") }));
      if (!rows.length) {
        capsCard.appendChild(alertEl("info", "未返回系统能力清单", "接口返回的数据中没有可识别的能力条目。"));
        return;
      }
      var supported = rows.filter(function (r) { return r.supported; }).length;
      var unsupported = rows.length - supported;
      var summary = h("div", { class: "cap-summary" });
      var okBadge = document.createElement("np-badge");
      okBadge.setAttribute("tone", "success");
      okBadge.textContent = "支持 " + supported + " 项";
      summary.appendChild(okBadge);
      if (unsupported > 0) {
        var noBadge = document.createElement("np-badge");
        noBadge.setAttribute("tone", "warning");
        noBadge.textContent = "不支持 " + unsupported + " 项";
        summary.appendChild(noBadge);
      }
      summary.appendChild(h("span", { class: "muted text-sm", text: "共 " + rows.length + " 项能力" }));
      capsCard.appendChild(summary);
      capsTable.loading = false;
      capsTable.error = "";
      capsTable.rows = rows;
      capsCard.appendChild(capsTable);
    }

    async function loadCapabilities() {
      capsState.loading = true;
      capsState.error = null;
      if (!capsState.data) renderCapabilities();
      try {
        var data = await apiGet("/system/capabilities", { signal: controller.signal });
        if (disposed) return;
        capsState.data = data;
        capsState.error = null;
        capsState.loading = false;
      } catch (err) {
        if (disposed || isAbort(err)) return;
        capsState.error = err;
        capsState.loading = false;
      }
      if (!disposed) renderCapabilities();
    }

    function renderUsers() {
      clear(usersCard);
      usersCard.appendChild(openUsersBtn);
      if (usersState.loading && !usersState.data) {
        usersCard.appendChild(loadingBlock("正在读取用户列表…"));
        return;
      }
      if (usersState.error) {
        var err = usersState.error;
        if (isNotFoundError(err)) {
          usersCard.appendChild(alertEl("info", "用户管理接口尚未开放", "GET /api/v1/users 返回 NOT_FOUND。可先通过命令行管理账户，例如：nexpanel user create --role owner"));
        } else if (isForbiddenError(err)) {
          usersCard.appendChild(alertEl("warning", "无权查看用户列表", errorText(err)));
        } else {
          usersCard.appendChild(alertEl("danger", "用户列表加载失败", errorText(err)));
        }
        var retryRow = h("div", { class: "row", style: { marginTop: "10px" } });
        retryRow.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { loadUsers(); } }));
        usersCard.appendChild(retryRow);
        return;
      }
      var list = usersState.data || [];
      if (!list.length) {
        var empty = document.createElement("np-empty");
        empty.setAttribute("heading", "暂无用户");
        empty.setAttribute("description", "用户管理接口返回了空列表。");
        empty.setAttribute("icon", "users");
        usersCard.appendChild(empty);
        return;
      }
      usersTable.error = "";
      usersTable.loading = false;
      usersTable.rows = list;
      usersCard.appendChild(usersTable);
    }

    async function loadUsers() {
      usersState.loading = true;
      usersState.error = null;
      if (!usersState.data) renderUsers();
      try {
        var data = await apiGet("/users", { signal: controller.signal });
        if (disposed) return;
        var list = [];
        asArray(data, ["users", "items", "list"]).forEach(function (raw) {
          var user = normalizeUserRow(raw);
          if (user) list.push(user);
        });
        list.sort(function (a, b) { return a.username.localeCompare(b.username, "zh-CN"); });
        usersState.data = list;
        usersState.error = null;
        usersState.loading = false;
      } catch (err) {
        if (disposed || isAbort(err)) return;
        usersState.error = err;
        usersState.loading = false;
      }
      if (!disposed) renderUsers();
    }

    async function refreshAll() {
      setButtonBusy(refreshAllBtn, true, "刷新中…");
      try {
        await Promise.all([loadIdentity(), loadCapabilities(), loadUpdate(), loadUsers(), loadDownloadSettings()]);
      } finally {
        if (!disposed) setButtonBusy(refreshAllBtn, false);
      }
    }

    pageRoot.appendChild(page);
    loadIdentity();
    loadCapabilities();
    loadUpdate();
    loadUsers();
    loadDownloadSettings();

    return function cleanup() {
      disposed = true;
      controller.abort();
      timers.forEach(function (id) { clearTimeout(id); });
      timers = [];
    };
  }

  /* ======================================================================
   * Users page
   * ==================================================================== */

  function mountUsersPage(pageRoot) {
    var controller = new AbortController();
    var disposed = false;
    var page = h("div", { class: "page" });
    var refreshBtn = makeBtn("刷新", { icon: "refresh", onClick: function () { load(); } });
    var addUserBtn = makeBtn("新增用户", { tone: "primary", icon: "plus", onClick: function () { openUserDialog(null); } });
    page.appendChild(pageHead(
      "用户管理",
      "创建、编辑、禁用和删除可登录面板的账户；支持重置密码。仅所有者拥有用户管理权限。",
      [refreshBtn, addUserBtn]
    ));
    var container = h("div", { class: "stack", style: { marginTop: "12px" } });
    page.appendChild(container);
    var table = createUsersTable({ onEdit: function (u) { openUserDialog(u); }, onDelete: function (u) { confirmDeleteUser(u); } });
    var notice = h("div", { class: "stack" });
    container.appendChild(notice);
    container.appendChild(table);
    table.addEventListener("np-retry", function () { load(); });
    var loadSeq = 0;

    function clearNotice() {
      clear(notice);
    }

    async function load() {
      var seq = ++loadSeq;
      table.hidden = false;
      table.loading = true;
      table.error = "";
      clearNotice();
      if (!table.rows.length) {
        /* np-table renders its own loading state */
      }
      try {
        var data = await apiGet("/users", { signal: controller.signal });
        if (disposed || seq !== loadSeq) return;
        var list = [];
        asArray(data, ["users", "items", "list"]).forEach(function (raw) {
          var user = normalizeUserRow(raw);
          if (user) list.push(user);
        });
        list.sort(function (a, b) { return a.username.localeCompare(b.username, "zh-CN"); });
        table.loading = false;
        table.error = "";
        table.rows = list;
        table.hidden = false;
      } catch (err) {
        if (disposed || seq !== loadSeq) return;
        if (isAbort(err)) return;
        table.loading = false;
        if (isNotFoundError(err)) {
          table.hidden = true;
          table.rows = [];
          var a1 = alertEl("info", "用户管理接口尚未开放", "GET /api/v1/users 返回 NOT_FOUND。请使用命令行管理用户，例如：nexpanel user create --role owner");
          notice.appendChild(a1);
          var retry1 = h("div", { class: "row" });
          retry1.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { load(); } }));
          notice.appendChild(retry1);
        } else if (isForbiddenError(err)) {
          table.hidden = true;
          table.rows = [];
          var a2 = alertEl("warning", "无权查看用户列表", errorText(err));
          notice.appendChild(a2);
          var retry2 = h("div", { class: "row" });
          retry2.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { load(); } }));
          notice.appendChild(retry2);
        } else {
          table.error = errorText(err);
        }
      }
    }

    var ROLE_OPTIONS = [
      { value: "owner", label: "所有者（全部权限）" },
      { value: "admin", label: "管理员（除用户管理与更新应用）" },
      { value: "operator", label: "操作员（变更操作）" },
      { value: "auditor", label: "审计员（审计与只读）" },
      { value: "readonly", label: "只读" }
    ];

    function openUserDialog(existing) {
      var dlg = document.createElement("np-dialog");
      dlg.setAttribute("heading", existing ? "编辑用户 · " + existing.username : "新增用户");
      dlg.setAttribute("size", "lg");
      trackDialog(dlg);
      var form = document.createElement("np-form");
      form.setAttribute("submit-label", existing ? "保存修改" : "创建用户");
      var fields = [
        {
          name: "username", label: "用户名", type: "text", required: true,
          disabled: !!existing,
          value: existing ? existing.username : "",
          placeholder: "例如 ops-admin",
          help: "2-64 位字母、数字、下划线、点或连字符；创建后不可修改。",
          validate: function (value) {
            if (!/^[A-Za-z0-9_.-]{2,64}$/.test(String(value || ""))) return "用户名只能包含字母、数字、下划线、点和连字符（2-64 位）。";
            return "";
          }
        },
        { name: "display_name", label: "显示名称", type: "text", value: existing ? (existing.display_name || "") : "", placeholder: "可选，用于界面显示" },
        {
          name: "role", label: "角色", type: "select", required: true,
          value: existing ? existing.role : "operator",
          options: ROLE_OPTIONS,
          help: "所有者可管理用户；管理员可安装和管理插件，但不能管理用户。"
        },
        {
          name: "password", label: existing ? "重置密码（留空不修改）" : "初始密码", type: "password",
          required: !existing,
          autocomplete: "new-password",
          help: existing ? "填写后将重置该用户密码并注销其现有会话。" : "至少 8 个字符。",
          validate: function (value) {
            var v = String(value || "");
            if (existing && !v) return "";
            if (v.length < 8) return "密码至少需要 8 个字符。";
            return "";
          }
        }
      ];
      if (existing) {
        fields.push({
          name: "disabled", label: "禁用该账户（禁用后无法登录，现有会话会被注销）",
          type: "checkbox", value: !!existing.disabled
        });
      }
      form.fields = fields;
      form.addEventListener("np-submit", async function (ev) {
        var values = ev.detail && ev.detail.values ? ev.detail.values : {};
        form.setFormError("");
        form.setBusy(true);
        try {
          if (!existing) {
            await apiPost("/users", {
              username: values.username,
              display_name: values.display_name || "",
              role: values.role,
              password: values.password
            });
            toast("用户 " + values.username + " 已创建", "success");
          } else {
            var patch = {
              display_name: values.display_name || "",
              role: values.role,
              disabled: !!values.disabled
            };
            if (values.password) patch.password = values.password;
            await apiRequest("PATCH", "/users/" + encodeURIComponent(existing.username), { body: patch });
            toast("用户 " + existing.username + " 已更新", "success");
          }
          if (disposed) return;
          dlg.close();
          load();
        } catch (err) {
          if (disposed || isAbort(err)) return;
          form.setBusy(false);
          form.setFormError(errorText(err));
        }
      });
      dlg.appendChild(form);
      document.body.appendChild(dlg);
      dlg.open();
    }

    function confirmDeleteUser(user) {
      var dlg = document.createElement("np-dialog");
      dlg.setAttribute("heading", "删除用户 · " + user.username);
      trackDialog(dlg);
      var body = h("div", { class: "detail-block" });
      dlg.appendChild(body);
      body.appendChild(alertEl("warning", "确认删除该用户", "删除后该用户将立即无法登录，现有会话会被注销；此操作不可恢复。"));
      var cancelBtn = makeBtn("取消", { tone: "ghost" });
      var delBtn = makeBtn("删除用户", { tone: "primary", icon: "trash" });
      cancelBtn.setAttribute("slot", "footer");
      delBtn.setAttribute("slot", "footer");
      dlg.appendChild(cancelBtn);
      dlg.appendChild(delBtn);
      cancelBtn.addEventListener("click", function () { dlg.close(); });
      delBtn.addEventListener("click", async function () {
        if (delBtn.disabled) return;
        setButtonBusy(delBtn, true, "删除中…");
        try {
          await apiRequest("DELETE", "/users/" + encodeURIComponent(user.username));
          if (disposed) return;
          dlg.close();
          toast("用户 " + user.username + " 已删除", "success");
          load();
        } catch (err) {
          if (disposed || isAbort(err)) return;
          setButtonBusy(delBtn, false);
          toast(errorText(err), "danger");
        }
      });
      document.body.appendChild(dlg);
      dlg.open();
    }

    pageRoot.appendChild(page);
    load();

    return function cleanup() {
      disposed = true;
      controller.abort();
    };
  }

  /* ======================================================================
   * Task center page
   * ==================================================================== */

  function timeValue(value) {
    var d = parseDate(value);
    return d ? d.getTime() : 0;
  }

  function shortJobId(id) {
    var s = String(id || "");
    if (s.length <= 18) return s;
    return s.slice(0, 10) + "…" + s.slice(-6);
  }

  function extractTaskLogLines(data) {
    if (typeof data === "string") {
      var parts = data.split(/\r?\n/);
      if (parts.length && parts[parts.length - 1] === "") parts.pop();
      return parts;
    }
    if (!data || typeof data !== "object") return [];
    if (typeof data.content === "string") return extractTaskLogLines(data.content);
    var entries = null;
    var keys = ["entries", "logs", "lines", "items", "records"];
    for (var k = 0; k < keys.length; k++) {
      if (Array.isArray(data[keys[k]])) {
        entries = data[keys[k]];
        break;
      }
    }
    if (!entries) {
      if (typeof data.data === "string") return extractTaskLogLines(data.data);
      if (Array.isArray(data.data)) entries = data.data;
    }
    if (!entries) return [];
    return entries.map(function (entry) {
      if (typeof entry === "string") return entry;
      if (entry && typeof entry === "object") {
        var msg = entry.message;
        if (msg === undefined) msg = entry.msg;
        if (msg === undefined) msg = entry.text;
        if (msg === undefined) msg = entry.line;
        if (msg === undefined) {
          try { return JSON.stringify(entry); } catch (e) { return String(entry); }
        }
        var prefix = "";
        var ts = entry.time || entry.timestamp || entry.ts || entry.created_at;
        if (ts) prefix += "[" + formatTimeShort(ts) + "] ";
        var lvl = entry.level || entry.severity;
        if (lvl) prefix += "[" + String(lvl).toUpperCase() + "] ";
        return prefix + String(msg);
      }
      return String(entry);
    });
  }

  function mountTaskCenterPage(pageRoot) {
    var controller = new AbortController();
    var disposed = false;
    var local = {
      tasks: [],
      filter: "",
      autoRefresh: true,
      listSeq: 0,
      detailSeq: 0,
      selectedId: "",
      drawer: null,
      drawerInfo: null,
      cancelBtn: null,
      logViewer: null,
      logState: null,
      logLoadBtn: null,
      logMoreBtn: null,
      logStatus: null,
      detailTimer: null
    };

    var page = h("div", { class: "page" });
    var refreshBtn = makeBtn("刷新", { icon: "refresh", onClick: function () { loadList(); } });
    var autoLabel = h("label", { class: "check-line" });
    var autoCheck = h("input", { type: "checkbox" });
    autoCheck.checked = true;
    autoCheck.addEventListener("change", function () {
      local.autoRefresh = autoCheck.checked;
      if (local.autoRefresh) loadList();
    });
    autoLabel.appendChild(autoCheck);
    autoLabel.appendChild(h("span", { text: "自动刷新" }));
    page.appendChild(pageHead(
      "任务中心",
      "查看插件与系统长任务的进度、错误与日志。任务在后台执行；列表通过 SSE 实时更新，并在页面可见时定时刷新。",
      [refreshBtn, autoLabel]
    ));

    var filterSelect = h("select", { class: "select", attrs: { "aria-label": "按任务状态筛选" } });
    filterSelect.style.width = "auto";
    filterSelect.style.minWidth = "160px";
    var allOption = h("option", { value: "", text: "全部状态" });
    filterSelect.appendChild(allOption);
    Object.keys(TASK_STATE_INFO).forEach(function (key) {
      filterSelect.appendChild(h("option", { value: key, text: TASK_STATE_INFO[key].label }));
    });
    filterSelect.addEventListener("change", function () {
      local.filter = filterSelect.value;
      applyRows();
    });
    var activeInfo = h("span", { class: "muted text-sm" });
    var filterRow = h("div", { class: "task-filter-row" });
    filterRow.appendChild(filterSelect);
    filterRow.appendChild(h("span", { class: "spacer" }));
    filterRow.appendChild(activeInfo);
    page.appendChild(filterRow);

    var table = document.createElement("np-table");
    table.setAttribute("searchable", "");
    table.setAttribute("search-placeholder", "搜索任务 ID、插件或处理器…");
    table.setAttribute("empty-text", "暂无任务");
    table.setAttribute("page-size", "10");
    table.setAttribute("row-click", "");
    table.rowSearchText = function (job) {
      return [job.id, job.plugin_id, job.handler, job.state].join(" ");
    };
    table.columns = [
      {
        key: "id",
        label: "任务",
        render: function (_value, job) {
          var cell = h("div", { class: "plugin-name-cell" });
          cell.appendChild(h("div", { class: "plugin-name", text: job.handler || "任务" }));
          var idEl = h("span", { class: "plugin-id", text: shortJobId(job.id), title: job.id });
          cell.appendChild(idEl);
          return cell;
        }
      },
      {
        key: "plugin_id",
        label: "插件",
        render: function (value) { return h("span", { class: "plugin-id", text: value || "—" }); }
      },
      {
        key: "state",
        label: "状态",
        sortable: true,
        render: function (value) { return stateBadge(value); }
      },
      {
        key: "progress",
        label: "进度",
        render: function (_value, job) {
          var pct = Math.max(0, Math.min(100, Math.round(numOr(job.progress, 0))));
          var wrap = h("div", { class: "task-progress", style: { minWidth: "120px" } });
          var head = h("div", { class: "task-progress-head" });
          head.appendChild(h("span", { class: "muted", text: " " }));
          head.appendChild(h("span", { text: pct + "%" }));
          var prog = document.createElement("np-progress");
          prog.setAttribute("max", "100");
          prog.setAttribute("value", String(pct));
          if (job.state === "SUCCEEDED") prog.setAttribute("tone", "success");
          else if (job.state === "FAILED") prog.setAttribute("tone", "danger");
          else if (job.state === "CANCELLED") prog.setAttribute("tone", "warning");
          wrap.appendChild(head);
          wrap.appendChild(prog);
          return wrap;
        }
      },
      {
        key: "updated_at",
        label: "更新时间",
        sortable: true,
        format: function (value, job) { return formatTimeShort(value || job.created_at); }
      },
      {
        key: "actions",
        label: "操作",
        actions: true,
        render: function (_value, job) {
          var row = h("div", { class: "action-row" });
          row.appendChild(makeBtn("查看", {
            small: true,
            tone: "ghost",
            onClick: function () { openDrawer(job.id); }
          }));
          if (ACTIVE_TASK_STATES.has(job.state)) {
            row.appendChild(makeBtn("取消", {
              small: true,
              tone: "danger",
              onClick: function () { cancelJob(job); }
            }));
          }
          return row;
        }
      }
    ];
    table.addEventListener("np-retry", function () { loadList(); });
    table.addEventListener("np-row-click", function (ev) {
      var job = ev.detail && ev.detail.row;
      if (job && job.id) openDrawer(job.id);
    });
    page.appendChild(table);

    function findTaskIndex(id) {
      for (var i = 0; i < local.tasks.length; i++) {
        if (local.tasks[i].id === id) return i;
      }
      return -1;
    }

    function mergeJob(previous, incoming) {
      var mergedRaw = Object.assign({}, previous && previous.raw ? previous.raw : {}, incoming && incoming.raw ? incoming.raw : {});
      return unwrapJob(mergedRaw) || incoming;
    }

    function applyRows() {
      var active = local.tasks.filter(function (t) { return ACTIVE_TASK_STATES.has(t.state); }).length;
      activeInfo.textContent = local.tasks.length ? "活动任务 " + active + " 个 · 共 " + local.tasks.length + " 个任务" : "";
      var rows = local.tasks;
      if (local.filter) {
        rows = rows.filter(function (t) { return t.state === local.filter; });
      }
      table.rows = rows;
    }

    async function loadList() {
      if (disposed) return;
      var seq = ++local.listSeq;
      if (!local.tasks.length) table.loading = true;
      table.error = "";
      try {
        var data = await apiGet("/tasks", { signal: controller.signal });
        if (disposed || seq !== local.listSeq) return;
        var rawList = asArray(data, ["tasks", "items", "jobs"]);
        var jobs = [];
        rawList.forEach(function (raw) {
          var job = unwrapJob(raw);
          if (job) jobs.push(job);
        });
        var prevById = new Map();
        local.tasks.forEach(function (t) { prevById.set(t.id, t); });
        jobs = jobs.map(function (job) {
          var previous = prevById.get(job.id);
          return previous ? mergeJob(previous, job) : job;
        });
        jobs.sort(function (a, b) {
          var ta = timeValue(a.created_at || a.updated_at);
          var tb = timeValue(b.created_at || b.updated_at);
          if (ta !== tb) return tb - ta;
          return String(b.id).localeCompare(String(a.id));
        });
        local.tasks = jobs;
        table.loading = false;
        table.error = "";
        applyRows();
        if (local.selectedId) scheduleDetailRefresh(local.selectedId);
      } catch (err) {
        if (disposed || seq !== local.listSeq) return;
        if (isAbort(err)) return;
        table.loading = false;
        table.error = errorText(err);
      }
    }

    function scheduleDetailRefresh(id) {
      if (!id || local.selectedId !== id) return;
      if (local.detailTimer) clearTimeout(local.detailTimer);
      local.detailTimer = setTimeout(function () {
        local.detailTimer = null;
        refreshDetailInfo(id, true);
      }, 400);
    }

    function onBusJob(ev) {
      var incoming = ev && ev.detail;
      if (!incoming || !incoming.id || disposed) return;
      var idx = findTaskIndex(incoming.id);
      if (idx >= 0) local.tasks[idx] = mergeJob(local.tasks[idx], incoming);
      else local.tasks.unshift(incoming);
      applyRows();
      if (local.selectedId === incoming.id) scheduleDetailRefresh(incoming.id);
    }

    function closeDrawer() {
      if (local.detailTimer) {
        clearTimeout(local.detailTimer);
        local.detailTimer = null;
      }
      var drawer = local.drawer;
      local.drawer = null;
      local.drawerInfo = null;
      local.cancelBtn = null;
      local.logViewer = null;
      local.logState = null;
      local.logLoadBtn = null;
      local.logMoreBtn = null;
      local.logStatus = null;
      local.selectedId = "";
      if (drawer) {
        try { drawer.close(); } catch (e) { /* ignore */ }
        try { drawer.remove(); } catch (e) { /* ignore */ }
      }
    }

    async function cancelJob(job) {
      var ok = await confirmDialog({
        heading: "取消任务",
        message: "确定取消任务 " + job.id + " 吗？正在执行且不可中断的步骤可能不会立即停止。",
        confirmText: "取消任务",
        cancelText: "返回",
        danger: true
      });
      if (!ok || disposed) return;
      try {
        await apiPost("/tasks/" + encodeURIComponent(job.id) + "/cancel", {});
        if (disposed) return;
        toast("已提交取消请求", "success");
        loadList();
        if (local.selectedId === job.id) refreshDetailInfo(job.id, true);
        refreshTaskSummary();
      } catch (err) {
        if (disposed) return;
        toast(errorText(err), "danger");
      }
    }

    function renderDetailError(err) {
      var infoBox = local.drawerInfo;
      if (!infoBox) return;
      clear(infoBox);
      infoBox.appendChild(alertEl("danger", "任务详情加载失败", errorText(err)));
      var row = h("div", { class: "row" });
      row.appendChild(makeBtn("重试", { small: true, icon: "refresh", onClick: function () { refreshDetailInfo(local.selectedId, true); } }));
      infoBox.appendChild(row);
    }

    function renderDetailInfo(job) {
      var infoBox = local.drawerInfo;
      if (!infoBox) return;
      clear(infoBox);
      var stateInfo = TASK_STATE_INFO[job.state];
      var active = ACTIVE_TASK_STATES.has(job.state);
      var head = h("div", { class: "row" });
      head.appendChild(stateBadge(job.state));
      head.appendChild(h("span", { class: "plugin-id break", text: job.id, title: job.id }));
      head.appendChild(makeBtn("复制 ID", {
        small: true,
        tone: "ghost",
        icon: "copy",
        onClick: async function () {
          var ok = await copyText(job.id);
          toast(ok ? "已复制任务 ID" : "复制失败，请手动选择文本", ok ? "success" : "warning");
        }
      }));
      infoBox.appendChild(head);

      var pct = Math.max(0, Math.min(100, Math.round(numOr(job.progress, 0))));
      var progressWrap = h("div", { class: "task-progress" });
      var progressHead = h("div", { class: "task-progress-head" });
      progressHead.appendChild(h("span", { text: "进度" }));
      progressHead.appendChild(h("span", { text: pct + "%" }));
      var prog = document.createElement("np-progress");
      prog.setAttribute("max", "100");
      prog.setAttribute("value", String(pct));
      if (job.state === "SUCCEEDED") prog.setAttribute("tone", "success");
      else if (job.state === "FAILED") prog.setAttribute("tone", "danger");
      else if (job.state === "CANCELLED") prog.setAttribute("tone", "warning");
      progressWrap.appendChild(progressHead);
      progressWrap.appendChild(prog);
      infoBox.appendChild(progressWrap);

      if (job.error) {
        var errText;
        if (typeof job.error === "string") errText = job.error;
        else if (job.error && typeof job.error === "object") {
          errText = (job.error.message || job.error.code || "") + (job.error.code ? "（" + job.error.code + "）" : "");
          if (!errText) {
            try { errText = JSON.stringify(job.error); } catch (e) { errText = String(job.error); }
          }
        } else errText = String(job.error);
        infoBox.appendChild(alertEl("danger", "任务错误", errText));
      }

      var kv = h("dl", { class: "task-kv" });
      function addKv(label, value) {
        kv.appendChild(h("dt", { text: label }));
        kv.appendChild(h("dd", { text: value === undefined || value === null || value === "" ? "—" : String(value) }));
      }
      addKv("任务 ID", job.id);
      addKv("插件", job.plugin_id);
      addKv("处理器", job.handler);
      addKv("状态", stateInfo ? stateInfo.label : job.state);
      addKv("请求 ID", job.request_id);
      addKv("创建时间", formatTime(job.created_at));
      addKv("更新时间", formatTime(job.updated_at));
      var raw = job.raw && typeof job.raw === "object" ? job.raw : {};
      var known = new Set(["id", "job_id", "jobId", "plugin_id", "pluginId", "handler", "state", "status", "progress", "created_at", "createdAt", "updated_at", "updatedAt", "request_id", "requestId", "error", "last_error", "error_message"]);
      Object.keys(raw).forEach(function (key) {
        if (known.has(key)) return;
        var value = raw[key];
        if (value === null || value === undefined) return;
        if (typeof value === "object") return;
        addKv(key, value);
      });
      infoBox.appendChild(kv);
      if (local.cancelBtn) local.cancelBtn.hidden = !active;
    }

    async function refreshDetailInfo(id, quiet) {
      if (disposed || !local.drawerInfo || local.selectedId !== id) return;
      var infoBox = local.drawerInfo;
      if (!quiet) {
        clear(infoBox);
        infoBox.appendChild(loadingBlock("正在读取任务详情…"));
      }
      var seq = ++local.detailSeq;
      try {
        var data = await apiGet("/tasks/" + encodeURIComponent(id), { signal: controller.signal });
        if (disposed || seq !== local.detailSeq || local.selectedId !== id || !local.drawerInfo) return;
        var payload = data && typeof data === "object" && data.task && typeof data.task === "object" ? data.task : data;
        var job = unwrapJob(payload);
        if (!job) throw new ApiError("任务详情数据无效", { code: "INVALID_ARGUMENT" });
        var idx = findTaskIndex(id);
        if (idx >= 0) {
          job = mergeJob(local.tasks[idx], job);
          local.tasks[idx] = job;
          applyRows();
        }
        renderDetailInfo(job);
      } catch (err) {
        if (disposed || isAbort(err) || seq !== local.detailSeq) return;
        if (err && err.name === "ApiError" && err.status === 401) return;
        renderDetailError(err);
      }
    }

    async function loadLogs(more) {
      var st = local.logState;
      if (!st || st.loading) return;
      if (more && (st.exhausted || !st.started)) return;
      var id = local.selectedId;
      if (!id) return;
      var limit = 32768;
      var offset = more ? st.nextOffset : 0;
      st.loading = true;
      if (!more && local.logViewer) local.logViewer.setLines([]);
      if (local.logStatus) local.logStatus.textContent = "正在加载日志…";
      if (local.logMoreBtn) local.logMoreBtn.disabled = true;
      try {
        var data = await apiGet("/tasks/" + encodeURIComponent(id) + "/logs?offset=" + encodeURIComponent(String(offset)) + "&limit=" + limit, { signal: controller.signal });
        if (disposed || local.logState !== st) return;
        var contentString = typeof data === "string" ? data :
          (data && typeof data === "object" && typeof data.content === "string" ? data.content : null);
        var lines = extractTaskLogLines(data);
        var next = null;
        if (data && typeof data === "object" && !Array.isArray(data)) {
          next = numOr(pick(data, ["next_offset", "nextOffset"]), null);
          var hasMore = pick(data, ["has_more", "hasMore", "more"]);
          if (next === null) {
            if (hasMore !== undefined && !toBool(hasMore)) next = null;
            else if (contentString !== null) {
              var readBytes = jsonByteLength(contentString);
              next = readBytes > 0 && readBytes >= limit ? offset + readBytes : null;
            } else if (lines.length >= limit) {
              next = offset + lines.length;
            }
          }
        } else if (contentString !== null) {
          var readRaw = jsonByteLength(contentString);
          next = readRaw > 0 && readRaw >= limit ? offset + readRaw : null;
        } else if (Array.isArray(data) && data.length >= limit) {
          next = offset + data.length;
        }
        if (!more) st.lines = [];
        st.lines = st.lines.concat(lines);
        if (st.lines.length > 5000) st.lines = st.lines.slice(st.lines.length - 5000);
        st.started = true;
        st.offset = offset;
        st.nextOffset = next === null ? offset + (contentString !== null ? jsonByteLength(contentString) : lines.length) : next;
        st.exhausted = next === null;
        if (local.logViewer) local.logViewer.setLines(st.lines);
        if (local.logStatus) local.logStatus.textContent = st.lines.length ? (st.exhausted ? "已加载全部日志" : "已加载 " + st.lines.length + " 行") : "暂无日志";
      } catch (err) {
        if (disposed || isAbort(err) || local.logState !== st) return;
        if (isNotFoundError(err)) {
          st.exhausted = true;
          st.started = true;
          if (local.logStatus) local.logStatus.textContent = "日志接口不可用";
          if (local.logViewer) local.logViewer.setLines(["任务日志接口暂不可用（可能尚未实现，或该任务没有日志）。"]);
        } else if (err && err.name === "ApiError" && err.status === 401) {
          return;
        } else {
          if (local.logStatus) local.logStatus.textContent = "日志加载失败";
          if (local.logViewer) local.logViewer.append("加载日志失败：" + errorText(err));
        }
      } finally {
        st.loading = false;
        if (!disposed && local.logState === st) {
          if (local.logMoreBtn) local.logMoreBtn.disabled = st.exhausted || !st.started;
          if (local.logLoadBtn && local.logLoadBtn.isConnected) setButtonBusy(local.logLoadBtn, false);
        }
      }
    }

    function openDrawer(taskId) {
      closeDrawer();
      local.selectedId = taskId;
      var drawer = document.createElement("np-drawer");
      drawer.setAttribute("heading", "任务详情");
      drawer.setAttribute("size", "lg");
      trackDialog(drawer);
      var content = h("div", { class: "task-detail" });
      var infoBox = h("div", { class: "stack tight" });
      var logSection = h("section", { attrs: { "aria-label": "任务日志" } });
      var logHead = h("div", { class: "task-section-head" });
      logHead.appendChild(h("h3", { text: "任务日志" }));
      var logActions = h("div", { class: "task-log-actions" });
      var logStatus = h("span", { class: "muted text-sm" });
      var loadLogsBtn = makeBtn("加载日志", { small: true, icon: "logs", onClick: function () { loadLogs(false); } });
      var moreLogsBtn = makeBtn("加载更多", { small: true, tone: "ghost", onClick: function () { loadLogs(true); }, disabled: true });
      logActions.appendChild(logStatus);
      logActions.appendChild(loadLogsBtn);
      logActions.appendChild(moreLogsBtn);
      logHead.appendChild(logActions);
      var logViewer = document.createElement("np-log-viewer");
      logViewer.setAttribute("height", "320px");
      logViewer.setAttribute("autoscroll", "");
      logViewer.setAttribute("wrap", "");
      logViewer.setAttribute("empty-text", "尚未加载日志");
      logSection.appendChild(logHead);
      logSection.appendChild(logViewer);
      content.appendChild(infoBox);
      content.appendChild(logSection);
      drawer.appendChild(content);

      var closeBtn = makeBtn("关闭", { tone: "ghost" });
      var cancelBtn = makeBtn("取消任务", { tone: "danger", icon: "stop" });
      closeBtn.setAttribute("slot", "footer");
      cancelBtn.setAttribute("slot", "footer");
      cancelBtn.hidden = true;
      closeBtn.addEventListener("click", function () { drawer.close(); });
      cancelBtn.addEventListener("click", function () {
        var idx = findTaskIndex(taskId);
        if (idx >= 0) cancelJob(local.tasks[idx]);
      });
      drawer.appendChild(closeBtn);
      drawer.appendChild(cancelBtn);
      local.drawer = drawer;
      local.drawerInfo = infoBox;
      local.cancelBtn = cancelBtn;
      local.logViewer = logViewer;
      local.logLoadBtn = loadLogsBtn;
      local.logMoreBtn = moreLogsBtn;
      local.logStatus = logStatus;
      local.logState = { offset: 0, nextOffset: 0, started: false, loading: false, exhausted: false, lines: [] };
      drawer.addEventListener("np-close", function () {
        if (local.drawer === drawer) {
          local.drawer = null;
          local.drawerInfo = null;
          local.cancelBtn = null;
          local.logViewer = null;
          local.logLoadBtn = null;
          local.logMoreBtn = null;
          local.logStatus = null;
          local.logState = null;
          local.selectedId = "";
        }
      });
      document.body.appendChild(drawer);
      drawer.open();
      infoBox.appendChild(loadingBlock("正在读取任务详情…"));
      refreshDetailInfo(taskId, false);
      loadLogs(false);
    }

    bus.addEventListener("job", onBusJob);
    var pollTimer = setInterval(function () {
      if (disposed || !local.autoRefresh) return;
      if (document.visibilityState !== "visible") return;
      loadList();
    }, 8000);

    pageRoot.appendChild(page);
    loadList();

    return function cleanup() {
      disposed = true;
      bus.removeEventListener("job", onBusJob);
      controller.abort();
      clearInterval(pollTimer);
      closeDrawer();
    };
  }

  /* ======================================================================
   * App bootstrap, login and event binding
   * ==================================================================== */

  async function enterApp() {
    state.authenticated = true;
    setView("app");
    hideLoginAlert();
    renderUserChrome();
    state.notifications = notificationsFromStorage();
    state.seenNotificationKeys = new Set();
    state.notifications.forEach(function (n) {
      state.seenNotificationKeys.add(notificationKey(n));
    });
    renderNotifications();
    updateNotificationCount();
    try {
      await loadNavigation();
    } catch (err) {
      if (isAbort(err)) return false;
      if (err && err.name === "ApiError" && err.status === 401) return false;
      state.nav = normalizeNavigation(fallbackNavigation(), { fallbackFixed: true });
      state.routeIndex = state.nav.routeIndex;
      state.homeTarget = state.nav.homeTarget;
      state.navSource = "fallback";
    }
    renderSidebar();
    renderUserChrome();
    setupSSE();
    loadHostIdentity();
    restoreTabsAndRoute();
    startTaskSummaryLoop();
    loadBootstrap();
    return true;
  }

  function bindLoginForm() {
    var form = $("#login-form");
    var username = $("#login-username");
    var password = $("#login-password");
    var toggle = $("#login-password-toggle");
    if (!form || !username || !password) return;
    if (toggle) {
      toggle.addEventListener("click", function () {
        var show = password.type === "password";
        password.type = show ? "text" : "password";
        toggle.setAttribute("aria-pressed", show ? "true" : "false");
        toggle.setAttribute("aria-label", show ? "隐藏密码" : "显示密码");
        try { password.focus(); } catch (e) { /* ignore */ }
      });
    }
    form.addEventListener("submit", async function (ev) {
      ev.preventDefault();
      if (state.loggingIn) return;
      var u = username.value.trim();
      var p = password.value;
      hideLoginAlert();
      if (!u) {
        showLoginAlert("请输入用户名。", "", "error");
        try { username.focus(); } catch (e) { /* ignore */ }
        return;
      }
      if (!p) {
        showLoginAlert("请输入密码。", "", "error");
        try { password.focus(); } catch (e) { /* ignore */ }
        return;
      }
      setLoginBusy(true);
      try {
        var loginData = await apiPost("/auth/login", { username: u, password: p }, { auth: false, csrf: false });
        if (loginData && typeof loginData === "object") {
          var token = pick(loginData, ["csrf_token", "csrfToken", "csrf"]);
          if (typeof token === "string" && token) state.csrf = token;
        }
        await refreshSession();
        form.reset();
        password.type = "password";
        if (toggle) {
          toggle.setAttribute("aria-pressed", "false");
          toggle.setAttribute("aria-label", "显示密码");
        }
        var entered = await enterApp();
        setLoginBusy(false);
        if (entered === false) return;
      } catch (err) {
        if (isAbort(err)) {
          setLoginBusy(false);
          return;
        }
        if (state.view === "app") {
          console.error("enter app failed", err);
          setLoginBusy(false);
          toast(errorText(err), "danger");
          return;
        }
        var ae = err && err.name === "ApiError" ? err : null;
        var code = ae ? ae.code : "";
        var message = ae ? ae.message : (err && err.message ? String(err.message) : "登录失败，请稍后重试。");
        var tone = "error";
        if (code === "AUTH_RATE_LIMITED" || code === "RATE_LIMITED") tone = "warning";
        showLoginAlert(message, code, tone);
        if (state.firstRunDetected || code === "AUTH_REQUIRED" || /bootstrap|引导|初始化|创建管理员|首次/i.test(message)) {
          showBootstrapHint(true);
        }
        setLoginBusy(false);
        password.value = "";
        focusLoginField(true);
      }
    });
  }

  function bindChrome() {
    var themeBtn = $("#btn-theme");
    if (themeBtn) themeBtn.addEventListener("click", toggleTheme);
    var tasksBtn = $("#btn-tasks");
    if (tasksBtn) tasksBtn.addEventListener("click", function () { go("/tasks"); });
    var bell = $("#btn-notifications");
    if (bell) bell.addEventListener("click", function () { toggleNotifications(); });
    var userBtn = $("#btn-user-menu");
    if (userBtn) {
      userBtn.addEventListener("click", function (ev) {
        ev.stopPropagation();
        toggleUserMenu();
      });
    }
    var logoutBtn = $("#btn-logout");
    if (logoutBtn) logoutBtn.addEventListener("click", function () { doLogout(); });
    var settingsLink = $("#user-settings-link");
    if (settingsLink) settingsLink.addEventListener("click", closeUserMenu);
    var mobileBtn = $("#btn-mobile-nav");
    if (mobileBtn) {
      mobileBtn.addEventListener("click", function () {
        var sidebar = $("#sidebar");
        if (sidebar && sidebar.classList.contains("open")) closeMobileNav();
        else openMobileNav();
      });
    }
    var backdrop = $("#sidebar-backdrop");
    if (backdrop) backdrop.addEventListener("click", closeMobileNav);
    var collapseBtn = $("#btn-collapse-sidebar");
    if (collapseBtn) collapseBtn.addEventListener("click", function () { setSidebarCollapsed(!state.sidebarCollapsed); });
    var searchBtn = $("#btn-search");
    if (searchBtn) searchBtn.addEventListener("click", openPalette);
    var clearNotif = $("#btn-clear-notifications");
    if (clearNotif) clearNotif.addEventListener("click", clearNotifications);

    document.addEventListener("click", function (ev) {
      var target = ev.target;
      var inUserMenu = target && target.closest ? target.closest(".user-menu-wrap") : null;
      if (!inUserMenu) closeUserMenu();
      var panel = $("#notifications-panel");
      var bellBtn = $("#btn-notifications");
      if (panel && !panel.hidden) {
        var inPanel = target && panel.contains(target);
        var inBell = bellBtn && target && bellBtn.contains(target);
        if (!inPanel && !inBell) closeNotifications();
      }
    });

    try {
      var mq = window.matchMedia("(prefers-color-scheme: dark)");
      var onMq = function () {
        if (!storageGet(STORAGE_KEYS.theme)) {
          applyTheme(mq.matches ? "dark" : "light", false, true);
        }
      };
      if (mq.addEventListener) mq.addEventListener("change", onMq);
      else if (mq.addListener) mq.addListener(onMq);
    } catch (e) { /* ignore */ }
  }

  function bindPalette() {
    var dialog = $("#palette");
    if (!dialog) return;
    var input = $("#palette-input");
    var closeBtn = $("#palette-close");
    if (closeBtn) closeBtn.addEventListener("click", closePalette);
    dialog.addEventListener("click", function (ev) {
      if (ev.target === dialog) closePalette();
    });
    dialog.addEventListener("close", function () {
      if (input) input.value = "";
    });
    if (input) {
      input.addEventListener("input", function () {
        state.paletteIndex = 0;
        renderPalette();
      });
      input.addEventListener("keydown", function (ev) {
        var items = state.paletteVisible || [];
        if (ev.key === "ArrowDown") {
          ev.preventDefault();
          if (!items.length) return;
          state.paletteIndex = (state.paletteIndex + 1) % items.length;
          updatePaletteActive(true);
        } else if (ev.key === "ArrowUp") {
          ev.preventDefault();
          if (!items.length) return;
          state.paletteIndex = (state.paletteIndex - 1 + items.length) % items.length;
          updatePaletteActive(true);
        } else if (ev.key === "Enter") {
          ev.preventDefault();
          choosePalette(state.paletteIndex);
        } else if (ev.key === "Escape") {
          ev.preventDefault();
          closePalette();
        } else if (ev.key === "Home") {
          ev.preventDefault();
          state.paletteIndex = 0;
          updatePaletteActive(true);
        } else if (ev.key === "End") {
          ev.preventDefault();
          if (items.length) state.paletteIndex = items.length - 1;
          updatePaletteActive(true);
        }
      });
    }
  }

  function bindGlobalEvents() {
    window.addEventListener("hashchange", handleRoute);
    window.addEventListener("resize", function () {
      if (window.innerWidth > 900) closeMobileNav();
    });
    window.addEventListener("message", handleFrameMessage);
    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "visible" && state.authenticated) refreshTaskSummary();
    });
    document.addEventListener("keydown", function (ev) {
      var key = ev.key || "";
      if ((ev.ctrlKey || ev.metaKey) && !ev.altKey && (key === "k" || key === "K")) {
        if (!state.authenticated) return;
        ev.preventDefault();
        var palette = $("#palette");
        if (palette && (palette.open || palette.hasAttribute("open"))) closePalette();
        else openPalette();
        return;
      }
      if (key === "Escape") {
        closeUserMenu();
        closeNotifications();
        closeMobileNav();
        var dlg = $("#palette");
        if (dlg && (dlg.open || dlg.hasAttribute("open"))) closePalette();
      }
    });
  }

  function init() {
    defineComponents();
    initTheme();
    state.sidebarCollapsed = storageGet(STORAGE_KEYS.sidebar) === "1";
    var savedGroups = jsonGet(STORAGE_KEYS.groups, []);
    state.openGroups = new Set(Array.isArray(savedGroups) ? savedGroups.filter(function (g) { return typeof g === "string"; }) : []);
    setSidebarCollapsed(state.sidebarCollapsed);
    bindLoginForm();
    bindChrome();
    bindPalette();
    bindGlobalEvents();
    loadBootstrap();
    (async function boot() {
      try {
        await refreshSession();
        await enterApp();
      } catch (err) {
        if (isAbort(err)) return;
        if (state.view === "login") return;
        var authProblem = err && err.name === "ApiError" &&
          (err.status === 401 || err.code === "AUTH_REQUIRED" || err.code === "AUTH_INVALID");
        if (authProblem) showLoginView({ bootstrapHint: true });
        else showLoginView({ message: errorText(err), tone: "warning" });
      }
    })();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
