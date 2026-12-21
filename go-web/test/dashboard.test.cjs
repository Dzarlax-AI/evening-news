const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = file => fs.readFileSync(path.join(__dirname, file), 'utf8');
const script = read('../templates/admin/dashboard.html').match(/<script>([\s\S]*?)<\/script>/)[1];
const flush = () => new Promise(resolve => setImmediate(resolve));

class Element {
    constructor(tag) {
        this.tag = tag;
        this.attrs = {};
        this.events = {};
        this.children = [];
    }
    append(...values) { this.children.push(...values); }
    replaceChildren(...values) { this.children = values; }
    set textContent(value) { this.replaceChildren(value); }
    get textContent() { return this.children.map(c => c.textContent ?? c).join(' '); }
    addEventListener(event, callback) { this.events[event] = callback; }
    setAttribute(name, value) { this.attrs[name] = value; }
    removeAttribute(name) { delete this.attrs[name]; }
    focus() { this.focused = true; }
    add(tag) { const el = new Element(tag); this.append(el); return el; }
    createTHead() { return this.add('thead'); }
    createTBody() { return this.add('tbody'); }
    insertRow() { return this.add('tr'); }
    find(tag) { return this.tag === tag ? this : this.children.map(c => c.find?.(tag)).find(Boolean); }
}

function setup(request, confirm = async () => false, lang = 'ru', hash = '') {
    const render = require('./render-admin.cjs');
    const nodes = new Map();
    const get = id => {
        if (!nodes.has(id)) nodes.set(id, new Element('div'));
        return nodes.get(id);
    };
    get('usage-period').value = '30';
    const location = new URL('https://example.test/admin/?locale=' + lang + hash);
    const ctx = vm.createContext({
        window: {location, history: {pushState(_, __, path) { location.href = new URL(path, location); }}, addEventListener() {} },
        document: {
            documentElement: {lang}, getElementById: get, addEventListener() {},
            createElement: tag => new Element(tag), createElementNS: (_, tag) => new Element(tag),
        },
    });
    vm.runInContext(render('main.js', lang), ctx);
    Object.assign(ctx.window.NewsAggregator, {apiRequest: request, confirmAction: confirm});
    vm.runInContext(lang === 'ru' ? script : [...render('dashboard',lang).matchAll(/<script>([\s\S]*?)<\/script>/g)].at(-1)[1], ctx);
    get.location = location;
    return get;
}

const timestamp = '2026-12-20T05:00:00';
const date = '2026-12-20';
function data(url) {
    if (url.endsWith('/dashboard')) return {queue_stats: {worker_available: false, queued_jobs: 3, active_jobs: 1}, today_articles: 19, processed_today: 10};
    if (url.endsWith('/sources')) return {sources: [{is_active: true, consecutive_failures: 2}, {is_active: true, degraded: true}, {is_active: true, last_error: 'timeout', error_count: 2}, {is_active: false, degraded: true}]};
    if (url.endsWith('/schedule/status')) return {scheduler_service: {paused: false}};
    if (url.endsWith('/schedule/settings')) return {settings: [{task_name: 'news_processing', enabled: true, last_status: 'failed', last_error: 'worker_error', last_run: timestamp}]};
    if (url.includes('/processing?')) return {timestamp, daily_stats: [{date, articles_fetched: 11}]};
    if (url.includes('/ai-usage?')) return {
        timestamp,
        total: {requests: 84, tokens: 700, cost: 1.5, known_cost_count: 60, unknown_cost_count: 24},
        today: {requests: 24, tokens: 70, cost: null, known_cost_count: 0, unknown_cost_count: 24},
        by_type: [{type:'digest', requests: 55, tokens: 560, cost: 1.125, known_cost_count: 31, unknown_cost_count: 24}],
        top_domains: [{domain: '<b>example</b>', requests: 29, tokens: 140, cost: 0.375, known_cost_count: 29, unknown_cost_count: 0}],
        daily: [
            {date: '2026-12-18', requests: 31, cost: 1.485},
            {date: '2026-12-19', requests: 29, cost: 0.015},
            {date, requests: 24, cost: null, known_cost_count: 0, unknown_cost_count: 24}
        ]
    };
    throw Error(url);
}

