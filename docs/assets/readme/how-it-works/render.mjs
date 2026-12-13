// Render docs/assets/readme/how-it-works-light.gif and -dark.gif from index.html.
// Needs Google Chrome and ffmpeg on PATH. Optional: gifsicle, for a smaller file.
//
//   node render.mjs                 # both themes, full loop
//   node render.mjs --theme light   # one theme
//   node render.mjs --at 0,4500     # PNG stills into ./shots/ (no gif)
//
// The page is served from the repo root so the vendored Inter files resolve.

import { spawn } from "node:child_process";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { setTimeout as delay } from "node:timers/promises";

const HERE = dirname(fileURLToPath(import.meta.url));
const ROOT = resolve(HERE, "../../../..");
const HTML = join(HERE, "index.html");
const OUT_DIR = resolve(HERE, "..");
const FPS = 12;
const SCALE = 2;
const WIDTH = 1080;
const HEIGHT = 392;

const html = readFileSync(HTML, "utf8");
if (/[\u2013\u2014]/.test(html)) {
  console.error("index.html contains an en dash or em dash");
  process.exit(1);
}

function arg(name, fallback) {
  const i = process.argv.indexOf(name);
  return i === -1 ? fallback : process.argv[i + 1];
}

const themeArg = arg("--theme", "both");
const atArg = arg("--at", "");
const themes = themeArg === "both" ? ["light", "dark"] : [themeArg];

const port = 8741;
const debugPort = 9333;

function start(cmd, args, opts = {}) {
  const child = spawn(cmd, args, { stdio: ["ignore", "pipe", "pipe"], ...opts });
  let log = "";
  child.stdout.on("data", (d) => { log += d; });
  child.stderr.on("data", (d) => { log += d; });
  child.log = () => log;
  return child;
}

async function waitFor(url, asJson, tries = 50) {
  for (let i = 0; i < tries; i++) {
    try {
      const res = await fetch(url);
      if (res.ok) return asJson ? await res.json() : true;
    } catch { /* booting */ }
    await delay(100);
  }
  throw new Error("timed out waiting for " + url);
}

function cdp(ws) {
  let n = 0;
  const pending = new Map();
  const waits = [];
  ws.addEventListener("message", (ev) => {
    const msg = JSON.parse(ev.data);
    if (msg.id && pending.has(msg.id)) {
      const p = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) p.reject(new Error(msg.error.message || JSON.stringify(msg.error)));
      else p.resolve(msg.result);
      return;
    }
    if (msg.method) {
      for (let i = waits.length - 1; i >= 0; i--) {
        const w = waits[i];
        if (w.method === msg.method && (!w.sessionId || w.sessionId === msg.sessionId)) {
          waits.splice(i, 1);
          w.resolve(msg.params);
        }
      }
    }
  });
  function send(method, params = {}, sessionId) {
    const id = ++n;
    return new Promise((resolveP, reject) => {
      pending.set(id, { resolve: resolveP, reject });
      const body = { id, method, params };
      if (sessionId) body.sessionId = sessionId;
      ws.send(JSON.stringify(body));
    });
  }
  function once(method, sessionId) {
    return new Promise((resolveP) => waits.push({ method, sessionId, resolve: resolveP }));
  }
  return { send, once };
}

async function shoot(theme, times, dir) {
  const url = `http://127.0.0.1:${port}/docs/assets/readme/how-it-works/index.html?theme=${theme}`;
  const version = await waitFor(`http://127.0.0.1:${debugPort}/json/version`, true);
  const ws = new WebSocket(version.webSocketDebuggerUrl);
  await new Promise((res, rej) => { ws.addEventListener("open", res); ws.addEventListener("error", rej); });
  const { send, once } = cdp(ws);
  const { targetId } = await send("Target.createTarget", { url: "about:blank" });
  const { sessionId } = await send("Target.attachToTarget", { targetId, flatten: true });
  await send("Page.enable", {}, sessionId);
  await send("Emulation.setDeviceMetricsOverride", {
    width: WIDTH, height: HEIGHT, deviceScaleFactor: SCALE, mobile: false,
  }, sessionId);
  const loaded = once("Page.loadEventFired", sessionId);
  await send("Page.navigate", { url }, sessionId);
  await loaded;
  await send("Runtime.evaluate", {
    expression: "document.fonts.ready.then(() => document.fonts.check('14px Inter'))",
    awaitPromise: true,
  }, sessionId);
  const font = await send("Runtime.evaluate", {
    expression: "document.fonts.check('14px Inter')",
    returnByValue: true,
  }, sessionId);
  if (!font.result.value) throw new Error("Inter did not load");
  mkdirSync(dir, { recursive: true });
  const files = [];
  for (let i = 0; i < times.length; i++) {
    await send("Runtime.evaluate", { expression: `seek(${times[i]})` }, sessionId);
    const shot = await send("Page.captureScreenshot", { format: "png" }, sessionId);
    const file = join(dir, `frame-${String(i).padStart(4, "0")}.png`);
    writeFileSync(file, Buffer.from(shot.data, "base64"));
    files.push(file);
    if (i % 20 === 0) process.stdout.write(`  ${theme} ${i + 1}/${times.length}\n`);
  }
  ws.close();
  return files;
}

