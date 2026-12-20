const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

process.env.TZ = 'Pacific/Kiritimati';

const renderAdmin = require('./render-admin.cjs');

function pageFixture(locale) {
    const template = renderAdmin('summaries', locale);
    const inlineScript = [...template.matchAll(/<script>([\s\S]*?)<\/script>/g)].at(-1)?.[1];
    assert.ok(inlineScript, 'summaries page should include its admin script');
    const utcInstant = '2026-10-27T23:30:00Z';
    class FixedDate extends Date {
        constructor(...args) {
            super(...(args.length ? args : [utcInstant]));
        }
    }

    let ready = false;
    const statusURLs = [];
    const generationURLs = [];
    const confirmations = [];
    const nodes = {
        'date-filter': {value: ''},
        'edition-actions': {dataset: {managed: 'false'}},
        'send-digest-button': {disabled: false},
        'delivery-state': {textContent: ''},
        'editorial-retry': {hidden: true},
        'category-filter': {value: ''},
        'summaries-container': {
            rows: [],
            append(...items) { this.rows.push(...items); },
            replaceChildren() { this.rows = []; },
        },
        'load-more': {hidden: true, disabled: false},
        'archive-status': {textContent: ''},
        'generate-summaries-button': {disabled: false},
        'editorial-generation-state': {dataset: {}, textContent: ''},
        'editorial-status-message': {textContent: ''},
        'editorial-preview-link': {
            hidden: false,
            removeAttribute(name) {
                if (name === 'href') delete this.href;
            },
        },
    };
    const section = {dataset: {}};
    const context = {
        Date: FixedDate,
        console,
        document: {
            documentElement: {lang: locale},
            addEventListener() {},
            getElementById(id) { return nodes[id] || {value: '', style: {}}; },
            querySelector(selector) {
                return selector === '.sum-editorial-status' ? section : null;
            },
        },
        fetch: async url => {
            statusURLs.push(url);
            const date = new URL(url, 'http://fixture').searchParams.get('date');
            return {
                ok: true,
                status: 200,
                json: async () => ({
                    date,
                    locale,
                    ready,
                    edition_id: ready ? '8c93bb34-383d-449c-9e85-28aa9121a4fe' : undefined,
                    preview_url: ready ? `/digest/${date}?locale=${locale}&edition=8c93bb34-383d-449c-9e85-28aa9121a4fe` : undefined,
                    main_count: ready ? 1 : 0,
                    brief_count: ready ? 2 : 0,
                    article_count: ready ? 3 : 0,
                }),
            };
        },
        URL,
        Request,
        location: {href: 'http://fixture/admin/summaries', origin: 'http://fixture', protocol: 'http:'},
        window: {addEventListener() {}},
    };
    context.window.location = context.location;
    context.window.fetch = context.fetch;

    vm.createContext(context);
    const localeScript = fs.readFileSync(path.join(__dirname, '../../web/static/js/locale.js'), 'utf8');
    const mainScript = renderAdmin('main.js', locale);
    vm.runInContext(localeScript, context);
    context.fetch = context.window.fetch;
    vm.runInContext(mainScript, context);
    context.window.NewsAggregator.apiRequest = async (url, options) => {
        generationURLs.push(url);
        options.onJobUpdate?.({status: 'succeeded'});
        ready = true;
        return {status: 'succeeded', success: true};
    };
    context.window.NewsAggregator.confirmAction = async message => {
        confirmations.push(message);
        return true;
    };
    vm.runInContext(inlineScript, context);
    const loadSummaries = context.loadSummaries;
    context.loadSummaries = async () => {};
    return {context, nodes, section, statusURLs, generationURLs, confirmations, loadSummaries};
}

