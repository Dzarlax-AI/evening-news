const assert=require('node:assert/strict'),render=require('../go-web/test/render-admin.cjs'),{chromium}=require('playwright')
const item={id:100,title:'Заголовок',t:'Заголовок',src:'Издание',day:'2026-12-10',d:'2026-12-10',h:'09:00',event_id:5,reason:'similar',approx:true,complaints:1}
const row={...item,id:1,articles:1,events:[{id:100,event_id:5,f:'Событие'}],status:'Обновлено',intro:'Введение'}
const version={run:55,revision:'stories-20261216',version:'2',feedback:true,cards:[row],items:[item],days:['2026-12-10'],total:1}
async function run(){
 const browser=await chromium.launch(process.env.BROWSER_PATH?{executablePath:process.env.BROWSER_PATH}:{})
 try{
 for(const width of [375,1280]){
 const page=await browser.newPage({viewport:{width,height:844}})
 const votes=[],errors=[]
 page.setDefaultTimeout(3000)
 page.on('pageerror',e=>{console.error(e.message);errors.push(e.message)})
 const locale=width===375?'sr-Latn':'ru'
 const topics=render('topics',locale),main=render('main.js',locale)
 const reviews=[]
 const library={run_id:55,state:'finished',current_run:true,group:'review',counts:{review:1},offset:0,total:1,processed:1,
   topics:[{id:8,title:'Review fixture',state:'review',revision:4,events:[],versions:[],
     links:[{article_id:100,parent:99,reason:'fixture',can_confirm:true,can_detach:true}]}]}
 let empty=false
 const go=path=>page.goto('https://example.invalid'+path)
 let disabled=false, failDetail=true
 await page.route('**/*',route=>{
  const r=route.request(),u=new URL(r.url()),p=u.pathname
  const html=body=>route.fulfill({contentType:'text/html;charset=utf-8',body})
  if(p==='/static/js/main.js'){
    assert.equal(u.searchParams.get('locale'),locale)
    return route.fulfill({contentType:'text/javascript;charset=utf-8',body:main})
  }
  if(p.startsWith('/static/'))return route.fulfill({path:'web'+p})
  if(p==='/stories'||p==='/sr/stories')return html('<html lang="'+locale+'"><meta charset=utf-8><main><div id=story-root></div></main><script src="/static/js/stories.js"></script>')
  if(p==='/')return html('<html lang="'+locale+'"><meta charset=utf-8><script src="/static/js/locale.js"></script><section id=story-highlights hidden></section><div id=news-list><article data-publication-id=100><div class=news-list-content></div></article></div><script src="/static/js/stories.js"></script>')
  if(p==='/admin/topics')return html(topics)
  if(p==='/api/v1/process/status')return route.fulfill({json:{worker_available:true}})
  if(p==='/api/public/v2/stories/matches')return route.fulfill({json:{matches:{101:2}}})
  if(p==='/api/public/v2/stories'){
    if(u.searchParams.get('locale')!==locale)errors.push('wrong locale')
    return disabled?route.fulfill({status:404}):route.fulfill({json:version})
  }
  if(p==='/api/public/v2/stories/feedback'){votes.push(r.postDataJSON());return route.fulfill({status:204})}
  if(p==='/api/v1/topics/library')return route.fulfill({json:library})
  if(p==='/api/v1/topics/library/8/review'){
    reviews.push([r.method(),r.headers()['x-csrf-token'],r.postDataJSON()])
    return route.fulfill({json:{ok:true}})
  }
  if(p==='/api/v1/story-editions'&&empty)return route.fulfill({status:404,json:{error:{code:'edition_unavailable'}}})
  if(p==='/api/v1/story-editions')return route.fulfill({json:{revision:version.revision,total:1,stories:[{...row,events:1}]}})
  if(p==='/api/v1/story-editions/1'&&failDetail){failDetail=false;return route.fulfill({status:503})}
  if(p==='/api/v1/story-editions/1')return route.fulfill({json:{...row,revision:version.revision,items:[item]}})
  if(p==='/api/v1/story-ratings')return route.fulfill({json:{stories:{yes:2,no:1},articles:{yes:1,no:1},revisions:[version.revision],reasons:{duplicate:1},complaints:[{title:item.t,story_id:1,article_id:100,revision:version.revision,count:1,reason:'duplicate'}]}})
  return route.fulfill({status:404})
 })
 await go('/')
 await page.evaluate(()=>document.querySelector('#news-list').insertAdjacentHTML('beforeend','<article data-publication-id=101><div class=news-list-content></div></article>'))
 await page.waitForSelector('[data-publication-id="101"] .story-context')
 await page.click('[data-publication-id="100"] .story-context')
 await page.waitForSelector('.story-event')
 assert.equal(await page.getAttribute('html','lang'),locale)
 assert(await page.evaluate(()=>document.body.scrollWidth<=innerWidth))
 await page.click('.story-follow button')
 await page.click('.story-event .story-rate button:nth-of-type(2)')
 await page.selectOption('.story-event select','duplicate')
 await page.click('.story-event .story-rate button:last-of-type')
 await page.waitForSelector('.story-event button[aria-pressed=true]')
 await page.click('.story-event .story-rate button:nth-of-type(3)')
 await page.waitForSelector('.story-event .story-rate button:nth-of-type(3)',{state:'hidden'})
 await page.click('.story-back')
 await page.click('.story-tabs a:nth-child(2)')
 await page.waitForSelector('.story-follow-list a')
 assert.deepEqual(votes.map(v=>[v.article_id,v.vote,v.reason]),[[100,-1,'duplicate'],[100,0,'']])
 assert.equal(votes[0].installation,votes[1].installation)
 await go('/admin/topics')
 await page.waitForSelector('.edition-panel .topic-row')
 const columns=()=>page.locator('.edition-panel .topics-layout').evaluate(layout=>getComputedStyle(layout).gridTemplateColumns.split(' ').length)
 assert.equal(await columns(),1)
 if(width>760){
   const bottoms=await page.locator('.edition-panel .topics-filter > *').evaluateAll(nodes=>nodes.map(el=>el.offsetTop+el.offsetHeight))
   assert(Math.max(...bottoms)-Math.min(...bottoms)<=1,'collapsed dates and actions share the filter row')
 }
 await page.click('.edition-panel .topic-row')
 assert.equal(await columns(),width>760?2:1)
 const retry=page.locator('.edition-panel .topics-detail button')
 await retry.waitFor()
 assert.equal(await retry.innerText(),locale==='sr-Latn'?'Pokušaj ponovo':'Повторить')
 assert(await retry.evaluate(b=>document.activeElement===b && b.getBoundingClientRect().top<innerHeight))
 await retry.click()
 await page.waitForSelector('.edition-panel .topics-detail a')
 assert.equal(await page.getAttribute('.edition-panel .topics-detail a','href'),'/article/100?locale=ru')
 assert(!(await page.innerText('.edition-panel > .topics-meta')).includes(version.revision))
 assert(!(await page.innerText('.edition-panel .topic-row')).includes(item.day))
 assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
 await page.click('.edition-dates summary')
 await page.fill('input[name=as_of]','2026-12-10')
 await page.click('.edition-panel .btn--primary')
 assert(page.url().includes('as_of=2026-12-10'))
 await page.click('#topic-ratings')
 await page.selectOption('.edition-panel select[name=platform]',{label:'Android'})
 const filtered=page.waitForRequest(r=>new URL(r.url()).pathname==='/api/v1/story-ratings'&&new URL(r.url()).searchParams.get('platform')==='android')
 await page.click('.edition-panel .btn--primary')
 await filtered
 await page.click('.edition-panel .topic-row')
 await page.waitForSelector('.edition-highlight')
 assert.equal(await page.innerText('.edition-stats h2'),'50%')
 await page.click('#archive-routes summary')
 await page.click('#topic-mode-library')
 for(const [index,action] of ['confirm','detach'].entries()){
   const control=page.locator('.library-actions button').nth(index)
   await control.click()
   await page.keyboard.press('Escape')
   await page.locator('#action-confirm').waitFor({state:'hidden'})
   assert.equal(reviews.length,index)
   await control.click()
   const decision=page.waitForResponse(r=>r.url().endsWith('/topics/library/8/review'))
   await page.click('#confirm-accept')
   await decision
   await page.waitForFunction(()=>/Решение сохранено|Odluka je sačuvana/.test(document.querySelector('#pilot-status').textContent))
   assert.deepEqual(reviews[index],['POST','1',{run_id:55,revision:4,article_id:100,action}])
 }
 assert.equal(reviews.length,2)
 empty=true
 await page.click('#topic-editions')
 await page.getByText(locale==='sr-Latn'?'U biblioteci još nema priča.':'В библиотеке пока нет сюжетов.').waitFor()
 assert.equal(await page.locator('.edition-panel > .topics-meta button').count(),0)
 disabled=true
 await go('/stories?edition=2')
 await page.waitForSelector('.story-error')
 assert.deepEqual(errors,[])
 console.log('Passed',locale,width)
 await page.close()
 }
 }finally{await browser.close()}
}
run()