function ffmpeg(args) {
  return new Promise((resolveP, reject) => {
    const child = spawn("ffmpeg", args, { stdio: ["ignore", "ignore", "pipe"] });
    let err = "";
    child.stderr.on("data", (d) => { err += d; });
    child.on("exit", (code) => code === 0 ? resolveP() : reject(new Error(err.slice(-800))));
  });
}

async function encode(dir, out) {
  const palette = join(dir, "palette.png");
  await ffmpeg(["-y", "-framerate", String(FPS), "-i", join(dir, "frame-%04d.png"),
    "-vf", "palettegen=max_colors=96:stats_mode=diff:reserve_transparent=0", palette]);
  const raw = join(dir, "raw.gif");
  await ffmpeg(["-y", "-framerate", String(FPS), "-i", join(dir, "frame-%04d.png"), "-i", palette,
    "-lavfi", "paletteuse=dither=none:diff_mode=rectangle", "-loop", "0", raw]);
  try {
    await new Promise((resolveP, reject) => {
      const child = spawn("gifsicle", ["-O3", "--colors", "96", "--loopcount=0", raw, "-o", out], { stdio: "inherit" });
      child.on("exit", (code) => code === 0 ? resolveP() : reject(new Error("gifsicle " + code)));
    });
  } catch {
    const { copyFileSync } = await import("node:fs");
    copyFileSync(raw, out);
  }
}

rmSync(join(tmpdir(), "csa-how-chrome"), { recursive: true, force: true });
const http = start("python3", ["-m", "http.server", String(port), "--bind", "127.0.0.1"], { cwd: ROOT });
const chrome = start("google-chrome", [
  "--headless=new", "--disable-gpu", "--hide-scrollbars", "--force-color-profile=srgb",
  "--no-first-run", "--no-default-browser-check", "--disable-extensions",
  `--remote-debugging-port=${debugPort}`, `--user-data-dir=${join(tmpdir(), "csa-how-chrome")}`,
  "about:blank",
]);

try {
  await waitFor(`http://127.0.0.1:${port}/docs/assets/readme/how-it-works/index.html`, false);
  await waitFor(`http://127.0.0.1:${debugPort}/json/version`, true);
  if (atArg) {
    const times = atArg.split(",").map((s) => Number(s.trim()));
    for (const theme of themes) {
      const dir = join(HERE, "shots", theme);
      rmSync(dir, { recursive: true, force: true });
      await shoot(theme, times, dir);
      console.log("stills", dir);
    }
  } else {
    const duration = 10000;
    const n = Math.round(duration / 1000 * FPS);
    const times = Array.from({ length: n }, (_, i) => Math.round(i * (duration / n)));
    for (const theme of themes) {
      const dir = join(tmpdir(), `csa-how-${theme}`);
      rmSync(dir, { recursive: true, force: true });
      console.log(`rendering ${theme} (${n} frames)`);
      await shoot(theme, times, dir);
      const out = join(OUT_DIR, `how-it-works-${theme}.gif`);
      await encode(dir, out);
      const bytes = readFileSync(out).length;
      console.log(`${out} ${(bytes / 1024).toFixed(0)} KB`);
    }
  }
} catch (err) {
  console.error(err);
  console.error(chrome.log().slice(-500));
  process.exitCode = 1;
} finally {
  http.kill("SIGTERM");
  chrome.kill("SIGTERM");
}
