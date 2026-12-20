const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
test('AI cost distinguishes unknown, partial and known totals', () => {
 const html=fs.readFileSync(path.join(__dirname,'../templates/admin/dashboard.html'),'utf8');
 const fn=html.match(/const minimumUSD =[\s\S]*?function costFigure\(item\) \{[\s\S]*?\n\}/)[0];
 const c={window:{addEventListener(){}},document:{addEventListener(){}}};
 vm.createContext(c);
 vm.runInContext(fs.readFileSync(path.join(__dirname,'../../web/static/js/main.js'),'utf8'),c);
 vm.runInContext(fn,c);
 assert.equal(c.costFigure({cost:null,unknown_cost_count:2}),'Неизвестно');
 assert.equal(c.costFigure({cost:0.25,unknown_cost_count:1}),'≥ $0.25');
 for (const [cost, label] of [[0.17,'$0.17'],[2.9,'$2.90'],[1.1,'$1.10'],[0.01,'$0.01']]) {
   assert.equal(c.costFigure({cost}),label);
 }
 assert.equal(c.costFigure({cost:0,unknown_cost_count:0}),'$0.00');
 assert.equal(c.costFigure({cost:0.000002,unknown_cost_count:0}),'$0.000002');
 assert.equal(c.window.NewsAggregator.formatUSD(0.000002),'< $0.01');
 assert.equal(c.costFigure({cost:0.00000002,unknown_cost_count:0}),'$0.00000002');
 assert.equal(c.window.NewsAggregator.formatUSD(0.00000002),'< $0.01');
});
