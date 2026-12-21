const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const asset = name => fs.readFileSync(path.join(__dirname, '../../web/static/js', name), 'utf8');
const flush = () => new Promise(resolve => setImmediate(resolve));

class Element {
    constructor(tag) {
        this.tag = tag;
        this.value = '';
        this.dataset = {};
        this.children = [];
        this.events = {};
        this.attrs = {};
    }
    set innerHTML(_) { throw Error('Untrusted markup'); }
    set textContent(value) { this.replaceChildren(value); }
    get textContent() { return this.children.map(node => node.textContent ?? node).join(''); }
    replaceChildren(...nodes) { this.children = nodes; }
    append(...nodes) { this.children.push(...nodes); }
    setAttribute(key, value) { this.attrs[key] = value; }
    querySelectorAll(tag) {
        return this.children.flatMap(node => node instanceof Element
            ? [...(tag.split(', ').includes(node.tag) ? [node] : []), ...node.querySelectorAll(tag)] : []);
    }
    querySelector(tag) { return this.querySelectorAll(tag)[0]; }
    addEventListener(type, fn) { this.events[type] = fn; }
    focus() {}
}

function fixture(fetch) {
    const ids = {};
    const get = id => ids[id] ||= new Element(id);
    const hide = [];
    const window = {
        fetch, URL, Headers, Request, Response, setTimeout, clearTimeout, AbortController,
        addEventListener(type, fn) { if (type === 'pagehide') hide.push(fn); }, leave: () => hide.forEach(fn => fn()), location: new URL('https://example.test/admin/'),
        presentError: e => e.message,
        document: {getElementById: get, addEventListener() {}, createElement: tag => new Element(tag), documentElement: {lang: 'ru'}},
    };
    window.window = window;
    const ctx = vm.createContext(window);
    vm.runInContext(asset('admin-csrf.js'), ctx);
    vm.runInContext(asset('main.js'), ctx);
    return {ctx, get};
}

test('sources render stored values as text, restrict URLs, count errors and toggle using returned state', async () => {
    let complete;
    const name = "<img src=x onerror=alert(1)> O'Brien";
    const message = '<script>bad()</script>';
    const item = {name, url: 'javascript:alert(1)', consecutive_failures: 3, degraded: true, last_failure: '2026-12-01T10:00:00', last_error: message, source_type: 'rss', articles_count: 2, is_active: true};
    const calls = [];
    const {ctx, get} = fixture(async (url, options) => {
        calls.push([url, options.method, options.body && JSON.parse(options.body)]);
        if (options.method === 'PUT') return new Promise(resolve => { complete = resolve; });
        return Response.json({sources: [{...item, id: 1}, {...item, id: 2, consecutive_failures: 0, degraded: false, last_error: '', url: 'https://example.test/feed'}]});
    });
    const table = get('sources');
    table.dataset.unconfirmed = 'Unexpected state';
    table.id = 'sources';
    table.tHead = {rows: [{cells: Array.from({length: 7}, () => new Element('th'))}]};
    table.tBodies = [new Element('tbody')];
    const filters = ['all', 'errors', 'off'].map(filter => {
        const chip = new Element('button');
        chip.dataset.filter = filter;
        chip.append(new Element('span'));
        return chip;
    });
    const form = new Element('form');
    form.append(new Element('[role=alert]'));
    get('editor').append(form);
    ctx.document.querySelector = selector => selector === 'table.records' ? table : get(selector.slice(1));
    ctx.document.querySelectorAll = () => filters;
    vm.runInContext(asset('admin-records.js'), ctx);
    await flush();
    const rows = table.tBodies[0];
    assert.equal(rows.children.length, 2);
    assert.equal(rows.querySelector('strong').textContent, name);
    assert.ok(rows.textContent.includes(message));
    assert.deepEqual(rows.querySelectorAll('a').map(link => link.attrs.href), ['https://example.test/feed']);
    assert.deepEqual(filters.map(chip => chip.textContent), ['2', '1', '0']);
    filters[1].events.click();
    assert.equal(rows.children.length, 1);
    const first = rows.querySelector('input');
    ctx.document.activeElement = first;
    first.checked = false;
    const pending = first.events.change();
    const search = get('source-search');
    ctx.document.activeElement = search;
    let stolen = false;
    get('switch-1').focus = () => { stolen = true; };
    search.events.input();
    filters[0].events.click();
    assert.equal(rows.querySelector('input').disabled, true);
    assert.equal(rows.querySelector('button').disabled, true);
    assert.equal(rows.querySelectorAll('button')[1].disabled, false);
    assert.ok(rows.querySelector('button').attrs['aria-label'].includes(name));
    await rows.querySelector('input').events.change();
    complete(Response.json({id: 1, is_active: false}));
    await pending;
    assert.equal(stolen, false);
    assert.equal(rows.querySelector('button').disabled, false);
    assert.deepEqual(calls, [['/api/v1/sources', undefined, undefined], ['/api/v1/sources/1', 'PUT', {is_active:false}]]);
    assert.equal(filters[2].textContent, '1');
    assert.equal(rows.querySelector('input').checked, false);
    ctx.setTimeout = () => 0;
    const stale = rows.querySelector('input');
    stale.checked = true;
    const mismatch = stale.events.change();
    complete(Response.json({id:1, is_active:false}));
    await mismatch;
    assert.deepEqual(calls.at(-2), ['/api/v1/sources/1', 'PUT', {is_active:true}]);
    assert.equal(calls.at(-1)[0], '/api/v1/sources', 'reconcile a mismatched receipt with a fresh read');
    assert.equal(get('admin-notification').textContent, 'Unexpected state');
    ctx.NewsAggregator.showNotification(message, 'error');
    assert.equal(get('admin-notification').textContent, message);
});

