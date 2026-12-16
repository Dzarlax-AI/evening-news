(() => {
  type Pub = {
    id: number;
    t: string;
    h: string;
    d: string;
    src: string;
    n: number;
    brief?: string;
    category?: string;
    photo?: string;
  };
  type Evt = { id: number; k: string; f: string };
  type Story = {
    id: number;
    d: string;
    t: string;
    intro: string;
    status: string;
    keys: number[];
    events: Evt[];
  };
  type Row = { id: string; t: string; n: number; story?: Story; item?: Pub };
  const el = <T extends HTMLElement = HTMLElement>(s: string) => document.querySelector<T>(s)!;
  type Edition = {
    version: '1';
    run: number;
    day: string;
    days: string[];
    cards: Story[];
    items: Pub[];
    links: { left: number; right: number; reason: string }[];
  };
  const home = document.getElementById('story-highlights');
  const storyRoot = document.getElementById('story-root');
  if (home || storyRoot) {
    void editionReader(home, storyRoot);
    return;
  }
  // Isolated v2 UI. Legacy URLs, browser storage and the feed work independently.
  async function editionReader(home: HTMLElement | null, page: HTMLElement | null) {
    type Edition2 = Omit<Edition, 'version'> & {version:string; revision:string; feedback:boolean; total:number};
    type Event2 = Evt & {event_id?:number};
    const params = new URLSearchParams(location.search);
    const latin = document.documentElement.lang==='sr-Latn';
    const tr = (ru:string,sr:string)=>latin?sr:ru;
    const locale = latin?'sr-Latn':'ru';
    // Serbian pages live under /sr; the language comes from the path, not a query parameter.
    const prefix = latin?'/sr':'';
    const url = prefix+'/stories?edition=2';
    const feedURL = prefix+'/';
    const label = tr('Сюжеты','Priče');
    const following = tr('Подписки','Praćenje');
    const id = Number(params.get('story_id'));
    const date = params.get('date') || '';
    const byDay = !home && date!=='' && /^\d{4}-\d\d-\d\d$/.test(date);
    const offset = Math.max(0, Number(params.get('offset')) || 0);
    const daySuffix = byDay?'&date='+date:'';
    const api = '/api/public/v2/stories';
    const pageSize = 30;
    const names:Record<string,string> = {
      wrong_story:tr('Другая история','Druga priča'), wrong_event:tr('Другое событие','Drugi događaj'),
      duplicate:tr('Повтор','Ponavljanje'), missing:tr('Не хватает новости','Nedostaje vest'),
      unhelpful:tr('Сюжет не помог','Priča nije korisna')
    };
    function node<K extends keyof HTMLElementTagNameMap>(k:K,t='',cls=''){
      const x=document.createElement(k);x.textContent=t;if(cls)x.className=cls;return x;
    }
    function anchor(t:string,href:string,cls=''){
      const x=node('a',t,cls); x.href=href;return x;
    }
    function button(t:string,action:()=>void,cls=''){
      const x=node('button',t,cls);x.type='button';x.onclick=action;return x;
    }
    function storage(k:string){
      try{return localStorage.getItem('en.v2.'+k)}catch{return null}
    }
    function persist(k:string,v:string){
      try{localStorage.setItem('en.v2.'+k,v);return true}catch{return false}
    }
    // Russian needs three plural forms; Serbian Latin uses the same rule.
    function plural(n:number,forms:[string,string,string]){
      const m10=n%10,m100=n%100;
      return n+' '+(m10===1&&m100!==11?forms[0]:m10>=2&&m10<=4&&(m100<12||m100>14)?forms[1]:forms[2]);
    }
    const publications=(n:number)=>plural(n,latin?['vest','vesti','vesti']:['публикация','публикации','публикаций']);
    const dayFormat=new Intl.DateTimeFormat(latin?'sr-Latn':'ru',{day:'numeric',month:'long',timeZone:'UTC'});
    const fullDayFormat=new Intl.DateTimeFormat(latin?'sr-Latn':'ru',{day:'numeric',month:'long',year:'numeric',timeZone:'UTC'});
    const shortDayFormat=new Intl.DateTimeFormat(latin?'sr-Latn':'ru',{day:'numeric',month:'short',timeZone:'UTC'});
    const weekdayFormat=new Intl.DateTimeFormat(latin?'sr-Latn':'ru',{weekday:'long',timeZone:'UTC'});
    // Timeline day heading: weekday and date, with the year only when it is not the current one.
    function dayHeading(d:string){
      const t=Date.parse(d+'T00:00:00Z');
      if(Number.isNaN(t))return d;
      const day=(d.slice(0,4)===String(new Date().getFullYear())?dayFormat:fullDayFormat).format(t);
      const weekday=weekdayFormat.format(t);
      return weekday.charAt(0).toUpperCase()+weekday.slice(1)+', '+day;
    }
    function dayLabel(d:string,full=false){
      const t=Date.parse(d+'T00:00:00Z');
      return Number.isNaN(t)?d:(full?fullDayFormat:dayFormat).format(t);
    }
    const root = home || page!;
    if(page){
      document.title=label+' — Evening News';
      root.setAttribute('aria-busy','true');
    }
    const request=new URLSearchParams({locale});
    if(!home && Number.isSafeInteger(id)&&id>0)request.set('story_id',String(id));
    if(byDay)request.set('date',date);
    else if(home || !request.has('story_id')){
      // Five cards: narrow screens show three in a row, wide screens list all five in the side rail.
      request.set('limit',home?'5':String(pageSize));
      request.set('offset',home?'0':String(offset));
      // The feed strip shows the day's biggest stories, not just the last updated.
      if(home)request.set('order','top');
    }
    const abort=new AbortController();
    const timeout=setTimeout(()=>abort.abort(),15000);
    let missing=false;
    try{
      const res=await fetch(api+'?'+request,{cache:'no-store',signal:abort.signal});
      missing=res.status===404&&request.has('story_id');
      if(!res.ok)throw Error();
      const ed:Edition2=await res.json();
      if(ed.version!=='2'||!ed.revision||!Number.isSafeInteger(ed.run)||!Array.isArray(ed.cards)||!Array.isArray(ed.items))throw Error();
      const pubs=new Map(ed.items.map(x=>[x.id,x]));
      const storyURL=(n:number)=>url+'&story_id='+n+daySuffix;
      function latest(c:Story){
        for(let i=c.events.length-1;i>=0;i--){const p=pubs.get(c.events[i].id);if(p)return p}
        return undefined;
      }
      function updated(c:Story){
        const p=latest(c);
        return p?tr('обновлено ','ažurirano ')+dayLabel(p.d)+', '+p.h:'';
      }
      function photoOf(c:Story){
        return c.events.slice().reverse().map(e=>pubs.get(e.id)?.photo).find(p=>p?.startsWith('https://'));
      }
      function image(src:string){
        const img=node('img');img.src=src;img.alt='';img.loading='lazy';img.decoding='async';img.referrerPolicy='no-referrer';
        img.onerror=()=>img.parentElement?.classList.add('is-empty');
        return img;
      }
      // One story tile, shared by the feed strip and the catalog grid.
      function tile(c:Story,cls:string){
        const a=anchor('',storyURL(c.id),'story-tile '+cls);
        const media=node('div','','story-tile-media');
        // Stories without a photo get a cover of their own: a colour fixed by the story id and
        // the first letter of its title, so the same story looks the same everywhere.
        media.style.setProperty('--cover-hue',String(c.id*47%360));
        media.dataset.letter=(c.t.match(/[\p{L}\p{N}]/u)?.[0]||'').toUpperCase();
        const photo=photoOf(c);
        if(photo)media.append(image(photo));else media.classList.add('is-empty');
        const body=node('div','','story-tile-body');
        body.append(node('span',tr('Сюжет','Priča')+' · '+publications(c.events.length),'story-kicker'),node('h3',c.t,'story-tile-title'));
        const fact=c.status||c.events[c.events.length-1]?.f;
        if(fact&&fact!==c.t)body.append(node('p',fact,'story-tile-fact'));
        const when=updated(c);
        if(when)body.append(node('span',when,'story-tile-time'));
        a.append(media,body);
        return a;
      }
      if(home){
        // The strip needs cards; article links below work without them.
        if(ed.cards.length){
          home.className='story-strip';
          home.setAttribute('aria-labelledby','story-strip-title');
          const head=node('div','','story-strip-head');
          const title=node('h2',tr('Сюжеты дня','Priče dana'),'story-strip-title');title.id='story-strip-title';
          const links=node('nav','','story-strip-links');links.setAttribute('aria-label',label);
          links.append(anchor(following,url+'&following=1'),anchor(tr('Все сюжеты →','Sve priče →'),url,'is-primary'));
          head.append(title,links);
          const shelf=node('div','','story-shelf');shelf.append(...ed.cards.slice(0,5).map(c=>tile(c,'is-compact')));
          home.replaceChildren(head,shelf);
          home.hidden=false;
          // On wide screens the strip is a side rail that keeps loading stories as the page scrolls,
          // like the feed. It never runs ahead of the feed, so it does not hold back the feed's own loading.
          const rail=home,wide=matchMedia('(min-width: 1280px)');
          const shown=new Set(ed.cards.map(c=>c.id));
          const more=node('div','','story-rail-more');more.setAttribute('aria-hidden','true');
          home.append(more);
          let next=ed.cards.length,loading=false,done=ed.cards.length<5||next>=ed.total;
          const railPage=10;
          function wanted(){
            if(loading||done||!wide.matches)return false;
            const end=rail.getBoundingClientRect().bottom;
            const feed=el('#news-list')?.getBoundingClientRect().bottom??Infinity;
            return end<innerHeight+800&&end<feed;
          }
          async function loadMore(){
            if(!wanted())return;
            loading=true;more.classList.add('is-loading');
            try{
              const q=new URLSearchParams({locale,limit:String(railPage),offset:String(next),order:'top'});
              const r=await fetch(api+'?'+q,{cache:'no-store'});
              if(!r.ok)throw Error();
              const page:Edition2=await r.json();
              if(!Array.isArray(page.cards)||!Array.isArray(page.items))throw Error();
              for(const x of page.items)pubs.set(x.id,x);
              // A newer edition can reorder stories between pages, so a story already shown is skipped.
              const fresh=page.cards.filter(c=>!shown.has(c.id));
              for(const c of fresh)shown.add(c.id);
              shelf.append(...fresh.map(c=>tile(c,'is-compact')));
              next+=page.cards.length;
              done=page.cards.length<railPage||next>=page.total;
            }catch{
              // A failed page stops the rail quietly; the feed and the stories page still work.
              done=true;
            }finally{
              loading=false;more.classList.remove('is-loading');
              if(done){more.remove();removeEventListener('scroll',onScroll)}
              // Fast scrolling can leave the rail short; keep filling until it reaches the reader again.
              else onScroll();
            }
          }
          let queued=false;
          function onScroll(){
            if(queued)return;
            queued=true;
            requestAnimationFrame(()=>{queued=false;void loadMore()});
          }
          if(!done){
            addEventListener('scroll',onScroll,{passive:true});
            wide.addEventListener('change',onScroll);
            onScroll();
          }
        }
        const related=new Map<number,{id:number;t?:string}>();
        for(const c of ed.cards)for(const e of c.events)related.set(e.id,c);
        const news=el('#news-list');
        function decorate(article:HTMLElement,c:{id:number;t?:string}){
          if(article.querySelector('.story-context'))return;
          const a=anchor('',storyURL(c.id),'story-context');a.onclick=e=>e.stopPropagation();
          a.append(node('span',tr('Сюжет','Priča'),'story-context-label'),node('span',c.t||tr('Вся история','Cela priča'),'story-context-title'),node('span','→','story-context-arrow'));
          a.setAttribute('aria-label',tr('Открыть сюжет','Otvori priču')+(c.t?': '+c.t:''));
          const content=article.querySelector('.news-list-content');
          const actions=content?.querySelector('.news-list-actions');
          if(actions)actions.before(a);else content?.append(a);
        }
        async function batch(rows:HTMLElement[]){
          const ids=rows.map(x=>x.dataset.publicationId).join(',');
          const ctl=new AbortController(),timer=setTimeout(()=>ctl.abort(),10000);
          try{
            const r=await fetch(api+'/matches?ids='+ids+(latin?'&locale=sr-Latn':''),{cache:'no-store',signal:ctl.signal});
            if(!r.ok)return;
            const {matches}=await r.json();
            for(const row of rows){
              const id=matches?.[row.dataset.publicationId!];
              if(row.isConnected&&Number.isSafeInteger(id)&&id>0)decorate(row,{id});
            }
          }catch{
            // Optional links never interrupt the normal feed.
          }finally{clearTimeout(timer)}
        }
        function attach(){
          const pending:HTMLElement[]=[];
          news.querySelectorAll<HTMLElement>('[data-publication-id]:not([data-story-checked])').forEach(article=>{
            const id=Number(article.dataset.publicationId);
            if(!Number.isSafeInteger(id)||id<=0)return;
            article.dataset.storyChecked='1';
            const c=related.get(id);
            if(c)decorate(article,c);else pending.push(article);
          });
          while(pending.length)void batch(pending.splice(0,50))
        }
        attach();new MutationObserver(attach).observe(news,{childList:true});return;
      }
      // Russian keeps its original key; other languages get their own list.
      const key=(latin?'sr-Latn.':'')+'follows.'+ed.run;
      let follows:Record<string,string>={};
      try{const saved=JSON.parse(storage(key)||'{}');if(saved&&typeof saved==='object'&&!Array.isArray(saved))follows=saved}catch{}
      function subscription(c:Story){
        const box=node('div','','story-follow');
        const action=button('',()=>{
          if(follows[c.id])delete follows[c.id];else follows[c.id]=c.t;
          const ok=persist(key,JSON.stringify(follows));refresh();
          status.textContent=ok?tr('Сохранено в этом браузере','Sačuvano u ovom pregledaču'):tr('Только до закрытия страницы','Samo do zatvaranja stranice')
        },'story-btn');
        const status=node('small','','story-status');status.setAttribute('role','status');
        function refresh(){
          const on=!!follows[c.id];
          action.textContent=on?tr('✓ В подписках','✓ Pratim'):tr('+ Следить','+ Prati');
          action.classList.toggle('is-on',on);action.setAttribute('aria-pressed',String(on));
        }
        refresh();box.append(action,status);return box
      }
      function rating(c:Story,article:number){
        const box=node('div','',article?'story-rate is-article':'story-rate');
        if(!ed.feedback){box.hidden=true;return box}
        const key='vote.'+ed.revision+'.'+c.id+'.'+article;
        const status=node('small','','story-status');status.setAttribute('role','status');
        const why=node('select','','story-select');why.setAttribute('aria-label',tr('Причина','Razlog'));
        why.add(new Option(tr('Причина необязательна','Razlog nije obavezan'),''));
        for(const k of article?['wrong_story','wrong_event','duplicate']:['missing','unhelpful'])why.add(new Option(names[k],k));
        const yes=button(tr('Да','Da'),()=>send(1),'story-chip'),no=button(tr('Нет','Ne'),()=>{why.hidden=submit.hidden=false;why.focus()},'story-chip');
        const undo=button(tr('Убрать оценку','Ukloni ocenu'),()=>send(0),'story-link'),submit=button(tr('Отправить','Pošalji'),()=>send(-1),'story-chip');
        function reflect(value:number){
          yes.setAttribute('aria-pressed',String(value===1));no.setAttribute('aria-pressed',String(value===-1));
          undo.hidden=!value;why.hidden=submit.hidden=true;
        }
        reflect(Number(storage(key)));
        box.append(node('span',article?tr('Относится к сюжету?','Pripada priči?'):tr('Полезен ли сюжет?','Da li je priča korisna?'),'story-rate-label'),yes,no,undo,why,submit,status);
        async function send(vote:number){
          let installation=storage('installation');
          if(!installation){
            if(!crypto.randomUUID||!persist('installation',crypto.randomUUID())||!(installation=storage('installation'))){
              status.textContent=tr('Для оценки разрешите хранение данных в браузере.','Omogućite skladištenje u pregledaču.');return
            }
          }
          const controls=[yes,no,undo,why,submit];controls.forEach(b=>b.disabled=true);
          status.textContent=tr('Сохранение…','Čuvanje…');
          const ctl=new AbortController(), timer=setTimeout(()=>ctl.abort(),12000);
          try{
            const r=await fetch(api+'/feedback',{method:'POST',headers:{'Content-Type':'application/json'},credentials:'omit',signal:ctl.signal,
              body:JSON.stringify({installation,platform:'web',client_version:'2',revision:ed.revision,story_id:c.id,article_id:article,vote,reason:vote===-1?why.value:''})});
            if(r.status!==204)throw Error();
            reflect(vote);persist(key,String(vote));status.textContent=vote?tr('Спасибо!','Hvala!'):tr('Оценка удалена','Ocena uklonjena');
          }catch{status.textContent=tr('Сохранение не подтверждено. Повторите попытку.','Čuvanje nije potvrđeno. Pokušajte ponovo.')}
          finally{clearTimeout(timer);controls.forEach(b=>b.disabled=false)}
        }
        return box
      }
      // Section switcher and date picker shared by every page of the reader.
      const view=request.has('story_id')?'story':params.has('following')?'following':'all';
      const bar=node('div','','story-bar');
      const tabs=node('nav','','story-tabs');tabs.setAttribute('aria-label',label);
      for(const [name,href,on] of [[tr('Все сюжеты','Sve priče'),url,view==='all'],[following,url+'&following=1',view==='following']] as [string,string,boolean][]){
        const a=anchor(name,href);if(on)a.setAttribute('aria-current','page');tabs.append(a);
      }
      const day=node('select','','story-select');day.setAttribute('aria-label',tr('На дату','Datum'));
      day.add(new Option(tr('Все даты','Svi datumi'),''));
      for(const d of [...ed.days].sort().reverse())day.add(new Option(dayLabel(d,true),d));
      day.value=byDay?date:'';day.onchange=()=>location.assign(url+(day.value?'&date='+day.value:''));
      bar.append(tabs,day);
      // A single story only needs the way back; the section switcher belongs to the lists.
      const parts:HTMLElement[]=view==='story'?[]:[bar];
      if(view==='story'){
        const c=ed.cards.find(x=>x.id===id);if(!c){missing=true;throw Error()}
        const back=anchor(tr('← Все сюжеты','← Sve priče'),url+daySuffix,'story-back');
        const head=node('header','','story-hero');
        const photo=photoOf(c);
        if(photo){const media=node('div','','story-hero-media');media.append(image(photo));head.append(media)}
        const text=node('div','','story-hero-text');
        const when=updated(c);
        text.append(node('span',tr('Сюжет','Priča')+' · '+publications(c.events.length)+(when?' · '+when:''),'story-kicker'),node('h1',c.t,'story-title'));
        if(c.intro)text.append(node('p',c.intro,'story-intro'));
        if(c.status&&c.status!==c.intro){
          const now=node('div','','story-latest');
          now.append(node('span',tr('Последнее','Najnovije'),'story-latest-label'),node('p',c.status));
          text.append(now);
        }
        const actions=node('div','','story-actions');actions.append(subscription(c),rating(c,0));
        text.append(actions);head.append(text);
        const timeline=node('section','','story-timeline');timeline.setAttribute('aria-labelledby','story-timeline-title');
        const th=node('h2',tr('Хронология','Hronologija'),'story-section-title');th.id='story-timeline-title';
        // Newest first by default, so the latest development is on top; the reader's choice is remembered.
        let newest=true;
        try{newest=localStorage.getItem('story-timeline-order')!=='oldest'}catch{}
        const order=node('div','','story-order');order.setAttribute('role','group');order.setAttribute('aria-label',tr('Порядок хронологии','Redosled hronologije'));
        const byNewest=button(tr('Сначала новые','Prvo novije'),()=>setOrder(true),'story-order-btn');
        const byOldest=button(tr('Сначала старые','Prvo starije'),()=>setOrder(false),'story-order-btn');
        order.append(byNewest,byOldest);
        const timelineHead=node('div','','story-timeline-head');timelineHead.append(th,order);
        timeline.append(timelineHead);
        const story=c;
        function buildList(){
          const ordered=newest?[...story.events as Event2[]].reverse():story.events as Event2[];
          const list=node('ol','','story-events');
          // Groups are per day, so a later publication of the same event sits under its own date.
          const groups=new Map<string,HTMLElement>();
          let lastDay='';
          for(const e of ordered){
            const a=pubs.get(e.id);if(!a)continue;
            if(a.d!==lastDay){
              lastDay=a.d;
              const day=node('li','','story-day');
              const when=node('time',dayHeading(a.d));when.setAttribute('datetime',a.d);
              day.append(when);list.append(day);
            }
            const gid=a.d+':'+(e.event_id||e.id);
            let group=groups.get(gid);
            const href=prefix+'/article/'+a.id;
            const fresh=!group;
            if(!group){
              group=node('li','','story-event');groups.set(gid,group);
              const title=node('h3','','story-event-title');
              // The event headline links straight to its first article instead of repeating it below.
              title.append(e.f&&e.f!==a.t?node('span',e.f):anchor(a.t,href));
              // The gutter repeats the date, so a publication keeps its day when read on its own.
              const when=node('time','','story-event-time');when.setAttribute('datetime',a.d+'T'+a.h);
              when.append(node('span',shortDayFormat.format(Date.parse(a.d+'T00:00:00Z')).replace(/\.$/,''),'story-event-date'),node('span',a.h));
              group.append(when,title);
              list.append(group);
            }
            const item=node('div','','story-pub');
            const repeated=fresh&&(!e.f||e.f===a.t);
            if(!repeated)item.append(anchor(a.t,href,'story-pub-title'));
            item.append(node('span',a.src+(fresh?'':' · '+a.h),'story-pub-meta'),rating(story,a.id));
            group.append(item);
          }
          return list;
        }
        let list=buildList();
        function setOrder(next:boolean){
          newest=next;
          try{localStorage.setItem('story-timeline-order',next?'newest':'oldest')}catch{}
          byNewest.setAttribute('aria-pressed',String(next));byOldest.setAttribute('aria-pressed',String(!next));
          const fresh=buildList();list.replaceWith(fresh);list=fresh;
        }
        byNewest.setAttribute('aria-pressed',String(newest));byOldest.setAttribute('aria-pressed',String(!newest));
        timeline.append(list,node('p',tr('Автоматическая подборка. Возможны ошибки.','Automatski izbor. Moguće su greške.'),'story-note'));
        parts.push(back,head,timeline);
      }else if(view==='following'){
        parts.push(node('h1',following,'story-page-title'));
        const saved=Object.entries(follows).filter(([id,t])=>/^\d+$/.test(id)&&typeof t==='string');
        if(!saved.length)parts.push(node('p',tr('Нажмите «Следить» в сюжете, чтобы он появился здесь. Подписки хранятся в этом браузере.','Pratite priču da biste je videli ovde. Praćenja se čuvaju u ovom pregledaču.'),'story-empty'));
        else{
          const ul=node('ul','','story-follow-list');
          for(const [i,title] of saved){const li=node('li');li.append(anchor(title,storyURL(Number(i))));ul.append(li)}
          parts.push(ul);
        }
      }else{
        const heading=node('div','','story-page-head');
        heading.append(node('h1',byDay?label+' · '+dayLabel(date,true):label,'story-page-title'),
          node('p',tr('Как развиваются истории: публикации разных изданий, собранные в хронологию.','Kako se priče razvijaju: vesti različitih izvora u hronologiji.'),'story-page-lead'));
        parts.push(heading);
        if(!ed.cards.length)parts.push(node('p',tr('Нет сюжетов за этот день.','Nema priča za ovaj datum.'),'story-empty'));
        const grid=node('div','','story-grid');
        for(const c of ed.cards){
          const card=node('article','','story-card');card.append(tile(c,''),subscription(c));grid.append(card);
        }
        parts.push(grid);
        if(!byDay&&(offset||offset+pageSize<ed.total)){
          const pager=node('nav','','story-pager');pager.setAttribute('aria-label',tr('Страницы','Stranice'));
          if(offset)pager.append(anchor(tr('← Назад','← Nazad'),url+'&offset='+Math.max(0,offset-pageSize),'story-btn'));
          pager.append(node('span',(offset+1)+'–'+Math.min(offset+ed.cards.length,ed.total)+' / '+ed.total,'story-pager-count'));
          if(offset+pageSize<ed.total)pager.append(anchor(tr('Далее →','Dalje →'),url+'&offset='+(offset+pageSize),'story-btn'));
          parts.push(pager);
        }
      }
      root.replaceChildren(...parts);
    }catch{
      if(!home){
        const box=node('div','','story-error');
        box.append(node('h1',missing?tr('Сюжет не найден','Priča nije pronađena'):tr('Сюжеты временно недоступны','Priče trenutno nisu dostupne'),'story-page-title'),
          node('p',missing?tr('Возможно, он больше не публикуется.','Možda više nije dostupna na ovom jeziku.'):tr('Попробуйте обновить страницу чуть позже.','Pokušajte ponovo malo kasnije.'),'story-page-lead'));
        const actions=node('div','','story-actions');
        if(missing)actions.append(anchor(tr('Все сюжеты','Sve priče'),url,'story-btn is-primary'),anchor(tr('К новостям','Vesti'),feedURL,'story-btn'));
        else actions.append(button(tr('Повторить','Pokušaj ponovo'),()=>location.reload(),'story-btn is-primary'),anchor(tr('К новостям','Vesti'),feedURL,'story-btn'));
        box.append(actions);root.replaceChildren(box);
      }
    }finally{clearTimeout(timeout);root.removeAttribute('aria-busy')}
  }
  let data: Edition;
  const params = new URLSearchParams(location.search);
  const locale = document.documentElement.lang === 'sr-Latn' ? 'sr-Latn' : 'ru';
  const layout = el('.layout'),
    notice = el('#notice');
  const resetButton = el<HTMLButtonElement>('[data-go=reset]');
  const photos = new Map<number, string>();
  const categories = new Map<number, string>();
  const positive = (id: number) => Number.isSafeInteger(id) && id > 0;
  const isDate = (d: string) =>
    typeof d === 'string' &&
    /^\d{4}-\d\d-\d\d$/.test(d) &&
    Number.isFinite(Date.parse(d)) &&
    new Date(d).toISOString().slice(0, 10) === d;
  function checkEdition(issue: Edition, date: string) {
    if (
      issue?.version !== '1' ||
      !positive(issue.run) ||
      !isDate(issue.day) ||
      (date && issue.day !== date) ||
      !Array.isArray(issue.days) ||
      !issue.days.every(isDate) ||
      !issue.days.includes(issue.day) ||
      !Array.isArray(issue.items) ||
      !Array.isArray(issue.cards) ||
      !Array.isArray(issue.links)
    )
      throw Error('Invalid edition');
    const ids = new Set<number>();
    for (const a of issue.items) {
      if (
        !positive(a.id) ||
        ids.has(a.id) ||
        !Number.isSafeInteger(a.n) ||
        !isDate(a.d) ||
        a.d > issue.day ||
        ![a.h, a.src, a.t].every((v) => typeof v === 'string')
      )
        throw Error('Invalid publication');
      ids.add(a.id);
    }
    const stories = new Set<number>();
    for (const c of issue.cards) {
      if (
        !positive(c.id) ||
        stories.has(c.id) ||
        c.d !== issue.day ||
        typeof c.t !== 'string' ||
        !Array.isArray(c.keys) ||
        !Array.isArray(c.events) ||
        !c.events.length ||
        !c.events.every((e) => ids.has(e.id))
      )
        throw Error('Invalid story');
      stories.add(c.id);
    }
  }
  function recentEvent(c: Story, predicate: (event: Evt) => boolean) {
    for (let i = c.events.length - 1; i >= 0; i--) if (predicate(c.events[i])) return c.events[i];
    return undefined;
  }
  const category = el<HTMLSelectElement>('#category');
  const pubs = new Map<number, Pub>();
  const pub = (id: number) => pubs.get(id)!;
  const esc = (s: string | number) =>
    String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  const modes = ['Лента', 'Сюжеты', 'Все статьи'];
  const dayLabel = new Intl.DateTimeFormat('ru', { day: 'numeric', month: 'long' });
  const datedLabel = new Intl.DateTimeFormat('ru', { day: 'numeric', month: 'long', year: 'numeric' });
  const selectorLabel = new Intl.DateTimeFormat('ru', { day: '2-digit', month: '2-digit', year: 'numeric' });
  const when = (d: string) =>
    (d.slice(0, 4) === day.value.slice(0, 4) ? dayLabel : datedLabel).format(new Date(d + 'T12:00:00'));
  const stamp = (a: Pub) => when(a.d) + ' · ' + esc(a.h);
  const btn = (g: string, t: string, cls = 'link') =>
    '<button class="' + cls + '" data-go="' + g + '">' + t + '</button>';
  const link = (id: number, txt: string, cls = '') =>
    '<a class="' +
    cls +
    '" href="/article/' +
    id +
    '?locale=ru" target="_blank" rel="noopener noreferrer">' +
    txt +
    ' ↗</a>';

  let seen: Record<string, number> = {};
  const day = el<HTMLSelectElement>('#day'),
    aside = el('aside'),
    main = el('main'),
    query = el<HTMLInputElement>('input'),
    rows = el('#rows'),
    dialog = el<HTMLDialogElement>('dialog');
  const last = (s: Story) => pub(s.events[s.events.length - 1].id);
  function storyPhoto(s: Story) {
    return recentEvent(s, (e) => photos.has(e.id) && pub(e.id).d <= day.value)?.id;
  }
  function photo(id: number | undefined, kind: 'thumb' | 'cover' | 'photo') {
    if (!id || !photos.has(id)) return '';
    return (
      '<img alt="" class="' +
      kind +
      '" data-photo="' +
      id +
      '" decoding="async" loading="' +
      (kind === 'photo' ? 'eager' : 'lazy') +
      '">'
    );
  }
  function showPhotos(root: HTMLElement) {
    for (const image of Array.from(root.querySelectorAll<HTMLImageElement>('img[data-photo]'))) {
      image.onerror = () => image.remove();
      image.src = photos.get(Number(image.dataset.photo))!;
    }
  }
  const mobile = matchMedia('(max-width:820px)');
  let mode = 0,
    selected = '',
    full = false,
    items: Row[] = [],
    storyByPub = new Map<number, Story>(),
    prior = 0;
  let archiveOnly = false;
  type Scope = 'all' | 'following' | 'updates';
  let scope: Scope = 'all';

  const follows = new Set<number>();
  let db: IDBDatabase | undefined;
  let persistent = false;
  const memoryWarning = 'Подписки и отметки доступны только в этой вкладке до перезагрузки.';
  function storageLost() {
    persistent = false;
    db?.close();
    db = undefined;
    el('.warning').textContent = memoryWarning;
    const status = document.querySelector('.storage');
    if (status) status.textContent = memoryWarning;
  }
  function openReader() {
    return new Promise<void>((resolve) => {
      let finished = false;
      const complete = () => {
        if (finished) return;
        finished = true;
        clearTimeout(timer);
        if (!persistent) storageLost();
        resolve();
      };
      const timer = setTimeout(complete, 1800);
      try {
        const req = indexedDB.open('evening-news-stories-v1-' + locale + '-' + data.run, 1);
        req.onupgradeneeded = () => req.result.createObjectStore('reader');
        req.onerror = req.onblocked = complete;
        req.onsuccess = () => {
          const connection = req.result;
          if (finished) {
            connection.close();
            return;
          }
          try {
            const tx = connection.transaction('reader', 'readonly');
            const store = tx.objectStore('reader');
            const all = store.getAllKeys();
            const values = store.getAll();
            const priorSeen: Record<string, number> = {};
            const priorFollows = new Set<number>();

            function restore(k: string, v: unknown) {
              if (/^[sa][0-9]+$/.test(k) && typeof v === 'number' && Number.isSafeInteger(v) && v > 0)
                priorSeen[k] = v;
              if (/^f[0-9]+$/.test(k) && v === true) priorFollows.add(Number(k.slice(1)));
            }
            values.onsuccess = () => {
              all.result.forEach((k, i) => restore(String(k), values.result[i]));
            };
            tx.onabort = () => {
              connection.close();
              complete();
            };
            tx.oncomplete = () => {
              if (finished) {
                connection.close();
                return;
              }
              db = connection;
              persistent = true;
              seen = priorSeen;
              priorFollows.forEach((id) => follows.add(id));
              connection.onversionchange = connection.onclose = storageLost;

              complete();
            };
          } catch {
            connection.close();
            complete();
          }
        };
      } catch {
        complete();
      }
    });
  }
  function write(update: (store: IDBObjectStore) => void, done?: () => void) {
    if (!db) return;
    try {
      const tx = db.transaction('reader', 'readwrite');
      tx.onabort = storageLost;
      tx.oncomplete = () => {
        if (persistent) done?.();
      };
      update(tx.objectStore('reader'));
    } catch {
      storageLost();
    }
  }
  function saveRead(id: string, n: number) {
    write((store) => {
      const old = store.get(id);
      old.onsuccess = () => store.put(Math.max(n, Number(old.result) || 0), id);
    });
  }
  function clearReads() {
    seen = {};
    prior = 0;
    write((store) => {
      for (const prefix of ['a', 's']) store.delete(IDBKeyRange.bound(prefix + '0', prefix + '9\uffff'));
    });
  }
  function hasHistory() {
    return cards().some((c) => seen['s' + c.id] > 0 && pub(c.events[0].id).n <= seen['s' + c.id]);
  }
  function links(c: Story) {
    const list = cards();
    return data.links.flatMap(({ left, right, reason: why }) => {
      const dest = list.find((x) => x.id === (left === c.id ? right : right === c.id ? left : -1));
      return dest ? [{ dest, why }] : [];
    });
  }
  function connectionList(c: Story) {
    const related = links(c);
    if (!related.length) return '';
    return (
      '<section class="connections" tabindex="-1"><h2>Связанные сюжеты</h2>' +
      related
        .map(({ dest, why }) =>
          btn(
            'visit' + dest.id,
            '<span class="cap">' +
              when(last(dest).d) +
              '　↗</span><b>' +
              esc(dest.t) +
              '</b><small>' +
              esc(why) +
              '</small>',
            'related',
          ),
        )
        .join('') +
      '</section>'
    );
  }
  function followButton(id: number) {
    const on = follows.has(id);
    return (
      '<button class="follow" data-go="follow" aria-pressed="' +
      on +
      '" aria-label="' +
      (on ? 'Перестать следить за сюжетом' : 'Следить за сюжетом') +
      '">' +
      (on ? '★ В подписках' : '☆ Следить') +
      '</button>'
    );
  }
  function unread(c: Story) {
    const before = seen['s' + c.id];
    return before > 0 && changeCount(c, before) > 0;
  }
  function renderScopes() {
    const list = cards();
    const chip = (s: Scope | 'today', t: string, n: number) =>
      '<button data-go="' +
      s +
      '" aria-pressed="' +
      (scope === s || (s === 'today' && archiveOnly)) +
      '">' +
      t +
      ' <span class="' +
      (s === 'updates' && n ? 'badge' : '') +
      '">' +
      n +
      '</span></button>';
    const subscriptions = list.filter((c) => follows.has(c.id));
    const changed = subscriptions.filter(unread).length;
    const dot = changed
      ? '<span class="dot" role="img" aria-label="Обновились подписки · ' + changed + '"></span>'
      : '';
    el('.personal').innerHTML =
      chip('following', dot + '★ Подписки', subscriptions.length) +
      (hasHistory()
        ? chip('updates', 'Новое', list.filter(unread).length)
        : chip('today', 'За день', list.filter((c) => changeCount(c, 0) > 0).length));
  }
  function emptyList() {
    if (query.value.trim() || category.value) return 'Совпадений нет. ' + btn('clear', 'Сбросить фильтры');
    const subs = scope === 'following';
    if (scope === 'all')
      return archiveOnly
        ? 'За этот день нет сюжетов. ' + btn('clear', 'Весь архив')
        : 'На эту дату публикаций нет. Выберите другой день.';
    return (
      '<h3>' +
      (subs ? 'За чем хотите следить?' : 'Нет новых событий') +
      '</h3><p>' +
      (subs
        ? 'Откройте сюжет и нажмите «Следить». Здесь появятся ваши подписки, доступные на выбранную дату.'
        : 'Здесь появятся новые события в уже открытых историях. Выберите более позднюю дату или вернитесь, когда появятся новые публикации.') +
      '</p>' +
      btn('mode1', 'Посмотреть все сюжеты →')
    );
  }

  function cards() {
    return data.cards;
  }
  function build() {
    if (scope === 'updates' && !hasHistory()) {
      scope = 'all';
      archiveOnly = true;
    }
    const list = cards(),
      articles = data.items.filter((a) => a.d === day.value);
    storyByPub.clear();
    for (const c of list) for (const e of c.events) storyByPub.set(e.id, c);
    const story = (s: Story): Row => ({ id: 's' + s.id, t: s.t, n: last(s).n, story: s });
    const item = (a: Pub): Row => ({ id: 'a' + a.id, t: a.t, n: a.n, item: a });
    const term = query.value.trim().toLocaleLowerCase('ru');
    const contains = (s: string) => s.toLocaleLowerCase('ru').includes(term);
    let next: Row[] = [];
    if (scope !== 'all')
      next = list.filter((c) => (scope === 'following' ? follows.has(c.id) : unread(c))).map(story);
    else if (mode === 1) next = list.filter((s) => !archiveOnly || changeCount(s, 0) > 0).map(story);
    else {
      const used = new Set<number>();
      for (const a of articles) {
        const s = storyByPub.get(a.id);
        if (mode === 0 && s && s.events.some((e) => pub(e.id).d === day.value && e.k === 'development')) {
          if (!used.has(s.id)) {
            next.push(story(s));
            used.add(s.id);
          }
        } else next.push(item(a));
      }
    }
    const groups = new Map(
      next.map((r) => [r.id, r.story ? recentEvent(r.story, (e) => categories.has(e.id))?.id : r.item?.id]),
    );
    const rubric = (r: Row) => categories.get(groups.get(r.id)!) || '';
    const options = Array.from(new Set(next.map(rubric).filter(Boolean))).sort((a, b) =>
      a.localeCompare(b, 'ru'),
    );
    const active = category.value;
    category.innerHTML =
      '<option value="">Все рубрики</option>' +
      options.map((name) => '<option>' + esc(name) + '</option>').join('');
    if (options.includes(active)) category.value = active;
    category.disabled = !options.length;
    items = next
      .filter((r) => !category.value || rubric(r) === category.value)
      .filter(
        (r) =>
          !term ||
          contains(r.t) ||
          (r.story
            ? r.story.events.some((e) => contains(e.f + ' ' + pub(e.id).t + ' ' + pub(e.id).src))
            : contains(r.item!.src + ' ' + (r.item!.brief || ''))),
      );
  }
  function changeCount(c: Story, before: number) {
    return c.events.filter(
      (e) => e.k === 'development' && (before ? pub(e.id).n > before : pub(e.id).d === day.value),
    ).length;
  }
  function renderList() {
    renderScopes();
    el('nav').innerHTML = modes
      .map((v, i) => '<button data-go="mode' + i + '" aria-pressed="' + (i === mode) + '">' + v + '</button>')
      .join('');
    query.placeholder = ['Поиск в ленте', 'Найти сюжет или событие', 'Найти статью или источник'][mode];
    const grouped = items.filter((r) => r.story).length;
    const changed = items.filter((r) => r.story && unread(r.story)).length;
    const scopeLabel =
      scope === 'updates'
        ? 'С обновлениями · ' + items.length
        : changed
          ? 'Обновились ' + changed + ' из ' + items.length
          : 'Слежу · ' + items.length;
    el('.count').innerHTML =
      scope !== 'all'
        ? '<span aria-live="polite">' + scopeLabel + '</span>' + btn('mode1', 'Все сюжеты')
        : '<span aria-live="polite">' +
          [
            'Новостей и сюжетов · ' + items.length,
            'Сюжетов · ' + items.length,
            'Публикаций · ' + items.length,
          ][mode] +
          '</span>' +
          (mode === 1
            ? btn('filter', archiveOnly ? 'Показать весь архив' : 'Только за день')
            : mode === 0
              ? hasHistory()
                ? btn('daily', 'Сюжеты дня · ' + grouped)
                : '<span>За ' + when(day.value) + '</span>'
              : '<span>По времени получения</span>');
    let prev = '';
    rows.innerHTML =
      items
        .map((r) => {
          const c = r.story,
            a = c ? last(c) : r.item!,
            before = seen[r.id] || 0;
          const count = c ? changeCount(c, before) : 0;
          let g = '';
          if (mode === 1 && prev !== a.d) {
            prev = a.d;
            g = '<div class="group">' + (a.d === day.value ? 'Обновились за день' : when(a.d)) + '</div>';
          }
          const topic = storyByPub.get(a.id);
          const star = c && follows.has(c.id) ? '<span class="star" aria-label="В подписках">★</span>' : '';
          const info = c
            ? star +
              '<span class="cap">Сюжет</span>' +
              (count ? '<span class="new">' + (before ? 'Новых · ' : 'За день · ') + count + '</span>' : '') +
              '<span class="push">' +
              c.events.length +
              ' мат.</span>'
            : esc(a.src) + (topic ? ' <span class="cap push">В сюжете</span>' : '');
          const latest = c
            ? (recentEvent(c, (e) => e.k === 'development') ?? c.events[c.events.length - 1])
            : undefined;
          const line = latest
            ? '<span class="excerpt">' +
              (latest.id !== a.id ? stamp(pub(latest.id)) + ' · ' : '') +
              esc(latest.f) +
              '</span>'
            : '';
          const image = c ? photo(storyPhoto(c), 'cover') : photo(a.id, 'thumb');
          return (
            g +
            '<button data-open="' +
            r.id +
            '" class="row ' +
            (c ? 'story ' : '') +
            (selected === r.id ? 'active ' : '') +
            (before >= a.n ? 'read' : '') +
            '"><span class="meta flex">' +
            esc(a.h) +
            ' ' +
            info +
            '</span>' +
            image +
            '<b>' +
            esc(r.t) +
            '</b>' +
            line +
            '</button>'
          );
        })
        .join('') +
      (items.length
        ? '<div class="foot meta">Конец списка · ' +
          when(day.value) +
          ' ' +
          day.value.slice(0, 4) +
          '<br>Время получения · Белград</div>'
        : '<div class="empty">' + emptyList() + '</div>');
    showPhotos(rows);
  }
  function body(c: Story) {
    const connections = links(c).length;
    const controls =
      '<div class="flex tools">' +
      followButton(c.id) +
      (connections ? btn('connections', 'Связанные · ' + connections + ' ↓') : '') +
      '</div><div class="meta storage" role="status">' +
      (persistent ? '' : 'Хранение доступно только до закрытия страницы.') +
      '</div>';
    const evs = [...c.events].reverse();
    const short = evs.filter(
      (e, i) =>
        c.keys.includes(e.id) || (e.k === 'development' && (i === 0 || (prior > 0 && pub(e.id).n > prior))),
    );
    const events = full || !short.length ? evs : short;
    const recent = evs.filter(
      (e) => e.k === 'development' && (prior ? pub(e.id).n > prior : pub(e.id).d === day.value),
    );
    const update = recent.length
      ? '<div class="cap">' +
        (prior ? 'После вашего визита' : 'Изменения за день') +
        '</div>' +
        recent.map((e) => '<p class="update">' + esc(e.f) + '</p>').join('')
      : '';
    const intro =
      '<details class="intro" data-panel="intro"' +
      (recent.length ? '' : ' open') +
      '><summary>С чего всё началось</summary><p>' +
      esc(c.intro) +
      '</p></details>';
    const tiles = events
      .map((e) => {
        const a = pub(e.id),
          isNew = e.k === 'development' && (prior ? a.n > prior : a.d === day.value);
        const label = (
          { context: 'Контекст', duplicate: 'Повтор', routine: 'Уточнение' } as Record<string, string>
        )[e.k];
        return (
          '<li class="' +
          (isNew ? 'fresh' : '') +
          '"><div class="meta">' +
          stamp(a) +
          (isNew ? ' · <span class="new">' + (prior ? 'Новое' : 'За день') + '</span>' : '') +
          (label ? ' · ' + esc(label) : '') +
          '</div><p>' +
          esc(e.f) +
          '</p><details data-panel="' +
          a.id +
          '"><summary>' +
          esc(a.src) +
          ' · Источник</summary><p><b>' +
          esc(a.t) +
          '</b></p>' +
          btn('article' + a.id, 'Открыть материал →') +
          '</details></li>'
        );
      })
      .join('');
    const sw = (f: boolean, txt: string) =>
      '<button data-go="' +
      (f ? 'full' : 'short') +
      '" aria-pressed="' +
      (f === full) +
      '">' +
      txt +
      '</button>';
    return (
      '<div class="flex eyebrow"><span class="cap">Сюжет · ' +
      c.events.length +
      ' материалов</span><small>' +
      when(pub(c.events[0].id).d) +
      ' — ' +
      when(last(c).d) +
      '</small></div><h1>' +
      esc(c.t) +
      '</h1>' +
      controls +
      photo(storyPhoto(c), 'photo') +
      update +
      '<div class="summary"><div class="cap">Положение на ' +
      when(day.value) +
      '</div><p>' +
      esc(c.status) +
      '</p></div>' +
      intro +
      '<div class="flex timelineHead"><h2>Хронология</h2>' +
      (short.length && short.length < evs.length
        ? '<div class="flex switch">' +
          sw(false, 'Кратко · ' + short.length) +
          sw(true, 'Все · ' + evs.length) +
          '</div>'
        : '') +
      '</div><ol class="timeline">' +
      tiles +
      '</ol><p class="note">Сначала новые сообщения. Даты указаны по времени получения в Белграде. Сюжет составлен автоматически и может содержать ошибки.</p>' +
      connectionList(c)
    );
  }
  function article(a: Pub) {
    const c = storyByPub.get(a.id);
    const fact = c?.events.find((e) => e.id === a.id)?.f;
    const summary = a.brief
      ? '<p class="lead">' + esc(a.brief) + '</p>'
      : fact
        ? '<div class="cap">Из хронологии сюжета</div><p class="lead">' + esc(fact) + '</p>'
        : '';
    return (
      '<div class="flex eyebrow"><span class="cap">' +
      esc(a.src) +
      '</span><small>' +
      stamp(a) +
      '</small></div><h1>' +
      esc(a.t) +
      '</h1>' +
      photo(a.id, 'photo') +
      summary +
      link(a.id, 'Открыть в Evening News', 'action') +
      (c && !history.state?.source
        ? '<button class="related" data-go="related"><span class="cap">Читать весь сюжет →</span><b>' +
          esc(c.t) +
          '</b></button>'
        : '') +
      '<p class="note">Архивная сводка. Время указано по поступлению материала.</p>'
    );
  }
  function sourceRow(id: string) {
    const key = Number(id.slice(1));
    const item = pubs.get(key);
    if (id.startsWith('a') && item && storyByPub.has(key)) return { id, t: item.t, n: item.n, item };
  }
  function current(): Row | undefined {
    if (history.state?.source) return sourceRow(selected);
    const r = items.find((x) => x.id === selected);
    if (r || scope === 'all') return r;
    const story = cards().find((c) => 's' + c.id === selected);
    if (story) return { id: selected, t: story.t, n: last(story).n, story };
  }
  function renderMain() {
    const r = current();
    main.innerHTML =
      '<div class="content">' +
      (history.state?.linked
        ? btn('back', history.state.source ? '← К хронологии' : '← Назад к материалу', 'return link')
        : btn(
            'back',
            '← ' + (scope === 'following' ? 'Подписки' : scope === 'updates' ? 'Новое' : modes[mode]),
            'mobile back link',
          )) +
      (r ? (r.story ? body(r.story) : article(r.item!)) : '<h2>Выберите материал</h2>') +
      '</div>';
    showPhotos(main);
  }
  function mark() {
    const r = current();
    if (!r) return;
    seen[r.id] = Math.max(r.n, seen[r.id] || 0);
    saveRead(r.id, seen[r.id]);
    if (scope === 'updates' || scope === 'following') {
      build();
      renderList();
      return;
    }
    renderScopes();
    const active = rows.querySelector('.active');
    active?.classList.add('read');
    active?.querySelector('.new')?.remove();
  }
  function openRow(id: string, explicit: boolean) {
    selected = id;
    prior = seen[id] || 0;
    full = false;
    document.body.classList.toggle('detail', explicit);
    renderList();
    renderMain();
    main.scrollTop = 0;
    if (explicit) {
      mark();
      main.focus({ preventScroll: true });
    }
  }
  function refresh(keep = false, preview = false) {
    const old = selected,
      show = keep && document.body.classList.contains('detail');
    build();
    const match = keep && items.find((r) => r.id === old);
    openRow(
      match ? old : mobile.matches ? '' : items[0]?.id || '',
      Boolean(match && show && (!preview || mobile.matches)),
    );
    aside.scrollTop = 0;
  }
  function back() {
    if (history.state?.inside) {
      history.back();
      return;
    }
    document.body.classList.remove('detail');
    selected = '';
    build();
    renderList();
    renderMain();
  }
  interface LocationState {
    run: number;
    day: string;
    m: number;
    q: string;
    category: string;
    a: boolean;
    offset: number;
    id: string;
    scroll: number;
    detail: boolean;
    full: boolean;
    scope: Scope;
    inside?: boolean;
    linked?: boolean;
    source?: boolean;
    prior: number;
    panels: string[];
  }
  const positions = new Map<string, LocationState>();
  function state(): LocationState {
    const panels = Array.from(
      main.querySelectorAll('details[open]'),
      (p) => (p as HTMLElement).dataset.panel!,
    );
    return {
      run: data.run,
      day: day.value,
      m: mode,
      q: query.value,
      category: category.value,
      a: archiveOnly,
      offset: aside.scrollTop,
      id: selected,
      scroll: main.scrollTop,
      detail: document.body.classList.contains('detail'),
      full,
      scope,
      prior,
      panels,
      inside: history.state?.inside,
      linked: history.state?.linked,
      source: history.state?.source,
    };
  }
  function push(linked = false, source = false) {
    history.replaceState(state(), '');
    history.pushState({ inside: true, linked, source }, '');
  }
  function remember() {
    if (history.state?.inside) history.replaceState(state(), '');
  }
  function clearTrail() {
    history.replaceState(null, '');
  }
  function restore(s: LocationState) {
    const dateChanged = day.value !== s.day;
    mode = s.m;
    query.value = s.q;
    archiveOnly = s.a;
    scope = s.scope;
    category.value = '';
    build();
    if (s.category && Array.from(category.options).some((o) => o.value === s.category)) {
      category.value = s.category;
      build();
    }
    const found = history.state?.source
      ? !!sourceRow(s.id)
      : items.some((r) => r.id === s.id) ||
        (s.detail && scope === 'updates' && cards().some((c) => 's' + c.id === s.id));
    selected = found ? s.id : mobile.matches ? '' : items[0]?.id || '';
    prior = found && !dateChanged ? s.prior : seen[selected] || 0;
    document.body.classList.toggle('detail', s.detail && found);
    full = found && s.full;
    renderList();
    renderMain();
    if (found && !dateChanged)
      for (const panel of Array.from(main.querySelectorAll<HTMLDetailsElement>('details'))) {
        panel.open = s.panels.includes(panel.dataset.panel!);
      }
    aside.scrollTop = dateChanged ? 0 : s.offset;
    main.scrollTop = found && !dateChanged ? s.scroll : 0;
  }
  window.onpopstate = (e) => {
    if (!data || layout.hidden) return;
    const s = e.state as LocationState;
    if (!s?.day || s.run !== data.run) {
      clearTrail();
      void load(new URLSearchParams(location.search).get('date') || '');
      return;
    }
    if (s.day !== day.value) {
      void load(s.day);
      return;
    }
    restore(s);
  };
  const locationKey = (m: number, group: Scope) => [day.value, m, group].join('/');
  function changeMode(i: number, group: Scope = 'all', reset = false) {
    const key = locationKey(i, group);
    if (!history.state?.linked) positions.set(locationKey(mode, scope), state());
    clearTrail();
    const saved = positions.get(key);
    if (saved && !reset) {
      restore(saved);
      return;
    }
    scope = group;
    mode = i;
    archiveOnly = false;
    query.value = '';
    category.value = '';
    refresh();
  }
  day.onchange = () => {
    const date = day.value;
    day.value = data.day;
    void load(date);
  };
  query.oninput = () => {
    clearTrail();
    refresh();
  };
  category.onchange = () => {
    clearTrail();
    refresh();
  };
  function openSource(id: number) {
    if (!current()?.story?.events.some((event) => event.id === id)) return;
    push(true, true);
    openRow('a' + id, true);
    remember();
  }
  function visit(id: number) {
    if (!cards().some((c) => c.id === id)) return;
    push(true);
    scope = 'all';
    mode = 1;
    archiveOnly = false;
    query.value = '';
    category.value = '';
    build();
    openRow('s' + id, true);
    if (!mobile.matches)
      aside.scrollTop = Math.max(0, el('.active').offsetTop - el('.toolbar').offsetHeight - 90);
    remember();
  }
  function toggleFollow(b: HTMLButtonElement) {
    const c = current()?.story;
    if (!c) return;
    const on = follows.has(c.id);
    if (on) follows.delete(c.id);
    else follows.add(c.id);
    write(
      (store) => {
        if (on) store.delete('f' + c.id);
        else store.put(true, 'f' + c.id);
      },
      () => {
        const feedback = document.querySelector('.storage');
        if (feedback && selected === 's' + c.id && follows.has(c.id) !== on)
          feedback.textContent = on ? 'Подписка отменена' : 'Сохранено в этом браузере';
      },
    );
    mark();
    if (scope === 'following' && on && !mobile.matches) {
      refresh();
      return;
    }
    renderList();
    b.outerHTML = followButton(c.id);
    el('.follow').focus({ preventScroll: true });
    el('.storage').textContent = persistent ? 'Сохраняем…' : memoryWarning;
  }
  document.addEventListener('click', (e) => {
    const b = (e.target as HTMLElement).closest('button');
    if (!b) return;
    const id = b.dataset.open,
      g = b.dataset.go;
    if (id) {
      if (mobile.matches) push();
      else clearTrail();
      openRow(id, true);
      remember();
      return;
    }
    if (!g) return;
    if (g.startsWith('mode')) changeMode(Number(g.slice(-1)));
    else if (g === 'back') back();
    else if (g === 'following' || g === 'updates') changeMode(1, g === scope ? 'all' : g);
    else if (g === 'follow') toggleFollow(b);
    else if (g === 'connections') {
      mark();
      el('.connections').focus();
      el('.connections').scrollIntoView({ block: 'start' });
    } else if (g.startsWith('visit')) visit(Number(g.slice(5)));
    else if (g.startsWith('article')) openSource(Number(g.slice(7)));
    else if (g === 'retry') void load(pendingDate);
    else if (g === 'latest') void load('');
    else if (g === 'theme') {
      const dark = document.documentElement.classList.toggle('night');
      try {
        localStorage.setItem('theme', dark ? 'dark' : 'light');
      } catch {}
    } else if (g === 'info') dialog.showModal();
    else if (g === 'close') dialog.close();
    else if (g === 'reset') {
      positions.clear();
      clearReads();
      dialog.close();
      if (scope === 'updates') changeMode(1);
      else {
        build();
        renderList();
        renderMain();
      }
    } else if (g === 'filter') {
      clearTrail();
      archiveOnly = !archiveOnly;
      refresh();
    } else if (g === 'daily' || g === 'today') {
      clearTrail();
      scope = 'all';
      mode = 1;
      archiveOnly = g === 'daily' || !archiveOnly;
      query.value = '';
      refresh();
    } else if (g === 'clear') {
      clearTrail();
      query.value = '';
      category.value = '';
      archiveOnly = false;
      refresh();
    } else if (g === 'full' || g === 'short') {
      full = g === 'full';
      mark();
      renderMain();
      el('[data-go=' + g + ']').focus({ preventScroll: true });
    } else if (g === 'related') {
      const c = storyByPub.get(Number(selected.slice(1)));
      if (c) visit(c.id);
    }
  });
  main.addEventListener('click', (e) => {
    if ((e.target as HTMLElement).closest('summary')) mark();
  });
  mobile.onchange = () => {
    if (!layout.hidden && !mobile.matches && !selected) refresh();
  };

  function displayFailure(missing: boolean) {
    const sr = locale === 'sr-Latn';
    const headline = sr
      ? 'Priče trenutno nisu dostupne'
      : missing
        ? 'Нет доступного выпуска'
        : 'Не удалось загрузить сюжеты';
    const feed = sr ? 'Otvori vesti' : 'Перейти к новостям';
    const action =
      locale !== 'ru'
        ? ''
        : pendingDate && missing
          ? btn('latest', 'Последний выпуск')
          : btn('retry', 'Попробовать ещё раз');
    notice.innerHTML =
      '<h1>' +
      headline +
      '</h1><p>' +
      action +
      '<a href="' +
      (sr ? '/sr/' : '/') +
      '">' +
      feed +
      '</a></p>';
  }
  let pendingDate = '';
  async function load(date: string) {
    pendingDate = date;
    resetButton.disabled = true;
    day.disabled = true;
    layout.hidden = true;
    notice.hidden = false;
    notice.textContent = 'Загрузка сюжетов…';
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), 15000);
    try {
      if (locale !== 'ru' || (date && !isDate(date))) {
        displayFailure(true);
        return;
      }
      const url = new URL('/api/public/stories', location.origin);
      url.searchParams.set('locale', locale);
      if (date) url.searchParams.set('date', date);
      const response = await fetch(url, { cache: 'no-store', signal: controller.signal });
      if (!response.ok) {
        displayFailure(response.status === 404);
        return;
      }
      const issue: Edition = await response.json();
      checkEdition(issue, date);
      const sameRun = issue.run === data?.run;
      data = issue;
      data.items.sort((a, b) => b.n - a.n);
      pubs.clear();
      categories.clear();
      photos.clear();
      for (const a of data.items) {
        pubs.set(a.id, a);
        if (a.category) categories.set(a.id, a.category === 'Other' ? 'Другое' : a.category);
        if (a.photo)
          try {
            const photoURL = new URL(a.photo);
            if (photoURL.protocol === 'https:' && !photoURL.username && !photoURL.password)
              photos.set(a.id, photoURL.href);
          } catch {}
      }
      data.cards.sort((a, b) => last(b).n - last(a).n);
      day.replaceChildren(
        ...Array.from(new Set(data.days))
          .sort()
          .reverse()
          .map((d) => new Option(selectorLabel.format(new Date(d + 'T12:00:00')), d)),
      );
      day.value = data.day;
      day.hidden = false;
      if (!sameRun) {
        db?.close();
        db = undefined;
        persistent = false;
        el('.warning').textContent = '';
        seen = {};
        follows.clear();
        positions.clear();
        scope = 'all';
        archiveOnly = false;
        await openReader();
      }
      const address = new URL(location.href);
      if (date) address.searchParams.set('date', date);
      else address.searchParams.delete('date');
      history.replaceState(null, '', address);
      layout.hidden = false;
      notice.hidden = true;
      refresh(sameRun, true);
      resetButton.disabled = false;
    } catch {
      layout.hidden = true;
      notice.hidden = false;
      displayFailure(false);
    } finally {
      clearTimeout(timer);
      day.disabled = false;
    }
  }
  let theme: string | null = null;
  try {
    theme = localStorage.getItem('theme');
  } catch {}
  document.documentElement.classList.toggle(
    'night',
    theme === 'dark' || (!theme && matchMedia('(prefers-color-scheme: dark)').matches),
  );
  if (locale === 'sr-Latn') {
    document.documentElement.lang = 'sr-Latn';
    document.title = 'Priče · Evening News';
    el<HTMLAnchorElement>('.brand').href = '/sr/';
    el('.mast .cap').textContent = 'Priče';
    el('.mast .wide').textContent = 'Vreme u Beogradu';
    el('[data-go=info]').hidden = true;
    el('[data-go=theme]').setAttribute('aria-label', 'Promeni temu');
  }
  void load(params.get('date') || '');
})();
