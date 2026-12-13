(() => {
  interface TopicArticle {
    title?: string;
    summary?: string;
    fact?: string;
    reason?: string;
    novelty?: string;
    url?: string;
  }
  interface Topic { id: string; title: string; context: string; state: string; opened_at?: string; last_material_at?: string; quieted_at?: string }
  interface TopicEvent extends TopicArticle { kind: string; event_at?: string; available_at?: string }
  interface TopicData {
    topics: Topic[];
    events: TopicEvent[];
    decisions: TopicArticle[];
    checkpoint?: { covered_through?: string; scan_article_id: number; replay_in_progress_at?: string };
    index?: { scanned_articles: number; completed_at?: string };
  }

  const locale = document.documentElement.lang === 'sr-Latn' ? 'sr-Latn' : 'ru';
  const sr = locale === 'sr-Latn';
  const eventLabels: Record<string, string> = sr
    ? { opened: 'Otvaranje', updated: 'Ažuriranje', quieted: 'Zatišje', returned: 'Povratak' }
    : { opened: 'Открытие', updated: 'Обновление', quieted: 'Затишье', returned: 'Возвращение' };
  const states: Record<string, string> = sr
    ? { active: 'Aktivna', dormant: 'U zatišju', candidate: 'Kandidat', review: 'Za proveru' }
    : { active: 'Активный', dormant: 'Затихший', candidate: 'Кандидат', review: 'На проверке' };
  const reasons: Record<string, [string, string]> = {
    unresolved_referent: ['Неясно, к чему относится сообщение', 'Nije jasno na šta se vest odnosi'],
    match_uncertain: ['Связь на проверке', 'Veza je na proveri'],
    novelty_uncertain: ['Новизна на проверке', 'Novina je na proveri'],
    material_update: ['Значимое обновление', 'Značajno ažuriranje'],
    repeat: ['Повтор', 'Ponavljanje'],
    context: ['Контекст', 'Kontekst'],
    one_material: ['Подтверждённое событие', 'Potvrđen događaj'],
    multiple_materials: ['Несколько фактов', 'Više činjenica'],
    quiet_window_elapsed: ['Семь суток без значимого обновления', 'Sedam dana bez značajnog ažuriranja'],
    new_material_update: ['Новый подтверждённый факт', 'Nova potvrđena činjenica']
  };

  function byId<T extends HTMLElement = HTMLElement>(id: string): T {
    const element = document.getElementById(id);
    if (!element) throw new Error(`Missing topics element: ${id}`);
    return element as T;
  }

  const list = byId('topics-list');
  const detail = byId('topics-detail');
  const status = byId('topics-status');
  const filter = byId<HTMLSelectElement>('topics-state');
  const query = byId<HTMLInputElement>('topics-query');
  const prev = byId<HTMLButtonElement>('topics-prev');
  const next = byId<HTMLButtonElement>('topics-next');
  const pageSize = 25;
  const loading = sr ? 'Učitavanje…' : 'Загрузка…';
  let offset = 0;
  let listRequest: AbortController | undefined;
  let detailRequest: AbortController | undefined;

  function node<K extends keyof HTMLElementTagNameMap>(tag: K, text = '', className = ''): HTMLElementTagNameMap[K] {
    const element = document.createElement(tag);
    element.textContent = text;
    element.className = className;
    return element;
  }

  const date = (value?: string) => value ? new Date(value).toLocaleString(locale) : '—';

  function article(target: HTMLElement, item: TopicArticle) {
    const box = node('div', '', 'topics-entry');
    if (item.title) box.append(node('strong', item.title));
    if (item.summary) box.append(node('p', item.summary));
    if (item.fact) box.append(node('p', `${sr ? 'Činjenica' : 'Факт'}: ${item.fact}`));
    const reason = reasons[item.reason || item.novelty || ''];
    if (reason) box.append(node('p', reason[sr ? 1 : 0], 'topics-meta'));
    try {
      const url = new URL(item.url || '');
      if (!url.username && !url.password && (url.protocol === 'https:' || url.protocol === 'http:')) {
        const link = node('a', sr ? 'Original' : 'Оригинал');
        link.href = url.href;
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
        box.append(link);
      }
    } catch (_) { /* Invalid source links are omitted. */ }
    target.append(box);
  }

  function coverage(data: TopicData): string {
    const { checkpoint, index } = data;
    if (checkpoint) {
      const lag = checkpoint.covered_through
        ? `${Math.max(0, Math.round((Date.now() - new Date(checkpoint.covered_through).getTime()) / 60000))} ${sr ? 'min' : 'мин'}`
        : (sr ? 'nepoznato' : 'неизвестна');
      const replay = checkpoint.replay_in_progress_at ? (sr ? ' · ponovna obrada' : ' · повторная обработка') : '';
      return sr
        ? `Pokriveno do ${date(checkpoint.covered_through)} · poslednji prilog ${checkpoint.scan_article_id} · kašnjenje ${lag}${replay}`
        : `Покрытие до ${date(checkpoint.covered_through)} · последний материал ${checkpoint.scan_article_id} · задержка ${lag}${replay}`;
    }
    if (index) {
      return sr
        ? `Članaka u indeksu — ${index.scanned_articles} · ${index.completed_at ? 'učitavanje završeno' : 'učitavanje je u toku'}`
        : `Статей в индексе — ${index.scanned_articles} · ${index.completed_at ? 'загрузка завершена' : 'загрузка идёт'}`;
    }
    return sr ? 'Pilot još nije pokrenut.' : 'Пилот ещё не запущен.';
  }

  async function get(params: URLSearchParams, signal: AbortSignal): Promise<TopicData> {
    const response = await fetch('/api/v1/topics?' + params, { credentials: 'same-origin', signal });
    if (!response.ok) throw new Error(`Topics request failed (HTTP ${response.status})`);
    return response.json();
  }

  async function load() {
    listRequest?.abort();
    detailRequest?.abort();
    const request = new AbortController();
    listRequest = request;
    const state = filter.value;
    status.textContent = loading;
    list.replaceChildren();
    list.setAttribute('aria-busy', 'true');
    detail.replaceChildren(node('p', sr ? 'Izaberite temu.' : 'Выберите сюжет.', 'topics-empty'));
    detail.removeAttribute('aria-busy');
    prev.disabled = true;
    next.disabled = true;
    try {
      const params = new URLSearchParams({ state, q: query.value, limit: String(pageSize), offset: String(offset) });
      const data = await get(params, request.signal);
      if (request.signal.aborted) return;
      status.textContent = coverage(data);
      if (state === 'review') {
        for (const item of data.decisions) article(list, item);
      } else {
        for (const item of data.topics) {
          const button = node('button', '', 'topic-row');
          button.type = 'button';
          button.setAttribute('aria-pressed', 'false');
          button.append(node('strong', item.title || (sr ? 'Bez naslova' : 'Без названия'), 'topic-row-title'));
          button.append(node('span', states[item.state] || item.state, 'topic-state'));
          if (item.context) button.append(node('span', item.context, 'topic-row-context'));
          button.addEventListener('click', () => show(item.id, button));
          list.append(button);
        }
      }
      const count = state === 'review' ? data.decisions.length : data.topics.length;
      if (count === 0) list.append(node('p', sr ? 'Nema rezultata.' : 'Ничего не найдено.', 'topics-empty'));
      next.disabled = count < pageSize;
    } catch (_) {
      if (request.signal.aborted) return;
      status.textContent = sr ? 'Učitavanje tema nije uspelo. Pokušajte ponovo.' : 'Не удалось загрузить сюжеты. Попробуйте ещё раз.';
    } finally {
      if (!request.signal.aborted) {
        prev.disabled = offset === 0;
        list.removeAttribute('aria-busy');
      }
    }
  }

  async function show(id: string, button: HTMLButtonElement) {
    detailRequest?.abort();
    const request = new AbortController();
    detailRequest = request;
    list.querySelector('.topic-row[aria-pressed="true"]')?.setAttribute('aria-pressed', 'false');
    button.setAttribute('aria-pressed', 'true');
    detail.setAttribute('aria-busy', 'true');
    detail.replaceChildren(node('p', loading, 'topics-empty'));
    try {
      const data = await get(new URLSearchParams({ id, limit: '100' }), request.signal);
      if (request.signal.aborted) return;
      const topic = data.topics[0];
      if (!topic) {
        detail.replaceChildren(node('p', sr ? 'Tema nije pronađena.' : 'Сюжет не найден.', 'topics-empty'));
        return;
      }
      const heading = node('h2', topic.title);
      const dates = sr
        ? `otvorena ${date(topic.opened_at)} · poslednji događaj ${date(topic.last_material_at)} · zatišje ${date(topic.quieted_at)}`
        : `открыт ${date(topic.opened_at)} · последнее событие ${date(topic.last_material_at)} · затих ${date(topic.quieted_at)}`;
      detail.replaceChildren(heading, node('p', topic.context),
        node('p', `${states[topic.state] || topic.state} · ${dates}`, 'topics-meta'),
        node('h3', sr ? 'Hronologija' : 'Хронология'));
      if (!data.events.length) detail.append(node('p', sr ? 'Još nema događaja.' : 'Событий пока нет.', 'topics-empty'));
      for (const event of data.events) {
        const entry = node('div');
        entry.append(node('h4', `${date(event.event_at || event.available_at)} · ${eventLabels[event.kind] || event.kind}`, 'topics-event-date'));
        article(entry, event);
        detail.append(entry);
      }
      const more = node('details');
      more.append(node('summary', sr ? 'Prilozi i odluke' : 'Материалы и решения'));
      for (const item of data.decisions) article(more, item);
      detail.append(more);
      if (matchMedia('(max-width: 700px)').matches && document.activeElement === button) {
        heading.tabIndex = -1;
        heading.focus({ preventScroll: true });
        detail.scrollIntoView({ block: 'start' });
      }
    } catch (_) {
      if (!request.signal.aborted) {
        detail.replaceChildren(node('p', sr ? 'Učitavanje hronologije nije uspelo.' : 'Не удалось загрузить историю.', 'topics-empty'));
      }
    } finally {
      if (!request.signal.aborted) detail.removeAttribute('aria-busy');
    }
  }

  byId('topics-filter').addEventListener('submit', event => { event.preventDefault(); offset = 0; void load(); });
  prev.addEventListener('click', () => { offset = Math.max(0, offset - pageSize); void load(); });
  next.addEventListener('click', () => { offset += pageSize; void load(); });

  interface PilotEvent {
    id: number;
    at: string;
    title: string;
    fact: string;
    kind: string;
    confidence?: string;
    protected: boolean;
    superseded_by?: number;
  }
  interface Edition {
    at: string;
    title: string;
    intro: string;
    status: string;
    keys: number[] | null;
    members?: number[];
    issues: { name: string; text: string; source: number }[] | null;
    reason?: string;
  }
  interface Story {
    id: number;
    title: string;
    state: string;
    reason?: string;
    merged_into?: number;
    events: PilotEvent[] | null;
    versions: Edition[] | null;
  }
  interface Pilot {
    state: string;
    started_at?: string;
    ends_at?: string;
    through?: string;
    reason?: string;
    processed: number;
    calls: number;
    cost_usd: number;
    limit_usd: number;
    topics: Story[] | null;
  }

  const tr = (ru: string, latin: string) => sr ? latin : ru;
  const pilotState: Record<string, string> = {
    off: tr('Пилот выключен', 'Pilot je isključen'),
    running: tr('Сбор идёт', 'Prikupljanje je u toku'),
    stopped: tr('Сбор остановлен', 'Prikupljanje je zaustavljeno'),
    paused: tr('Сбор приостановлен', 'Prikupljanje je pauzirano'),
    finished: tr('Сбор завершён', 'Prikupljanje je završeno'),
  };
  const storyState = { ...states, merged: tr('Объединён', 'Spojena') } as Record<string, string>;
  const kindLabels: Record<string, string> = {
    development: tr('Новое событие', 'Novi događaj'),
    context: tr('Контекст', 'Kontekst'),
    routine: tr('Обзор', 'Pregled'),
    duplicate: tr('Повтор', 'Ponavljanje'),
    repeat: tr('Повтор', 'Ponavljanje'),
  };
  const pilotList = byId('pilot-list');
  const pilotDetail = byId('pilot-detail');
  const pilotQuery = byId<HTMLInputElement>('pilot-query');
  const pilotFilter = byId<HTMLSelectElement>('pilot-state');
  const pilotPrev = byId<HTMLButtonElement>('pilot-prev');
  const pilotNext = byId<HTMLButtonElement>('pilot-next');
  const pilotRefresh = byId<HTMLButtonElement>('pilot-refresh');
  const pilotStatus = byId('pilot-status');
  const stats = byId('pilot-stats');
  const timeFormat = new Intl.DateTimeFormat(locale, {
    year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
    timeZone: 'Europe/Belgrade',
  });
  const instant = (t?: string) => t && !t.startsWith('0001-') ? Date.parse(t) : NaN;
  const moment = (t?: string) => Number.isFinite(instant(t)) ? timeFormat.format(instant(t)) : '—';
  let stories: Story[] = [];
  let pilotOffset = 0;
  let selectedStory: number | undefined;

  function metrics(data: Pilot) {
    const cutoff = Math.min(instant(data.ends_at), Date.now());
    const lag = Math.max(0, Math.round((cutoff - instant(data.through)) / 60000));
    const money = (amount: number) => Number.isFinite(amount) ? '$' + amount.toFixed(4) : '—';
    const indicators = [
      [tr('Начало · Белград', 'Početak · Beograd'), moment(data.started_at)],
      [tr('Окончание · Белград', 'Kraj · Beograd'), moment(data.ends_at)],
      [tr('Граница последней выборки', 'Granica poslednjeg upita'), moment(data.through)],
      [tr('Возраст выборки', 'Starost upita'), Number.isFinite(lag) ? lag + tr(' мин', ' min') : '—'],
      [tr('Статьи / вызовы AI', 'Članci / AI pozivi'), (data.processed || 0) + ' / ' + (data.calls || 0)],
      [tr('Расходы / лимит', 'Trošak / limit'), money(data.cost_usd) + ' / ' + money(data.limit_usd)],
    ];
    stats.replaceChildren();
    for (const [label, value] of indicators) {
      const pair = node('div');
      pair.append(node('dt', label), node('dd', value));
      stats.append(pair);
    }
    pilotStatus.textContent = [pilotState[data.state] || data.state, data.reason].filter(Boolean).join(' · ');
  }

  function source(id: number) {
    const link = node('a', '№ ' + id);
    if (Number.isSafeInteger(id) && id > 0) {
      link.href = '/article/' + id + '?locale=ru';
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
    }
    return link;
  }

  function renderStory(story: Story, focus: boolean) {
    const events = story.events || [];
    const versions = story.versions || [];
    const heading = node('h2', story.title || '#' + story.id);
    const meta = node('p', [storyState[story.state], '#' + story.id, story.state !== 'active' && story.reason].filter(Boolean).join(' · '), 'topics-meta');
    pilotDetail.replaceChildren(heading, meta);
    if (story.merged_into) {
      const jump = node('button', tr('Перейти к сюжету', 'Pređi na temu') + ' #' + story.merged_into, 'btn btn--secondary');
      jump.type = 'button';
      jump.addEventListener('click', () => {
        pilotQuery.value = pilotFilter.value = '';
        selectedStory = story.merged_into;
        pilotOffset = Math.floor(Math.max(0, stories.findIndex(t => t.id === selectedStory)) / pageSize) * pageSize;
        renderPage(true);
      });
      pilotDetail.append(jump);
    }
    const select = node('select', '', 'admin-input');
    if (versions.length) {
      const label = node('label', tr('Редакция · Белград', 'Izdanje · Beograd'), 'pilot-edition');
      versions.forEach((v, i) => select.prepend(new Option('№ ' + (i + 1) + ' · ' + moment(v.at), String(i))));
      select.value = String(versions.length - 1);
      label.append(select);
      pilotDetail.append(label);
    }
    const content = node('div');
    pilotDetail.append(content);
    const renderEdition = () => {
      const edition = versions[Number(select.value)];
      heading.textContent = edition?.title || story.title || '#' + story.id;
      content.replaceChildren();
      if (edition) {
        const statusBox = node('div', '', 'pilot-latest');
        statusBox.append(node('strong', tr('На момент обновления', 'U trenutku ažuriranja')), node('p', edition.status));
        for (const issue of edition.issues || []) {
          const row = node('div', '', 'topics-entry');
          row.append(node('strong', issue.name), node('p', issue.text));
          if (issue.source) {
            const when = events.find(e => e.id === issue.source)?.at;
            const evidence = node('p', moment(when) + ' · ', 'topics-meta');
            evidence.append(source(issue.source));
            row.append(evidence);
          }
          statusBox.append(row);
        }
        content.append(node('p', edition.intro), statusBox);
        if (edition.reason) content.append(node('p', edition.reason, 'topics-meta'));
      } else {
        content.append(node('p', tr('Редакций пока нет.', 'Još nema izdanja.'), 'topics-empty'));
      }
      const keys = new Set(edition?.keys || []);
      const latest = edition === versions[versions.length - 1];
      const members = new Set(edition?.members || []);
      const timeline = latest ? events : events.filter(e => members.size ? members.has(e.id) : instant(e.at) <= instant(edition.at));
      const present = new Set(timeline.map(e => e.id));
      const main = timeline.filter(e => keys.has(e.id));
      const feed = node('div');
      const showEvents = (items: PilotEvent[]) => {
        feed.replaceChildren();
        if (!items.length) feed.append(node('p', tr('Событий пока нет.', 'Još nema događaja.'), 'topics-empty'));
        for (const item of items) {
          const entry = node('div', '', 'topics-entry');
          const evidence = node('p', moment(item.at) + ' · ', 'topics-meta');
          evidence.append(source(item.id));
          if (kindLabels[item.kind]) evidence.append(' · ' + kindLabels[item.kind]);
          if (item.confidence === 'uncertain') evidence.append(tr(' · Требует проверки', ' · Potrebna provera'));
          if (edition && instant(item.at) > instant(edition.at)) {
            evidence.append(tr(' · После редакции', ' · Posle izdanja'));
          }
          if (item.superseded_by && present.has(item.superseded_by)) {
            evidence.append(tr(' · Уточнено в ', ' · Ažurirano u '), source(item.superseded_by));
          } else if (item.protected) {
            evidence.append(tr(' · Защищённый факт', ' · Zaštićena činjenica'));
          }
          entry.append(evidence, node('strong', item.title), node('p', item.fact));
          feed.append(entry);
        }
      };
      const controls = node('div', '', 'pilot-views');
      const brief = node('button', tr('Главное', 'Najvažnije') + ' · ' + main.length);
      const all = node('button', tr('Все события', 'Svi događaji') + ' · ' + timeline.length);
      const choose = (full: boolean) => {
        brief.setAttribute('aria-pressed', String(!full));
        all.setAttribute('aria-pressed', String(full));
        showEvents(full ? timeline : main);
      };
      brief.type = all.type = 'button';
      brief.disabled = !main.length;
      brief.addEventListener('click', () => choose(false));
      all.addEventListener('click', () => choose(true));
      controls.append(brief, all);
      content.append(controls, feed);
      choose(!main.length);
    };
    select.addEventListener('change', renderEdition);
    renderEdition();
    if (focus && matchMedia('(max-width: 800px)').matches) {
      heading.tabIndex = -1;
      heading.focus({ preventScroll: true });
      pilotDetail.scrollIntoView({ block: 'start' });
    }
  }

  function renderPage(focus = false) {
    const q = pilotQuery.value.trim().toLocaleLowerCase(locale);
    const matches = stories.filter(story => (!pilotFilter.value || story.state === pilotFilter.value)
      && (!q || [story.title, '#' + story.id, ...(story.events || []).map(e => e.title + ' ' + e.fact)]
        .some(text => text?.toLocaleLowerCase(locale).includes(q))));
    if (pilotOffset >= matches.length) pilotOffset = 0;
    const page = matches.slice(pilotOffset, pilotOffset + pageSize);
    const current = page.find(item => item.id === selectedStory) || page[0];
    selectedStory = current?.id;
    pilotPrev.disabled = pilotOffset === 0;
    pilotNext.disabled = pilotOffset + pageSize >= matches.length;
    byId('pilot-count').textContent = page.length
      ? (pilotOffset + 1) + '–' + (pilotOffset + page.length) + tr(' из ', ' od ') + matches.length : '';
    pilotList.replaceChildren();
    pilotDetail.replaceChildren();
    if (!current) {
      pilotList.append(node('p', stories.length ? tr('Ничего не найдено.', 'Nema rezultata.')
        : tr('В пилоте пока нет сюжетов.', 'Još nema tema u pilotu.'), 'topics-empty'));
      return;
    }
    for (const story of page) {
      const button = node('button', '', 'topic-row');
      button.type = 'button';
      button.setAttribute('aria-pressed', String(story === current));
      const events = story.events || [];
      button.append(node('strong', story.title || '#' + story.id, 'topic-row-title'),
        node('span', storyState[story.state] || story.state, 'topic-state'),
        node('span', moment(events[events.length - 1]?.at) + ' · ' + tr('События', 'Događaji') + ' ' + events.length, 'topics-meta'));
      button.addEventListener('click', () => {
        selectedStory = story.id;
        pilotList.querySelector('[aria-pressed=true]')?.setAttribute('aria-pressed', 'false');
        button.setAttribute('aria-pressed', 'true');
        renderStory(story, true);
      });
      pilotList.append(button);
    }
    renderStory(current, focus);
  }

  let pilotRequest: AbortController | undefined;
  async function loadPilot() {
    pilotRequest?.abort();
    const request = new AbortController();
    pilotRequest = request;
    pilotRefresh.disabled = true;
    pilotStatus.textContent = loading;
    pilotList.setAttribute('aria-busy', 'true');
    try {
      const response = await fetch('/api/v1/topics/pilot', { credentials: 'same-origin', cache: 'no-store', signal: request.signal });
      if (!response.ok) throw new Error('Pilot unavailable');
      const data: Pilot = await response.json();
      if (request.signal.aborted) return;
      const priority: Record<string, number> = { active: 0, review: 1, candidate: 2, merged: 3 };
      const updated = (story: Story) => {
        const events = story.events || [];
        return instant(events[events.length - 1]?.at) || 0;
      };
      stories = (data.topics || []).sort((a, b) =>
        priority[a.state] - priority[b.state] || updated(b) - updated(a));
      metrics(data);
      renderPage();
    } catch (_) {
      if (request.signal.aborted) return;
      pilotStatus.textContent = tr('Не удалось обновить данные пилота. Попробуйте ещё раз.', 'Ažuriranje podataka nije uspelo. Pokušajte ponovo.');
    } finally {
      if (!request.signal.aborted) {
        pilotRefresh.disabled = false;
        pilotList.removeAttribute('aria-busy');
      }
    }
  }

  function resetPage() { pilotOffset = 0; renderPage(); }
  byId('pilot-filter').addEventListener('submit', e => { e.preventDefault(); resetPage(); });
  pilotFilter.addEventListener('change', resetPage);
  pilotPrev.addEventListener('click', () => { pilotOffset = Math.max(0, pilotOffset - pageSize); renderPage(); });
  pilotNext.addEventListener('click', () => { pilotOffset += pageSize; renderPage(); });
  pilotRefresh.addEventListener('click', () => void loadPilot());

  function openMode() {
    const pilot = location.hash === '#pilot';
    byId('topics-current').hidden = pilot;
    byId('topics-pilot').hidden = !pilot;
    byId('topic-mode-current').setAttribute('aria-current', pilot ? 'false' : 'location');
    byId('topic-mode-pilot').setAttribute('aria-current', pilot ? 'location' : 'false');
    if (pilot) {
      listRequest?.abort();
      detailRequest?.abort();
      void loadPilot();
    } else {
      pilotRequest?.abort();
      void load();
    }
  }
  window.addEventListener('hashchange', openMode);
  openMode();
})();