test('category editing preserves quotes in both names and treats the description as text', async () => {
    const category = {
        id: 3, category: 'news', display_name: "O'Brien", serbian_display_name: "Vesti 'danas'",
        description: '<img src=x>', color: 'invalid', count: 5, is_local: true
    };
    let sent, fail = true;
    const {ctx, get} = fixture(async (_, options) => {
        if (options.method === 'PUT') {
            sent = JSON.parse(options.body);
            if (fail) throw Error('write failed');
            return Response.json({id: category.id});
        }
        return Response.json({categories: [category, {category: 'advertisements'}]});
    });
    const table = get('categories');
    table.id = 'categories';
    table.tHead = {rows: [{cells: Array.from({length: 5}, () => new Element('th'))}]};
    table.tBodies = [new Element('tbody')];
    const form = new Element('form');
    form.elements = {namedItem: get};
    form.reset = () => {};
    for (const id of ['name', 'description', 'is_local']) {
        get(id).tag = id === 'description' ? 'textarea' : 'input';
        form.append(get(id));
    }
    form.append(new Element('[role=alert]'));
    const editor = get('editor');
    editor.append(form);
    editor.close = () => { editor.open = false; };
    editor.showModal = () => { editor.open = true; };
    ctx.getComputedStyle = () => ({getPropertyValue: () => '#123456'});
    ctx.document.querySelector = selector => selector === 'table.records' ? table : get(selector.slice(1));
    ctx.document.querySelectorAll = () => [];
    vm.runInContext(asset('admin-records.js'), ctx);
    await flush();
    const rows = table.tBodies[0];
    assert.equal(rows.children.length, 1);
    assert.ok(rows.textContent.includes(category.description));
    rows.querySelector('button').events.click();
    assert.equal(editor.open, true);
    assert.equal(get('display_name').value, category.display_name);
    assert.equal(get('serbian_display_name').value, category.serbian_display_name);
    assert.equal(get('is_local').checked, true);
    assert.equal(get('color').value, '#123456');
    get('description').value = 'new text';
    form.events.submit({preventDefault() {}});
    await flush();
    assert.equal(editor.open, true);
    assert.equal(get('description').disabled, false);
    assert.equal(get('name').disabled, true);
    assert.equal(form.querySelector('[role=alert]').textContent, 'write failed');
    fail = false;
    form.events.submit({preventDefault() {}});
    assert.equal(get('description').disabled, true);
    assert.equal(get('is_local').disabled, true);
    await flush();
    assert.equal(sent.description, 'new text');
    assert.equal('color' in sent, false);
    rows.querySelector('button').events.click();
    get('color').value = '#abcd12';
    get('color').events.input();
    form.events.submit({preventDefault() {}});
    await flush();
    assert.equal(sent.color, '#abcd12');
});

