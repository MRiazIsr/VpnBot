// Проверка логики страницы-зонда без браузера. Запускает TestPageJS (pagelogic_test.go).
"use strict";
const assert = require("assert"), fs = require("fs"), path = require("path"), vm = require("vm");
vm.runInThisContext(fs.readFileSync(path.join(__dirname, "../page/logic.js"), "utf8"));

const NOW = 1800000000;
const rep = (id, ageSec) => ({ run_id: id, taken_at: NOW - (ageSec || 0), results: [] });
function mem(initial) {
  let list = initial.slice();
  return { load: () => list.slice(), save: (v) => { list = v.slice(); }, ids: () => list.map((r) => r.run_id) };
}
function gate() { let open; const p = new Promise((r) => { open = r; }); return { wait: p, open }; }

(async () => {
  // Второй вызов flush во время отправки получает то же обещание. Раньше он
  // возвращал undefined, и страница писала «отправлено» про неотправленный отчёт.
  {
    const g = gate(), store = mem([rep("a")]);
    const q = createQueue(store, async () => { await g.wait; return 200; }, () => NOW);
    const p1 = q.flush(), p2 = q.flush();
    assert.strictEqual(p1, p2, "flush во время отправки должен вернуть идущую отправку");
    g.open();
    assert.strictEqual((await p2).left, 0);
  }

  // Полная очередь и идущая отправка: новый отчёт не должен пропасть.
  {
    const g = gate(), store = mem(Array.from({ length: 20 }, (_, i) => rep("old" + i)));
    const q = createQueue(store, async () => { await g.wait; return 0; }, () => NOW);
    const flying = q.flush();
    q.add(rep("new"));
    g.open();
    await flying;
    assert.ok(q.has("new"), "новый отчёт пропал при полной очереди");
    assert.strictEqual(q.size(), 20, "очередь не должна расти больше 20");
  }

  // Какой ответ что значит: принят или негоден — убрать, остальное повторять.
  // 404 повторяем: его даёт и снятая настройка сайта, а отчёт терять нельзя.
  {
    const codes = { ok: 200, bad: 400, gone: 404, busy: 429, down: 502, net: 0 };
    const store = mem(Object.keys(codes).map((k) => rep(k)));
    const q = createQueue(store, async (r) => codes[r.run_id], () => NOW);
    const res = await q.flush();
    assert.deepStrictEqual(store.ids().sort(), ["busy", "down", "gone", "net"]);
    assert.strictEqual(res.left, 4);
  }

  // Исключение при отправке не теряет отчёт и не ломает следующие.
  {
    const store = mem([rep("boom"), rep("fine")]);
    const q = createQueue(store, async (r) => { if (r.run_id === "boom") throw new Error("x"); return 200; }, () => NOW);
    await q.flush();
    assert.deepStrictEqual(store.ids(), ["boom"]);
  }

  // Отчёт старше 30 дней сервер пометил бы временем приёма, и он выглядел бы
  // свежим замером. Такой выбрасываем без отправки.
  {
    const sent = [], store = mem([rep("ancient", 31 * 86400), rep("fresh", 60)]);
    const q = createQueue(store, async (r) => { sent.push(r.run_id); return 0; }, () => NOW);
    await q.flush();
    assert.deepStrictEqual(sent, ["fresh"]);
    assert.deepStrictEqual(store.ids(), ["fresh"]);
  }

  // submit говорит правду, ушёл ли именно этот отчёт, даже если в это время шла
  // чужая отправка.
  {
    const g = gate(), posted = [], store = mem([rep("old")]);
    const q = createQueue(store, async (r) => { posted.push(r.run_id); if (r.run_id === "old") await g.wait; return 200; }, () => NOW);
    q.flush();
    const mine = q.submit(rep("mine"));
    g.open();
    assert.strictEqual(await mine, true, "отчёт, добавленный во время отправки, должен уйти следующим заходом");
    assert.deepStrictEqual(posted, ["old", "mine"]);
  }
  {
    const posted = [], store = mem([]);
    const q = createQueue(store, async (r) => { posted.push(r.run_id); return 0; }, () => NOW);
    assert.strictEqual(await q.submit(rep("mine")), false, "сети нет — отчёт не отправлен");
    assert.deepStrictEqual(posted, ["mine"], "без сети отчёт пробуем отправить один раз, а не дважды");
    assert.ok(q.has("mine"));
  }

  // Прямой прогон: пауза после каждого запроса к своему адресу, и после стука
  // тоже — частые рукопожатия к одному SNI дают заморозку.
  {
    const targets = [
      { id: "ru", kind: "control_ru", mode: "reach" },
      { id: "world", kind: "control_world", mode: "reach" },
      { id: "entry", kind: "entry", mode: "bytes" },
      { id: "knock1", kind: "port", mode: "knock" },
      { id: "knock2", kind: "port", mode: "knock" },
      { id: "port", kind: "port", mode: "bytes" },
      { id: "extra", kind: "extra", mode: "img" },
    ];
    const log = [];
    const out = await runDirect(targets,
      async (t) => { log.push(t.id); return { ok: t.id !== "port", bytes: t.mode === "bytes" ? 262144 : 0, ms: 5, err: "" }; },
      async (ms) => { log.push("pause" + ms); }, 2000, null);
    assert.deepStrictEqual(log, ["ru", "world", "entry", "pause2000", "knock1", "pause2000", "knock2", "pause2000", "port", "pause2000", "extra"]);
    assert.deepStrictEqual([out.ru, out.world, out.ownOK, out.ownAll], [true, true, 1, 2]);
    assert.strictEqual(out.results.length, 7);
    assert.deepStrictEqual(out.results[2], { id: "entry", mode: "bytes", kind: "entry", ok: true, bytes: 262144, ms: 5, err: "" });
  }

  // Без сети запрос падает сразу, и стук выглядел бы как ответ порта: пропускаем.
  {
    const measured = [];
    const out = await runDirect(
      [{ id: "ru", kind: "control_ru", mode: "reach" }, { id: "knock", kind: "port", mode: "knock" }, { id: "entry", kind: "entry", mode: "bytes" }],
      async (t) => { measured.push(t.id); return { ok: false, bytes: 0, ms: 1, err: "refused" }; },
      async () => {}, 2000, null);
    assert.deepStrictEqual(measured, ["ru", "entry"]);
    assert.strictEqual(out.results.length, 2);
  }

  // Кнопка «Проверить» ждёт всех трёх ответов. Без ответа о сети замер с Wi-Fi
  // попадал в сводку как замер оператора.
  {
    const full = { busy: false, operator: "МТС", vpn: false, net: "cellular" };
    assert.strictEqual(ready(full), true);
    assert.strictEqual(ready(Object.assign({}, full, { vpn: true, net: "wifi" })), true);
    assert.strictEqual(ready(Object.assign({}, full, { net: "" })), false, "нет ответа о сети");
    assert.strictEqual(ready(Object.assign({}, full, { vpn: null })), false, "нет ответа о VPN");
    assert.strictEqual(ready(Object.assign({}, full, { operator: "" })), false, "нет оператора");
    assert.strictEqual(ready(Object.assign({}, full, { busy: true })), false, "идёт проверка");
  }
})().then(() => console.log("logic ok"), (e) => { console.error(e); process.exit(1); });
