(() => {
  const message = document.querySelector('#message');
  const say = (text, tone = '') => { message.textContent = text; message.className = 'notice' + (tone ? ' ' + tone : ''); };
  function retryRead(container, retry) {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = 'Повторить';
    button.addEventListener('click', () => {
      button.disabled = true;
      void retry();
    });
    container.replaceChildren('Не удалось загрузить данные. ', button);
  }
  const headers = {'Content-Type':'application/json', 'X-CSRF-Token':'1'};
  const login = document.querySelector('#login-form');
  if (login) {
    login.addEventListener('submit', async event => {
      event.preventDefault(); const data = new FormData(login);
      const encoded = btoa(String.fromCharCode(...new TextEncoder().encode(`${data.get('username')}:${data.get('password')}`)));
      try { const res = await fetch('/auth/login', {method:'POST', headers:{Authorization:`Basic ${encoded}`, 'X-CSRF-Token':'1'}}); login.elements.password.value = ''; if (!res.ok) throw Error('Не удалось войти. Проверьте имя и пароль.'); location.assign(window.localizedURL('/setup')); } catch (err) { say(window.presentError(err), 'error'); }
    }); return;
  }
  const claim = document.querySelector('#claim'), wizard = document.querySelector('#wizard');
  const stages = ['storage','ai','telegram','sources','categories','schedule','finish'];
  const labels = ['Подключение','Обработка AI','Публикация','Источники','Категории','Расписание','Готовность'];
  let progress, index = 0, moving = false;
  async function request(url, options = {}) {const response = await fetch(url, options); if (!response.ok) {if (response.status === 409) { const error = Error('Данные изменились. Состояние обновлено; повторите действие.'); error.status = 409; throw error; } throw Error(`Не удалось сохранить или загрузить данные (${response.status}).`);} return response.json();}
  async function start() {
    say('Загрузка…');
    try {
      const status = await request('/api/v1/setup/status');
      if (!status.admin_configured) {
        say('');
        claim.hidden = false;
        return;
      }
      progress = await request('/api/v1/installation/progress');
      index = Math.max(0, stages.indexOf(progress.step));
      wizard.hidden = false;
      await render();
    } catch {
      retryRead(message, start);
    }
  }
  document.querySelector('#claim-form').addEventListener('submit',async event=>{event.preventDefault();const form=event.currentTarget;const data=new FormData(form);try{await request('/api/v1/setup/claim',{method:'POST',headers,body:JSON.stringify({token:data.get('token'),username:data.get('username'),password:data.get('password')})});form.reset();claim.hidden=true;await start();}catch(err){form.elements.token.value='';form.elements.password.value='';say(window.presentError(err), 'error');}});
  async function render(){
    say(''); const content=document.querySelector('#content'); const navigation=document.querySelector('#steps');navigation.replaceChildren();const list=document.createElement('ol');
    labels.forEach((label,step)=>{const item=document.createElement('li'),button=document.createElement('button'),number=document.createElement('span'),text=document.createElement('span');button.type='button';button.className='step-link';button.setAttribute('aria-label',label);if(step===index)button.setAttribute('aria-current','step');number.className='step-number';number.textContent=step+1;text.className='step-label';text.textContent=label;button.append(number,text);button.addEventListener('click',()=>move(step));item.appendChild(button);list.appendChild(item);});navigation.appendChild(list);document.querySelector('#step-count').textContent=`Шаг ${index+1} из ${stages.length}`; document.querySelector('#previous').disabled=index===0;document.querySelector('#next').textContent=index===stages.length-1?'Завершить':'Далее →';
    const html=[
      '<h2>Можно начинать</h2><p>Установка готова. Осталось выбрать обработку новостей, добавить источники и настроить расписание.</p>',
      '<h2>Обработка новостей</h2><p>Выберите провайдера для саммари и категорий. Сначала сохраните API-ключ, затем выберите модели.</p><div id="credential"></div><div id="models" class="form-section"></div>',
      '<h2>Дайджест в Telegram</h2><p>Подключите бота и укажите канал для выпусков. Этот шаг можно пропустить и вернуться к нему позже.</p><div id="credential"></div><div id="telegram-settings" class="form-section"></div>',
      '<h2>Источники</h2><p>Добавьте источники новостей.</p><a href="/admin/sources">Открыть источники</a>',
      '<h2>Категории</h2><p>Настройте категории.</p><a href="/admin/categories">Открыть категории</a>',
      '<h2>Расписание</h2><p>Проверьте расписания перед включением автоматического запуска.</p><a href="/admin/schedule">Открыть расписание →</a>',
      '<h2>Проверка настройки</h2><div id="readiness" role="status">Загрузка...</div><p>Вы можете вернуться к настройкам в любое время.</p><a href="/admin">Открыть панель</a>'
    ];content.innerHTML=html[index];if(index===1||index===2) await credentialForm(index===1?'gemini':'telegram'); if(index===1) await modelsForm(); if(index===2) await telegramForm(); if(index===6) await readiness();
  }
  async function credentialForm(initial){const box=document.querySelector('#credential');box.innerHTML=`${index===1?'<label>Провайдер ключа<select id="provider"><option value="gemini">Gemini</option><option value="openai">OpenAI</option></select></label>':'<h3>Бот Telegram</h3><input id="provider" type="hidden" value="telegram">'}<p id="presence"></p><form id="credential-form"><label>${index===1?'API-ключ':'Токен бота'}<input id="secret" type="password" autocomplete="off" placeholder="${index===1?'Вставьте API-ключ провайдера':'Вставьте токен от BotFather'}" required><span class="field-hint">${index===1?'Ключ будет сохранён в зашифрованном виде.':'Создайте бота через @BotFather и скопируйте его токен.'}</span></label><button type="submit">Сохранить ${index===1?'ключ':'токен'}</button></form><button id="delete" class="button-delete" type="button" hidden>Удалить сохранённый ключ</button>`;const select=box.querySelector('#provider'), secret=box.querySelector('#secret'), presence=box.querySelector('#presence'); let meta;
    async function load(){
      const save = box.querySelector('button[type="submit"]');
      const remove = box.querySelector('#delete');
      const provider = select.value;
      save.disabled = true;
      remove.hidden = true;
      presence.textContent = 'Загрузка…';
      try {
        const data = await request(`/api/v1/credentials/${provider}`);
        if (select.value !== provider) return;
        meta = data;
        presence.textContent = meta.configured ? 'Ключ сохранён · подключение не проверено' : 'Пока не подключён';
        box.dataset.configured = String(meta.configured);
        remove.hidden = !meta.configured;
        save.disabled = false;
      } catch {
        if (select.value !== provider) return;
        meta = null;
        retryRead(presence, load);
      }
    }
    select.addEventListener('change',()=>{secret.value='';load();});box.querySelector('#credential-form').addEventListener('submit',async event=>{event.preventDefault();const value=secret.value;secret.value='';try{meta=await request(`/api/v1/credentials/${select.value}`,{method:'PUT',headers,body:JSON.stringify({expected_revision:meta.revision,value})});await load();say('Ключ сохранён. Проверить подключение можно отдельно.', 'success');}catch(err){if(err.status===409) await load();say(window.presentError(err), 'error');}});box.querySelector('#delete').addEventListener('click',async()=>{if(!confirm('Удалить сохранённый ключ?'))return;try{await request(`/api/v1/credentials/${select.value}`,{method:'DELETE',headers,body:JSON.stringify({expected_revision:meta.revision})});await load();say('Ключ удалён.', 'success');}catch(err){if(err.status===409) await load();say(window.presentError(err), 'error');}});await load();
  }
  async function telegramForm(){
    const box=document.querySelector('#telegram-settings');box.innerHTML='<h3>Куда отправлять новости</h3><form><div class="field-grid"><label>Канал дайджеста<input name="chat_id" autocomplete="off" placeholder="@channel или ID"><span class="field-hint">Добавьте бота в администраторы канала.</span></label><label>Канал уведомлений<input name="service_chat_id" autocomplete="off" placeholder="Необязательно"><span class="field-hint">Если пусто, используем канал дайджеста.</span></label></div><button>Сохранить каналы</button></form><p role="status" aria-live="polite"></p>';const form=box.querySelector('form'), status=box.querySelector('p');let settings;
    async function load(){try{settings=await request('/api/v1/configuration/telegram');form.elements.chat_id.value=settings.chat_id;form.elements.service_chat_id.value=settings.service_chat_id;window.acceptForm(form);status.textContent='';return true;}catch {settings=null;retryRead(status,load);return false;}}
    form.addEventListener('submit',async event=>{event.preventDefault();if(!settings)return;try{settings=await request('/api/v1/configuration/telegram',{method:'PUT',headers,body:JSON.stringify({expected_revision:settings.revision,chat_id:form.elements.chat_id.value.trim(),service_chat_id:form.elements.service_chat_id.value.trim()})});window.acceptForm(form);status.textContent='Каналы сохранены.';}catch(err){if(err.status===409 && !await load())return;status.textContent=window.presentError(err);}});await load();
  }
  async function readiness(){
    const box=document.querySelector('#readiness');try{const [ready,sources,categories,schedule]=await Promise.all([request('/api/v1/configuration/readiness'),request('/api/v1/sources'),request('/api/v1/categories/'),request('/api/v1/schedule/settings')]);box.replaceChildren();const list=document.createElement('ul');const lines=[ready.ai_configured?'AI: настроен':'AI: настройте провайдера и ключ', ready.telegram_configured?'Telegram: настроен':'Telegram: не настроен (необязательно)',`Источников: ${sources.sources.length}`,`Категорий: ${categories.categories.length}`,`Расписаний включено: ${schedule.settings.filter(s=>s.enabled).length}`];for(const text of lines){const li=document.createElement('li');li.textContent=text;list.appendChild(li);}box.appendChild(list);}catch {retryRead(box,readiness);}
  }
  async function modelsForm() {
    const box=document.querySelector('#models'); box.innerHTML='<h3>Провайдер и модели</h3><form id="models-form"><label>Активный провайдер<select name="provider"><option value="gemini">Gemini</option><option value="openai">OpenAI</option></select></label><details class="model-options"><summary>Модели для обработки</summary><div id="model-fields"></div></details><button>Сохранить выбор</button></form><p id="model-status" role="status"></p>';
    const form=box.querySelector('form'), fields=box.querySelector('#model-fields'), status=box.querySelector('#model-status'); let settings;
    for(const provider of ['gemini','openai']) { const heading=document.createElement('h4');heading.textContent=provider==='gemini'?'Gemini':'OpenAI';fields.appendChild(heading);for(const [purpose,label] of [['article','Статьи'],['digest','Дайджест'],['text','Текст']]) {const container=document.createElement('label');container.textContent=label;const input=document.createElement('input');input.name=provider+'_'+purpose;input.maxLength=128;container.appendChild(input);fields.appendChild(container);} }
    async function load(){try{settings=await request('/api/v1/ai/settings');form.elements.provider.value=settings.active_provider;for(const provider of ['gemini','openai']) for(const purpose of ['article','digest','text']) form.elements[provider+'_'+purpose].value=settings.profiles[provider].models[purpose];window.acceptForm(form);status.textContent=settings.configured[settings.active_provider]?'Ключ активного провайдера настроен':'Ключ активного провайдера не настроен';return true;}catch {settings=null;retryRead(status,load);return false;}}
    form.addEventListener('submit',async event=>{event.preventDefault();if(!settings)return;const profiles={};for(const provider of ['gemini','openai']) {const models={};for(const purpose of ['article','digest','text'])models[purpose]=form.elements[provider+'_'+purpose].value.trim();profiles[provider]={models};}try{await request('/api/v1/ai/settings',{method:'PUT',headers,body:JSON.stringify({expected_revision:settings.revision,active_provider:form.elements.provider.value,profiles,reset_to_env:false})});if(await load())status.textContent='Модели сохранены.';}catch(err){if(err.status===409 && !await load())return;status.textContent=window.presentError(err);}});await load();
  }
  async function move(next){if(moving)return;moving=true;try{progress=await request('/api/v1/installation/progress',{method:'PUT',headers,body:JSON.stringify({step:stages[next],completed:next===stages.length-1&&index===next,expected_revision:progress.revision})});index=next;if(progress.completed){location.assign(window.localizedURL('/admin'));return;}await render();}catch(err){if(err.status===409){try{progress=await request('/api/v1/installation/progress');index=Math.max(0,stages.indexOf(progress.step));await render();}catch(_){}}say(window.presentError(err), 'error');}finally{moving=false;}}
  document.querySelector('#previous').onclick=()=>move(Math.max(0,index-1));document.querySelector('#next').onclick=()=>move(Math.min(stages.length-1,index+1));start();
})();
