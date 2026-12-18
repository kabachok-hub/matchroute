const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const page = fs.readFileSync(path.join(__dirname, '../tools/MatchRoute-Log.html'), 'utf8');
const code = page.match(/<script>([\s\S]+)<\/script>/)[1];
const setup = () => {
  const elements = new Map();
  const context = vm.createContext({document: { getElementById: name => {
    if (!elements.has(name)) elements.set(name, {value: '', hidden: false, textContent: ''});
    return elements.get(name);
  }}});
  vm.runInContext(code, context);
  return {context,elements};
};
const event = (extra = {}) => ({AgeSec:8,Stage:'Поиск матча',Route:'WARP',Evidence:'обмен в обе стороны',Out:23,In:11,ErrorCode:0,...extra});
const report = (events, extra = {}) => ({Version:'0.11.0',Active:true,Checked:false,SetupOK:false,Events:events,...extra});

test('confirmed UDP exchange does not claim that a configured label is the actual route', ()=>{
  const {context} = setup();
  const result = context.summarizeRedactedReports(report([event()], {Selection:{Fallback:true,Relay:'исключён после ошибки',Direct:{Sent:30,Received:30}}}));
  assert.match(result.text,/Двусторонний обмен по UDP-счётчикам · 1/);
  assert.match(result.text,/WARP · 1/);
  assert.match(result.text,/Выбранный маршрут: в этой схеме не записан/);
  assert.match(result.text,/Фактический маршрут пакетов: по этому отчёту не подтверждается/);
  assert.match(result.text,/В проверке отмечен переход на запасной вариант · 1/);
  assert.match(result.text,/исключён после ошибки · 1/);
});

test('one report is counted once per known stage and error, with relative age only', ()=>{
  const {context} = setup();
  const result = context.summarizeRedactedReports([
    report([event({Stage:'Ошибка входа',ErrorCode:22,AgeSec:72}),event({Stage:'Ошибка входа',ErrorCode:22,AgeSec:80})]),
    report(null,{Version:'v0.10.3',Checked:true,SetupOK:false}),
  ]);
  assert.equal(result.valid,2);
  assert.match(result.text,/Ошибка входа · 1/);
  assert.match(result.text,/№22 · 1/);
  assert.match(result.text,/за 1 мин 12 с до отчёта/);
  assert.match(result.text,/Автонастройка не прошла · 1/);
  assert.match(result.text,/v0\.10\.3 · 1/);
});

test('only allowlisted fields appear, and mismatched evidence or missing age is not confirmation', ()=>{
  const {context} = setup();
  const secret='fixture-private-identifier';
  const result=context.summarizeRedactedReports([
    report([event({Route:secret,In:0,User:secret}),event({Stage:secret,AgeSec:0}),event({Route:'MASQUE',AgeSec:undefined})],{ReportID:secret}),
    report([event()],{Version:secret}),
  ]);
  assert.equal(result.valid,1);
  assert.equal(result.rejected,1);
  assert.ok(!result.text.includes(secret));
  assert.ok(!result.text.includes('MASQUE'));
  assert.ok(!result.text.includes('Двусторонний обмен'));
  assert.match(result.text,/Данных об обмене недостаточно/);
  assert.match(result.text,/за 0 мин 8 с/);
});

test('rejects invalid batches and differentiates a loss of responses from continuous exchange', ()=>{
  const {context} = setup();
  assert.equal(context.summarizeRedactedReports([]),null);
  assert.equal(context.summarizeRedactedReports(Array(17).fill(report([event()]))),null);
  assert.equal(context.summarizeRedactedReports(report([])),null);
  const x=context.summarizeRedactedReports(report([
    event({Evidence:'ответы прекратились',Stage:'Нет ответов'}),
    event({Evidence:'отправка без ответа',In:0})
  ]));
  assert.match(x.text,/Ответы прекратились/);
  assert.match(x.text,/Отправки есть, ответов в счётчике нет/);
  assert.ok(!x.text.includes('Двусторонний обмен'));
});

test('JSON upload clears a previous preview and keeps the stricter no-network CSP', async()=>{
  const {elements} = setup();
  assert.match(page,/connect-src 'none'/);
  assert.match(page,/default-src 'none'/);
  const input=elements.get('safeReports');
  const data=JSON.stringify(report([event()]));
  await input.onchange({target:{files:[{size:data.length,text:async()=>data}],value:'fixture'}});
  const output=elements.get('safeReportsOut');
  assert.equal(output.hidden,false);
  await input.onchange({target:{files:[{size:262145,text:async()=>{throw Error('should not read');}}],value:'fixture'}});
  assert.equal(output.hidden,true);
  assert.equal(output.value,'');
});

