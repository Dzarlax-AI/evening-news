const assert=require('node:assert/strict'),fs=require('node:fs'),{chromium}=require('playwright')
const item={id:100,title:'Заголовок',t:'Заголовок',src:'Издание',day:'2026-12-10',d:'2026-12-10',h:'09:00',event_id:5,reason:'similar',approx:true,complaints:1}
const row={...item,id:1,articles:1,events:[{id:100,event_id:5,f:'Событие'}],status:'Обновлено',intro:'Введение'}
const version={run:55,revision:'stories-20261216',version:'2',feedback:true,cards:[row],items:[item],days:['2026-12-10'],total:1}
const get=f=>fs.readFileSync(f,'utf8')
const topics=get('go-web/templates/admin/topics.html').split('{{define "content"}}')[1].split('{{end}}')[0]
async function run(){
 const browser=await chromium.launch(process.env.BROWSER_PATH?{executablePath:process.env.BROWSER_PATH}:{})
 try{
 for(const width of [390,1280]){
 const page=await browser.newPage({viewport:{width,height:844}})
 const votes=[],errors=[]
 page.setDefaultTimeout(3000)
 page.on('pageerror',e=>{console.error(e.message);errors.push(e.message)})
 const locale=width===390?'sr-Latn':'ru'
 const go=path=>page.goto('https://example.invalid'+path)
 let disabled=false
 await page.route('**/*',route=>{
  const r=route.request(),u=new URL(r.url()),p=u.pathname
  const html=body=>route.fulfill({contentType:'text/html;charset=utf-8',body})
  if(p.startsWith('/static/'))return route.fulfill({path:'web'+p})
  if(p==='/stories'||p==='/sr/stories')return html('<html lang="'+locale+'"><meta charset=utf-8><main><div id=story-root></div></main><script src="/static/js/stories.js"></script>')
  if(p==='/')return html('<html lang="'+locale+'"><meta charset=utf-8><script src="/static/js/locale.js"></script><section id=story-highlights hidden></section><div id=news-list><article data-publication-id=100><div class=news-list-content></div></article></div><script src="/static/js/stories.js"></script>')
  if(p==='/admin/topics')return html('<html lang="'+locale+'"><meta charset=utf-8><link rel=stylesheet href=/static/css/dzarlax.css><link rel=stylesheet href=/static/css/admin.css>'+topics+'<script src="/static/js/admin-topics.js"></script>')
  if(p==='/api/public/v2/stories/matches')return route.fulfill({json:{matches:{101:2}}})
  if(p==='/api/public/v2/stories'){
    if(u.searchParams.get('locale')!==locale)errors.push('wrong locale')
    return disabled?route.fulfill({status:404}):route.fulfill({json:version})
  }
  if(p==='/api/public/v2/stories/feedback'){votes.push(r.postDataJSON());return route.fulfill({status:204})}
  if(p==='/api/v1/story-editions')return route.fulfill({json:{revision:version.revision,total:1,stories:[{...row,events:1}]}})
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
 await page.click('.edition-panel .topic-row')
 await page.waitForSelector('.edition-panel .topics-detail a')
 await page.click('.edition-dates summary')
 await page.fill('input[name=as_of]','2026-12-10')
 await page.click('.edition-panel .btn--primary')
 assert(page.url().includes('as_of=2026-12-10'))
 await page.click('[href="#ratings"]')
 await page.selectOption('.edition-panel select[name=platform]',{label:'Android'})
 const filtered=page.waitForRequest(r=>new URL(r.url()).pathname==='/api/v1/story-ratings'&&new URL(r.url()).searchParams.get('platform')==='android')
 await page.click('.edition-panel .btn--primary')
 await filtered
 await page.click('.edition-panel .topic-row')
 await page.waitForSelector('.edition-highlight')
 assert.equal(await page.innerText('.edition-stats h2'),'50%')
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
