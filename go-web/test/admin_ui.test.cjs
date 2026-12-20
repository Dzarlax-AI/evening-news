const {after, before, test} = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const fs = require('node:fs');
const {chromium} = require('playwright');
const render = require('./render-admin.cjs');

let browser;
before(async () => { browser = await chromium.launch({executablePath: process.env.BROWSER_PATH}); });
after(async () => { await browser?.close(); });

async function fixture(t, section, api, locale = 'ru', profile = 'managed') {
    const page = await browser.newPage({viewport: {width: 375, height: 844}, colorScheme: 'dark'});
    page.setDefaultTimeout(4000);
    const errors = [];
    page.on('pageerror', err => errors.push(err.message));
    t.after(async () => { await page.close(); assert.deepEqual(errors, []); });
    const html = section === 'setup'
        ? fs.readFileSync(path.join(__dirname, '../templates/admin/setup.html'), 'utf8')
            .replace(/{{asset "([^"]+)"}}/g, '/static/$1')
        : render(section, locale, profile);
    const main = render(section === 'setup' ? 'onboarding.js' : 'main.js', locale);
    await page.route('**/*', route => {
        const req = route.request();
        const {pathname} = new URL(req.url());
        if (req.isNavigationRequest()) return route.fulfill({contentType:'text/html;charset=utf-8',body:html});
        if (/^\/static\/js\/(main|onboarding)\.js$/.test(pathname)) {
            return route.fulfill({contentType:'text/javascript;charset=utf-8',body:main});
        }
        if (pathname.startsWith('/static/')) return route.fulfill({path:path.join(__dirname,'../../web',pathname)});
        if (pathname === '/api/v1/process/status') return route.fulfill({json:{worker_available:true}});
        const result = api(pathname,req);
        return route.fulfill(result || {status:503,json:{}});
    });
    await page.goto('https://fixture.invalid/' + (section === 'setup' ? 'setup' : section === 'dashboard' ? 'admin/' : 'admin/' + section));
    return page;
}

test('mobile keyboard sequence, Book gutters and source editor geometry', async t => {
    const source = {id:1,name:'Example',url:'https://example.invalid/feed',source_type:'rss',
        is_active:true,articles_count:1,error_count:0,last_success:'2026-12-19T10:30:00',last_updated:'2026-12-19T10:30:00'};
    const page = await fixture(t, 'sources', () => ({json:{sources:[source]}}));
    await page.waitForSelector('#change-1');
    await page.focus('.nav-brand a');
    await page.keyboard.press('Tab');
    assert.ok(await page.locator('.admin-tools a').evaluate(el => el === document.activeElement));
    for (const [width, gutter] of [[1024,48],[901,48],[375,12]]) {
        await page.setViewportSize({width,height:844});
        const dimensions = await page.evaluate(() => ({
            logo:document.querySelector('.brand-logo').getBoundingClientRect().x,
            heading:document.querySelector('h1').getBoundingClientRect().x,
            overflow:document.documentElement.scrollWidth-innerWidth
        }));
        assert.deepEqual(dimensions,{logo:gutter,heading:gutter,overflow:0});
    }
    assert.equal(await page.locator('#sources tbody td:nth-child(5)').innerText(), '');
    assert.equal(await page.locator('#sources tbody td:nth-child(4) small').count(), 0);
    await page.click('#change-1');
    const cancel = await page.locator('#cancel').boundingBox();
    const save = await page.locator('#editor .btn--primary').boundingBox();
    assert.equal(cancel.y, save.y);
    assert.ok(save.x + save.width < 375);
});

test('Settings Back restores Schedule and Telegram cancellation restores keyboard focus', async t => {
    const page = await fixture(t, 'settings', url => {
        if (url.endsWith('/schedule/settings')) return {json:{settings:[]}};
        if (url.endsWith('/schedule/status')) return {json:{enabled_tasks:0,scheduler_service:{paused:false}}};
        if (url.endsWith('/credentials/telegram')) return {json:{configured:true}};
        if (url.endsWith('/configuration/telegram')) return {json:{revision:3,chat_id:'fixture',service_chat_id:''}};
    });
    assert.equal(new URL(page.url()).hash,'#schedule');
    await page.click('[data-tab=ai]');
    await page.waitForSelector('#settings-tab-ai');
    await page.goBack();
    await page.waitForSelector('#settings-tab-schedule');
    await page.click('[data-tab=telegram]');
    await page.click('#tg-test');
    await page.waitForSelector('#action-confirm');
    await page.keyboard.press('Escape');
    await page.waitForFunction(() => document.activeElement.id === 'tg-test');
});

test('Serbian overview keeps the schedule failure labelled and worker warning unique', async t => {
    const page = await fixture(t, 'dashboard', url => {
        if (url.endsWith('/dashboard')) return {json:{today_articles:0, processed_today:0,
            queue_stats:{worker_available:false, queued_jobs:0,active_jobs:0}}};
    }, 'sr-Latn');
    await page.waitForSelector('#schedule-state button');
    assert.match(await page.innerText('#schedule-state'), /Raspored[\s\S]*Podaci nisu učitani.[\s\S]*Pokušaj ponovo/);
    assert.equal(await page.locator('#background-worker-notice').count(),0);
    assert.doesNotMatch(await page.innerText('body'), /[А-Яа-я]/);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    assert.ok(await page.locator('#admin-notification').evaluate(el => getComputedStyle(el).display !== 'none'));
});

for (const [step, status] of [['telegram',409],['ai',409],['ai',200]]) {
    test('setup keeps Retry after failed ' + step + ' reload following HTTP ' + status, async t => {
        let reads = 0;
        const page = await fixture(t, 'setup', (url,req) => {
            if (url.endsWith('/setup/status')) return {json:{admin_configured:true}};
            if (url.endsWith('/installation/progress')) return {json:{step}};
            if (url.includes('/credentials/')) return {json:{configured:false}};
            if (req.method() === 'PUT') return {status,json:{}};
            if (++reads === 2) return {status:503,json:{}};
            const profile = {models:{article:'a',digest:'b',text:'c'}};
            return {json:{revision:1,chat_id:'fixture',service_chat_id:'',active_provider:'gemini',
                profiles:{gemini:profile,openai:profile},configured:{gemini:true}}};
        });
        const box = step === 'ai' ? '#models' : '#telegram-settings';
        await page.waitForFunction(() => document.querySelector('#models input, #telegram-settings input')?.value);
        assert.ok(await page.locator(box+' input').first().evaluate(el => parseFloat(getComputedStyle(el).fontSize) >= 16));
        await page.click(box+' form button');
        await page.click(box+' [role=status] button');
        await page.waitForSelector(box+' [role=status] button',{state:'detached'});
        assert.equal(reads,3);
    });
}

test('feedback links open the original and display percentage similarity', async t => {
    const page = await fixture(t, 'related_feedback', () => ({json:{total:1,items:[{
        source_article_id:10,related_article_id:20,source_title:'First',related_title:'Second',
        created_at:'2026-12-20T10:00:00Z',similarity_score:0.81
    }]}}), 'sr-Latn');
    await page.waitForSelector('.related-feedback-score');
    assert.equal(await page.textContent('.related-feedback-score'), '81 %');
    assert.deepEqual(await page.locator('.related-feedback-article a').evaluateAll(links => links.map(a=>a.getAttribute('href'))),
        ['/article/10?locale=ru','/article/20?locale=ru']);
    await page.setViewportSize({width:1280,height:844});
    assert.equal((await page.locator('h1').boundingBox()).x,(await page.locator('td').first().boundingBox()).x);
});

test('edition date matches the status and archive controls fit both layouts', async t => {
    const dates = [];
    const page = await fixture(t, 'summaries', (url,req) => {
        if (url.endsWith('/categories')) return {json:{categories:[]}};
        if (url.endsWith('/daily')) {
            dates.push(new URL(req.url()).searchParams.get('date'));
            return {json:{summaries:[{category:'News',articles_count:1}]}};
        }
        return {json:{date:new URL(req.url()).searchParams.get('date'),locale:'ru',ready:false}};
    });
    await page.waitForSelector('[data-state=missing]');
    assert.equal(await page.inputValue('#date-filter'),new Date().toISOString().slice(0,10));
    assert.match(await page.textContent('.archive-row summary'), /^News · /);
    assert.deepEqual(dates,[null]);
    const filtered = page.waitForResponse(r => r.url().includes('daily?') && r.url().includes('date=2025-01-01'));
    await page.fill('#date-filter','2025-01-01');
    await filtered;
    assert.deepEqual(dates,[null,'2025-01-01']);
    for (const width of [375,1280]) {
        await page.setViewportSize({width,height:844});
        assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
        const field = await page.locator('#date-filter').boundingBox();
        const label = await page.locator('label:has(#date-filter)').boundingBox();
        assert.ok(field.x > label.x && field.y < label.y+10);
    }
});

for (const locale of ['ru', 'sr-Latn']) {
    test('overview cost navigation, proportional bars, keyboard and responsive tables in ' + locale, async t => {
        const queries = [];
        const page = await fixture(t, 'dashboard', (url, req) => {
            if (url.endsWith('/dashboard')) return {json:{today_articles:8, processed_today:7,
                queue_stats:{worker_available:true, queued_jobs:2, active_jobs:1}}};
            if (url.endsWith('/sources')) return {json:{sources:[{is_active:true}]}};
            if (url.endsWith('/schedule/settings')) return {json:{settings:[]}};
            if (url.endsWith('/schedule/status')) return {json:{scheduler_service:{paused:false}}};
            if (url.endsWith('/processing')) return {json:{daily_stats:[]}};
            if (!url.endsWith('/ai-usage')) return;
            queries.push(new URL(req.url()).searchParams.get('days'));
            const row = {requests:4, tokens:50000, cost:1.25, known_cost_count:4, unknown_cost_count:0};
            const unknown = {requests:1, tokens:100, cost:null, known_cost_count:0, unknown_cost_count:1};
            const today = {...row, date:'2026-12-20'};
            return {json:{today, timestamp:today.date,
                total:{requests:17,tokens:200100,cost:5,known_cost_count:16,unknown_cost_count:1},
                daily:[{...unknown,date:'2026-12-16'}, ...[17,18,19,20].map(day=>({...row,date:'2026-12-'+day}))],
                by_type:[{...row,type:'digest'},{...unknown,type:'summarization'}],
                top_domains:[{...row,domain:'very-long-domain-name-for-a-mobile-screen.example.test'}]}};
        }, locale);
        await page.waitForSelector('#today-cost-link');
        assert.equal(await page.isVisible('#cost-chart'), false);
        await page.click('#today-cost-link');
        assert.equal(new URL(page.url()).hash, '#costs');
        await page.waitForSelector('#cost-chart svg');
        assert.equal(await page.isVisible('#articles-chart'), false);
        assert.equal(await page.locator('#usage-types progress').count(), 1);
        assert.equal(await page.locator('#usage-domains progress').evaluate(el=>el.value), .25);
        assert.match(await page.innerText('#ai-cost-total'), /^≥ \$5\.00$/);
        if (locale === 'sr-Latn') assert.doesNotMatch(await page.innerText('body'), /[А-Яа-яЁё]/);
        for (const [width,colorScheme] of [[375,'dark'],[1280,'light']]) {
            await page.setViewportSize({width,height:844});
            await page.emulateMedia({colorScheme});
            assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
            assert.equal(await page.locator('#cost-chart svg').evaluate(el=>el.clientWidth > .7 * document.querySelector('main').clientWidth), true);
        }
        await page.selectOption('#usage-period', '7');
        await page.waitForSelector('#cost-chart svg[aria-valuemax="8"]');
        await page.focus('#cost-chart svg');
        await page.keyboard.press('ArrowLeft');
        assert.match(await page.innerText('#cost-chart output'), /2026-12-19 · \$1.25/);
        await page.click('#cost-chart summary');
        assert.match(await page.innerText('#cost-chart table'), /2026-12-16\s+(Неизвестно|Nepoznato)/);
        await page.goBack();
        await page.waitForSelector('#overview-summary');
        assert.equal(await page.inputValue('#usage-period'), '7');
        assert.deepEqual(queries,['30','7']);
        await page.goForward();
        await page.reload();
        await page.waitForSelector('#cost-chart svg');
        assert.equal(await page.getAttribute('#costs-tab', 'aria-current'), 'location');
    });
}