test('original synthetic Fortnite log input still parses permissibly known metrics', ()=>{
  const {context} = setup();
  const log='[2026.12.18-12.00.00:123][ 10]LogFortAnalyticsEvent: Display: Core.EndGamePhase_ClientMetrics General Stats: PingRTT: 41 MaxPing: 61';
  const rows=context.extract(log);
  assert.equal(rows.length,1);
  assert.match(context.report(rows[0]),/RTT 41 мс, пик 61 мс/);
});

test('counts only reports with checked setup or an admissible event', ()=>{
  const {context} = setup();
  const invalid=report([{},null,event({Stage:'synthetic-unknown'}),event({AgeSec:1801})],{
    Version:'0.11.1',Selection:{Fallback:true,Relay:'\u043f\u0440\u043e\u0432\u0435\u0440\u0435\u043d'}
  });
  const result=context.summarizeRedactedReports([
    invalid,report([], {Version:'0.11.2'}),
    report([{},event()]),
    report([{}], {Version:'0.11.3',Checked:true,SetupOK:true})
  ]);
  assert.equal(context.summarizeRedactedReports(invalid),null);
  assert.equal(result.valid,2);
  assert.equal(result.rejected,2);
  assert.doesNotMatch(result.text,/0\.11\.[12]\b|\u043e\u0442\u0445\u043e\u0434 \u043d\u0430 \u0437\u0430\u043f\u0430\u0441\u043d\u043e\u0439/);
  assert.match(result.text,/0\.11\.3\b/);
});

test('game RTT and peak come only from matched phase fields; aggregate counts reports not samples', () => {
  const {context}=setup();
  const measured=extra=>event({Stage:'Итоги этапа',RTT:56,Peak:115,...extra});
  const result=context.summarizeRedactedReports([
    report([measured(),measured({RTT:24,Peak:27}),event({RTT:1800,Peak:1850,GapMS:2100})]),
    report([measured({RTT:35,Peak:151}),measured({RTT:29,Peak:4}),measured({RTT:10001,Peak:12000})]),
    report([event({Stage:'Вход подтверждён',RTT:'18',Peak:555,GapMS:620})],
      {DirectMS:10,Selection:{Direct:{Sent:5,Received:5,MedianMS:5}}}),
  ]);
  assert.match(result.text,/измеренным RTT: 2 из 3 отчётов/);
  assert.match(result.text,/RTT за этап: 24–56 мс\. Максимальный зафиксированный пик: 151 мс/);
  assert.doesNotMatch(result.text,/1800|1850|2100|620|10001|12000|555/);
});

test('measurements are not inferred from setup, UDP gaps, zero or unknown stages',()=>{
  const {context}=setup();
  const result=context.summarizeRedactedReports(report([
    event({Stage:'Итоги этапа',RTT:0,Peak:33}),event({Stage:'Вход подтверждён',RTT:20,Peak:0}),
    event({RTT:20,Peak:30,GapMS:784,PrivateId:'fixture-secret'})
  ],{DirectMS:12,VPNMS:20,RelayIn:900}));
  assert.match(result.text,/Игровой пинг неизвестен/);
  assert.doesNotMatch(result.text,/RTT за этап:|fixture-secret|784/);
  assert.match(result.text,/Без снимков: 1/);
});

test('resource samples distinguish missing, partial and a sustained delay with corroboration',()=>{
  const {context}=setup();
  const asset=extra=>event({Stage:'Задержка загрузки',HasAssets:true,Pending:2,LoadMS:5000,Errors:0,...extra});
  const result=context.summarizeRedactedReports([
    report([asset({}),asset({LoadMS:5044})]),
    report([asset({Stage:'Итоги этапа',LoadMS:6000})]),
    report([asset({Errors:3})]), // errors alone can cause the delay stage
    report([asset({Pending:0,LoadMS:0,Errors:1})]),
    report([asset({LoadMS:null}),asset({Errors:-1}),asset({Pending:0})]),
    report([asset({HasAssets:false}),asset({HasAssets:'true'})]),
  ]);
  assert.match(result.text,/Снимок очереди: в 4 из 6 отчётов\. Только неполные снимки: 1\. Без снимков: 1\./);
  assert.match(result.text,/Длительная очередь подтверждена: в 1 из 4/);
  assert.match(result.text,/Новые ошибки загрузки отмечены: в 2 из 4/);
  assert.match(result.text,/не замер нагрузки на сервер/);
});

