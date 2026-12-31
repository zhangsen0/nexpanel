/*
 * NexPanel plugin bridge (UI ABI 1).
 *
 * Loaded by plugin pages that run inside a sandboxed iframe
 * (sandbox="allow-scripts", opaque origin). The bridge never reads or touches
 * cookies, localStorage, CSRF tokens or the management HTTP API directly.
 * It only forwards structured calls to the parent Shell, which owns the
 * authenticated session and enforces permissions.
 *
 * Usage inside a plugin page:
 *   <script src="/static/plugin-bridge.js"></script>
 *   const result = await NexPanel.invoke("get_dashboard", {});
 *   render(result.data);
 *
 * Protocol (postMessage):
 *   Shell -> iframe : {protocol:1,type:"shell.init",nonce,plugin_id,route,user,theme}
 *   iframe -> Shell : {protocol:1,type:"plugin.invoke",nonce,request_id,plugin_id,method,args}
 *   Shell -> iframe : {protocol:1,type:"plugin.result",nonce,request_id,ok,data,error}
 *   Shell -> iframe : {protocol:1,type:"shell.theme",theme}
 */
(function () {
  "use strict";

  var PROTOCOL = 1;
  var BRIDGE_VERSION = "1.0.0";
  var TIMEOUT_MS = 300000;
  var MAX_ARGS_BYTES = 512 * 1024;
  var MAX_METHOD_LENGTH = 64;
  var METHOD_RE = /^[A-Za-z0-9_.\-]+$/;
  var REQUEST_ID_RE = /^[A-Za-z0-9_.\-]{4,128}$/;

  var initInfo = null;
  var pending = new Map();
  var readyWaiters = [];
  var subscribers = {
    init: new Set(),
    theme: new Set(),
    error: new Set()
  };

  function makeError(code, message, extra) {
    var err = new Error(message || code || "请求失败");
    err.name = "NexPanelError";
    err.code = code || "UNKNOWN_ERROR";
    if (extra && typeof extra === "object") {
      if (extra.request_id) err.request_id = extra.request_id;
      if (typeof extra.retryable === "boolean") err.retryable = extra.retryable;
      if (extra.details !== undefined) err.details = extra.details;
    }
    return err;
  }

  function randomId(prefix) {
    var bytes = new Uint8Array(16);
    if (window.crypto && typeof window.crypto.getRandomValues === "function") {
      window.crypto.getRandomValues(bytes);
    } else {
      for (var i = 0; i < bytes.length; i++) {
        bytes[i] = Math.floor(Math.random() * 256);
      }
    }
    var hex = "";
    for (var j = 0; j < bytes.length; j++) {
      hex += (bytes[j] < 16 ? "0" : "") + bytes[j].toString(16);
    }
    return (prefix || "req") + "-" + hex;
  }

  function byteLength(text) {
    if (typeof TextEncoder === "function") {
      try {
        return new TextEncoder().encode(text).length;
      } catch (e) {
        /* fall through */
      }
    }
    return text.length;
  }

  function snapshotInit() {
    if (!initInfo) return null;
    return {
      nonce: initInfo.nonce,
      plugin_id: initInfo.plugin_id,
      route: initInfo.route,
      user: initInfo.user,
      theme: initInfo.theme
    };
  }

  function emit(event, payload) {
    var set = subscribers[event];
    if (!set) return;
    set.forEach(function (cb) {
      try {
        cb(payload);
      } catch (e) {
        if (window.console && console.error) console.error("NexPanel bridge listener error", e);
      }
    });
  }

  function applyTheme(theme) {
    var value = theme === "dark" ? "dark" : "light";
    if (document.documentElement) {
      document.documentElement.setAttribute("data-theme", value);
    }
    return value;
  }

  function validateArgs(args) {
    if (args === undefined || args === null) return "{}";
    if (typeof args !== "object") {
      throw makeError("INVALID_ARGUMENT", "invoke 的 args 必须是对象或数组");
    }
    var json;
    try {
      json = JSON.stringify(args);
    } catch (e) {
      throw makeError("INVALID_ARGUMENT", "args 必须可序列化为 JSON");
    }
    if (typeof json !== "string") {
      throw makeError("INVALID_ARGUMENT", "args 必须可序列化为 JSON");
    }
    if (byteLength(json) > MAX_ARGS_BYTES) {
      throw makeError("REQUEST_TOO_LARGE", "args 超过 512 KiB 限制");
    }
    return json;
  }

  function validateMethod(method) {
    if (typeof method !== "string" || !method || method.length > MAX_METHOD_LENGTH || !METHOD_RE.test(method)) {
      throw makeError("INVALID_ARGUMENT", "非法的插件方法名");
    }
    return method;
  }

  function post(message) {
    if (window.parent && window.parent !== window) {
      window.parent.postMessage(message, "*");
    }
  }

  function send(entry) {
    if (!initInfo) return;
    entry.sent = true;
    entry.nonce = initInfo.nonce;
    post({
      protocol: PROTOCOL,
      type: "plugin.invoke",
      nonce: initInfo.nonce,
      request_id: entry.requestId,
      plugin_id: initInfo.plugin_id,
      method: entry.method,
      args: JSON.parse(entry.argsJson)
    });
  }

  function settleReject(entry, error) {
    if (!pending.has(entry.requestId)) return;
    pending.delete(entry.requestId);
    if (entry.timer) clearTimeout(entry.timer);
    try {
      emit("error", error);
    } catch (e) {
      /* ignore */
    }
    entry.reject(error);
  }

  /**
   * Invoke a plugin NVM entrypoint through the Shell.
   * Resolves with {ok:true, data, request_id}; rejects with a NexPanelError
   * carrying .code/.message/.request_id when the core or Shell reports failure.
   */
  function invoke(method, args) {
    return new Promise(function (resolve, reject) {
      var argsJson;
      try {
        validateMethod(method);
        argsJson = validateArgs(args);
      } catch (err) {
        reject(err);
        return;
      }
      var requestId = randomId("req");
      var entry = {
        requestId: requestId,
        method: method,
        argsJson: argsJson,
        resolve: resolve,
        reject: reject,
        sent: false,
        nonce: null,
        timer: null
      };
      if (initInfo) entry.nonce = initInfo.nonce;
      pending.set(requestId, entry);
      entry.timer = setTimeout(function () {
        var err = makeError("TIMEOUT", "插件调用超时（300 秒）", { request_id: requestId, retryable: true });
        if (pending.has(requestId)) {
          pending.delete(requestId);
          emit("error", err);
          reject(err);
        }
      }, TIMEOUT_MS);
      if (initInfo) {
        try {
          send(entry);
        } catch (e) {
          settleReject(entry, makeError("INVALID_ARGUMENT", "无法发送请求"));
        }
      }
      // Otherwise the request stays queued until shell.init arrives.
    });
  }

  function handleMessage(event) {
    if (event.source !== window.parent) return;
    var data = event.data;
    if (!data || typeof data !== "object" || data.protocol !== PROTOCOL) return;

    if (data.type === "shell.init") {
      if (typeof data.nonce !== "string" || data.nonce.length < 8 || data.nonce.length > 256) return;
      if (typeof data.plugin_id !== "string" || !data.plugin_id) return;
      var previousNonce = initInfo ? initInfo.nonce : null;
      var next = {
        nonce: data.nonce,
        plugin_id: data.plugin_id,
        route: typeof data.route === "string" ? data.route : "",
        user: data.user && typeof data.user === "object" ? data.user : null,
        theme: applyTheme(data.theme)
      };
      initInfo = next;
      if (previousNonce && previousNonce !== next.nonce) {
        // A new handshake invalidates any in-flight requests for the old nonce.
        Array.from(pending.values()).forEach(function (entry) {
          if (entry.sent) {
            settleReject(entry, makeError("PLUGIN_BRIDGE_REINIT", "插件页面已重新握手", { request_id: entry.requestId }));
          }
        });
      }
      pending.forEach(function (entry) {
        if (!entry.sent) {
          try {
            send(entry);
          } catch (e) {
            settleReject(entry, makeError("INVALID_ARGUMENT", "无法发送请求"));
          }
        }
      });
      var resolved = readyWaiters.splice(0, readyWaiters.length);
      resolved.forEach(function (fn) { fn(snapshotInit()); });
      emit("init", snapshotInit());
      try {
        document.dispatchEvent(new CustomEvent("nexpanel:init", { detail: snapshotInit() }));
      } catch (e) {
        /* CustomEvent may be unavailable in very old engines */
      }
      return;
    }

    if (data.type === "plugin.result") {
      if (!initInfo || data.nonce !== initInfo.nonce) return;
      if (typeof data.request_id !== "string" || !REQUEST_ID_RE.test(data.request_id)) return;
      var entry = pending.get(data.request_id);
      if (!entry) return;
      pending.delete(data.request_id);
      if (entry.timer) clearTimeout(entry.timer);
      if (data.ok === true) {
        entry.resolve({
          ok: true,
          data: data.data,
          request_id: data.request_id
        });
      } else {
        var errInfo = data.error && typeof data.error === "object" ? data.error : {};
        var err = makeError(
          typeof errInfo.code === "string" && errInfo.code ? errInfo.code : "PLUGIN_ERROR",
          typeof errInfo.message === "string" && errInfo.message ? errInfo.message : "插件调用失败",
          {
            request_id: data.request_id,
            retryable: typeof errInfo.retryable === "boolean" ? errInfo.retryable : false
          }
        );
        emit("error", err);
        entry.reject(err);
      }
      return;
    }

    if (data.type === "shell.theme") {
      var theme = applyTheme(data.theme);
      if (initInfo) initInfo.theme = theme;
      emit("theme", theme);
    }
  }

  window.addEventListener("message", handleMessage);

  function ready() {
    if (initInfo) return Promise.resolve(snapshotInit());
    return new Promise(function (resolve) {
      readyWaiters.push(resolve);
    });
  }

  function on(event, callback) {
    if (!subscribers[event] || typeof callback !== "function") {
      return function () {};
    }
    subscribers[event].add(callback);
    return function () {
      subscribers[event].delete(callback);
    };
  }

  function off(event, callback) {
    if (subscribers[event]) subscribers[event].delete(callback);
  }

  var api = {
    protocol: PROTOCOL,
    bridgeVersion: BRIDGE_VERSION,
    invoke: invoke,
    ready: ready,
    on: on,
    off: off
  };

  Object.defineProperties(api, {
    pluginId: { get: function () { return initInfo ? initInfo.plugin_id : ""; } },
    route: { get: function () { return initInfo ? initInfo.route : ""; } },
    user: { get: function () { return initInfo ? initInfo.user : null; } },
    theme: { get: function () { return initInfo ? initInfo.theme : "light"; } },
    initialized: { get: function () { return !!initInfo; } }
  });

  window.NexPanel = Object.freeze(api);
})();
