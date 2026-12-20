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

  const {el: node, button: action} = window.NewsAggregator;

  function detailError(panel: HTMLElement, retry: () => void) {
    window.NewsAggregator.loadError(panel, retry);
    panel.querySelector('button')?.focus({preventScroll: true});
    panel.scrollIntoView({block: 'nearest'});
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
    detail.replaceChildren(node('p', sr ? 'Izaberite priču.' : 'Выберите сюжет.', 'topics-empty'));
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
      window.NewsAggregator.loadError(status, load);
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
        detail.replaceChildren(node('p', sr ? 'Priča nije pronađena.' : 'Сюжет не найден.', 'topics-empty'));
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
        detailError(detail, () => show(id, button));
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
    approximate?: boolean;
  }
  interface LibraryLink {
    article_id: number;
    parent: number;
    related: number;
    reason: string;
    event_date?: string;
    evidence?: string;
    revived: boolean;
    confirmed: boolean;
    anchors: string[] | null;
    can_detach: boolean;
    can_confirm: boolean;
  }
  interface Edition {
    recorded_at?: string;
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
    links?: LibraryLink[] | null;
    aliases?: string[] | null;
    revision?: number;
    revived?: boolean;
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
    confirmed_usd?: number;
    reserved_usd?: number;
    cost_usd: number;
    limit_usd: number;
    topics: Story[] | null;
  }

  type StoryLink = Pick<Story, 'id' | 'title' | 'merged_into'>;
  interface Archive extends Pilot {
    group: Group;
    counts: Record<Group, number>;
    offset: number;
    total: number;
    approximate: number;
    links: StoryLink[] | null;
  }

  interface Library extends Archive {
    current_run: boolean;
    run_id: number;
  }

  const tr = (ru: string, latin: string) => sr ? latin : ru;
  const pilotState: Record<string, string> = {
    off: tr('Пилот выключен', 'Pilot je isključen'),
    running: tr('Сбор идёт', 'Prikupljanje je u toku'),
    stopped: tr('Сбор остановлен', 'Prikupljanje je zaustavljeno'),
    paused: tr('Сбор приостановлен', 'Prikupljanje je pauzirano'),
    finished: tr('Сбор завершён', 'Prikupljanje je završeno'),
  };
  const archiveState: Record<string, string> = {
    off: tr('Архив ещё не запущен', 'Obrada arhive nije pokrenuta'),
    running: tr('Архив обрабатывается', 'Obrada arhive je u toku'),
    stopped: tr('Обработка архива остановлена', 'Obrada arhive je zaustavljena'),
    paused: tr('Обработка архива приостановлена', 'Obrada arhive je pauzirana'),
    finished: tr('Архив обработан', 'Arhiva je obrađena'),
  };
  const libraryState: Record<string, string> = {
    off: tr('Библиотека ещё не собрана', 'Biblioteka još nije formirana'),
    running: tr('Сборка библиотеки', 'Formiranje biblioteke'),
    stopped: tr('Сборка библиотеки остановлена', 'Formiranje biblioteke je zaustavljeno'),
    paused: tr('Сборка библиотеки приостановлена', 'Formiranje biblioteke je pauzirano'),
    finished: tr('Библиотека собрана', 'Biblioteka je formirana'),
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
  const groups = byId('pilot-groups');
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
  let archiveMode = false;
  let libraryMode = false;
  let library: Library | undefined;
  let libraryID: number | undefined;
  let libraryFilters = new URLSearchParams();
  const asOf = byId<HTMLInputElement>('library-date');
  const activityFrom = byId<HTMLInputElement>('library-from');
  const activityTo = byId<HTMLInputElement>('library-to');
  const libraryNote = byId('library-note');
  const revived = tr('Возобновился', 'Ponovo aktivna');
  const libraryAPI = '/api/v1/topics/library';
  let linkedStories: StoryLink[] = [];
  let stories: Story[] = [];
  let pilotOffset = 0;
  let selectedStory: number | undefined;

  function metrics(data: Pilot | Archive) {
    const archive = 'counts' in data ? data : undefined;
    const cutoff = Math.min(instant(data.ends_at), Date.now());
    const lag = Math.max(0, Math.round((cutoff - instant(data.through)) / 60000));
    const money = window.NewsAggregator.formatUSD;
    const indicators = [
      [tr('Начало · Белград', 'Početak · Beograd'), moment(data.started_at)],
      [tr('Окончание · Белград', 'Kraj · Beograd'), moment(data.ends_at)],
      [libraryMode ? tr('Обработано до', 'Obrađeno do') : archive ? tr('Архив обработан до', 'Arhiva obrađena do') : tr('Граница последней выборки', 'Granica poslednjeg upita'), moment(data.through)],
      archive ? [libraryMode ? tr('Всего статей', 'Ukupno članaka') : tr('Всего в архиве', 'Ukupno u arhivi'), String(archive.total)] :
        [tr('Возраст выборки', 'Starost upita'), Number.isFinite(lag) ? lag + tr(' мин', ' min') : '—'],
      [tr('Статьи / вызовы AI', 'Članci / AI pozivi'), (data.processed || 0) + ' / ' + (data.calls || 0)],
      [libraryMode ? tr('С резервом / лимит', 'Sa rezervom / limit') : tr('Расходы / лимит', 'Trošak / limit'), money(data.cost_usd) + ' / ' + money(data.limit_usd)],
    ];
    if (libraryMode && data.confirmed_usd !== undefined && data.reserved_usd !== undefined) {
      indicators.push([tr('Подтверждено', 'Potvrđeno'), money(data.confirmed_usd)],
        [tr('В резерве', 'Rezervisano'), money(data.reserved_usd)]);
    }
    stats.replaceChildren();
    for (const [label, value] of indicators) {
      const pair = node('div');
      pair.append(node('dt', label), node('dd', value));
      stats.append(pair);
    }
    if (archive) {
      const bar = byId<HTMLProgressElement>('archive-bar');
      bar.max = Math.max(1, archive.total);
      bar.value = archive.processed;
      byId('archive-progress').hidden = !archive.total;
      byId('archive-timing').textContent = archive.approximate
        ? tr('Для части статей время готовности заменено временем загрузки. Приблизительных отметок — ',
          'Za deo članaka vreme preuzimanja zamenjuje vreme obrade. Približne oznake — ') + archive.approximate
        : tr('Время указано по Белграду.', 'Vreme je prikazano po Beogradu.');
      const states = libraryMode ? libraryState : archiveState;
      pilotStatus.textContent = [states[archive.state] || archive.state, archive.total &&
        (archive.processed + ' / ' + archive.total), archive.total && (money(archive.cost_usd) + ' / ' + money(archive.limit_usd)),
        archive.reason].filter(Boolean).join(' · ');
    } else {
      pilotStatus.textContent = [pilotState[data.state] || data.state, data.reason].filter(Boolean).join(' · ');
    }
  }

  const groupLabels = {
    ready: tr('Сюжеты', 'Priče'),
    revived: tr('Возобновившиеся', 'Ponovo aktivne'),
    forming: tr('Формируются', 'U nastajanju'),
    review: tr('На проверке', 'Za proveru'),
    single: tr('Отдельные сообщения', 'Pojedinačne vesti'),
    merged: tr('Объединённые', 'Spojene'),
  };
  type Group = keyof typeof groupLabels;
  const groupOrder = Object.keys(groupLabels) as Group[];
  let chosenGroup: Group | undefined;
  let searchText = '';
  const noEdition = tr('Без редакции', 'Bez izdanja');
  const latestOf = (story: Story) => story.versions?.[story.versions.length - 1];
  function groupOf(story: Story): Group {
    if (story.merged_into || story.state === 'merged') return 'merged';
    if (story.state === 'review') return 'review';
    if (latestOf(story)) return 'ready';
    return (story.events?.length || 0) > 1 ? 'forming' : 'single';
  }

  function preview(story: Story) {
    const facts = (story.events || []).filter(e => !e.superseded_by && e.fact && e.kind !== 'duplicate');
    const headline = story.events?.find(e => e.title)?.title || story.title;
    return facts[facts.length - 1]?.fact || (headline
      ? tr('Источник · ', 'Izvor · ') + headline
      : tr('Материал № ', 'Vest br. ') + story.id);
  }

  function jumpTo(id: number) {
    if (libraryMode) {
      location.hash = libraryHref(id);
      return;
    }
    if (archiveMode) {
      void loadArchive({ id });
      return;
    }
    const target = stories.find(t => t.id === id);
    if (!target) return;
    searchText = pilotQuery.value = '';
    chosenGroup = groupOf(target);
    selectedStory = id;
    const index = stories.filter(t => groupOf(t) === chosenGroup).indexOf(target);
    pilotOffset = Math.floor(index / pageSize) * pageSize;
    renderPage(true);
  }

  function linkStory(story: Story | StoryLink) {
    const title = 'versions' in story ? latestOf(story)?.title || preview(story) : story.title;
    const button = node('button', title || '#' + story.id, 'btn btn--secondary');
    button.type = 'button';
    button.addEventListener('click', () => jumpTo(story.id));
    return button;
  }

  function source(item: Pick<PilotEvent, 'id' | 'title'>) {
    const details = node('details', '', 'pilot-source');
    const link = node('a', item.title || '№ ' + item.id);
    link.href = '/article/' + item.id + '?locale=ru';
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    details.append(node('summary', tr('Источник', 'Izvor')), link);
    return details;
  }

  function showEvents(parent: HTMLElement, items: PilotEvent[], present: Map<number, PilotEvent>) {
    const feed = node('ol', '', 'pilot-timeline');
    for (const item of items) {
      const entry = node('li');
      const stamp = node('time', moment(item.at), 'topics-meta');
      stamp.dateTime = item.at;
      const meta = node('div', '', 'topics-meta');
      if (libraryMode) {
        meta.append(tr('Получено ', 'Primljeno '));
        if (item.approximate) meta.append(tr('примерно ', 'približno '));
      }
      meta.append(stamp);
      if (kindLabels[item.kind] && item.kind !== 'development') meta.append(' · ' + kindLabels[item.kind]);
      if (item.confidence === 'uncertain') meta.append(tr(' · Требует проверки', ' · Potrebna provera'));
      const correction = item.superseded_by && present.get(item.superseded_by);
      if (correction) {
        meta.append(tr(' · Уточнено ', ' · Ažurirano ') + moment(correction.at));
        entry.classList.add('pilot-corrected');
      } else if (item.protected) {
        meta.append(tr(' · Защищённый факт', ' · Zaštićena činjenica'));
      }
      entry.append(meta, node('p', item.fact || tr('Факт требует проверки', 'Činjenicu treba proveriti')), source(item));
      if (correction) {
        const evidence = source(correction);
        evidence.querySelector('summary')!.textContent = tr('Источник уточнения', 'Izvor ispravke');
        entry.append(evidence);
      }
      feed.append(entry);
    }
    parent.replaceChildren(feed);
  }

  function renderEvidence(content: HTMLElement, story: Story, events: Map<number, PilotEvent>, data: Library) {
    const evidence = node('details', '', 'pilot-branches');
    evidence.open = story.state === 'review' || story.revived === true;
    evidence.append(node('summary', tr('Почему связаны материалы', 'Zašto su vesti povezane') + ' · ' + story.links!.length));
    for (const link of story.links!) {
      const item = events.get(link.article_id);
      const row = node('div', '', 'topics-entry');
      row.append(node('strong', item?.title || '№ ' + link.article_id));
      if (link.revived) row.append(node('span', revived, 'topic-state'));
      if (link.event_date) row.append(node('div', tr('Дата события · ', 'Datum događaja · ') + displayDay(link.event_date), 'topics-meta'));
      row.append(node('p', link.reason), source(item || { id: link.article_id, title: '' }));
      if (link.evidence) row.append(node('blockquote', link.evidence));
      if (link.anchors?.length) row.append(node('div', link.anchors.join(' · '), 'topics-meta'));
      if (link.parent) {
        const previous = source(events.get(link.parent) || { id: link.parent, title: '' });
        previous.querySelector('summary')!.textContent = tr('Связанный материал', 'Povezana vest');
        row.append(previous);
      }
      if (link.related) {
        const target = linkedStories.find(s => s.id === link.related);
        row.append(node('div', tr('Связанный сюжет', 'Povezana priča')), linkStory(target || { id: link.related, title: '' }));
      }
      if (link.confirmed) row.append(node('div', tr('Связь подтверждена', 'Veza je potvrđena'), 'topics-meta'));
      if (data.state === 'finished' && data.current_run && !libraryFilters.has('as_of') && story.revision && (link.can_confirm || link.can_detach)) {
        const actions = node('div', '', 'library-actions');
        const result = node('div');
        result.setAttribute('role', 'status');
        const addAction = (action: 'detach' | 'confirm', text: string) => {
          const button = node('button', text, 'btn btn--secondary');
          button.type = 'button';
          button.addEventListener('click', async () => {
            if (reviewPending || library !== data || !await window.NewsAggregator.confirmAction(text + '?') || library !== data) return;
            reviewPending = true;
            actions.querySelectorAll('button').forEach(b => b.disabled = true);
            result.textContent = loading;
            try {
              const response = await fetch(libraryAPI + '/' + story.id + '/review', {
                method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ run_id: data.run_id, revision: story.revision, article_id: link.article_id, action }),
              });
              if (response.status === 409) {
                result.textContent = tr('Связь изменилась или действие недоступно. Обновите данные.', 'Veza je promenjena ili radnja nije dostupna. Osvežite podatke.');
                return;
              }
              if (!response.ok || !(await response.json()).ok) throw new Error('Review not confirmed');
              if (library === data) {
                await loadLibrary({ q: searchText, group: chosenGroup, offset: pilotOffset });
                if (libraryMode && library) pilotStatus.append(' · ' + tr('Решение сохранено', 'Odluka je sačuvana'));
              }
            } catch {
              result.textContent = tr('Результат неизвестен. Обновите данные перед повтором.', 'Ishod je nepoznat. Osvežite podatke pre novog pokušaja.');
            } finally {
              reviewPending = false;
            }
          });
          actions.append(button);
        };
        if (link.can_confirm) addAction('confirm', tr('Подтвердить связь', 'Potvrdi vezu'));
        if (link.can_detach) addAction('detach', link.parent ? tr('Отделить материал', 'Odvoji vest') : tr('Убрать связь', 'Ukloni vezu'));
        row.append(actions, result);
      }
      evidence.append(row);
    }
    content.append(evidence);
  }

  let reviewPending = false;
  function renderStory(story: Story, focus: boolean) {
    const events = story.events || [];
    const versions = story.versions || [];
    const heading = node('h2');
    pilotDetail.replaceChildren(heading);
    if (story.state === 'review' || story.merged_into) {
      pilotDetail.append(node('p', [storyState[story.state], story.reason].filter(Boolean).join(' · '), 'pilot-warning'));
    }
    const related = archiveMode ? linkedStories : stories;
    if (library) {
      const link = node('a', tr('Постоянная ссылка', 'Stalna veza') + ' · № ' + story.id);
      link.href = libraryHref(story.id);
      pilotDetail.append(link);
      if (story.revived) pilotDetail.append(node('span', revived, 'topic-state'));
      if (story.aliases?.length) {
        const names = node('details', '', 'pilot-source');
        names.append(node('summary', tr('Другие названия', 'Drugi nazivi')), node('p', story.aliases.join(' · ')));
        pilotDetail.append(names);
      }
    }
    const target = related.find(t => t.id === story.merged_into);
    if (target) pilotDetail.append(node('p', tr('Основной сюжет', 'Glavna priča')), linkStory(target));
    const select = node('select', '', 'admin-input');
    const label = node('label', tr('Редакция · Белград', 'Izdanje · Beograd'), 'pilot-edition');
    versions.forEach((v, i) => select.prepend(new Option('№ ' + (i + 1) + ' · ' + moment(v.at), String(i))));
    select.value = String(versions.length - 1);
    label.append(select);
    const content = node('div');
    pilotDetail.append(content);
    const renderEdition = () => {
      const edition = versions[Number(select.value)];
      const latest = edition === latestOf(story);
      heading.textContent = edition?.title || (library && story.title) || noEdition;
      content.replaceChildren();
      const members = new Set(edition?.members || []);
      const included = (e: PilotEvent) => !edition || (members.size ? members.has(e.id) : instant(e.at) <= instant(edition.at));
      const timeline = events.filter(included);
      const later = latest && edition ? events.filter(e => !included(e)) : [];
      const present = new Map((latest ? events : timeline).map(e => [e.id, e]));
      if (edition) {
        const status = node('div', '', 'pilot-latest');
        status.append(node('strong', !archiveMode && latest && groupOf(story) === 'ready' && !later.length ? tr('Сейчас', 'Sada') :
          tr('На момент редакции', 'U trenutku izdanja')), node('p', edition.status));
        content.append(node('p', edition.intro, 'pilot-intro'), status);
        if (edition.issues?.length) {
          content.append(node('h3', tr('Вопросы по сюжету', 'Pitanja o priči')));
          for (const issue of edition.issues) {
            const row = node('div', '', 'topics-entry');
            row.append(node('strong', issue.name), node('p', issue.text));
            const evidence = timeline.find(e => e.id === issue.source);
            if (Number.isSafeInteger(issue.source) && issue.source > 0) {
              row.append(source(evidence || { id: issue.source, title: '' }));
            }
            content.append(row);
          }
        }
        content.append(label);
        if (libraryMode && edition.recorded_at) {
          content.append(node('div', tr('Редакция создана ', 'Izdanje napravljeno ') + moment(edition.recorded_at), 'topics-meta'));
        }
        if (edition.reason) {
          const note = node('details', '', 'pilot-source');
          note.append(node('summary', tr('Решение редактора', 'Odluka urednika')), node('p', edition.reason));
          content.append(note);
        }
      } else {
        content.append(node('p', tr('Предварительные факты. Общего вывода пока нет.', 'Preliminarne činjenice. Još nema zajedničkog zaključka.')));
      }
      if (later.length) {
        const updates = node('div');
        showEvents(updates, later, present);
        content.append(node('h3', tr('После редакции', 'Posle izdanja')), updates);
      }
      content.append(node('h3', tr('Как развивались события', 'Tok događaja')));
      const keys = new Set(edition?.keys || []);
      const main = timeline.filter(e => keys.has(e.id));
      const feed = node('div');
      if (main.length) {
        const controls = node('div', '', 'pilot-views');
        const brief = node('button', tr('Главное', 'Najvažnije') + ' · ' + main.length);
        const all = node('button', tr('Все события', 'Svi događaji') + ' · ' + timeline.length);
        const choose = (full: boolean) => {
          brief.setAttribute('aria-pressed', String(!full));
          all.setAttribute('aria-pressed', String(full));
          showEvents(feed, full ? timeline : main, present);
        };
        brief.type = all.type = 'button';
        brief.addEventListener('click', () => choose(false));
        all.addEventListener('click', () => choose(true));
        controls.append(brief, all);
        content.append(controls);
        choose(false);
      } else showEvents(feed, timeline, present);
      content.append(feed);
      if (latest && library && story.links?.length) renderEvidence(content, story, present, library);
      const branches = related.filter(t => t.merged_into === story.id);
      if (latest && branches.length) {
        const links = node('details', '', 'pilot-branches');
        links.append(node('summary', tr('Объединённые ветки', 'Spojene grane') + ' · ' + branches.length), ...branches.map(linkStory));
        content.append(links);
      }
    };
    select.addEventListener('change', () => { renderEdition(); select.focus({ preventScroll: true }); });
    renderEdition();
    if (focus && (libraryID || matchMedia('(max-width: 800px)').matches)) {
      heading.tabIndex = -1;
      heading.focus({ preventScroll: true });
      pilotDetail.scrollIntoView({ block: 'start' });
    }
  }

  function renderPage(focus = false) {
    const filtered = stories.filter(story => !searchText || [story.title, '#' + story.id,
      ...(story.events || []).map(e => e.title + ' ' + e.fact),
      ...(story.versions || []).map(v => v.title + ' ' + v.intro + ' ' + v.status)]
      .some(text => text?.toLocaleLowerCase(locale).includes(searchText)));
    const buckets = new Map(groupOrder.map(g => [g, filtered.filter(t => groupOf(t) === g)]));
    const automatic = searchText ? groupOrder : (['ready', 'forming'] as Group[]);
    const group = chosenGroup || automatic.find(g => buckets.get(g)?.length) || 'ready';
    const matches = buckets.get(group) || [];
    if (pilotOffset >= matches.length) pilotOffset = 0;
    renderGroup(group, g => buckets.get(g)?.length || 0, matches.slice(pilotOffset, pilotOffset + pageSize), focus);
  }

  function renderGroup(group: Group, count: (g: Group) => number, page: Story[], focus: boolean) {
    groups.replaceChildren();
    for (const g of groupOrder) {
      if (!libraryMode && g === 'revived') continue;
      const button = node('button', groupLabels[g] + ' · ' + count(g));
      button.type = 'button';
      button.setAttribute('aria-pressed', String(group === g));
      button.addEventListener('click', () => {
        if (archiveMode) {
          void loadArchive({ group: g, q: searchText, offset: 0 }, true);
          return;
        }
        chosenGroup = g;
        resetPage();
        groups.querySelector<HTMLButtonElement>('[aria-pressed=true]')?.focus();
      });
      groups.append(button);
    }
    const total = count(group);
    const current = page.find(item => item.id === selectedStory) || page[0];
    selectedStory = current?.id;
    pilotPrev.disabled = pilotOffset === 0;
    pilotNext.disabled = pilotOffset + pageSize >= total;
    byId('pilot-pagination').hidden = total <= pageSize;
    byId('pilot-count').textContent = page.length
      ? (pilotOffset + 1) + '–' + (pilotOffset + page.length) + tr(' из ', ' od ') + total : '';
    pilotList.replaceChildren();
    pilotDetail.replaceChildren();
    if (!current) {
      pilotList.append(node('p', searchText ? tr('Ничего не найдено.', 'Nema rezultata.')
        : tr('В этой группе пока нет материалов.', 'U ovoj grupi još nema sadržaja.'), 'topics-empty'));
      return;
    }
    for (const story of page) {
      const button = node('button', '', 'topic-row');
      button.type = 'button';
      button.setAttribute('aria-pressed', String(story === current));
      const events = story.events || [];
      const edition = latestOf(story);
      const start = moment(events[0]?.at).replace(/,?\s+\d{2}:\d{2}$/, '');
      const end = moment(events[events.length - 1]?.at);
      const dates = end.startsWith(start) ? end : start + ' – ' + end;
      button.append(node('strong', edition?.title || preview(story), 'topic-row-title'));
      if (edition) {
        button.append(node('span', edition.status, 'topic-row-context'));
        if (events.some(e => edition.members?.length ? !edition.members.includes(e.id) : instant(e.at) > instant(edition.at))) {
          button.append(node('span', tr('Есть обновления после редакции', 'Ima novosti posle izdanja'), 'topic-state'));
        }
      }
      if (story.revived) button.append(node('span', revived, 'topic-state'));
      if (story.state === 'review') button.append(node('span', storyState.review, 'topic-state'));
      const count = edition ? tr('Ключевых событий ', 'Ključnih događaja ') + (edition.keys || []).length
        : noEdition + tr(' · Материалов ', ' · Vesti ') + events.length;
      button.append(node('span', dates + ' · ' + count, 'topics-meta'));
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
  async function readPage<T extends Pilot>(url: string, render: (data: T) => void) {
    pilotRequest?.abort();
    const request = new AbortController();
    pilotRequest = request;
    pilotRefresh.disabled = true;
    pilotStatus.textContent = loading;
    pilotList.setAttribute('aria-busy', 'true');
    try {
      const response = await fetch(url, { credentials: 'same-origin', cache: 'no-store', signal: request.signal });
      if (!request.signal.aborted && libraryMode && response.status === 404) {
        pilotStatus.textContent = tr('Сюжет не найден на выбранную дату.', 'Priča nije pronađena za izabrani datum.');
        return;
      }
      if (!response.ok) throw new Error('Stories unavailable');
      const data: T = await response.json();
      if (!request.signal.aborted) render(data);
    } catch (_) {
      if (request.signal.aborted) return;
      pilotStatus.textContent = libraryMode
        ? tr('Не удалось загрузить библиотеку. Проверьте дату и повторите запрос.', 'Učitavanje biblioteke nije uspelo. Proverite datum i pokušajte ponovo.')
        : archiveMode
        ? tr('Не удалось загрузить архив. Попробуйте ещё раз.', 'Učitavanje arhive nije uspelo. Pokušajte ponovo.')
        : tr('Не удалось обновить данные пилота. Попробуйте ещё раз.', 'Ažuriranje podataka nije uspelo. Pokušajte ponovo.');
    } finally {
      if (!request.signal.aborted) {
        pilotRefresh.disabled = false;
        pilotList.removeAttribute('aria-busy');
      }
    }
  }

  function loadPilot() {
    return readPage<Pilot>('/api/v1/topics/pilot', data => {
      const updated = (story: Story) => {
        const events = story.events || [];
        return Math.max(instant(events[events.length - 1]?.at) || 0, instant(latestOf(story)?.at) || 0);
      };
      stories = (data.topics || []).sort((a, b) =>
        updated(b) - updated(a));
      metrics(data);
      renderPage();
    });
  }

  interface ArchiveRequest {
    q?: string;
    group?: Group;
    offset?: number;
    id?: number;
  }

  function libraryHref(id?: number) {
    const day = libraryFilters.get('as_of');
    return '#library' + (id ? '/' + id : '') + (day ? '?as_of=' + day : '');
  }

  function applyLibraryFilters(focusStory = false) {
    if ((activityTo.value && activityFrom.value > activityTo.value) || (asOf.value && activityFrom.value > asOf.value)) {
      pilotStatus.textContent = tr('Проверьте начало периода и дату среза.', 'Proverite početak perioda i datum preseka.');
      activityFrom.focus();
      return;
    }
    libraryFilters = new URLSearchParams();
    if (asOf.value) libraryFilters.set('as_of', asOf.value);
    if (activityFrom.value) libraryFilters.set('from', activityFrom.value);
    if (activityTo.value) libraryFilters.set('to', activityTo.value);
    const q = pilotQuery.value.trim();
    if (q || activityFrom.value || activityTo.value) libraryID = undefined;
    history.replaceState(history.state, '', libraryHref(libraryID));
    void loadLibrary({ q }, false, focusStory);
  }

  byId('library-clear').addEventListener('click', () => {
    asOf.value = activityFrom.value = activityTo.value = '';
    applyLibraryFilters();
  });

  function loadLibrary(query: ArchiveRequest, focusGroup = false, focusStory = false) {
    const params = new URLSearchParams(libraryFilters);
    const id = libraryID;
    if (!id) {
      if (query.q) params.set('q', query.q);
      if (query.group) params.set('group', query.group);
      params.set('offset', String(query.offset || 0));
    }
    searchText = query.q || '';
    chosenGroup = query.group;
    pilotOffset = query.offset || 0;
    library = undefined;
    const day = params.get('as_of');
    libraryNote.replaceChildren();
    if (id) {
      const back = node('a', tr('Все сюжеты', 'Sve priče'));
      back.href = libraryHref();
      libraryNote.append(back, ' · ');
    }
    libraryNote.append((day ? tr('На конец дня ', 'Na kraju dana ') + displayDay(day) + ' · ' : '') +
      tr('Реконструкция по доступным материалам. Сводки могли измениться. Время указано по Белграду.',
        'Rekonstrukcija na osnovu dostupnih vesti. Sažeci su se možda promenili. Vreme je prikazano po Beogradu.'));
    // Do not show a later snapshot while an earlier date is loading or unavailable.
    for (const el of [pilotDetail, pilotList, groups, stats, byId('pilot-count')]) el.replaceChildren();
    byId('archive-progress').hidden = byId('pilot-pagination').hidden = true;
    pilotList.parentElement!.hidden = Boolean(id);
    pilotDetail.classList.toggle('library-single', Boolean(id));
    const path = libraryAPI + (id ? '/' + id : '');
    return readPage<Library>(path + (params.size ? '?' + params : ''), data => {
      const page = data.topics || [];
      linkedStories = data.links || [];
      library = data;
      chosenGroup = data.group;
      pilotOffset = data.offset;
      metrics(data);
      if (data.run_id) {
        pilotStatus.append(data.current_run ? tr(' · Текущая версия', ' · Trenutna verzija') :
          tr(' · Предпросмотр', ' · Pregled pre aktiviranja'));
      }
      if (id) {
        const story = page.find(t => t.id === id);
        if (!story) throw new Error('Missing story');
        renderStory(story, focusStory);
      } else {
        renderGroup(data.group, g => data.counts[g] || 0, page, false);
        if (focusGroup) groups.querySelector<HTMLButtonElement>('[aria-pressed=true]')?.focus();
      }
    });
  }

  function loadArchive(query: ArchiveRequest, focusGroup = false) {
    if (libraryMode) return loadLibrary(query, focusGroup);
    const params = new URLSearchParams();
    if (query.id) {
      params.set('id', String(query.id));
    } else {
      if (query.group) params.set('group', query.group);
      if (query.q) params.set('q', query.q);
      params.set('offset', String(query.offset || 0));
    }
    return readPage<Archive>('/api/v1/topics/archive?' + params, data => {
      const page = data.topics || [];
      if (query.id && !page.some(t => t.id === query.id)) throw new Error('Story missing');
      stories = page;
      linkedStories = data.links || [];
      searchText = query.q || '';
      if (query.id) pilotQuery.value = '';
      selectedStory = query.id ?? selectedStory;
      chosenGroup = data.group;
      pilotOffset = data.offset;
      metrics(data);
      renderGroup(data.group, g => data.counts[g] || 0, page, Boolean(query.id));
      if (focusGroup) groups.querySelector<HTMLButtonElement>('[aria-pressed=true]')?.focus();
    });
  }

  function resetPage() { pilotOffset = 0; renderPage(); }
  byId('pilot-filter').addEventListener('submit', e => {
    e.preventDefault();
    if (libraryMode) {
      applyLibraryFilters();
      return;
    }
    const q = pilotQuery.value.trim();
    if (archiveMode) {
      void loadArchive({ q });
      return;
    }
    searchText = q.toLocaleLowerCase(locale);
    chosenGroup = undefined;
    resetPage();
  });

  function gotoPage(offset: number) {
    if (archiveMode) {
      void loadArchive({ offset, q: searchText, group: chosenGroup });
      return;
    }
    pilotOffset = offset;
    renderPage();
  }
  pilotPrev.addEventListener('click', () => gotoPage(Math.max(0, pilotOffset - pageSize)));
  pilotNext.addEventListener('click', () => gotoPage(pilotOffset + pageSize));
  pilotRefresh.addEventListener('click', () => archiveMode ? gotoPage(pilotOffset) : void loadPilot());

  interface Evidence { id: number; title: string; date: string; fact: string }
  interface Proposal {
    id: number; title: string; revision: number; marked: boolean; stale: boolean; caution?: string;
    events: Evidence[]; before: number[] | null;
    target: number; target_title: string; target_events: Evidence[] | null;
    preview: {
      action: string; reason: string; evidence: number[] | null;
      move: number[] | null; shared: number[] | null; dependent: number[] | null; keys: number[] | null;
    };
  }
  const queue = byId<HTMLDetailsElement>('library-proposals');
  const actions: Record<string, string> = {
    split: tr('Разделить', 'Razdvojiti'), move: tr('Перенести', 'Premestiti'),
    merge: tr('Объединить', 'Spojiti'), manual: tr('Проверить вручную', 'Proveriti ručno'),
    keep: tr('Оставить', 'Zadržati')
  };
  const markedLabel = tr('Отмеченные', 'Označene');
  const controlLabel = tr('Контроль', 'Kontrola');
  const staleLabel = tr('Версия изменилась', 'Verzija se promenila');
  const queueLabel = node('summary', tr('Предложения AI', 'Predlozi AI'));
  const queueStatus = node('p', '', 'topics-meta');
  queueStatus.setAttribute('role', 'status');
  const queueResults = node('div');
  const filters = node('div', '', 'topics-filter');
  function queueFilter(all: string, options: Record<string, string>) {
    const input = node('select', '', 'admin-input');
    input.setAttribute('aria-label', all);
    input.add(new Option(all, ''));
    for (const [value, label] of Object.entries(options)) input.add(new Option(label, value));
    input.onchange = renderQueue;
    filters.append(input);
    return input;
  }
  const actionFilter = queueFilter(tr('Все действия', 'Sve radnje'), actions);
  const groupFilter = queueFilter(tr('Обе группы', 'Obe grupe'), { marked: markedLabel, control: controlLabel });
  const versionFilter = queueFilter(tr('Все версии', 'Sve verzije'), { stale: staleLabel, current: tr('Актуальные', 'Aktuelne') });
  const reloadQueue = node('button', tr('Обновить предложения', 'Osveži predloge'), 'btn btn--secondary');
  reloadQueue.type = 'button';
  reloadQueue.onclick = loadQueue;
  filters.append(reloadQueue);
  queue.append(queueLabel, node('p', tr('Только просмотр. Предложения относятся к отдельному снимку библиотеки. Фильтры ниже по странице на него не влияют.',
    'Samo pregled. Predlozi se odnose na poseban presek biblioteke. Filteri ispod ne utiču na njega.')), filters, queueStatus, queueResults);
  let proposals: Proposal[] = [];
  function proposalCard(p: Proposal) {
    const v = p.preview;
    const card = node('details', '', 'topics-entry');
    const summary = node('summary');
    summary.append(node('strong', actions[v.action]), ' · ' + p.title);
    if (p.stale) summary.append(node('strong', ' · ' + staleLabel));
    card.append(summary);
    const link = (id: number, title: string) => {
      const a = node('a', '#' + id + ' ' + title);
      a.href = '#library/' + id;
      return a;
    };
    const meta = node('p', '', 'topics-meta');
    meta.append(link(p.id, tr('Открыть сюжет', 'Otvori priču')), ' · v' + p.revision + ' · ' + (p.marked ? markedLabel : controlLabel));
    card.append(meta);
    if (p.caution) {
      summary.append(' · ' + tr('Есть замечание', 'Napomena'));
      card.append(node('strong', tr('При сверке источников', 'Provera izvora')), node('p', p.caution));
    }
    card.append(node('strong', tr('Предложение AI', 'Predlog AI')), node('p', v.reason));
    if (p.stale) card.append(node('strong', tr('Предложение устарело. Сверьте события с текущей версией.', 'Predlog je zastareo. Uporedite događaje sa aktuelnom verzijom.')));
    const changed = ['merge', 'move', 'split'].includes(v.action);
    const moved = new Set([...(v.move || []), ...(v.dependent || [])]);
    const before = node('section');
    const after = node('section');
    before.append(node('strong', tr('Сейчас в снимке', 'Trenutno u preseku')));
    after.append(node('strong', tr('После предлагаемого изменения', 'Posle predložene promene')));
    const ids = (items: number[]) => items.map(i => '#' + i).join(', ') || '—';
    const retained: number[] = [], transferred: number[] = [];
    function source(item: Evidence, original: boolean) {
      const entry = node('li');
      const a = node('a', '#' + item.id + ' · ' + item.title);
      a.href = '/article/' + item.id + '?locale=ru';
      const labels = [item.date];
      if (original && p.before?.includes(item.id)) labels.push(tr('ключевое', 'ključno'));
      if (original && v.evidence?.includes(item.id)) labels.push(tr('основание', 'dokaz'));
      entry.append(node('div', labels.join(' · '), 'topics-meta'), a);
      if (item.fact) entry.append(node('div', item.fact));
      return entry;
    }
    const list = node('ol');
    for (const item of p.events) {
      list.append(source(item, true));
      const move = v.action === 'merge' || moved.has(item.id);
      if (!move) retained.push(item.id);
      if (move || v.shared?.includes(item.id)) transferred.push(item.id);
    }
    before.append(list);
    if (p.target) {
      before.append(link(p.target, p.target_title));
      const other = node('ol');
      for (const item of p.target_events || []) other.append(source(item, false));
      before.append(other);
    }
    if (changed) {
      after.append(node('p', v.action === 'merge' ? tr('Отдельная карточка закроется', 'Posebna kartica bi se zatvorila') :
        tr('Останутся в исходном сюжете', 'Ostaju u prvobitnoj priči') + ' · ' + ids(retained)));
      after.append(p.target ? link(p.target, p.target_title) : node('strong', tr('Новый сюжет', 'Nova priča')));
      after.append(node('p', tr('Добавятся', 'Dodaju se') + ' · ' + ids(transferred)));
      if (v.shared?.length) after.append(node('p', tr('Общие источники', 'Zajednički izvori') + ' · ' + ids(v.shared)));
      if (v.dependent?.length) after.append(node('p', tr('Зависимые продолжения', 'Povezani nastavci') + ' · ' + ids(v.dependent)));
      if (v.keys?.length) after.append(node('p', tr('Пересмотреть ключевые события', 'Proveriti ključne događaje') + ' · ' + ids(v.keys)));
      after.append(node('p', tr('Введение, статус и короткую версию затронутых сюжетов потребуется отредактировать.', 'Treba urediti uvod, status i kratku verziju zahvaćenih priča.')));
    } else {
      after.append(node('p', tr('Состав сюжета без изменений.', 'Sastav priče ostaje isti.')));
    }
    const columns = node('div', '', 'proposal-columns');
    columns.append(before, after);
    card.append(columns);
    return card;
  }
  function renderQueue() {
    const visible = proposals.filter(p => (!actionFilter.value || actionFilter.value === p.preview.action) &&
      (!groupFilter.value || groupFilter.value === (p.marked ? 'marked' : 'control')) &&
      (!versionFilter.value || versionFilter.value === (p.stale ? 'stale' : 'current')));
    queueStatus.textContent = proposals.length ? tr('Показано ', 'Prikazano ') + visible.length + ' / ' + proposals.length :
      tr('Предложений пока нет.', 'Još nema predloga.');
    queueResults.replaceChildren(...visible.map(proposalCard));
  }
  async function loadQueue() {
    if (reloadQueue.disabled) return;
    for (const input of [actionFilter, groupFilter, versionFilter]) input.disabled = true;
    reloadQueue.disabled = true;
    filters.hidden = true;
    queueResults.replaceChildren();
    queueStatus.textContent = tr('Загрузка…', 'Učitavanje…');
    try {
      const response = await fetch(libraryAPI + '?group=proposals', { cache: 'no-store', credentials: 'same-origin' });
      if (!response.ok) throw new Error();
      proposals = await response.json();
      if (!Array.isArray(proposals)) throw new Error();
      renderQueue();
      for (const input of [actionFilter, groupFilter, versionFilter]) input.disabled = false;
    } catch {
      queueStatus.textContent = tr('Не удалось загрузить предложения.', 'Učitavanje predloga nije uspelo.');
      proposals = [];
    } finally {
      reloadQueue.disabled = false;
      filters.hidden = false;
    }
  }
  queue.ontoggle = () => { if (queue.open) void loadQueue(); };

  type EditionRow = {id:number; title:string; day:string; articles:number; events:number; complaints:number};
  type EditionDetail = {revision:string;id:number;title:string;items:{id:number;title:string;day:string;event_id:number;reason:string;approx:boolean;complaints:number}[]};
  type RateCounts = {yes:number;no:number};
  type Ratings = {articles:RateCounts;stories:RateCounts;revisions:string[];reasons:Record<string,number>;complaints:{story_id:number;article_id:number;title:string;revision:string;reason:string;count:number}[]};
  const editionPanel=node('section','','edition-panel');
  const archiveRoutes = byId<HTMLDetailsElement>('archive-routes');
  const oldRoutes = archiveRoutes.querySelector('.topic-modes')!;
  const libraryTab = byId('topic-editions');
  const ratingsTab = byId('topic-ratings');
  byId('topics-current').before(editionPanel);
  let editionRequest: AbortController|undefined;
  const reasonLabels:Record<string,string>={
    wrong_story:tr('Другая история','Druga priča'),wrong_event:tr('Другое событие','Drugi događaj'),
    duplicate:tr('Повтор','Ponavljanje'),missing:tr('Не хватает новости','Nedostaje vest'),
    unhelpful:tr('Не помогло','Nije korisno')
  };
  function displayDay(day: string) {
    const d = new Date(day + 'T00:00:00Z');
    if (!Number.isFinite(d.getTime())) return '—';
    return d.toLocaleDateString(locale, {
      day: 'numeric', month: 'long', timeZone: 'UTC',
      year: d.getUTCFullYear() === new Date().getUTCFullYear() ? undefined : 'numeric'
    });
  }

  function editionMode(){
    editionRequest?.abort();
    const [view,queryString]=location.hash.slice(1).split('?');
    const ratings=view==='ratings';
    const active=ratings||!view||view==='editions';
    libraryTab.setAttribute('aria-current',active&&!ratings?'location':'false');
    ratingsTab.setAttribute('aria-current',ratings?'location':'false');
    editionPanel.hidden=!active;
    archiveRoutes.open=!active;
    if(!active)return false;
    for(const a of Array.from(oldRoutes.children))a.setAttribute('aria-current','false');
    byId('topics-current').hidden=byId('topics-pilot').hidden=true;
    listRequest?.abort();detailRequest?.abort();pilotRequest?.abort();
    const req=editionRequest=new AbortController();
    const options=new URLSearchParams(queryString);
    const form=node('form','','topics-filter');
    const result=node('div');
    const msg=node('p',loading,'topics-meta');msg.setAttribute('role','status');
    editionPanel.replaceChildren(form,msg,result);
    function input(title:string,k:string,type:string,group:HTMLElement=form){
      const label=node('label',title),field=node('input','','admin-input');
      field.type=type;field.name=k;field.maxLength=200;field.value=options.get(k)||'';
      label.append(field);group.append(label);return field;
    }
    function select(title:string,k:string,pairs:string[][]){
      const label=node('label',title),field=node('select','','admin-input');
      for(const [v,t] of pairs)field.add(new Option(t,v));
      field.name=k;field.value=options.get(k)||pairs[0][0];
      label.append(field);form.append(label);return field;
    }
    function navigate(p:URLSearchParams){
      const hash=(ratings?'#ratings':'#editions')+(p.size?'?'+p:'');
      if(hash===location.hash)editionMode();else location.hash=hash;
    }
    const page=Math.max(0,Number(options.get('offset'))||0);
    let revision:HTMLSelectElement|undefined;
    let range:HTMLSelectElement|undefined;
    const dates=node('details','','edition-dates');
    if(ratings){
      range=select(tr('Период отзывов','Period ocena'),'period',[['7',tr('7 дней','7 dana')],['1',tr('Сегодня','Danas')],['30',tr('30 дней','30 dana')],['custom',tr('Выбрать даты','Izaberi datume')]]);
      select(tr('Платформа','Platforma'),'platform',[['',tr('Все','Sve')],['web',tr('Веб','Veb')],['ios','iOS'],['android','Android']]);
      revision=select(tr('Версия','Verzija'),'revision',[['',tr('Все','Sve')]]);
      if(options.get('revision'))revision.add(new Option(options.get('revision')!,options.get('revision')!,true,true));
    }else{
      input(tr('Поиск по сюжетам','Pretraži priče'),'q','search');
      select(tr('Показывать','Prikaži'),'group',[['stories',tr('Сюжеты','Priče')],['standalone',tr('Отдельные статьи','Pojedinačne vesti')]]);
      select(tr('Порядок','Redosled'),'sort',[['latest',tr('По обновлению','Po promeni')],['size',tr('Крупнейшие','Najveće')],['complaints',tr('Больше жалоб','Najviše prijava')]]);
    }
    dates.append(node('summary',ratings?tr('Даты отзывов · Белград','Datumi ocena · Beograd'):tr('Выбрать даты','Izaberi datume')));
    const from=input(ratings?tr('С','Od'):tr('Активность с','Aktivnost od'),'from','date',dates);
    const to=input(ratings?tr('По','Do'):tr('Активность по','Aktivnost do'),'to','date',dates);
    const asOf=ratings?undefined:input(tr('На конец дня','Do kraja dana'),'as_of','date',dates);
    if(!ratings)dates.append(node('small',tr('Показываем сюжеты за выбранный период. Можно скрыть события после указанного дня. Время белградское.','Prikazujemo priče iz izabranog perioda. Možete sakriti događaje nakon izabranog dana. Vreme je beogradsko.')));
    dates.open=!!(from.value||to.value||asOf?.value);
    const today=new Intl.DateTimeFormat('sv-SE',{timeZone:'Europe/Belgrade'}).format(new Date());
    if(range){
      const adjust=()=>{
        if(range!.value!=='custom'){
          const start=new Date(today);start.setUTCDate(start.getUTCDate()-Number(range!.value)+1);
          from.value=start.toISOString().slice(0,10);to.value=today;
        }else dates.open=true;
      };
      range.onchange=adjust;adjust();
      from.onchange=to.onchange=()=>{range!.value='custom'};
    }
    const apply=node('button',tr('Применить','Primeni'),'btn btn--primary');
    form.append(dates,apply,action(tr('Сбросить','Poništi'),()=>navigate(new URLSearchParams())));
    function params(){
      const p=new URLSearchParams();
      new FormData(form).forEach((v,k)=>{if(v)p.set(k,String(v))});
      return p;
    }
    function valid(){
      if((from.value&&to.value&&from.value>to.value)||(asOf?.value&&(to.value>asOf.value||from.value>asOf.value))){
        dates.open=true;msg.textContent=tr('Проверьте порядок дат.','Proverite redosled datuma.');return false
      }
      return true
    }
    form.onsubmit=e=>{e.preventDefault();if(valid())navigate(params())};
    const unavailable = new Error('edition_unavailable');
    async function request<T>(path:string){
      const r=await fetch('/api/v1/'+path,{cache:'no-store',signal:req.signal});
      if (r.status === 404 && path.startsWith('story-editions?') &&
          (await r.json()).error?.code === 'edition_unavailable') throw unavailable;
      if(!r.ok||req.signal.aborted)throw Error();
      const data:T=await r.json();if(req.signal.aborted)throw Error();return data;
    }
    function failure(error: unknown){
      if (req.signal.aborted) return;
      if (error === unavailable) msg.textContent = tr('В библиотеке пока нет сюжетов.', 'U biblioteci još nema priča.');
      else window.NewsAggregator.loadError(msg, editionMode);
    }
    async function showDetail(panel:HTMLElement,id:number,revision:string,article:number,day:string){
      const query=new URLSearchParams({revision});
      if(day)query.set('as_of',day);
      panel.setAttribute('aria-live', 'polite');
      panel.textContent=loading;
      let card: EditionDetail;
      try {
        card = await request<EditionDetail>('story-editions/' + id + '?' + query);
      } catch {
        if (req.signal.aborted || !panel.isConnected) return;
        detailError(panel, () => void showDetail(panel, id, revision, article, day));
        return;
      }
      if (!panel.isConnected) return;
      panel.replaceChildren(node('h2',card.title),node('small',tr('Версия ','Verzija ')+card.revision));
      const groups=new Map<number,HTMLElement>();
      let target:HTMLElement=panel;
      for(const item of card.items||[]){
        let group=groups.get(item.event_id);
        if(!group){
          group=node('section','','topics-entry');
          group.append(node('strong',tr('Событие ','Događaj ')+(groups.size+1)));
          groups.set(item.event_id,group);panel.append(group)
        }
        const entry=node('div','','topics-entry');
        const link=node('a',item.title+' ↗');link.href='/article/'+item.id+'?locale=ru';link.target='_blank';link.rel='noopener noreferrer';
        entry.append(node('small',(item.approx?'≈ ':'')+displayDay(item.day)+' · '+tr('Жалоб ','Prijave ')+item.complaints),node('br'),link,node('p',item.reason,'topics-meta'));
        if(item.id===article){entry.classList.add('edition-highlight');target=entry}
        group.append(entry)
      }
      if (article || matchMedia('(max-width:760px)').matches) {
        target.tabIndex = -1;
        target.focus({preventScroll: true});
        target.scrollIntoView({block: 'start'});
      }
    }
    async function read(){
      if(!valid())return;
      const p=params();p.delete('period');
      if(ratings){
        const data=await request<Ratings>('story-ratings?'+p);
        for(const rev of data.revisions||[])if(rev!==options.get('revision'))revision!.add(new Option(rev,rev));
        msg.textContent=displayDay(from.value)+' — '+displayDay(to.value)+' · '+tr('Белград · последняя оценка с каждой установки','Beograd · poslednja ocena po instalaciji');
        const stats=node('div','','edition-stats');
        for(const [label,r] of [[tr('Связь статей','Povezanost vesti'),data.articles],[tr('Полезность сюжетов','Korisnost priča'),data.stories]] as const){
          const total=r.yes+r.no,box=node('section');
          box.append(node('h3',label),node('h2',total?Math.round(100*r.yes/total)+'%':'—'),node('p',tr('Положительных ','Pozitivne ')+r.yes+' / '+total+' · '+tr('Отрицательных ','Negativne ')+r.no));stats.append(box)
        }
        result.append(stats);
        if (Object.keys(data.reasons || {}).length) result.append(node('h3',tr('Причины','Razlozi')));
        for(const [k,n] of Object.entries(data.reasons||{}))result.append(node('p',(reasonLabels[k]||tr('Без уточнения','Bez razloga'))+' · '+n));
        const layout=node('div','','topics-layout'),rows=node('div','','topics-list'),panel=node('section','','topics-detail');
        const issues=data.complaints||[];
        result.append(node('h3',tr('Что проверить','Za proveru')),layout);layout.append(rows,panel);
        panel.hidden=true;
        if(!issues.length)rows.textContent=tr('Нет жалоб за период.','Nema prijava za period.');
        for(const c of issues){
          const row=node('button','','topic-row');
          row.append(node('strong',c.title,'topic-row-title'),node('small',(reasonLabels[c.reason]||tr('Без уточнения','Bez razloga'))+' · '+c.count+' · '+c.revision));
          row.addEventListener('click', () => {
            rows.querySelectorAll('.topic-row').forEach(r => r.setAttribute('aria-pressed', String(r === row)));
            panel.hidden = false;
            const next = node('section');
            panel.replaceChildren(next);
            void showDetail(next, c.story_id, c.revision, c.article_id, '').catch(failure);
          });
          rows.append(row)
        }
      }else{
        p.set('offset',String(page));
        const data=await request<{revision:string;total:number;stories:EditionRow[]}>('story-editions?'+p);
        msg.textContent=tr('Найдено ','Pronađeno ')+data.total+(asOf?.value?' · '+displayDay(asOf.value):'');
        const layout=node('div','','topics-layout'),rows=node('div','','topics-list'),panel=node('section','','topics-detail');
        result.append(layout);layout.append(rows,panel);
        panel.hidden=true;
        for(const s of data.stories||[]){
          const row=node('button','','topic-row');
          row.append(node('small',displayDay(s.day)),node('strong',s.title,'topic-row-title'),node('small',tr('Событий ','Događaji ')+s.events+' · '+tr('Статей ','Vesti ')+s.articles+' · '+tr('Жалоб ','Prijave ')+s.complaints));
          row.addEventListener('click', () => {
            rows.querySelectorAll('.topic-row').forEach(r=>r.setAttribute('aria-pressed',String(r===row)));
            panel.hidden=false;
            const next=node('section');panel.replaceChildren(next);
            void showDetail(next,s.id,data.revision,0,p.get('as_of')||'').catch(failure);
          });
          rows.append(row)
        }
        if(!data.total)msg.textContent=tr('Нет результатов. Измените фильтры.','Nema rezultata. Promenite filtere.');
        const pager=node('div','','topics-pagination');
        const move=(n:number)=>{const target=new URLSearchParams(options);target.set('offset',String(n));navigate(target)};
        if(page>0)pager.append(action(tr('Назад','Nazad'),()=>move(Math.max(0,page-30))));
        if(page+30<data.total)pager.append(action(tr('Далее','Dalje'),()=>move(page+30)));
        rows.append(pager)
      }
    }
    void read().catch(failure);return true;
  }
  function openMode(event?: HashChangeEvent) {
    if(editionMode())return;
    const current = location.hash === '#current';
    const route = /^#library(?:\/([^?]*))?(?:\?(.*))?$/.exec(location.hash);
    const archive = location.hash === '#archive' || Boolean(route);
    queue.hidden = !route || route[1] !== undefined;
    if (queue.hidden) queue.open = false;
    byId('topics-current').hidden = !current;
    byId('topics-pilot').hidden = current;
    byId('topic-mode-current').setAttribute('aria-current', current ? 'location' : 'false');
    byId('topic-mode-library').setAttribute('aria-current', route ? 'location' : 'false');
    byId('topic-mode-archive').setAttribute('aria-current', archive && !route ? 'location' : 'false');
    byId('topic-mode-pilot').setAttribute('aria-current', !current && !archive ? 'location' : 'false');
    if (current) {
      library = undefined;
      pilotRequest?.abort();
      void load();
      return;
    }
    listRequest?.abort();
    detailRequest?.abort();
    if (archiveMode !== archive || libraryMode || route) {
      libraryMode = Boolean(route);
      library = undefined;
      libraryID = undefined;
      byId('library-dates').hidden = byId('library-clear').hidden = libraryNote.hidden = !route;
      byId('pilot-list').parentElement!.hidden = false;
      pilotDetail.classList.remove('library-single');
      const operations = route ? tr('Сборка библиотеки', 'Formiranje biblioteke') : tr('Обработка архива', 'Obrada arhive');
      byId('archive-bar').setAttribute('aria-label', operations);
      archiveMode = archive;
      stories = linkedStories = [];
      selectedStory = chosenGroup = undefined;
      searchText = pilotQuery.value = '';
      pilotOffset = 0;
      byId('pilot-operations-label').textContent = archive ? operations : tr('Работа пилота', 'Rad pilota');
      byId('archive-progress').hidden = true;
      byId('pilot-pagination').hidden = true;
      for (const element of [stats, groups, pilotDetail, pilotList, byId('pilot-count')]) element.replaceChildren();
    }
    if (route) {
      libraryID = route[1] ? Number(route[1]) : undefined;
      const params = new URLSearchParams(route[2]);
      asOf.value = params.get('as_of') || '';
      activityFrom.value = activityTo.value = '';
      const invalidID = route[1] !== undefined && (!/^\d+$/.test(route[1]) || !libraryID || !Number.isSafeInteger(libraryID));
      const invalidDate = params.has('as_of') && (!asOf.value || asOf.value !== params.get('as_of') || params.getAll('as_of').length !== 1);
      if (invalidID || invalidDate) {
        pilotRequest?.abort();
        libraryID = undefined;
        libraryFilters = new URLSearchParams();
        pilotList.removeAttribute('aria-busy');
        pilotStatus.textContent = tr('Проверьте номер сюжета и дату.', 'Proverite broj priče i datum.');
        pilotRefresh.disabled = true;
        libraryNote.replaceChildren();
        return;
      }
      applyLibraryFilters(Boolean(event && libraryID));
    } else if (archive) void loadArchive({ q: searchText, group: chosenGroup, offset: pilotOffset });
    else void loadPilot();
  }
  window.addEventListener('hashchange', openMode);
  openMode();
})();