test('mixed complete and malformed resource snapshots do not double count a report',()=>{
  const {context}=setup();
  const result=context.summarizeRedactedReports(report([
    event({HasAssets:true,Pending:0,LoadMS:0,Errors:0}),event({HasAssets:true,Pending:0,LoadMS:125,Errors:0})
  ]));
  assert.match(result.text,/Снимок очереди: в 1 из 1 отчётов\. Только неполные снимки: 0\. Без снимков: 0/);
  assert.match(result.text,/Длительная очередь подтверждена: в 0 из 1/);
  assert.doesNotMatch(result.text,/125|без задержек/i);
});

const probe=(Sent,Received,MedianMS,JitterMS)=>({Sent,Received,MedianMS,JitterMS});

test('full WARP replies with high spread are visible but do not imply a stable or faster game route',()=>{
  const {context}=setup();
  const result=context.summarizeRedactedReports(report([
    event({Stage:'Переход в игру',Evidence:'',Out:0,In:0,Route:'MASQUE'})
  ],{Selection:{Direct:probe(0,0,0,0),Warp:probe(60,60,74,182),Relay:'проверен',Private:'not-for-display'}}));
  assert.match(result.text,/Игровой пинг неизвестен/);
  assert.match(result.text,/Маршруты нельзя сравнить: нет достаточных серий напрямую и через туннель в одной проверке/);
  assert.match(result.text,/Напрямую · [^\n]*без замера: 1/);
  assert.match(result.text,/WARP · [^\n]*60\/60; медиана 74 мс; разброс 182 мс; большой разброс/);
  assert.match(result.text,/MASQUE: счётчики игрового обмена не переданы/);
  assert.match(result.text,/Сторонний VPN или сетевой адаптер сводка не исключает/);
  assert.doesNotMatch(result.text,/not-for-display|RTT за этап: 74|маршрут быстрее|отчётов со счётчиками/);
});

test('comparisons do not pair unrelated reports, partial trials, or checks from changed networks',()=>{
  const {context}=setup();
  const direct=probe(60,60,66,8), warp=probe(60,60,58,18), masque=probe(60,60,70,6);
  const one=(Selection,extra)=>report([event()],{Selection,...extra});
  const result=context.summarizeRedactedReports([
    one({Direct:direct}),one({Warp:warp}),one({Direct:direct,Masque:probe(30,29,79,6)}),
    one({Direct:direct,Warp:probe(60,56,66,18)}),
    one({Direct:direct,Warp:warp},{NetworkChanged:true}),
    one({Direct:direct,Masque:masque,Relay:'проверка прервана'}),
  ]);
  assert.match(result.text,/Маршруты нельзя сравнить/);
  assert.match(result.text,/прерванной проверки: 2/);
  assert.doesNotMatch(result.text,/есть достаточные серии напрямую и через туннель/);
  const comparable=context.summarizeRedactedReports([
    one({Direct:direct,Warp:probe(60,57,58,18)}),one({Masque:masque})
  ]);
  assert.match(comparable.text,/В 1 из 2 проверок есть достаточные серии напрямую и через туннель/);
  assert.match(comparable.text,/Это сравнение проб, не матчей/);
});

test('no replies, malformed fields, and one reply never synthesize jitter',()=>{
  const {context}=setup();
  const result=context.summarizeRedactedReports(report([event()],{
    Selection:{
      Direct:probe(60,0,555,789),
      Warp:probe(60,1,75,999),
      Masque:probe(60,61,321,987)
    },RelayOut:15,RelayIn:12
  }));
  assert.match(result.text,/Напрямую · [^\n]*без ответов: 1[^\n]*0\/60/);
  assert.match(result.text,/WARP · [^\n]*неполных: 1[^\n]*1\/60; медиана 75 мс\./);
  assert.match(result.text,/MASQUE · [^\n]*неполных: 1/);
  assert.match(result.text,/MASQUE: игровой обмен за подключение зафиксирован в 1 из 1/);
  assert.match(result.text,/не доказывают маршрут конкретного матча/);
  assert.doesNotMatch(result.text,/555 мс|789 мс|999 мс|321 мс|987 мс/);
});

test('game RTT and relay status stay separate from a positive probe and one-way relay traffic',()=>{
  const {context}=setup();
  const result=context.summarizeRedactedReports(report([
    event({Stage:'Итоги этапа',RTT:95,Peak:126,Route:'MASQUE'})
  ],{Selection:{Masque:probe(60,60,48,1),Relay:'проверен'},RelayOut:3}));
  assert.match(result.text,/RTT за этап: 95 мс/);
  assert.match(result.text,/медиана 48 мс; разброс 1 мс/);
  assert.match(result.text,/MASQUE: игровой обмен за подключение зафиксирован в 0 из 1/);
  const old=context.summarizeRedactedReports(report([event()]));
  assert.match(old.text,/результатов одной проверки нет/);
  assert.doesNotMatch(old.text,/MASQUE: игровой обмен/);
});