test('overview reports queue, failures, precise daily usage and keyboard-readable charts', async () => {
    const get = setup(data);
    await flush();
    assert.match(get('attention').textContent, /требующие внимания/);
    assert.match(get('worker-state').textContent, /Не отвечает · В очереди 3 · В работе 1/);
    assert.match(get('source-state').textContent, /С ошибками 2/);
    assert.match(get('schedule-state').textContent, /worker_error/);
    assert.equal(get('today-processed').textContent, '10');
    assert.equal(get('today-requests').textContent, '24');
    assert.equal(get('today-cost').textContent, 'Неизвестно');
    assert.match(get('usage-domains').textContent, /<b>example<\/b> 29 140 \$0.38/);
    assert.match(get('cost-chart').find('table').textContent, /2026-12-19 \$0\.015/);
    const chart = get('articles-chart').find('svg');
    assert.equal(chart.attrs['aria-valuetext'], '2026-12-20 · 11');
    chart.events.keydown({key: 'ArrowLeft', preventDefault() {}});
    assert.equal(chart.attrs['aria-valuetext'], '2026-12-19 · —');
});

test('failed status read can retry, stale period results cannot overwrite newer ones', async () => {
    let errors = 0, finish;
    const get = setup(url => {
        if (url.endsWith('/sources') && !errors++) throw Error('offline');
        if (url.endsWith('/ai-usage?days=30')) return new Promise(resolve => { finish = resolve; });
        return data(url);
    });
    await flush();
    await get('source-state').find('button').events.click();
    assert.match(get('source-state').textContent, /С ошибками 2/);
    get('usage-period').value = '7';
    get('usage-period').events.change();
    await flush();
    finish({...data('/ai-usage?days=30'), today: {requests: 90, cost: 17}});
    await flush();
    assert.equal(get('today-requests').textContent, '24');
    for (const id of ['cost-chart', 'articles-chart']) assert.equal(get(id).find('svg').attrs['aria-valuemax'], 8);
});

test('collection requires cost confirmation, prevents duplicate jobs and reports collection without claiming processing', async () => {
    let approved = false, posts = 0, finish;
    const get = setup((url, opts) => {
        if (opts?.method !== 'POST') return data(url);
        assert.equal(url, '/api/v1/process/run');
        posts++;
        return new Promise(resolve => { finish = resolve; });
    }, async message => { assert.match(message, /платных запросов к AI/); return approved; });
    const collect = get('sync-button').events.click;
    await collect();
    assert.equal(posts, 0);
    approved = true;
    const job = collect();
    await flush();
    assert.equal(get('sync-button').disabled, true);
    await collect();
    assert.equal(posts, 1);
    finish({status: 'succeeded', success: true, result: {status: 'success', articles_fetched: 9, errors_count: 0}});
    await job;
    assert.equal(get('sync-button').disabled, false);
    assert.equal(get('sync-message').textContent, 'Сбор завершён.');
});

test('paused scheduler alone needs attention and suppresses pending run times', async () => {
    const get = setup(url => {
        if (url.endsWith('/schedule/status')) return {scheduler_service:{paused:true}};
        if (url.endsWith('/schedule/settings')) return {settings:[{task_name:'news_processing',enabled:true,next_run:timestamp}]};
        if (url.endsWith('/sources')) return {sources:[{is_active:true}]};
        if (url.endsWith('/dashboard')) return {queue_stats:{worker_available:true,queued_jobs:0,active_jobs:0},today_articles:0,processed_today:0};
        return data(url);
    });
    await flush();
    assert.match(get('attention').textContent, /требующие внимания/);
    assert.match(get('schedule-state').textContent, /приостановлен/);
    assert.doesNotMatch(get('schedule-state').textContent, /Следующий запуск/);
});

