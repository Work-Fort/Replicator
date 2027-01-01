// SPDX-License-Identifier: Apache-2.0
//
// Runs the unmodified SolidCraft web build in this page and carries out the
// typed steps the server sends, one at a time, in order.
//
// The server never sends code. Each step names one operation of OPERATIONS and
// its arguments; an unknown operation, an unknown argument or a wrong type is
// refused before anything reaches the editor.
//
// The design is the server's. This page shows it, and brings it back whenever it
// connects anew. The viewer can look at it from any side, which nobody else sees,
// but reaches the editor itself only after taking over, which the server decides.
//
// Upstream's own index.html registers a service worker. This page doesn't: a
// preview origin answers that with 403, so that a preview can't outlive its
// revocation, and the editor doesn't need one.

const MAX_TEXT = 16 * 1024 * 1024; // The editor's own limit on a request.
const MAX_ORBIT_SECONDS = 30;

const check = (ok, what) => { if (!ok) throw new Error(what); };

// Argument types: each takes a value and its name, and returns the value.
const number = (v, name) => { check(typeof v === "number" && Number.isFinite(v), `${name} must be a number`); return v; };
const positive = (v, name) => { check(number(v, name) > 0, `${name} must be more than 0`); return v; };
const flag = (v, name) => { check(typeof v === "boolean", `${name} must be true or false`); return v; };
const text = (max) => (v, name) => {
  check(typeof v === "string" && v.length > 0 && v.length <= max, `${name} must be 1 to ${max} characters`);
  return v;
};
const label = text(128);
const object = (v, name) => { check(isObject(v), `${name} must be an object`); return v; };
const optional = (type) => (v, name) => (v === undefined ? undefined : type(v, name));
const oneOf = (...values) => (v, name) => { check(values.includes(v), `${name} must be one of ${values.join(", ")}`); return v; };
const point = (size) => (v, name) => {
  check(Array.isArray(v) && v.length === size, `${name} must be ${size} numbers`);
  return v.map((n) => number(n, name));
};

const request = (method, params) => window.solidcraft.request(method, params);
const execute = (command, params) => window.solidcraft.execute(command, params);
const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
const nextFrame = () => new Promise((resolve) => requestAnimationFrame(resolve));

// Whether the viewer may use the editor itself.
let unlocked = false;
// Whether the page has shown a design yet.
let shown = false;

// Opens the design where the last step left it, and keeps the viewer's view of it.
async function restore({ name, text, sketch, selection, cursor }) {
  unlocked = false;
  const camera = shown ? await request("ui.camera", {}) : null;
  await request("document.import", { name, text });
  if (sketch) await execute("sketch.edit", { sketch });
  if (selection) await OPERATIONS.select_face.run(checkArgs("select_face", selection));
  await request("ui.agent_cursor", cursor ? checkArgs("cursor", cursor) : { show: false });
  if (camera) {
    const { target, yaw, pitch, distance } = camera;
    await request("ui.camera", { target, yaw, pitch, distance });
  } else {
    await request("ui.view", { view: "home", animate: false });
  }
  shown = true;
}

async function orbit({ yaw, pitch, seconds }) {
  check(seconds <= MAX_ORBIT_SECONDS, `seconds must be at most ${MAX_ORBIT_SECONDS}`);
  const from = await request("ui.camera", {});
  const rad = Math.PI / 180, began = performance.now();
  for (;;) {
    const t = Math.min(1, (performance.now() - began) / (seconds * 1000));
    const eased = t * t * (3 - 2 * t);
    const camera = await request("ui.camera", {
      yaw: from.yaw + yaw * rad * eased,
      pitch: from.pitch + pitch * rad * eased,
    });
    if (t === 1) return camera;
    await nextFrame();
  }
}

// Every operation there is: its arguments with their types, and what it runs.
const OPERATIONS = {
  cursor: {
    args: { show: flag, speed: number, follow_camera: flag },
    run: (a) => request("ui.agent_cursor", a),
  },
  sketch_on_plane: {
    args: { plane: oneOf("XY", "XZ", "YZ"), name: label },
    run: (a) => execute("sketch.create", a),
  },
  sketch_on_selection: {
    args: { name: label },
    run: async ({ name }) => {
      const { items } = await execute("selection.get", {});
      check(items.length === 1 && items[0].kind === "face" && items[0].planar, "one flat face must be selected");
      const { body, index, point } = items[0];
      return execute("sketch.create", { plane: { face: point, body, index }, name });
    },
  },
  rectangle: {
    args: { center: point(2), corner: point(2) },
    run: (a) => execute("sketch.rectangle.center", a),
  },
  circle: {
    args: { center: point(2), radius: positive },
    run: (a) => execute("sketch.circle.center", a),
  },
  finish_sketch: {
    args: {},
    run: () => execute("sketch.finish", {}),
  },
  select_face: {
    args: { body: label, point: point(3) },
    run: async (a) => {
      await execute("select.set", { items: [{ type: "face", ...a }] });
      const selection = await execute("selection.get", {});
      check(selection.count === 1, "no face was selected at that point");
      return selection;
    },
  },
  extrude: {
    args: { distance: positive, reverse: flag, operation: oneOf("new", "join", "cut"), inside: point(2), name: label },
    run: ({ inside, reverse, ...a }) =>
      execute("solid.extrude", { ...a, direction: reverse ? "negative" : "positive", profiles: [{ point: inside }] }),
  },
  fillet: {
    args: { edge: point(3), radius: positive, name: label },
    run: ({ edge, ...a }) => execute("solid.fillet", { ...a, edges: [edge] }),
  },
  view: {
    args: { view: oneOf("home", "fit", "front", "back", "left", "right", "top", "bottom", "iso") },
    run: (a) => request("ui.view", { ...a, animate: true }),
  },
  orbit: {
    args: { yaw: number, pitch: number, seconds: positive },
    run: orbit,
  },
  // The three that follow are the server's own; no agent can ask for them.
  restore: {
    args: {
      name: label,
      text: text(MAX_TEXT),
      sketch: optional(positive),
      selection: optional(object),
      cursor: optional(object),
    },
    run: restore,
  },
  unlock: {
    args: {},
    run: async () => {
      await request("ui.agent_cursor", { show: false });
      unlocked = true;
    },
  },
  export: {
    args: {},
    run: () => null, // every answer has the design
  },
};

