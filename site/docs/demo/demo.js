const PORT = 8080;
const LOG_LINES = 400;
const $ = (id) => document.getElementById(id);
const machineId = [...crypto.getRandomValues(new Uint8Array(4))].map((b) => b.toString(16).padStart(2, "0")).join("");
const basePath = new URL(`run/${machineId}`, location.href).pathname;
const cookies = new Map();
let vm, booting, saving;
let edited = $("crontab").value !== ""; // the visitor may have typed before this script loaded

setTheme(matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
cookies.set("theme", document.documentElement.dataset.theme);
navigator.serviceWorker?.addEventListener("message", onRequest);
if (!$("version").textContent) {
  $("start").hidden = true;
  $("problem").textContent = "The demo is unavailable at the moment, please try again later.";
  $("problem").hidden = false;
}
loadCrontab().catch(console.error).finally(() => { $("start").disabled = false; });

$("start").addEventListener("click", async () => {
  $("start").hidden = true;
  $("problem").hidden = true;
  $("progress").hidden = false;
  try {
    await start();
  } catch (e) {
    fail(e);
  }
});
$("save").addEventListener("click", save);
$("crontab").addEventListener("input", () => {
  edited = true;
  if (vm && !saving) $("save").disabled = false;
});
$("crontab").addEventListener("keydown", (e) => {
  if (e.key === "s" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); if (!$("save").disabled) save(); }
});

function fail(e) {
  console.error(e);
  booting?.then((machine) => machine.stop()).catch(console.error);
  vm = booting = undefined;
  $("save").disabled = true;
  $("progress").hidden = true;
  $("problem").textContent = `cronn is not running: ${e.message}`;
  $("problem").hidden = false;
  $("start").hidden = false;
  $("dashboard").hidden = true;
  $("intro").hidden = false;
}

async function loadCrontab() {
  const r = await fetch("crontab.yml");
  if (!r.ok) throw new Error(`crontab.yml: HTTP ${r.status}`);
  const text = await r.text();
  if (!edited) $("crontab").value = text;
}

async function start() {
  if (!navigator.serviceWorker) throw new Error("the page needs HTTPS or localhost");
  progress("Downloading Linux and cronn");
  const { checkSupport, createKernel } = await import("./unkernel/web.mjs")
    .catch((cause) => { throw new Error("a part of the page did not load, reload it to try again", { cause }); });
  const support = await checkSupport();
  if (!support.ok) throw new Error(`this browser is too old for it. It needs Chrome 137, Firefox 153, Safari 27 or newer (${support.problems.join("; ")})`);

  if (!edited && !$("crontab").value) await loadCrontab();
  await navigator.serviceWorker.register("sw.js");
  await navigator.serviceWorker.ready;
  booting = createKernel({ worker: true, memoryMiB: 512, log: (m) => console.debug(m) });
  const [binary, machine] = await Promise.all([download("cronn.gz"), booting]);

  progress("Starting cronn");
  await put(machine, "/usr/local/bin/cronn", binary, "755");
  const zone = timeZone();
  await put(machine, `/usr/share/zoneinfo/${zone.name}`, zone.file, "644");
  await put(machine, "/srv/crontab.yml", $("crontab").value, "644");
  const cronn = await machine.spawn("sh", ["-c", `cd /srv && exec cronn -f crontab.yml --update --update-interval=1s --log.enabled \
    --web.enabled --web.address=127.0.0.1:${PORT} --web.base-url=${basePath} --web.update-interval=2s --web.hostname=browser-tab 2>&1`], { pty: false, env: { TZ: zone.name } });
  vm = machine;
  cronn.stderr.cancel();
  showLog(cronn.stdout);
  const ended = cronn.ended.then(() => { throw new Error("it exited, see the cronn output"); });
  await Promise.race([untilAnswers(), ended]);
  document.addEventListener("visibilitychange", setClock);

  $("dashboard").src = `${basePath}/`;
  $("dashboard").hidden = false;
  $("intro").hidden = true;
  // cronn answers before it has read the whole crontab, so a bad entry far down ends it only now
  ended.catch(fail);
}

function progress(text) { $("progress").textContent = `${text}…`; }

async function download(url) {
  const r = await fetch(url);
  if (!r.ok) throw new Error(`${url}: HTTP ${r.status}`);
  return new Uint8Array(await new Response(r.body.pipeThrough(new DecompressionStream("gzip"))).arrayBuffer());
}

// Writes next to the target and renames, so cronn never reads half a crontab.
async function put(machine, path, input, mode) {
  const { exitCode, stderr } = await machine.exec("sh", ["-c", 'mkdir -p "${1%/*}" && cat > "$1.new" && chmod "$2" "$1.new" && mv "$1.new" "$1"', "put", path, mode], { input });
  if (exitCode !== 0) throw new Error(`could not write ${path}: ${stderr}`);
}