test('usage includes the rolling boundary and distinguishes unknown cost from no requests', async () => {
    const get = setup(url => {
        const response = data(url);
        const first = '2026-11-20';
        if (response.daily) response.daily = [{date:first, requests:1, cost:null, unknown_cost_count:1}];
        if (response.daily_stats) response.daily_stats.push({date:first,articles_fetched:9});
        return response;
    });
    await flush();
    assert.match(get('articles-chart').find('table').textContent, /2026-11-20 9/);
    assert.match(get('cost-chart').textContent, /Стоимость запросов.*неизвестна/);
    assert.match(get('cost-chart').find('table').textContent, /2026-11-20 Неизвестно/);
    assert.doesNotMatch(get('cost-chart').textContent, /Нет данных/);
});

test('Serbian schedule keeps loaded tasks, translates errors and retries the failed read', async () => {
    let failed = false;
    const get = setup(async url => {
        if (url.endsWith('/schedule/status') && !failed) { failed = true; throw Error(); }
        const response = data(url);
        if (response.by_type) response.by_type = ['combined_analysis','digest','summarization','selector_discovery','dom_structure','new_type']
            .map(type => ({type,tokens:2,cost:2.9}));
        return response;
    }, undefined, 'sr-Latn');
    await flush();
    const row = get('schedule-state');
    assert.match(row.textContent, /Raspored.*Podaci nisu učitani.*Pokušaj ponovo.*Prikupljanje vesti/);
    assert.match(get('usage-types').textContent, /Sveobuhvatna analiza.*Pregled vesti.*Sažetak.*Pronalaženje selektora.*Analiza DOM-a.*new_type/);
    assert.doesNotMatch(get('usage-types').textContent, /[А-Яа-я]/);
    await row.find('button').events.click();
    assert.equal(row.find('button'), undefined);
    assert.match(row.textContent, /worker_error/);
});

test('costs deep link restores period and today totals, priced-day mean and shares against the whole period', async () => {
    const get = setup(data, undefined, 'ru', '#costs');
    await flush();
    assert.equal(get('overview-summary').hidden, true);
    assert.equal(get('articles-chart').hidden, true);
    assert.equal(get('costs-tab').attrs['aria-current'], 'location');
    assert.equal(get('costs-panel').hidden, false);
    assert.equal(get('costs-data').hidden, false);
    assert.equal(get('ai-cost-total').textContent, '≥ $1.50');
    assert.equal(get('ai-cost-today').textContent, 'Неизвестно');
    assert.equal(get('ai-requests-total').textContent, '84');
    assert.equal(get('ai-requests-today').textContent, 'Сегодня 24');
    assert.equal(get('ai-tokens-total').textContent, '700');
    assert.match(get('ai-tokens-today').textContent, /^Сегодня 70 · 10\s*%$/);
    assert.match(get('ai-daily-average').textContent, /дни с полной стоимостью \$0.75/);
    assert.match(get('cost-warning').textContent, /24.*нижнюю границу/);
    assert.equal(get('usage-domains').find('progress').value, .25);
    assert.match(get('usage-domains').textContent, /25\s*%/);
    assert.match(get('usage-types').textContent, /Дайджест 55 560 ≥ \$1\.12/);
    assert.equal(get('usage-types').find('progress'), undefined);
    get('overview-tab').events.click({preventDefault() {}});
    assert.equal(get.location.href, 'https://example.test/admin/?locale=ru');
    assert.equal(get('costs-panel').hidden, true);
    assert.equal(get('articles-chart').hidden, false);
    get('today-cost-link').events.click({preventDefault() {}});
    assert.equal(get.location.hash, '#costs');
    assert.equal(get('costs-tab').focused, true);
});

test('partial amounts use the same lower bound in totals, tooltip, daily table and breakdowns', async () => {
    for (const [cost, label] of [[1.125, '≥ $1.12'], [.000002, '≥ $0.000002']]) {
        const item = {requests: 2, tokens: 70, cost, known_cost_count: 1, unknown_cost_count: 1};
        const get = setup(url => url.includes('/ai-usage?') ? {
            timestamp, total: item, today: item, by_type: [{...item, type: 'digest'}],
            daily: [{...item, date}], top_domains: [{...item, domain: 'example.test'}]
        } : data(url));
        await flush();
        for (const id of ['today-cost', 'ai-cost-total', 'ai-cost-today']) assert.equal(get(id).textContent, label);
        assert.equal(get('cost-chart').find('output').textContent, date + ' · ' + label);
        assert.ok(get('cost-chart').find('table').textContent.endsWith(label));
        for (const id of ['usage-types', 'usage-domains']) {
            assert.ok(get(id).textContent.endsWith(label + ' —'));
            assert.equal(get(id).find('progress'), undefined);
        }
    }
});