function checkArgs(op, args) {
  check(isObject(args), "args must be an object");
  const types = OPERATIONS[op].args;
  for (const name of Object.keys(args)) check(Object.hasOwn(types, name), `unknown argument ${name}`);
  const checked = {};
  for (const [name, type] of Object.entries(types)) checked[name] = type(args[name], name);
  return checked;
}

function runStep({ op, args }) {
  check(typeof op === "string" && Object.hasOwn(OPERATIONS, op), "unknown operation");
  return OPERATIONS[op].run(checkArgs(op, args));
}

// The viewer's own camera. Until the page is unlocked nothing that the viewer does
// reaches the editor: these listeners come before its own.
const wanted = { yaw: 0, pitch: 0, zoom: 1, right: 0, up: 0 };
const pointers = new Map();
let turning = false;

async function turn() {
  if (turning || !shown) return;
  turning = true;
  try {
    while (wanted.yaw || wanted.pitch || wanted.right || wanted.up || wanted.zoom !== 1) {
      const by = { ...wanted };
      Object.assign(wanted, { yaw: 0, pitch: 0, zoom: 1, right: 0, up: 0 });
      const { yaw, pitch, distance, target } = await request("ui.camera", {});
      // Seen from the camera, in the design's coordinates with Z up.
      const right = [-Math.sin(yaw), Math.cos(yaw), 0];
      const up = [-Math.sin(pitch) * Math.cos(yaw), -Math.sin(pitch) * Math.sin(yaw), Math.cos(pitch)];
      await request("ui.camera", {
        yaw: yaw + by.yaw,
        pitch: Math.max(-Math.PI / 2, Math.min(Math.PI / 2, pitch + by.pitch)),
        distance: distance * by.zoom,
        target: target.map((v, i) => v + (right[i] * by.right + up[i] * by.up) * distance),
      });
      await nextFrame();
    }
  } catch {
    // The editor is busy or opens a design: the next move tries again.
  } finally {
    turning = false;
  }
}

function look(event) {
  const size = Math.max(1, innerHeight);
  if (event.type === "wheel") {
    wanted.zoom *= Math.exp(Math.max(-1, Math.min(1, event.deltaY / 500)));
  } else if (event.type === "pointerdown") {
    pointers.set(event.pointerId, [event.clientX, event.clientY]);
    return;
  } else if (event.type === "pointermove" && pointers.has(event.pointerId)) {
    const before = pointers.get(event.pointerId), now = [event.clientX, event.clientY];
    pointers.set(event.pointerId, now);
    const dx = (now[0] - before[0]) / size, dy = (now[1] - before[1]) / size;
    if (pointers.size > 1) {
      const other = [...pointers].find(([id]) => id !== event.pointerId)[1];
      const gap = (p) => Math.max(1, Math.hypot(p[0] - other[0], p[1] - other[1]));
      wanted.zoom *= gap(before) / gap(now);
    } else if (event.shiftKey) {
      wanted.right -= dx;
      wanted.up += dy;
    } else {
      wanted.yaw -= dx * Math.PI;
      wanted.pitch += dy * Math.PI;
    }
  } else {
    if (event.type !== "pointermove") pointers.delete(event.pointerId);
    return;
  }
  turn();
}

const LOOKING = ["pointerdown", "pointermove", "pointerup", "pointercancel", "wheel"];
const BLOCKED = [
  "mousedown", "mousemove", "mouseup", "click", "dblclick", "auxclick", "contextmenu",
  "touchstart", "touchmove", "touchend", "touchcancel",
  "keydown", "keyup", "keypress", "beforeinput", "input", "compositionstart", "compositionupdate", "compositionend",
  "copy", "cut", "paste", "dragenter", "dragover", "dragleave", "drop",
];
for (const type of [...LOOKING, ...BLOCKED]) {
  addEventListener(type, (event) => {
    if (unlocked) return;
    event.stopImmediatePropagation();
    // Tab and the browser's own keys go on working.
    if (event.cancelable && !type.startsWith("key")) event.preventDefault();
    if (LOOKING.includes(type)) look(event);
  }, { capture: true, passive: false });
}

