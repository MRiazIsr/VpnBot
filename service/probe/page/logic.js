// Логика страницы-зонда без DOM. Вшивается в index.html при старте (page.go)
// и проверяется на node (pagelogic_test.go, testdata/logic_test.js).

var QUEUE_MAX = 20;
var QUEUE_MAX_AGE_S = 30 * 24 * 3600; // отчёт старше сервер пометил бы временем приёма

// ready — можно ли начинать проверку: человек ответил на все три вопроса.
// Тип сети и состояние VPN страница сама узнать не может.
function ready(s) { return !s.busy && !!s.operator && !!s.net && s.vpn !== null; }

// createQueue — очередь отчётов, которые сервер ещё не принял.
// store: {load() → список, save(список)}; post(отчёт) → Promise<код ответа, 0 — сеть не ответила>;
// now() → unix-секунды.
function createQueue(store, post, now) {
  var inflight = null;

  function read() { return store.load() || []; }
  function has(runID) { return read().some(function (r) { return r.run_id === runID; }); }
  // Убираем по run_id, а не по месту в списке: пока шла отправка, список мог измениться.
  function remove(runID) { store.save(read().filter(function (r) { return r.run_id !== runID; })); }
  function add(report) {
    var list = read();
    list.push(report);
    store.save(list.slice(-QUEUE_MAX));
  }

  async function pass() {
    var tried = {}, snapshot = read();
    for (var i = 0; i < snapshot.length; i++) {
      var report = snapshot[i];
      if (now() - report.taken_at > QUEUE_MAX_AGE_S) { remove(report.run_id); continue; }
      var status = 0;
      try { status = await post(report); } catch (e) {}
      tried[report.run_id] = true;
      // 2xx — принят; 400 — негоден, повтор не поможет. Остальное повторяем позже:
      // 404 даёт и снятая настройка сайта, а замер терять нельзя.
      if ((status >= 200 && status < 300) || status === 400) remove(report.run_id);
    }
    return { left: read().length, tried: tried };
  }

  // flush отправляет очередь. Все, кто позвал во время отправки, получают одно
  // и то же обещание: иначе страница приняла бы «занято» за «всё отправлено».
  function flush() {
    if (!inflight) {
      inflight = pass().then(
        function (res) { inflight = null; return res; },
        function (err) { inflight = null; throw err; });
    }
    return inflight;
  }

  // submit кладёт отчёт в очередь и говорит, принял ли его сервер.
  async function submit(report) {
    add(report);
    var res = await flush();
    // Шла чужая отправка, и до нашего отчёта она не дошла — ещё один заход.
    if (has(report.run_id) && !res.tried[report.run_id]) await flush();
    return !has(report.run_id);
  }

  return { add: add, flush: flush, submit: submit, has: has, size: function () { return read().length; } };
}

// runDirect меряет прямые цели по очереди. measure(цель) → Promise<{ok, bytes, ms, err}>.
async function runDirect(targets, measure, sleep, pauseMs, onStep) {
  var out = { results: [], ru: false, world: false, ownOK: 0, ownAll: 0 };
  for (var i = 0; i < targets.length; i++) {
    var t = targets[i];
    if (onStep) onStep(i + 1, targets.length);
    // Без сети запрос падает сразу, и стук в порт выглядел бы как ответ.
    if (t.mode === "knock" && !out.ru && !out.world) continue;
    var m = await measure(t);
    out.results.push({ id: t.id, mode: t.mode, kind: t.kind, ok: m.ok, bytes: m.bytes, ms: m.ms, err: m.err });
    if (t.kind === "control_ru" && m.ok) out.ru = true;
    if (t.kind === "control_world" && m.ok) out.world = true;
    if (t.kind === "entry" || t.kind === "port") {
      if (t.mode === "bytes") { out.ownAll++; if (m.ok) out.ownOK++; }
      // Пауза после каждого запроса к своему адресу, и после стука тоже: частые
      // рукопожатия к одному SNI дают заморозку и испортили бы следующие замеры.
      await sleep(pauseMs);
    }
  }
  return out;
}