test('a completed disabled job never confirms delivery or processing', async () => {
    for (const status of ['delivery_disabled', 'processing_disabled', 'delivery_unknown']) {
        const {ctx} = fixture(async () => Response.json({status: 'succeeded', result: {status}}));
        ctx.setTimeout = fn => fn();
        const job = await ctx.resolveBackgroundResponse({status: 202}, {job_id: '1', status_url: '/jobs/1'});
        assert.equal(job.success, false);
        assert.ok(job.message);
    }
});

test('polling interrupted by navigation never confirms an accepted job', async () => {
    const {ctx} = fixture(async (_, {signal}) => {
        ctx.leave();
        signal.throwIfAborted();
    });
    ctx.setTimeout = fn => fn();
    const accepted = {success:true, job_id:'1', status_url:'/jobs/1'};
    for (let i = 0; i < 2; i++) {
        const job = await ctx.resolveBackgroundResponse({status:202}, accepted);
        assert.equal(job.left_while_running, true);
        assert.equal(job.success, false);
        assert.equal(job.status, 'queued');
    }
});

test('raw shared helpers follow the Serbian page language on static hosts', async () => {
    const {ctx, get} = fixture(async () => { throw Error(); });
    ctx.document.documentElement.lang = 'sr-Latn';
    const api = ctx.NewsAggregator;
    api.loadError(get('error'), () => {});
    assert.equal(get('error').textContent, 'Podaci nisu učitani.Pokušaj ponovo');
    await ctx.checkWorker();
    assert.match(get('background-worker-notice').textContent, /Nije moguće.*Pokušaj ponovo/);
    ctx.updateWorkerNotice(false);
    assert.match(get('background-worker-notice').textContent, /Pozadinski proces ne odgovara/);
    ctx.setTimeout = fn => fn();
    for (const status of ['delivery_unknown','delivery_disabled','processing_disabled','dry_run','retry_wait','deferred','rejected','warning']) {
        ctx.fetch = async () => Response.json({status:'succeeded',result:{status}});
        const job = await ctx.resolveBackgroundResponse({status:202}, {job_id:'1',status_url:'/jobs/1'});
        assert.ok(job.message);
        assert.doesNotMatch(job.message, /[А-Яа-я]|^The /);
    }
    assert.deepEqual(['news_processing','news_digest','telegram_digest','reprocess_failed'].map(api.taskName),
        ['Prikupljanje vesti','Prikupljanje i izdavanje','Slanje pregleda','Ponovna obrada']);
});

test('the admin worker notice retries failed reads and follows nested queue status', async () => {
    let reads = 0;
    const {ctx, get} = fixture(async url => {
        assert.equal(url, '/api/v1/process/status');
        if (!reads++) throw Error('offline');
        return Response.json({worker_available:false});
    });
    await ctx.checkWorker();
    const notice = get('background-worker-notice');
    await notice.querySelector('button').events.click();
    assert.match(notice.textContent, /не отвечает/);
    await ctx.resolveBackgroundResponse({status:200}, {queue_stats:{worker_available:true}});
    assert.equal(notice.textContent, '');
    assert.ok(!notice.hidden);
});
