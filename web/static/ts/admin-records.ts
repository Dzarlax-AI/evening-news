// Sources and categories share one editor lifecycle. All UI copy comes from the localized template.
interface Window {
  NewsAggregator: {
    apiRequest<T>(url: string, options?: RequestInit): Promise<T>;
    el<K extends keyof HTMLElementTagNameMap>(tag: K, text?: string, className?: string): HTMLElementTagNameMap[K];
    button(label: string, action: () => void, className?: string): HTMLButtonElement;
    confirmAction(message: string, option?: {label: string; checked: boolean}): Promise<boolean>;
    loadError(container: HTMLElement, retry: () => void): void;
    compactTime(value?: string): string;
    formatTime(value?: string): string;
    formatUSD(value: number): string;
    sourceHasError(source: {consecutive_failures: number; degraded: boolean}): boolean;
    showNotification(message: string, type?: string): void;
    httpURL(value: string): string | null;
    tableRow(table: HTMLTableElement, cells: (Node | string)[]): HTMLTableRowElement;
  };
}

(() => {
  type Source = {
    id: number; name: string; url: string; source_type: string; is_active: boolean; articles_count: number;
    consecutive_failures: number; degraded: boolean; empty_runs: number; last_failure?: string; last_error?: string; last_updated?: string; last_success?: string;
  };
  type Category = {
    id: number; category: string; display_name: string; serbian_display_name?: string;
    color: string; description?: string; is_local: boolean; count: number;
  };
  type Item = Source | Category;
  const {apiRequest, el, button, confirmAction, loadError, compactTime, sourceHasError, httpURL, tableRow} = window.NewsAggregator;
  const table = document.querySelector<HTMLTableElement>('table.records')!;
  const copy = table.dataset;
  const sources = table.id === 'sources';
  const endpoint = sources ? '/api/v1/sources' : '/api/v1/categories/';
  const status = document.getElementById('list-status')!;
  const loading = status.textContent;
  const dialog = document.querySelector<HTMLDialogElement>('#editor')!;
  const form = dialog.querySelector('form')!;
  const error = form.querySelector<HTMLElement>('[role=alert]')!;
  const field = (name: string) => form.elements.namedItem(name) as HTMLInputElement;
  const add = document.getElementById('add-item')!;
  const remove = document.getElementById('delete-source');
  const search = document.querySelector<HTMLInputElement>('#source-search');
  const filters = Array.from(document.querySelectorAll<HTMLButtonElement>('[data-filter]'));
  const validColor = (value: string) => /^#[0-9a-f]{6}$/i.test(value);
  let selected: Item | undefined;
  let items: Item[] = [];
  let filter = 'all';
  let busy = false;
  const pending = new Map<number, boolean>();
  let focusOwner: HTMLInputElement | undefined;
  document.addEventListener('focusin', () => { focusOwner = undefined; });
  let loadVersion = 0;
  let loadingList = false;
  let colorChanged = false;
  if (!sources) field('color').addEventListener('input', () => { colorChanged = true; });

  function edit(item?: Item) {
    if (busy || (item && pending.has(item.id))) return;
    selected = item;
    colorChanged = false;
    form.reset();
    error.textContent = '';
    document.getElementById('editor-title')!.textContent = item ? dialog.dataset.title! : add.textContent;
    if (remove) remove.hidden = !item;
    if (item && 'url' in item) {
      field('name').value = item.name;
      field('url').value = item.url;
      field('source_type').value = item.source_type;
      field('is_active').checked = item.is_active;
    } else if (!sources) {
      const category = item as Category | undefined;
      field('name').disabled = Boolean(category);
      field('name').value = category?.category || '';
      field('display_name').value = category?.display_name || '';
      field('serbian_display_name').value = category?.serbian_display_name || '';
      field('description').value = category?.description || '';
      field('is_local').checked = Boolean(category?.is_local);
      if (category && validColor(category.color)) field('color').value = category.color;
      else {
        const accent = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim();
        if (validColor(accent)) field('color').value = accent;
      }
    }
    window.acceptForm?.(form);
    dialog.showModal();
    field(item && !sources ? 'display_name' : 'name').focus();
  }

  function sourceRow(source: Source, change: HTMLButtonElement) {
    const name = el('div');
    const url = httpURL(source.url);
    const address = url ? el('a', source.url) : el('span', source.url);
    if (url) {
      address.setAttribute('href', url);
      address.setAttribute('target', '_blank');
      address.setAttribute('rel', 'noopener noreferrer');
    }
    const line = el('small');
    line.append(address);
    name.append(el('strong', source.name), line);
    const failed = sourceHasError(source);
    const state = el('div');
    if (!source.is_active) state.append(el('span', copy.disabled, 'state muted'));
    if (failed) state.append(el('span', source.degraded ? copy.degraded : copy.error, 'state danger'));
    if (source.consecutive_failures) state.append(el('small', copy.failures + ' ' + source.consecutive_failures));
    if (source.empty_runs) state.append(el('small', copy.emptyRuns + ' ' + source.empty_runs));
    if (source.last_failure) state.append(el('small', [copy.lastFailure, compactTime(source.last_failure), source.last_error].filter(Boolean).join(' · ')));
    const last = compactTime(source.last_updated || source.last_success);
    const updated = el('div', last);
    const success = compactTime(source.last_success);
    if (source.last_success) updated.append(el('small', copy.lastSuccess + ' ' + success));
    const toggle = el('input');
    toggle.type = 'checkbox';
    toggle.checked = pending.get(source.id) ?? source.is_active;
    toggle.setAttribute('role', 'switch');
    toggle.setAttribute('aria-label', copy.switch + ' · ' + source.name);
    toggle.disabled = change.disabled = pending.has(source.id);
    toggle.addEventListener('change', async () => {
      if (pending.has(source.id)) return;
      focusOwner = document.activeElement === toggle ? toggle : undefined;
      const enabled = toggle.checked;
      pending.set(source.id, enabled);
      toggle.disabled = change.disabled = true;
      try {
        const result = await apiRequest<Source>(endpoint + '/' + source.id, {
          method: 'PUT', body: JSON.stringify({is_active: enabled})
        });
        if (result.id !== source.id || result.is_active !== enabled) throw Error(copy.unconfirmed);
        const current = items.find(item => item.id === source.id);
        if (current && 'url' in current) current.is_active = result.is_active;
        // A concurrent list read may have started before the update committed.
        if (loadingList) await load();
      } catch (e) {
        window.NewsAggregator.showNotification(window.presentError(e), 'error');
        await load();
      } finally {
        pending.delete(source.id);
        if (!loadingList && !table.hidden) {
          render();
          if (focusOwner === toggle && document.activeElement === document.body) {
            (document.getElementById(toggle.id) || filters.find(b => b.dataset.filter === filter))?.focus();
          }
        }
      }
    });
    toggle.id = 'switch-' + source.id;
    const type = Array.from(form.querySelectorAll('option')).find(o => o.value === source.source_type);
    return tableRow(table, [name, type?.textContent || source.source_type, String(source.articles_count),
      updated, state, toggle, change]);
  }

  function categoryRow(item: Category, change: HTMLButtonElement) {
    const name = el('div');
    if (validColor(item.color)) {
      const mark = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      mark.setAttribute('width', '12');
      mark.setAttribute('height', '12');
      mark.setAttribute('aria-hidden', 'true');
      const dot = document.createElementNS(mark.namespaceURI, 'circle');
      dot.setAttribute('cx', '6');
      dot.setAttribute('cy', '6');
      dot.setAttribute('r', '6');
      dot.setAttribute('fill', item.color);
      mark.append(dot);
      name.append(mark);
    }
    name.append(el('strong', item.display_name || item.category));
    if (item.is_local) name.append(el('small', copy.local));
    return tableRow(table, [name, item.serbian_display_name || '—', item.description || '—', String(item.count), change]);
  }

  function render() {
    const focusedID = document.activeElement?.id;
    const matches = (item: Item, mode?: string) => !('url' in item) ||
      (mode === 'errors' ? sourceHasError(item) : mode === 'off' ? !item.is_active : true);
    for (const chip of filters) {
      chip.setAttribute('aria-pressed', String(chip.dataset.filter === filter));
      chip.querySelector('span')!.textContent = String(items.filter(i => matches(i, chip.dataset.filter)).length);
    }
    const q = search?.value.trim().toLowerCase();
    const rows = items.filter(i => matches(i, filter) && (!q || !('url' in i) ||
      (i.name + ' ' + i.url).toLowerCase().includes(q))).map(item => {
      const change = button(copy.edit!, () => edit(item), 'btn btn--ghost');
      change.id = 'change-' + item.id;
      change.setAttribute('aria-label', copy.edit + ' · ' + ('url' in item ? item.name : item.display_name || item.category));
      return 'url' in item ? sourceRow(item, change) : categoryRow(item, change);
    });
    table.tBodies[0].replaceChildren(...rows);
    table.hidden = !rows.length;
    if (focusedID && /^(change|switch)-/.test(focusedID)) document.getElementById(focusedID)?.focus();
    status.textContent = rows.length ? '' : copy.empty!;
  }

  async function load(focusID?: number) {
    const version = ++loadVersion;
    loadingList = true;
    table.hidden = true;
    status.textContent = loading;
    if (search) search.disabled = true;
    filters.forEach(b => b.disabled = true);
    try {
      const data = await apiRequest<Record<string, Item[]>>(endpoint);
      if (version !== loadVersion) return;
      // The categories endpoint also includes a synthetic advertisements total with no id.
      items = data[table.id].filter(item => item.id);
      render();
      if (search) search.disabled = false;
      filters.forEach(b => b.disabled = false);
      if (focusID) (document.getElementById('change-' + focusID) || add).focus();
    } catch {
      if (version === loadVersion) loadError(status, () => load());
    } finally {
      if (version === loadVersion) loadingList = false;
    }
  }

  async function mutate(operation: () => Promise<number>) {
    if (busy) return;
    busy = true;
    error.textContent = '';
    const controls = Array.from(form.querySelectorAll<HTMLInputElement>('input, textarea, select, button'))
      .filter(control => !control.disabled);
    controls.forEach(control => control.disabled = true);
    try {
      const id = await operation();
      dialog.close();
      await load(id);
    } catch (e) {
      error.textContent = window.presentError(e);
    } finally {
      busy = false;
      controls.forEach(control => control.disabled = false);
    }
  }

  async function save() {
    const value = (key: string) => field(key).value.trim();
    const data = sources ? {
      name: value('name'), url: value('url'), source_type: value('source_type'), is_active: field('is_active').checked
    } : {
      display_name: value('display_name'), serbian_display_name: value('serbian_display_name'),
      description: value('description'), color: !selected || colorChanged ? value('color') : undefined
    };
    const local = !sources && field('is_local').checked;
    const update = (id: number) => apiRequest<{id: number}>(endpoint + (sources ? '/' : '') + id, {
      method: 'PUT', body: JSON.stringify(sources ? data : {...data, is_local: local})
    });
    if (selected) {
      const updated = await update(selected.id);
      if (updated.id !== selected.id) throw Error();
      return updated.id;
    }
    const created = await apiRequest<{id: number}>(endpoint, {
      method: 'POST', body: JSON.stringify({...data, name: value('name')})
    });
    if (!created.id) throw Error();
    // CategoryCreate has no is_local. Never repeat a successful POST if the follow-up fails.
    if (local) {
      try {
        if ((await update(created.id)).id !== created.id) throw Error();
      } catch {
        window.NewsAggregator.showNotification(dialog.dataset.partial!, 'error');
      }
    }
    return created.id;
  }

  add.addEventListener('click', () => edit());
  document.getElementById('cancel')!.addEventListener('click', () => dialog.close());
  dialog.addEventListener('cancel', event => { if (busy) event.preventDefault(); });
  search?.addEventListener('input', render);
  for (const chip of filters) chip.addEventListener('click', () => { filter = chip.dataset.filter!; render(); });
  form.addEventListener('submit', event => {
    event.preventDefault();
    for (const input of Array.from(form.querySelectorAll<HTMLInputElement>('input[required]:enabled'))) {
      input.value = input.value.trim();
      if (!input.reportValidity()) return;
    }
    void mutate(save);
  });
  remove?.addEventListener('click', async () => {
    if (!selected || !('url' in selected)) return;
    const source = selected;
    const option = {label: remove.dataset.option!, checked: false};
    if (!await confirmAction(remove.dataset.question + ' ' + source.name + ' · ' + source.articles_count, option)) return;
    if (source.articles_count && !option.checked) {
      error.textContent = remove.dataset.keep!;
      return;
    }
    await mutate(async () => {
      const result = await apiRequest<{deleted_source_id: number}>(endpoint + '/' + source.id +
        (option.checked ? '?delete_articles=true' : ''), {method: 'DELETE'});
      if (result.deleted_source_id !== source.id) throw Error();
      return source.id;
    });
  });
  void load();
})();
