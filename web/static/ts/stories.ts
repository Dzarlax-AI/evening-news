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
    // Stable across editions; equals id when the story was never re-keyed.
    key: number;
    // Older keys that now lead to this story.
    aliases?: number[];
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
    // key= opens a story by its permanent key (or an older alias) across editions.
    const keyParam = Number(params.get('key'));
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
    function forget(k:string){
      try{localStorage.removeItem('en.v2.'+k)}catch{}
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
    if(!home && Number.isSafeInteger(keyParam)&&keyParam>0)request.set('key',String(keyParam));
    else if(!home && Number.isSafeInteger(id)&&id>0)request.set('story_id',String(id));
    if(byDay)request.set('date',date);
    else if(home || !(request.has('story_id')||request.has('key'))){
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
      missing=res.status===404&&(request.has('story_id')||request.has('key'));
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
        // A photo that fails to load leaves a text-only tile, as for a story without one.
        img.onerror=()=>{const media=img.parentElement;media?.parentElement?.classList.add('no-media');media?.remove()};
        return img;
      }
      // One story tile, shared by the feed strip and the catalog grid.
      function tile(c:Story,cls:string){
        const a=anchor('',storyURL(c.id),'story-tile '+cls);
        // Stories without a photo are shown as text only; no made-up cover.
        const photo=photoOf(c);
        const media=photo?node('div','','story-tile-media'):null;
        if(media&&photo)media.append(image(photo));else a.classList.add('no-media');
        const body=node('div','','story-tile-body');
        // The story's neutral name leads; the latest publication sits under it in small type.
        // Until the server has named a story, its name is the first publication's title.
        const latest=c.status||c.events[c.events.length-1]?.f;
        body.append(node('span',tr('Сюжет','Priča')+' · '+publications(c.events.length),'story-kicker'),node('h3',c.t,'story-tile-title'));
        if(latest&&latest!==c.t)body.append(node('p',latest,'story-tile-fact'));
        const when=updated(c);
        if(when)body.append(node('span',when,'story-tile-time'));
        if(media)a.append(media);
        a.append(body);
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
              if(done){more.remove();removeEventListener('scroll',onScroll);removeEventListener('resize',onScroll);grows?.disconnect()}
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
          // The feed grows after the first check and the window can change height,
          // so both re-run the same check as a scroll.
          const feedList=el('#news-list');
          const grows=!done&&feedList&&'ResizeObserver' in window?new ResizeObserver(onScroll):null;
          if(!done){
            addEventListener('scroll',onScroll,{passive:true});
            addEventListener('resize',onScroll,{passive:true});
            wide.addEventListener('change',onScroll);
            if(grows&&feedList)grows.observe(feedList);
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
      // Follows are keyed by the story's stable key, not the per-edition id; other languages get their own list.
      const followsKey=(latin?'sr-Latn.':'')+'follows.v3';
      // The pre-v3 list was keyed by per-run ids, which equal the keys of the current edition, so it is carried over once.
      const legacyKey=(latin?'sr-Latn.':'')+'follows.'+ed.run;
      function readFollows(k:string):Record<string,string>|null{
        const raw=storage(k);
        if(raw===null)return null;
        try{const saved=JSON.parse(raw);if(saved&&typeof saved==='object'&&!Array.isArray(saved))return saved}catch{}
        return {};
      }
      let follows:Record<string,string>=readFollows(followsKey)??{};
      if(storage(followsKey)===null){
        const legacy=readFollows(legacyKey);
        // Show the carried-over list even if this browser refuses to save it; the old entry stays until a save succeeds.
        if(legacy){follows=legacy;if(persist(followsKey,JSON.stringify(legacy)))forget(legacyKey)}
      }
      // A card from an older server has no key; its id stands in.
      const keyOf=(c:Story)=>c.key??c.id;
      // Followed under its key, or under an older key that now leads to it. An alias entry is moved to the key.
      function followed(c:Story){
        const k=keyOf(c);
        if(typeof follows[k]==='string')return true;
        const a=(c.aliases??[]).find(x=>typeof follows[x]==='string');
        if(a===undefined)return false;
        follows[k]=follows[a];delete follows[a];
        persist(followsKey,JSON.stringify(follows));
        return true;
      }
      function subscription(c:Story){
        const box=node('div','','story-follow');
        const action=button('',()=>{
          if(followed(c)){
            delete follows[keyOf(c)];
            for(const x of c.aliases??[])delete follows[x];
          }else follows[keyOf(c)]=c.t;
          const ok=persist(followsKey,JSON.stringify(follows));refresh();
          status.textContent=ok?tr('Сохранено в этом браузере','Sačuvano u ovom pregledaču'):tr('Только до закрытия страницы','Samo do zatvaranja stranice')
        },'story-btn');
        const status=node('small','','story-status');status.setAttribute('role','status');
        function refresh(){
          const on=followed(c);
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
      // Section switcher shared by every page of the reader.
      const view=(request.has('story_id')||request.has('key'))?'story':params.has('following')?'following':'all';
      const bar=node('div','','story-bar');
      const tabs=node('nav','','story-tabs');tabs.setAttribute('aria-label',label);
      for(const [name,href,on] of [[tr('Все сюжеты','Sve priče'),url,view==='all'],[following,url+'&following=1',view==='following']] as [string,string,boolean][]){
        const a=anchor(name,href);if(on)a.setAttribute('aria-current','page');tabs.append(a);
      }
      bar.append(tabs);
      // A single story only needs the way back; the section switcher belongs to the lists.
      const parts:HTMLElement[]=view==='story'?[]:[bar];
      if(view==='story'){
        // Followed stories link by key, which can differ from the per-edition id.
        const c=request.has('key')?ed.cards.find(x=>(x.key??x.id)===keyParam||(x.aliases??[]).includes(keyParam)):ed.cards.find(x=>x.id===id);if(!c){missing=true;throw Error()}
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
          for(const [i,title] of saved){const li=node('li');li.append(anchor(title,url+'&key='+i+daySuffix));ul.append(li)}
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
})();
