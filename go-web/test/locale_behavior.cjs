const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');

(async () => {
  const listeners = {};
  const buttons=[]; let confirmed = 0, navigated = '';
  const host = {dataset:{}, classList:{add(){}}, setAttribute(){}, append(el){buttons.push(el);}};
  class Element { constructor(editable=false){this.editable=editable;} matches(){return this.editable;} closest(){return null;} }
  const fields = [];
  const document = {
    querySelectorAll: () => fields,
    documentElement:{lang:'sr-Latn'}, cookie:'',
    addEventListener(name, fn){(listeners[name] ||= []).push(fn);},
    querySelector(selector){return selector === '[data-language-switch]' ? host : null;},
    createElement(tag){return {tag, style:{}, children:[], events:{}, setAttribute(name,value){(this.attrs ||= {})[name]=value;}, append(child){this.children.push(child);}, addEventListener(name,fn){this.events[name]=fn;}};},
  };
  const location = {href:'https://example.test/admin/settings?tab=telegram', origin:'https://example.test', protocol:'https:', assign(url){navigated=url;}};
  let payload = {detail:'Mapping was saved but private category cache invalidation failed; do not retry automatically',code:'cache_invalidation_failed',user_value:'Исходный пользовательский текст'};
  const window = {location, fetch:async()=>new Response(JSON.stringify(payload),{status:503,headers:{'content-type':'application/json'}})};
  const context = vm.createContext({window,document,location,Element,Request,Response,URL,console,confirm:()=>{confirmed++;return false;},alert:()=>{}});
  vm.runInContext(fs.readFileSync(path.join(__dirname,'../../web/static/js/locale.js'),'utf8'),context);
  const naive = ms => new Date(ms).toISOString().slice(0,-1);
  const fetched = naive(Date.now() - 2.5 * 3600000);
  const future = naive(Date.now() + 86400000);
  const midnight = days => {
    const now = new Date();
    return naive(Date.UTC(now.getFullYear(),now.getMonth(),now.getDate()-days));
  };
  assert.equal(window.publicationLabel(null,fetched),'pronađeno pre 2 h');
  assert.equal(window.publicationLabel(future,fetched),'pronađeno pre 2 h');
  assert.equal(window.publicationLabel(midnight(1)),'juče');
  const time = {};
  window.publicationLabel('2025-12-19T22:39:33',null,'reader',time);
  assert.equal(time.dateTime,'2025-12-19T22:39:33Z');
  for (const [n,expected] of [[0,'rezultata'],[1,'rezultat'],[2,'rezultata'],[4,'rezultata'],[5,'rezultata'],[11,'rezultata'],[14,'rezultata'],[21,'rezultat'],[22,'rezultata'],[111,'rezultata']]) assert.equal(window.serbianCountForm(n,'rezultat','rezultata','rezultata'),expected);
  for (const [n,expected] of [[1,'članak'],[2,'članka'],[4,'članka'],[5,'članaka'],[11,'članaka'],[21,'članak'],[22,'članka']]) assert.equal(window.serbianCountForm(n,'članak','članka','članaka'),expected);
  const response = await window.fetch('/api/v1/configuration/operational');
  const data = await response.json();
  assert.match(data.detail,/Nemojte automatski ponavljati/);
  assert.equal(data.code,'cache_invalidation_failed');
  assert.equal(data.user_value,'Исходный пользовательский текст');
  payload = {detail:'Unknown private raw detail',error_code:'fixture_code'};
  const other = await (await window.fetch('/api/v1/configuration/operational')).json();
  assert.doesNotMatch(other.detail,/Unknown private raw detail/);
  assert.match(other.detail,/fixture_code/);
  assert.doesNotMatch(window.presentError(new Error('raw network error')),/raw network error/);
  for(const fn of listeners.DOMContentLoaded) fn();
  const field = Object.assign(new Element(true), {type:'text', value:'original'});
  const form = {querySelectorAll: () => [field]};
  fields.push(field, Object.assign(new Element(true), {type:'checkbox',checked:false,defaultChecked:false}));
  window.acceptForm(form);
  field.value = 'draft';
  window.NewsAggregator = {confirmAction: async message => {assert.match(message, /nesačuvane/); confirmed++;return false;}};
  assert.deepEqual(buttons.map(b=>b.textContent),['RU','SR']);
  assert.equal(buttons[1].className,'lang-btn active');
  assert.equal(buttons[1].attrs['aria-pressed'],'true');
  buttons[1].events.click();assert.equal(confirmed,0);
  await buttons[0].events.click();
  assert.equal(confirmed,1);assert.equal(navigated,'');assert.equal(document.cookie,'');
  window.acceptForm(form);
  await buttons[0].events.click();
  assert.equal(confirmed, 1);assert.match(navigated, /locale=ru/);
  fields.length = 0;
  const pairedButtons=[]; let pairedNavigation = '', missingAlerts = 0;
  const pairedListeners = {};
  const pairedHost = {dataset:{editionSwitch:'true',localeRu:'/digest/2026-10-26?edition=ru-id&locale=ru',localeSr:'/digest/2026-10-26?edition=sr-id&locale=sr-Latn'},classList:{add(){}},setAttribute(){},append(el){pairedButtons.push(el);}};
  const pairedDocument = {...document, cookie:'', documentElement:{lang:'ru'}, querySelector(selector){return selector === '[data-language-switch]' ? pairedHost : null;},addEventListener(name,fn){(pairedListeners[name] ||= []).push(fn);}};
  const pairedLocation = {href:'https://example.test/digest/2026-10-26?edition=ru-id',origin:'https://example.test',protocol:'https:',assign(url){pairedNavigation=url;}};
  const pairedWindow = {location:pairedLocation,fetch:window.fetch};
  const pairedContext = vm.createContext({window:pairedWindow,document:pairedDocument,location:pairedLocation,Element,Request,Response,URL,console,confirm:()=>true,alert:()=>{missingAlerts++;}});
  vm.runInContext(fs.readFileSync(path.join(__dirname,'../../web/static/js/locale.js'),'utf8'),pairedContext);
  assert.equal(pairedWindow.publicationLabel(null,fetched),'найдено 2 ч. назад');
  assert.equal(pairedWindow.publicationLabel(midnight(1)),'вчера');
  for (const fn of pairedListeners.DOMContentLoaded) fn();
  pairedButtons[1].events.click();
  assert.equal(pairedNavigation,'https://example.test/digest/2026-10-26?edition=sr-id&locale=sr-Latn');
  assert.match(pairedDocument.cookie,/news_locale=sr-Latn/);
  pairedNavigation='';pairedDocument.cookie='';pairedHost.dataset.localeSr='';pairedButtons[1].events.click();
  assert.equal(missingAlerts,1);assert.equal(pairedNavigation,'');assert.equal(pairedDocument.cookie,'');
  // Serbian reading pages live under /sr; other pages keep ?locale=.
  assert.equal(window.localizedURL('/search?q=a'),'https://example.test/sr/search?q=a');
  assert.equal(window.localizedURL('/article/5?locale=ru'),'https://example.test/sr/article/5');
  assert.equal(window.localizedURL('/admin/'),'https://example.test/admin/?locale=sr-Latn');
  assert.equal(pairedWindow.localizedURL('/sr/search?q=a'),'https://example.test/search?q=a');
  const clicked = href => { const link = {href}; for (const fn of listeners.click) fn({target:Object.assign(new Element(),{closest:()=>link})}); return link.href; };
  assert.equal(clicked('https://example.test/'),'https://example.test/sr/');
  assert.equal(clicked('https://example.test/digest/2026-10-26?edition=x'),'https://example.test/sr/digest/2026-10-26?edition=x');
  assert.equal(clicked('https://example.test/article/1?locale=ru'),'https://example.test/article/1');
  assert.equal(clicked('https://example.test/sr/stories'),'https://example.test/sr/stories');
  assert.equal(clicked('https://example.test/admin/settings'),'https://example.test/admin/settings?locale=sr-Latn');
  assert.equal(clicked('https://other.test/'),'https://other.test/');
  const switchButtons=[]; let switchNavigation='';
  const switchListeners = {};
  const switchHost = {dataset:{},classList:{add(){}},setAttribute(){},append(el){switchButtons.push(el);}};
  const switchDocument = {...document, cookie:'', documentElement:{lang:'sr-Latn'}, querySelector(selector){return selector === '[data-language-switch]' ? switchHost : null;},addEventListener(name,fn){(switchListeners[name] ||= []).push(fn);}};
  const switchLocation = {href:'https://example.test/sr/search?q=x',origin:'https://example.test',protocol:'https:',assign(url){switchNavigation=url;}};
  const switchContext = vm.createContext({window:{location:switchLocation,fetch:window.fetch},document:switchDocument,location:switchLocation,Element,Request,Response,URL,console,confirm:()=>true,alert:()=>{}});
  vm.runInContext(fs.readFileSync(path.join(__dirname,'../../web/static/js/locale.js'),'utf8'),switchContext);
  for (const fn of switchListeners.DOMContentLoaded) fn();
  switchButtons[0].events.click();
  assert.equal(switchNavigation,'https://example.test/search?q=x');
  assert.match(switchDocument.cookie,/news_locale=ru/);
  const settings = fs.readFileSync(path.join(__dirname, '../templates/admin/settings.html'), 'utf8');
  const script = settings.match(/<script>([\s\S]*?)<\/script>/)[1];
  for (const readable of [true, false]) {
    const tabs = ['schedule', 'telegram', 'ai', 'operational', 'viber'];
    const panels = Object.fromEntries(tabs.map(name => ['settings-tab-' + name, {id:'settings-tab-' + name}]));
    let init, onHash;
    const called = [];
    const location = {hash: ''};
    const settingsContext = vm.createContext({
      document: {
        documentElement: {lang:'ru'},
        addEventListener(name, fn) { if (name === 'DOMContentLoaded') init = fn; },
        getElementById(id) { return id.startsWith('settings-tab-') ? panels[id] : {addEventListener(){}}; },
        querySelectorAll(selector) { return selector === '.settings-panel' ? Object.values(panels) : []; },
      },
      window: {addEventListener(name, fn) { if (name === 'hashchange') onHash = fn; }},
      location,
      history: {replaceState(_, title, hash) { location.hash = hash; }},
      localStorage: {
        getItem() {
          if (!readable) throw new Error('Storage is disabled');
          return 'ai';
        },
        setItem() { throw new Error('Storage quota exceeded'); },
      }
    });
    vm.runInContext(script, settingsContext);
    Object.assign(settingsContext, {
      tgLoadSettings: () => called.push('telegram'),
      schLoadAll: () => called.push('schedule'),
      aiLoad: () => called.push('ai'),
      operationalLoad: () => called.push('operational'),
    });
    init();
    const first = readable ? 'ai' : 'schedule';
    assert.equal(location.hash, '#' + first);
    assert.deepEqual(called, [first]);
    assert.equal(panels['settings-tab-' + first].hidden, false);
    location.hash = '#telegram';
    onHash();
    assert.equal(panels['settings-tab-telegram'].hidden, false);
    assert.equal(panels['settings-tab-' + first].hidden, true);
    location.hash = '#operational';
    onHash();
    location.hash = '#telegram';
    onHash();
    assert.deepEqual(called, [first, 'telegram', 'operational'], 'explicit hashes take priority and preserve unsaved fields');
    location.hash = '#missing';
    onHash();
    assert.equal(panels['settings-tab-schedule'].hidden, false);
  }
})().catch(error=>{console.error(error);process.exit(1);});