for (const locale of ['ru', 'sr-Latn']) {
    test(`default status and successful generation use the backend UTC edition date (${locale})`, async () => {
        const {context, nodes, section, statusURLs, generationURLs, confirmations} = pageFixture(locale);
        assert.equal(new Date('2026-10-27T23:30:00Z').getDate(), 28, 'fixture should be on the next local day');

        await vm.runInContext('loadEditorialStatus()', context);
        assert.match(statusURLs[0], new RegExp(`date=2026-10-27&locale=${locale}`));
        assert.equal(nodes['date-filter'].value, '2026-10-27');
        assert.equal(section.dataset.state, 'missing');
        if (locale === 'sr-Latn') assert.match(nodes['editorial-status-message'].textContent, /Uredničko izdanje za .*još nije dostupno/);
        assert.equal(nodes['editorial-preview-link'].hidden, true);

        await vm.runInContext('generateDailySummaries()', context);
        assert.deepEqual(generationURLs, ['/api/v1/summaries/generate']);
        assert.match(confirmations[0], /2026-10-27 UTC.*AI/);
        assert.equal(nodes['date-filter'].value, '2026-10-27');
        assert.match(statusURLs[1], new RegExp(`date=2026-10-27&locale=${locale}`));
        assert.equal(section.dataset.state, 'ready');
        if (locale === 'sr-Latn') {
            assert.match(confirmations[0], /^Generisati izdanje za .*AI/);
            assert.equal(nodes['editorial-generation-state'].textContent, 'Uredničko izdanje je spremno');
            assert.doesNotMatch(nodes['editorial-status-message'].textContent, /[А-Яа-я]/);
        }
        assert.equal(nodes['editorial-preview-link'].href, `/digest/2026-10-27?locale=${locale}&edition=8c93bb34-383d-449c-9e85-28aa9121a4fe`);
    });
}

test('cancelling generation or delivery sends no mutation and unlocks both actions', async () => {
    const {context, nodes} = pageFixture('ru');
    const api = context.window.NewsAggregator;
    const calls = [];
    api.confirmAction = async () => false;
    api.apiRequest = async url => {
        calls.push(url);
        return {token_configured: true, chat_id: 'fixture'};
    };
    await context.generateDailySummaries();
    await context.sendDigest();
    assert.deepEqual(calls, ['/api/v1/telegram/settings']);
    assert.equal(nodes['send-digest-button'].disabled, false);
    assert.equal(nodes['generate-summaries-button'].disabled, false);
});

test('managed delivery confirms all enabled destinations and warns about AI costs only once', async () => {
    const {context, nodes, confirmations} = pageFixture('sr-Latn');
    nodes['date-filter'].value = '2023-01-01';
    nodes['edition-actions'].dataset.managed = 'true';
    const config = {
        operational: {delivery_enabled: true, serbian_enabled: true},
        telegram: {chat_id: 'ru-chat', serbian_chat_id: 'sr-chat', serbian_delivery_enabled: true},
        viber: {delivery_enabled: true, enabled_from: '2026-09-01', channel_id: 'viber-channel'},
        readiness: {telegram_configured: true, viber_configured: true},
    };
    const posts = [];
    context.window.NewsAggregator.apiRequest = async (url, options) => {
        if (!options) return config[url.split('/').at(-1)];
        posts.push([url, options.method]);
        return {status: 'succeeded', success: true, result: {parts_sent: 2}};
    };
    await Promise.all([context.sendDigest(), context.sendDigest()]);
    assert.equal(confirmations.length, 1);
    assert.match(confirmations[0], /^Poslati pregled vesti za 2026-10-27 UTC.*Poruka će biti poslata na kanale.*Telegram RU · ru-chat.*Telegram SR · sr-chat.*Viber SR · viber-channel.*AI/);
    assert.deepEqual(posts, [['/api/v1/telegram/send-digest', 'POST']]);
    assert.match(nodes['delivery-state'].textContent, /Broj potvrđenih delova.*Telegramu.*2/);
    config.operational.serbian_enabled = false;
    assert.deepEqual(Array.from(await context.digestChannels()), ['Telegram RU · ru-chat']);
    config.operational.delivery_enabled = false;
    await context.sendDigest();
    assert.equal(posts.length, 1);
    assert.equal(confirmations.length, 1);
});

test('disabled, failed, zero-part and unknown jobs do not claim confirmed delivery', () => {
    const {context} = pageFixture('ru');
    const sent = {status: 'succeeded', success: true};
    assert.match(context.deliveryOutcome({...sent, result: {status: 'delivery_disabled'}}), /отключена/);
    assert.match(context.deliveryOutcome({...sent, result: {parts_sent: 0}}), /не подтверждена/);
    assert.match(context.deliveryOutcome({...sent, result: {}}), /не подтверждена/);
    assert.match(context.deliveryOutcome({status: 'failed'}), /не выполнено/);
    assert.match(context.deliveryOutcome({status: 'delivery_unknown'}), /неизвестен/);
});

