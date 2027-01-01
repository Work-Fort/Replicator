// SPDX-License-Identifier: Apache-2.0
//
// Runs the unmodified SolidCraft web build in this page and carries out the
// typed steps the server sends, one at a time, in order.
//
// The server never sends code. Each step names one operation of OPERATIONS and
// its arguments; an unknown operation, an unknown argument or a wrong type is
// refused before anything reaches the editor.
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
const oneOf = (...values) => (v, name) => { check(values.includes(v), `${name} must be one of ${values.join(", ")}`); return v; };
const point = (size) => (v, name) => {
  check(Array.isArray(v) && v.length === size, `${name} must be ${size} numbers`);
  return v.map((n) => number(n, name));
};

const request = (method, params) => window.solidcraft.request(method, params);
const execute = (command, params) => window.solidcraft.execute(command, params);
const nextFrame = () => new Promise((resolve) => requestAnimationFrame(resolve));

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
  inspect: {
    args: {},
    run: () => window.solidcraft.inspect({ measure: true }),
  },
  export: {
    args: {},
    run: () => request("document.export", {}),
  },
  import: {
    args: { name: label, text: text(MAX_TEXT) },
    run: (a) => request("document.import", a),
  },
};

function runStep({ op, args }) {
  check(typeof op === "string" && Object.hasOwn(OPERATIONS, op), "unknown operation");
  check(args !== null && typeof args === "object" && !Array.isArray(args), "args must be an object");
  const operation = OPERATIONS[op];
  for (const name of Object.keys(args)) check(Object.hasOwn(operation.args, name), `unknown argument ${name}`);
  const checked = {};
  for (const [name, type] of Object.entries(operation.args)) checked[name] = type(args[name], name);
  return operation.run(checked);
}

// The link to the server. What is sent before it opens waits for it.
const link = new WebSocket(new URL("cadlive/session", location.href.replace(/^http/, "ws")));
const opened = new Promise((resolve) => link.addEventListener("open", resolve, { once: true }));
const send = async (message) => { await opened; link.send(JSON.stringify(message)); };

addEventListener("securitypolicyviolation", (e) => {
  send({ type: "csp", directive: e.effectiveDirective, blocked: e.blockedURI });
});

// Steps run strictly one after the other, each answered before the next starts.
let previous = Promise.resolve();
link.addEventListener("message", (event) => {
  previous = previous.then(async () => {
    const step = JSON.parse(event.data);
    try {
      await send({ type: "result", seq: step.seq, ok: true, result: (await runStep(step)) ?? null });
    } catch (error) {
      await send({ type: "result", seq: step.seq, ok: false, error: String(error?.message ?? error) });
    }
  });
});

async function start() {
  // The editor reads its mode from the address: an editor without start page,
  // that keeps nothing in the browser.
  const here = new URL(location.href);
  here.searchParams.set("embed", "editor");
  history.replaceState(null, "", here);

  // The build's files are named after their contents; build.json lists them.
  const response = await fetch("build.json");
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

  await send({
    type: "ready",
    version: build.version,
    cross_origin_isolated: window.crossOriginIsolated,
    shared_array_buffer: typeof SharedArrayBuffer !== "undefined",
  });
}

start().catch((error) => {
  const loading = document.getElementById("solidcraft_loading");
  if (loading) loading.textContent = "The editor couldn\u2019t start.";
  send({ type: "failed", error: String(error?.message ?? error) });
});