// The visitor's current UTC offset, since the machine has no time zone database. The C library parses the name
// as a POSIX zone ("LCL-01:00"), while Go looks up a zone file of that name. The abbreviation stays at three letters:
// cronn up to 1.19.1 stores it with every time, and Go cannot parse a longer made-up one back.
function timeZone() {
  const behind = new Date().getTimezoneOffset();
  const two = (n) => String(n).padStart(2, "0");
  const name = `LCL${behind < 0 ? "-" : "+"}${two(Math.trunc(Math.abs(behind) / 60))}:${two(Math.abs(behind) % 60)}`;
  const file = new Uint8Array(44 + 6 + 4);
  const view = new DataView(file.buffer);
  file.set(new TextEncoder().encode("TZif"));
  view.setUint32(36, 1);
  view.setUint32(40, 4);
  view.setInt32(44, -behind * 60);
  file.set(new TextEncoder().encode("LCL\0"), 50);
  return { name, file };
}

// A browser may pause a hidden tab, and the machine's clock then stays behind. It is only ever moved forward:
// cron runs nothing after a step back until the old time comes round again.
async function setClock() {
  if (document.hidden || !vm) return;
  await vm.exec("sh", ["-c", '[ $(($1 - $(date +%s))) -le 2 ] || date -s "@$1"', "clock", `${Math.floor(Date.now() / 1000)}`]);
}

async function untilAnswers() {
  let cause;
  for (let i = 0; i < 100; i++) {
    try {
      const { status } = await guestRequest({ method: "GET", path: `${basePath}/ping`, headers: [] });
      if (status === 200) return;
      cause = `HTTP ${status}`;
    } catch (e) { cause = e; }
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error("the dashboard did not answer, see the cronn output", { cause });
}

async function save() {
  let text = $("crontab").value;
  saving = true;
  $("save").disabled = true;
  try {
    await put(vm, "/srv/crontab.yml", text, "644");
  } catch (e) {
    log([`crontab.yml was not saved: ${e.message}`], "bad");
    text = undefined;
  }
  saving = false;
  $("save").disabled = !vm || $("crontab").value === text;
  if (text === undefined) return;
  setTimeout(() => $("dashboard").contentDocument?.body?.dispatchEvent(new Event("refresh-jobs")), 2500);
}

async function onRequest({ data, ports: [port] }) {
  if (data?.type !== "request") return;
  if (!vm || data.id !== machineId) { port.postMessage(null); return; }
  try {
    const reply = await guestRequest(data);
    port.postMessage(reply, [reply.body]);
  } catch (e) {
    port.postMessage({ status: 502, headers: [], body: new TextEncoder().encode(`cronn did not answer: ${e.message}`).buffer });
  }
}

// HTTP/1.0 by hand instead of vm.fetch(): a browser's Response drops Set-Cookie, which cronn keeps the theme and the sorting in.
async function guestRequest({ method, path, headers, body }) {
  const skip = /^(host|cookie|origin|referer|connection|content-length|accept-encoding|sec-.*)$/i;
  const lines = [`${method} ${path} HTTP/1.0`, `Host: 127.0.0.1:${PORT}`, `Content-Length: ${body?.byteLength ?? 0}`];
  for (const [k, v] of headers) if (!skip.test(k)) lines.push(`${k}: ${v}`);
  if (cookies.size) lines.push(`Cookie: ${[...cookies].map(([k, v]) => `${k}=${v}`).join("; ")}`);

  const socket = await vm.connect(PORT);
  const writer = socket.writable.getWriter();
  await writer.write(new TextEncoder().encode(`${lines.join("\r\n")}\r\n\r\n`));
  if (body?.byteLength) await writer.write(new Uint8Array(body));
  const bytes = new Uint8Array(await new Response(socket.readable).arrayBuffer());
  socket.close();

  const text = new TextDecoder("latin1").decode(bytes.subarray(0, 65536));
  const end = text.indexOf("\r\n\r\n");
  if (end < 0) throw new Error("incomplete answer");
  const [statusLine, ...rest] = text.slice(0, end).split("\r\n");
  const out = [];
  for (const line of rest) {
    const at = line.indexOf(":");
    const name = line.slice(0, at).toLowerCase(), value = line.slice(at + 1).trim();
    if (name === "set-cookie") keepCookie(value);
    else if (name !== "connection" && name !== "content-length") out.push([name, value]);
  }
  return { status: Number(statusLine.split(" ")[1]), headers: out, body: bytes.slice(end + 4).buffer };
}

function keepCookie(value) {
  const [pair] = value.split(";");
  const at = pair.indexOf("=");
  cookies.set(pair.slice(0, at), pair.slice(at + 1));
  if (pair.slice(0, at) === "theme") setTheme(pair.slice(at + 1));
}

function setTheme(theme) { document.documentElement.dataset.theme = theme; }

async function showLog(stream) {
  let rest = "";
  for await (const chunk of stream.pipeThrough(new TextDecoderStream())) {
    const lines = (rest + chunk).split("\n");
    rest = lines.pop();
    log(lines);
  }
}

function log(lines, className) {
  const box = $("log");
  const atEnd = box.scrollHeight - box.scrollTop - box.clientHeight < 30;
  box.append(...lines.slice(-LOG_LINES).map((line) => {
    const row = document.createElement("div");
    row.textContent = line;
    row.className = className ?? (/^\S+ \S+ (WARN|ERROR)\b/.test(line) ? "bad" : "");
    return row;
  }));
  while (box.childElementCount > LOG_LINES) box.firstElementChild.remove();
  if (atEnd) box.scrollTop = box.scrollHeight;
}
