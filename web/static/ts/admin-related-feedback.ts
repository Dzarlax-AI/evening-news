(() => {
  interface RelatedFeedbackItem {
    source_article_id: number;
    source_title: string;
    source_name: string;
    source_published_at?: string;
    source_fetched_at?: string;
    related_article_id: number;
    related_title: string;
    related_source_name: string;
    related_published_at?: string;
    related_fetched_at?: string;
    similarity_score: number;
    created_at: string;
  }
  interface RelatedFeedbackResponse {
    total: number;
    limit: number;
    offset: number;
    items: RelatedFeedbackItem[];
  }

  const locale = document.documentElement.lang === 'sr-Latn' ? 'sr-Latn' : 'ru';
  const sr = locale === 'sr-Latn';
  const pageSize = 50;

  function byId<T extends HTMLElement = HTMLElement>(id: string): T {
    const element = document.getElementById(id);
    if (!element) throw new Error(`Missing related feedback element: ${id}`);
    return element as T;
  }

  const statusEl = byId('related-feedback-status');
  const tableEl = byId<HTMLTableElement>('related-feedback-table');
  const bodyEl = byId<HTMLTableSectionElement>('related-feedback-body');
  const emptyEl = byId('related-feedback-empty');
  const prevBtn = byId<HTMLButtonElement>('related-feedback-prev');
  const nextBtn = byId<HTMLButtonElement>('related-feedback-next');
  const retryBtn = byId<HTMLButtonElement>('related-feedback-retry');
  retryBtn.textContent = sr ? 'Pokušaj ponovo' : 'Повторить';

  let offset = 0;
  let activeRequest: AbortController | null = null;

  const formatDateTime = (value?: string): string => {
    if (!value) return '—';
    const d = new Date(value);
    return isNaN(d.valueOf()) ? '—' : d.toLocaleString(locale);
  };

  const formatArticleCell = (id: number, title: string, sourceName: string, publishedAt?: string, fetchedAt?: string): HTMLTableCellElement => {
    const td = document.createElement('td');
    td.className = 'related-feedback-article';
    const link = document.createElement('a');
    link.href = `/article/${id}?locale=ru`;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.textContent = title || `#${id}`;
    td.append(link);

    const metaParts: string[] = [`#${id}`];
    if (sourceName) metaParts.push(sourceName);
    const date = window.publicationLabel(publishedAt, fetchedAt, 'date');
    if (date) metaParts.push(date);
    const meta = document.createElement('span');
    meta.className = 'related-feedback-meta';
    meta.textContent = metaParts.join(' · ');
    td.append(meta);
    return td;
  };

  async function load(): Promise<void> {
    activeRequest?.abort();
    const controller = new AbortController();
    activeRequest = controller;

    statusEl.textContent = sr ? 'Učitavanje…' : 'Загрузка…';
    emptyEl.hidden = tableEl.hidden = true;
    prevBtn.hidden = nextBtn.hidden = retryBtn.hidden = true;
    prevBtn.disabled = true;
    nextBtn.disabled = true;
    retryBtn.disabled = true;

    try {
      const params = new URLSearchParams({ limit: String(pageSize), offset: String(offset) });
      const response = await fetch(`/api/v1/related-feedback?${params}`, {
        credentials: 'same-origin',
        cache: 'no-store',
        signal: controller.signal
      });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const data = await response.json() as RelatedFeedbackResponse;
      if (controller.signal.aborted) return;

      if (!Array.isArray(data?.items)) throw Error('Invalid feedback');
      const items = data.items;
      const total = typeof data?.total === 'number' ? data.total : items.length;

      retryBtn.hidden = true;
      bodyEl.replaceChildren();
      if (items.length === 0) {
        tableEl.hidden = true;
        emptyEl.hidden = total !== 0;
        statusEl.textContent = total === 0 ? '' : (sr ? 'Nema više prijava.' : 'Больше отзывов нет.');
      } else {
        emptyEl.hidden = true;
        for (const item of items) {
          const tr = document.createElement('tr');

          const dateTd = document.createElement('td');
          dateTd.textContent = formatDateTime(item.created_at);
          tr.append(dateTd);

          tr.append(formatArticleCell(item.source_article_id, item.source_title, item.source_name, item.source_published_at, item.source_fetched_at));
          tr.append(formatArticleCell(item.related_article_id, item.related_title, item.related_source_name, item.related_published_at, item.related_fetched_at));

          const scoreTd = document.createElement('td');
          scoreTd.className = 'related-feedback-score';
          scoreTd.textContent = typeof item.similarity_score === 'number' ? Math.round(item.similarity_score * 100) + ' %' : '—';
          tr.append(scoreTd);

          Array.from(tr.cells).forEach((cell, index) => {
            cell.dataset.label = tableEl.tHead!.rows[0].cells[index].textContent || '';
          });
          bodyEl.append(tr);
        }
        tableEl.hidden = false;
        const from = offset + 1;
        const to = offset + items.length;
        statusEl.textContent = sr
          ? `Prikazano ${from}–${to} od ${total}`
          : `Показано ${from}–${to} из ${total}`;
      }

      prevBtn.hidden = nextBtn.hidden = !offset && items.length >= total;
      prevBtn.disabled = offset <= 0;
      nextBtn.disabled = offset + items.length >= total;
    } catch (err) {
      if ((err as Error)?.name === 'AbortError' || controller.signal.aborted) return;
      tableEl.hidden = true;
      emptyEl.hidden = true;
      statusEl.textContent = sr
        ? 'Nije moguće učitati prijave.'
        : 'Не удалось загрузить отзывы.';
      retryBtn.hidden = false;
      retryBtn.disabled = false;
    }
  }

  prevBtn.addEventListener('click', () => {
    offset = Math.max(0, offset - pageSize);
    void load();
  });
  nextBtn.addEventListener('click', () => {
    offset += pageSize;
    void load();
  });
  retryBtn.addEventListener('click', () => void load());

  void load();
})();