test('schedule timestamps use compact local dates in both languages', async () => {
    const now = new Date().toISOString();
    for (const [lang, today] of [['ru', 'сегодня'], ['sr-Latn', 'danas']]) {
        const get = setup(url => url.endsWith('/schedule/settings') ? {settings: [{
            task_name: 'news_processing', enabled: true, last_run: now.slice(0, -1), next_run: now
        }]} : data(url), undefined, lang);
        await flush();
        const time = new Date(now).toLocaleTimeString(lang, {hour: '2-digit', minute: '2-digit'});
        assert.equal(get('schedule-state').textContent.split(today + ', ' + time).length, 3);
    }
});

test('unknown and free costs remain distinct, with no share for an undefined denominator', async () => {
    for (const cost of [null, 0]) {
        const item = {requests: 1, tokens: 12, cost, known_cost_count: Number(cost === 0), unknown_cost_count: Number(cost === null)};
        const get = setup(url => url.includes('/ai-usage?') ? {
            timestamp, total: item, today: item, by_type: [{...item, type: 'digest'}],
            daily: [{...item, date}], top_domains: []
        } : data(url), undefined, 'sr-Latn', '#costs');
        await flush();
        const price = cost === null ? 'Nepoznato' : '$0.00';
        assert.equal(get('ai-cost-total').textContent, price);
        assert.ok(get('ai-daily-average').textContent.endsWith(price));
        assert.equal(get('cost-warning').hidden, cost === 0);
        if (cost === null) assert.match(get('cost-warning').textContent, /cene je 1.*nije moguće utvrditi/);
        assert.ok(get('usage-types').textContent.includes(price));
        assert.equal(get('usage-types').find('progress'), undefined);
    }
});

test('cost retry keeps the chosen period and an empty response removes the previous results', async () => {
    let tries = 0;
    const get = setup(url => {
        if (!url.endsWith('ai-usage?days=90')) return data(url);
        if (!tries++) throw Error('offline');
        const empty = {requests: 0, tokens: 0, cost: null, known_cost_count: 0, unknown_cost_count: 0};
        return {total: empty, today: empty, daily: [], top_domains: [], by_type: []};
    }, undefined, 'ru', '#costs');
    await flush();
    get('usage-period').value = '90';
    get('usage-period').events.change();
    await flush();
    assert.equal(get('costs-data').hidden, true);
    assert.equal(get('usage-domains').find('table'), undefined);
    await get('usage-status').find('button').events.click();
    assert.equal(tries, 2);
    assert.match(get('usage-status').textContent, /Нет данных/);
    assert.equal(get('today-requests').textContent, '0');
    assert.equal(get('today-cost').textContent, '—');
    assert.equal(get('cost-chart').find('svg'), undefined);
});

test('period receipts include undated costs while daily mean uses only returned complete days', async () => {
    const get = setup(url => {
        const response = data(url);
        if (response.daily) {
            const today = {date, requests:2, tokens:12, cost:0.000002, known_cost_count:2, unknown_cost_count:0};
            response.today = today;
            response.total = {...today, requests:5, tokens:30, cost:0.019, known_cost_count:4, unknown_cost_count:1};
            response.daily = [today, {...today, date:'2026-12-19',cost:.011,known_cost_count:1,unknown_cost_count:1}];
        }
        return response;
    });
    await flush();
    assert.equal(get('ai-cost-total').textContent, '≥ $0.019');
    assert.equal(get('ai-cost-today').textContent, '$0.000002');
    assert.match(get('ai-daily-average').textContent, /\$0\.000002$/);
});