// The link to the server, and the one before it if that was lost.
let link = null;
let socket = null; // also while it connects
let isReady = false;
const send = (message, to = link) => {
  if (to?.readyState === WebSocket.OPEN) to.send(JSON.stringify(message));
};
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

addEventListener("securitypolicyviolation", (e) => send({ type: "csp", directive: e.effectiveDirective }));
document.addEventListener("visibilitychange", () => send({ type: "visible", visible: !document.hidden }));

// Chat hands over the token of a takeover. The server knows whether it is one.
addEventListener("message", (event) => {
  if (window.parent === window || event.source !== window.parent || !isObject(event.data)) return;
  const { type, token } = event.data;
  if (type === "workfort.cad.takeover" && typeof token === "string" && token.length <= 128) send({ type: "claim", token });
});

// Steps run strictly one after the other, each answered before the next starts.
// Every answer has the design as it is then.
let previous = Promise.resolve();
function onStep(event) {
  const from = event.target;
  previous = previous.then(async () => {
    if (from !== link) return; // The connection it came over is gone.
    const step = JSON.parse(event.data);
    try {
      const result = (await runStep(step)) ?? null;
      const { name, text } = await request("document.export", {});
      send({ type: "result", seq: step.seq, ok: true, result, document: { name, text } }, from);
    } catch (error) {
      send({ type: "result", seq: step.seq, ok: false, error: String(error?.message ?? error) }, from);
    }
  });
}

// connect opens the link, and resolves with the event that ended it.
async function connect() {
  const response = await fetch("cadlive/ticket", { cache: "no-store" });
  check(response.ok, `the server answered ${response.status}`);
  const { ticket } = await response.json();
  const address = new URL("cadlive/session", location.href.replace(/^http/, "ws"));
  address.searchParams.set("ticket", ticket);
  check(!away, "the page was left");
  socket = new WebSocket(address);
  return new Promise((resolve) => {
    socket.addEventListener("message", onStep);
    socket.addEventListener("close", resolve, { once: true });
    socket.addEventListener("open", (event) => {
      link = event.target;
      send({ type: "visible", visible: !document.hidden });
      if (isReady) send({ type: "ready" });
    }, { once: true });
  });
}

// A page that is left can be kept, frozen, for the browser's back button, with its
// connection open. It shows nothing to anybody then, so it must not count as a viewer.
// If it is shown again, stayConnected goes on.
let away = false;
addEventListener("pagehide", () => { away = true; socket?.close(); });
addEventListener("pageshow", () => { away = false; });

const ENDED = 4410, RELOAD = 4411; // As in stage.go.

async function stayConnected() {
  for (let wait = 1000; ; wait = Math.min(30000, wait * 2)) {
    const began = Date.now();
    const closed = await connect().catch(() => null);
    link = null;
    unlocked = false; // What was not saved is gone: the server sends its design again.
    if (closed?.code === ENDED) return;
    if (Date.now() - began > 60000) wait = 1000;
    await pause(wait * (0.5 + Math.random() / 2));
    if (closed?.code === RELOAD) return location.reload();
  }
}

async function start() {
  // The editor reads its mode from the address: an editor without start page,
  // that keeps nothing in the browser.
  const here = new URL(location.href);
  here.searchParams.set("embed", "editor");
  history.replaceState(null, "", here);

  // The build's files are named after their contents; build.json lists them.
  let response = await fetch("build.json");
  while (response.status === 503) { // The server is still downloading the editor.
    await pause(3000);
    response = await fetch("build.json");
  }
  check(response.ok, `build.json: the server answered ${response.status}`);
  const build = await response.json();
  const find = (pattern) => {
    const found = build.files.map((f) => f.file).filter((f) => pattern.test(f));
    check(found.length === 1, `the build has ${found.length} files like ${pattern}`);
    return new URL(found[0], document.baseURI).href;
  };
  const script = find(/^solidcraft-web-[0-9a-f]+\.js$/);
  const wasm = find(/^solidcraft-web-[0-9a-f]+_bg\.wasm$/);

  // The editor's own workers look up the page's script and wasm by these links.
  for (const [rel, href] of [["modulepreload", script], ["solidcraft-wasm", wasm]]) {
    document.head.append(Object.assign(document.createElement("link"), { rel, href }));
  }
  const { default: init } = await import(script);
  await init({ module_or_path: wasm });
  while (!window.solidcraft || document.getElementById("solidcraft_loading")) await nextFrame();

  isReady = true;
  send({ type: "ready" });
}

stayConnected();

start().catch((error) => {
  const loading = document.getElementById("solidcraft_loading");
  if (loading) loading.textContent = "The editor couldn\u2019t start.";
  send({ type: "failed", error: String(error?.message ?? error) });
});