test('archive ignores stale filters and prevents duplicate pagination', async () => {
    const {context, nodes, loadSummaries} = pageFixture('ru');
    const requests = [];
    context.window.NewsAggregator.apiRequest = url => new Promise(resolve => requests.push({url, resolve}));
    context.summaryRow = item => item.id;
    const first = loadSummaries();
    nodes['category-filter'].value = "Today's news";
    const second = loadSummaries();
    assert.match(requests[1].url, /category=Today's%20news/);
    requests[1].resolve({summaries: Array.from({length: 30}, (_, id) => ({id}))});
    await second;
    requests[0].resolve({summaries: [{id: 'stale'}]});
    await first;
    const more = loadSummaries(false);
    await loadSummaries(false);
    assert.equal(requests.length, 3);
    assert.match(requests[2].url, /offset=30/);
    requests[2].resolve({summaries: [{id: 30}]});
    await more;
    assert.deepEqual(nodes['summaries-container'].rows, Array.from({length: 31}, (_, i) => i));
    assert.equal(nodes['load-more'].hidden, true);
});

test('an invalid preview never becomes a link and the status can be retried', async () => {
    const {context, nodes, section} = pageFixture('ru');
    const original = context.fetch;
    context.fetch = async () => ({
        ok: true,
        json: async () => ({
            ready: true, date: '2026-10-27', locale: 'ru',
            edition_id: '8c93bb34-383d-449c-9e85-28aa9121a4fe',
            preview_url: 'javascript:alert(1)',
        }),
    });
    await context.loadEditorialStatus();
    assert.equal(section.dataset.state, 'error');
    assert.equal(nodes['editorial-preview-link'].hidden, true);
    assert.equal(nodes['editorial-retry'].hidden, false);
    context.fetch = original;
    await context.loadEditorialStatus();
    assert.equal(section.dataset.state, 'missing');
    assert.equal(nodes['editorial-retry'].hidden, true);
});

test('generation and delivery reconfirm after UTC midnight and reconcile queued jobs at start', async () => {
    for (const action of ['generateDailySummaries', 'sendDigest']) {
        const {context, nodes, statusURLs} = pageFixture('ru');
        let today = '2026-10-27', posts = 0;
        const prompts = [];
        context.currentUTCDate = date => date ? date.toISOString().slice(0,10) : today;
        context.window.NewsAggregator.confirmAction = async prompt => {
            prompts.push(prompt);
            today = '2026-10-28';
            return true;
        };
        context.window.NewsAggregator.apiRequest = async (_, options) => {
            if (!options) return {chat_id:'demo',token_configured:true};
            posts++;
            return {success:true,status:'succeeded',started_at:'2026-10-29T00:05:00',result:{parts_sent:1}};
        };
        await context[action]();
        assert.equal(posts,1);
        assert.equal(prompts.length,2);
        assert.match(prompts[0],/2026-10-27 UTC/);
        assert.match(prompts[1],/2026-10-28 UTC/);
        assert.match(statusURLs[0],/date=2026-10-29/);
        if (action === 'generateDailySummaries') assert.equal(nodes['date-filter'].value,'2026-10-29');
    }
});

test('archive links only real calendar dates to the Russian digest even in Serbian', () => {
    const {context} = pageFixture('sr-Latn');
    const links = [], titles = [];
    context.document.createElement = tag => {
        const node = {append(){},addEventListener(){}};
        if (tag === 'a') links.push(node);
        if (tag === 'summary') titles.push(node);
        return node;
    };
    for (const date of ['2026-02-29','../bad','2026-12-20']) context.summaryRow({date, category:'News', articles_count:3});
    assert.match(titles[0].textContent, /^News · /);
    assert.deepEqual(links.map(a => a.href), ['/digest/2026-12-20?locale=ru']);
});

test('delivery asks again after a channel changes and cancellation sends nothing', async () => {
    const {context, confirmations} = pageFixture('ru');
    const api = context.window.NewsAggregator;
    let channel = 'first', posts = 0;
    api.apiRequest = async (_, opts) => {
        if (opts) posts++;
        return {chat_id:channel, token_configured:true};
    };
    api.confirmAction = async message => {
        confirmations.push(message);
        channel = 'second';
        return confirmations.length === 1;
    };
    await context.sendDigest();
    assert.equal(posts, 0);
    assert.equal(confirmations.length, 2);
    assert.match(confirmations[0], /first/);
    assert.match(confirmations[1], /second/);
});
