// Проверка service worker страницы-зонда без браузера. Запускает TestPageJS.
"use strict";
const assert = require("assert"), fs = require("fs"), path = require("path"), vm = require("vm");

const PAGE = "https://site.test/check/1-abc/";
const listeners = {};
let cache, net;
global.self = {
  location: new URL(PAGE + "sw.js"),
  addEventListener: (name, fn) => { listeners[name] = fn; },
  skipWaiting() {},
  clients: { claim: async () => {} },
};
global.caches = {
  open: async () => ({ add: async () => {}, put: async (key, resp) => { cache.set(key, resp); } }),
  match: async (key) => cache.get(key),
};
global.Response = { error: () => ({ networkError: true }) };
global.fetch = (req) => net(req);
// Ожидание сети в 4 с сжимаем в 40 мс, чтобы тест не тянулся.
const realTimeout = setTimeout;
global.setTimeout = (fn, ms) => realTimeout(fn, ms / 100);

vm.runInThisContext(fs.readFileSync(path.join(__dirname, "../page/sw.js"), "utf8"));

const resp = (status, extra) => Object.assign({ status, ok: status >= 200 && status < 300, type: "basic", clone() { return this; } }, extra);
const CACHED = resp(200, { cached: true });
function ask(url, method) {
  return new Promise((resolve) => {
    let taken = false;
    listeners.fetch({ request: { url, method: method || "GET" }, respondWith: (p) => { taken = true; Promise.resolve(p).then(resolve); } });
    if (!taken) resolve("PASSTHROUGH");
  });
}
const withCache = () => { cache = new Map([[PAGE, CACHED]]); };
const noCache = () => { cache = new Map(); };

(async () => {
  // Сервер ответил ошибкой быстро (перезапуск vpnbot, отказ плеча): человек
  // должен увидеть страницу из кэша, а не «502 Bad Gateway».
  for (const status of [502, 504, 500, 404]) {
    withCache();
    net = async () => resp(status);
    assert.strictEqual(await ask(PAGE), CACHED, "ответ " + status + " при наличии кэша должен дать страницу из кэша");
  }

  // Без кэша ошибку показываем как есть: подменять нечем.
  noCache();
  net = async () => resp(502);
  assert.strictEqual((await ask(PAGE)).status, 502);

  // Обычный ответ отдаём и кладём в кэш.
  noCache();
  const fresh = resp(200);
  net = async () => fresh;
  assert.strictEqual(await ask(PAGE), fresh);
  await new Promise((r) => realTimeout(r, 5));
  assert.strictEqual(cache.get(PAGE), fresh, "свежая страница должна попасть в кэш");

  // Ошибочный ответ кэш не портит.
  withCache();
  net = async () => resp(502);
  await ask(PAGE);
  await new Promise((r) => realTimeout(r, 5));
  assert.strictEqual(cache.get(PAGE), CACHED, "ответ с ошибкой не должен затирать страницу в кэше");

  // Сеть упала: кэш, а без него — ошибка сети.
  withCache();
  net = async () => { throw new TypeError("offline"); };
  assert.strictEqual(await ask(PAGE), CACHED);
  noCache();
  assert.deepStrictEqual(await ask(PAGE), { networkError: true });

  // Под белым списком запрос висит: не ждём дольше 4 с.
  withCache();
  net = () => new Promise(() => {});
  assert.strictEqual(await ask(PAGE), CACHED);

  // Перенаправление браузер обрабатывает сам.
  withCache();
  const redirect = resp(0, { ok: false, type: "opaqueredirect" });
  net = async () => redirect;
  assert.strictEqual(await ask(PAGE), redirect);

  // Цели замера и отчёты идут мимо: ответ из кэша был бы ложным замером.
  withCache();
  net = async () => { throw new Error("service worker не должен трогать этот запрос"); };
  assert.strictEqual(await ask(PAGE + "targets"), "PASSTHROUGH");
  assert.strictEqual(await ask("https://site.test/check/blob.bin?n=1"), "PASSTHROUGH");
  assert.strictEqual(await ask("https://site.test:2063/check/blob.bin"), "PASSTHROUGH");
  assert.strictEqual(await ask(PAGE, "POST"), "PASSTHROUGH");
  assert.strictEqual(await ask(PAGE + "report", "POST"), "PASSTHROUGH");
})().then(() => { console.log("sw ok"); process.exit(0); }, (e) => { console.error(e); process.exit(1); });
