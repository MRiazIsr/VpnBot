"use strict";
// Service worker страницы-зонда. Хранит только саму страницу: под белым списком
// сайт не откроется, а замер нужен именно тогда.
var CACHE = "probe-v1";
var PAGE = new URL("./", self.location).href;
var NETWORK_WAIT_MS = 4000;

self.addEventListener("install", function (event) {
  self.skipWaiting();
  event.waitUntil(caches.open(CACHE).then(function (cache) { return cache.add(PAGE); }));
});

self.addEventListener("activate", function (event) {
  event.waitUntil(self.clients.claim());
});

self.addEventListener("fetch", function (event) {
  var req = event.request;
  // Цели замера и отчёты идут мимо: их ответ из кэша был бы ложным замером.
  if (req.method !== "GET" || req.url.split("?")[0] !== PAGE) return;

  event.respondWith(new Promise(function (resolve) {
    var settled = false;
    var cached = caches.match(PAGE);
    function answer(resp) { if (!settled && resp) { settled = true; resolve(resp); } }

    // Под белым списком запрос к сайту висит до тайм-аута: не ждём дольше 4 с.
    var timer = setTimeout(function () { cached.then(answer); }, NETWORK_WAIT_MS);
    fetch(req).then(function (resp) {
      clearTimeout(timer);
      if (resp.ok) {
        var copy = resp.clone();
        caches.open(CACHE).then(function (cache) { cache.put(PAGE, copy); });
        answer(resp);
        return;
      }
      // Сервер ответил ошибкой (перезапуск, отказ плеча, снятая настройка): страница
      // из кэша полезнее, чем «502». Перенаправление браузер обрабатывает сам.
      if (resp.type === "opaqueredirect") { answer(resp); return; }
      cached.then(function (hit) { answer(hit || resp); });
    }).catch(function () {
      clearTimeout(timer);
      cached.then(function (resp) { answer(resp || Response.error()); });
    });
  }));
});
