const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = file => fs.readFileSync(path.join(__dirname, file), 'utf8');
const script = read('../templates/admin/settings.html').match(/<script>([\s\S]*?)<\/script>/)[1];

function fixture(managed = true) {
    const nodes = new Map();
    const get = id => {
        if (!managed && id === 'settings-tab-operational') return null;
        if (!nodes.has(id)) nodes.set(id, {
            value: '', disabled: false, focus() { this.focused = true; }, replaceChildren(...items) { this.items = items; }
        });
        return nodes.get(id);
    };
    const ctx = vm.createContext({
        window: {addEventListener() {}}, Headers,
        document: {
            documentElement: {lang: 'ru'}, getElementById: get, addEventListener() {},
            createElement: () => ({addEventListener(){}}),
            querySelectorAll: query => query === '#sch-weekdays input:checked' ? [{value:'1'}, {value:'6'}] : []
        }
    });
    vm.runInContext(read('../../web/static/js/main.js'), ctx);
    vm.runInContext(script, ctx);
    return {ctx, get, api: ctx.window.NewsAggregator};
}

test('schedule create starts disabled and interval edit preserves task options and timezone', () => {
    const {ctx, get} = fixture();
    get('sch-timezone').value = 'Europe/Paris';
    get('sch-type').value = 'interval';
    get('sch-task').value = 'news_digest';
    get('sch-interval').value = '17';
    const created = ctx.schPayload(null);
    assert.equal(created.enabled, false);
    assert.equal(created.task_name, 'news_digest');
    assert.equal(created.task_config.interval_minutes, 17);
    const item = {task_config:{send_telegram:false, timeout_seconds:120, interval_minutes:30}};
    const edited = ctx.schPayload(item);
    assert.deepEqual({...edited.task_config}, {send_telegram:false, timeout_seconds:120, interval_minutes:17});
    assert.equal(edited.timezone, 'Europe/Paris');
    assert.equal(item.task_config.interval_minutes, 30);
    assert.equal('interval_minutes' in edited, false);
    assert.equal('enabled' in edited, false);
    assert.match(ctx.schDescription({...edited, weekdays:[]}), /17.*Europe\/Paris/);
    get('sch-type').value = 'weekly';
    get('sch-hour').value = '7';
    get('sch-minute').value = '35';
    const weekly = ctx.schPayload(item);
    assert.deepEqual(Array.from(weekly.weekdays), [1,6]);
    assert.equal(weekly.hour, 7);
    assert.equal(weekly.minute, 35);
    assert.equal('task_config' in weekly, false, 'omission preserves the stored payload on PUT');
});

test('scheduler displays actual enabled count, pause state and retries failed loads', async () => {
    const {ctx, get} = fixture();
    const summary = {enabled_tasks:0, scheduler_service:{paused:true}};
    const calls = [];
    ctx.fetch = async url => {
        calls.push(url);
        const statusRequest = url.endsWith('/status');
        return {ok: !statusRequest || calls.length > 2, status: 503,
            json: async () => statusRequest ? summary : {settings:[]}};
    };
    await ctx.schLoadAll();
    assert.equal(get('sch-add').disabled, true);
    assert.match(get('sch-status').items[1].textContent, /Повторить/);
    await ctx.schLoadAll();
    assert.match(get('sch-status').items[0].textContent, /приостановлен.*0$/);
    assert.equal(get('sch-add').disabled, false);
    assert.equal(calls.length, 4);
});

test('enabling delivery asks about AI and publication before any write, then refreshes status', async () => {
    const {ctx, api} = fixture();
    const item = {task_name:'news_digest', enabled:false, task_config:{}};
    const toggle = {checked:true};
    const calls = [];
    let approved = false;
    api.confirmAction = async text => {
        assert.match(text, /AI.*публикация/);
        return approved;
    };
    api.apiRequest = async (url, options) => {
        calls.push([url, options]);
        if (options) return {success:true, setting:{enabled:true}};
        if (url.endsWith('/status')) return {enabled_tasks:1, scheduler_service:{paused:false}};
        return {settings:[]};
    };
    await ctx.schToggle(item, toggle);
    assert.equal(calls.length, 0);
    assert.equal(toggle.checked, false);
    approved = true;
    toggle.checked = true;
    await ctx.schToggle(item, toggle);
    assert.equal(calls[0][1].method, 'PUT');
    assert.deepEqual(JSON.parse(calls[0][1].body), {enabled:true});
    assert.deepEqual(calls.map(([url]) => url), [
        '/api/v1/schedule/settings/news_digest', '/api/v1/schedule/settings', '/api/v1/schedule/status'
    ]);
});

test('managed Telegram refuses failed credential reads and confirms a test to the saved channel', async () => {
    const {ctx, get, api} = fixture();
    const settings = {revision:1, chat_id:'@main', service_chat_id:'@service', serbian_chat_id:'', serbian_delivery_enabled:false};
    let ok = false, sent = 0, saved = settings;
    ctx.fetch = async url => {
        if (url.endsWith('/test')) {
            sent++;
            return {ok:true, json:async () => ({success:false, error:'delivery unknown'})};
        }
        const credential = url.includes('/credentials/');
        return {ok: !credential || ok, json:async () => credential ? {configured:true} : saved};
    };
    await ctx.tgLoadSettings();
    assert.equal(get('tg-fields').disabled, true);
    assert.match(get('tg-status-body').items[1].textContent, /Повторить/);
    ok = true;
    await ctx.tgLoadSettings();
    get('tg-service-chat-id').value = '@not-saved';
    let prompt;
    saved = {...settings, service_chat_id:'@changed'};
    api.confirmAction = async text => { prompt = text; return false; };
    await ctx.tgTestConnection();
    assert.match(prompt, /@changed/);
    assert.equal(get('tg-service-chat-id').value, '@not-saved');
    assert.equal(sent, 0);
    assert.equal(get('tg-test').focused, true);
    const prompts = [];
    api.confirmAction = async text => {
        prompts.push(text);
        saved = {...saved, service_chat_id:'@new'};
        return prompts.length === 1;
    };
    await ctx.tgTestConnection();
    assert.equal(sent, 0);
    assert.match(prompts[1], /@new/);
    api.confirmAction = async () => true;
    await ctx.tgTestConnection();
    assert.equal(sent, 1);
    assert.match(get('tg-result').textContent, /не подтверждена/);
});

test('manual Telegram warns when the saved settings may not be active', async () => {
    const {ctx, get} = fixture(false);
    ctx.fetch = async (_, options) => ({
        ok:true, json:async () => options.method === 'POST'
            ? {success:true, warning:'not active'}
            : {token_configured:true, chat_id:'@main', chat_id_source:'db', service_chat_id:'@test', service_chat_id_source:'db'}
    });
    await ctx.tgLoadSettings();
    await ctx.tgSaveSettings();
    assert.match(get('tg-result').textContent, /сохранены.*не подтвердил/);
});
