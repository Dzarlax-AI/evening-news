interface Window {
  publicationLabel: (published?: string | null, fetched?: string | null, style?: 'relative' | 'date' | 'reader', element?: HTMLTimeElement) => string;
  acceptForm: (form: HTMLFormElement) => void;
  serbianCountForm: (value: number, one: string, few: string, many: string) => string;
  presentError: (error: unknown) => string;
  presentMessage: (message: string | undefined, code: unknown, success?: boolean) => unknown;
  localizedURL: (raw: string) => string;
  viberSettingsText: (key: string) => string;
}

(() => {
  const locale = document.documentElement.lang === 'sr-Latn' ? 'sr-Latn' : 'ru';
  const utcDate = (raw?: string | null): Date | null => {
    if (!raw) return null;
    const value = raw.length === 10 ? raw + 'T00:00:00Z' : /(?:Z|[+-]\d\d:?\d\d)$/i.test(raw) ? raw : raw + 'Z';
    const date = new Date(value);
    return Number.isFinite(date.valueOf()) ? date : null;
  };

  window.publicationLabel = (published, fetched, style = 'relative', element) => {
    const sr = locale === 'sr-Latn';
    const now = new Date();
    const date = utcDate(published);
    const unknown = !date || date > now;
    const value = unknown ? utcDate(fetched) : date;
    const dayOnly = !unknown && value && value.valueOf() % 86400000 === 0;
    if (element) {
      if (unknown || !value) element.removeAttribute('datetime');
      else element.dateTime = dayOnly ? value.toISOString().slice(0, 10) : value.toISOString().replace('.000Z', 'Z');
    }
    if (!value) return '';
    if (dayOnly) {
      const days = (Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()) - value.valueOf()) / 86400000;
      if (days === 0) return sr ? 'danas' : 'сегодня';
      if (days === 1) return sr ? 'juče' : 'вчера';
      return value.toLocaleDateString(locale, { timeZone: 'UTC' });
    }
    if (unknown || style === 'relative') {
      const prefix = unknown ? (sr ? 'pronađeno ' : 'найдено ') : '';
      const hours = Math.max(0, Math.floor((now.valueOf() - value.valueOf()) / 3600000));
      if (hours === 0) return prefix + (sr ? 'upravo sada' : 'только что');
      if (hours < 24) return prefix + (sr ? 'pre ' + hours + ' h' : hours + ' ч. назад');
      const days = Math.floor(hours / 24);
      if (days < 7) return prefix + (sr ? 'pre ' + days + ' ' + window.serbianCountForm(days, 'dan', 'dana', 'dana') : days + ' дн. назад');
      return prefix + value.toLocaleDateString(locale);
    }
    return value.toLocaleString(locale, {
      day: 'numeric', month: 'long', year: value.getFullYear() === now.getFullYear() ? undefined : 'numeric',
      ...(style === 'reader' ? { hour: '2-digit', minute: '2-digit' } : {}),
    });
  };

  const viberLabels: Record<string, Record<string, string>> = {
    ru: {
      heading:'Viber · Srpski', loading:'Загрузка настроек…', overview:'Состояние подключения', credential:'Токен канала', channel:'Канал', sender:'Отправитель',
      tokenLabel:'Токен канала', tokenPlaceholder:'Введите новый токен', tokenHelp:'Токен хранится в зашифрованном виде. Его значение больше не показывается.',
      configured:'Токен сохранён', missing:'Токен не задан', saveToken:'Сохранить токен', verify:'Проверить канал', connect:'Подключить webhook',
      enable:'Включить доставку в Viber', disable:'Отключить доставку в Viber', refresh:'Обновить', previewTitle:'Предпросмотр сохранённого выпуска',
      editionLabel:'ID сербского выпуска', editionPlaceholder:'Введите ID выпуска', preview:'Показать предпросмотр',
      noPreview:'Введите ID сохранённого сербского выпуска, чтобы увидеть предпросмотр.',
      enableHint:'Доставка новых выпусков начинается только после включения. Глобальная остановка доставки действует и для Viber.',
      sourceHint:'Названия источников убраны из короткой публикации; ссылки остаются отдельными.',
      loadingError:'Не удалось загрузить настройки.',
      testTitle:'Пробное сообщение', testButton:'Отправить тест в Viber',
      testHelp:'Отправляет одно пробное сообщение в этот канал. Не публикует дайджест и не меняет автоматическую доставку.',
      testConfirm:'Отправить одно пробное сообщение на сербском в канал Viber?',
      testConfirmDuplicate:'Результат предыдущего теста неизвестен. Новая попытка может создать дубликат. Всё равно отправить новое тестовое сообщение?',
      testSending:'Отправляем одно тестовое сообщение…', testSent:'Viber подтвердил приём тестового сообщения.',
      testRejected:'Viber отклонил тестовое сообщение. Автоматического повтора не будет.',
      testUnknown:'Результат тестового сообщения не подтверждён. Настройки обновлены; новая попытка может создать дубликат.',
      testUnknownNoRefresh:'Результат тестового сообщения не подтверждён, а состояние не обновлено. Не отправляйте тест повторно, пока не проверите статус.',
      testSendingState:'Тестовое сообщение ещё обрабатывается. Обновите состояние перед новой отправкой.',
      testConflict:'Настройки изменились. Состояние обновлено; тест автоматически не повторялся.',
      testConflictNoRefresh:'Настройки изменились, но состояние не удалось обновить. Тест не повторялся; обновите страницу перед новой попыткой.',
      testUnavailable:'Не удалось создать идентификатор тестового сообщения. Сообщение не отправлено.',
      noTest:'Тестовых сообщений пока нет.', testState_sent:'Отправлено и подтверждено',
      testState_rejected:'Отклонено', testState_unknown:'Результат не подтверждён', testState_sending:'Отправка выполняется',
      conflict:'Настройки изменились в другом окне. Обновите их перед повторной попыткой.', tokenSaved:'Токен сохранён. Проверьте канал перед подключением.',
      tokenSaveUnknown:'Результат сохранения токена не подтверждён. Обновите состояние перед повторной попыткой.', verified:'Канал проверен.',
      toggleRejected:'Изменение отклонено (HTTP 422). Настройки обновлены; проверьте состояние перед повторной попыткой.',
      toggleRejectedNoRefresh:'Изменение отклонено (HTTP 422), но не удалось обновить настройки. Обновите состояние перед новым действием.',
      toggleUnknown:'Результат изменения не подтверждён (HTTP {status}). Настройки обновлены; проверьте состояние перед повторной попыткой.',
      toggleUnknownNoRefresh:'Результат изменения не подтверждён (HTTP {status}). Не удалось обновить настройки; проверьте состояние вручную перед повторной попыткой.',
      conflictNoRefresh:'Настройки изменились в другом окне, но их не удалось обновить. Обновите состояние перед повторной попыткой.',
      verifyError:'Проверка канала не подтверждена.', connected:'Webhook зарегистрирован. Ожидается подтверждение входящего callback.',
      connectError:'Подключение webhook не подтверждено.', enabled:'Доставка в Viber включена для новых выпусков.', disabled:'Доставка в Viber отключена.',
      previewError:'Не удалось загрузить предпросмотр.', selectSender:'Выберите superadmin-отправителя',
      senderRequired:'Выберите отправителя и повторно проверьте канал.', notVerified:'Канал нужно проверить с текущим токеном.',
      webhookPending:'Ожидается подтверждение callback.', ready:'Готово', enabledStatus:'Включена', disabledStatus:'Выключена',
      verifiedAt:'Проверен', enabledFrom:'Включена с', lastDelivery:'Последняя доставка', noDelivery:'Доставок пока нет',
      partOne:'часть', partFew:'части', partMany:'частей',
      delivery_waiting_edition:'Ожидает выпуска', delivery_ready:'Готово к отправке', delivery_sending:'Отправка',
      delivery_retry_wait:'Ожидает повтора', delivery_completed:'Доставлено', delivery_rejected:'Отклонено',
      delivery_unknown:'Доставка не подтверждена', delivery_exhausted:'Попытки исчерпаны',
      delivery_configuration_changed:'Настройки изменились', delivery_cancelled:'Отменено',
      partUnit:'единиц UTF-16', byteUnit:'байт JSON', previewPart:'Часть', budget:'Лимит',
      previewIdRequired:'Введите ID выпуска.', noSend:'Предпросмотр не отправляет сообщения.', retryLoad:'Повторить загрузку', errorStatus:'Состояние недоступно.'
    },
    'sr-Latn': {
      heading:'Viber · Srpski', loading:'Učitavanje podešavanja…', overview:'Status veze', credential:'Token kanala', channel:'Kanal', sender:'Pošiljalac',
      tokenLabel:'Token za kanal', tokenPlaceholder:'Unesite novi token', tokenHelp:'Token se čuva šifrovano. Vrednost se nikada ponovo ne prikazuje.',
      configured:'Token je sačuvan', missing:'Token nije podešen', saveToken:'Sačuvaj token', verify:'Proveri kanal', connect:'Poveži webhook',
      enable:'Uključi Viber dostavu', disable:'Isključi Viber dostavu', refresh:'Osveži', previewTitle:'Pregled sačuvanog izdanja',
      editionLabel:'ID srpskog izdanja', editionPlaceholder:'Unesite ID izdanja', preview:'Prikaži pregled',
      noPreview:'Unesite ID sačuvanog srpskog izdanja da biste videli pregled.',
      enableHint:'Dostava za nova izdanja počinje tek nakon uključivanja. Globalno zaustavljanje dostave važi i za Viber.',
      sourceHint:'Nazivi izvora su izostavljeni iz kratke objave; linkovi ostaju odvojeni.',
      loadingError:'Podešavanja nisu učitana.',
      testTitle:'Probna poruka', testButton:'Pošalji probnu poruku',
      testHelp:'Šalje jednu probnu poruku u ovaj kanal. Ne objavljuje dnevni pregled i ne menja automatsku dostavu.',
      testConfirm:'Poslati jednu probnu poruku na srpskom na Viber kanal?',
      testConfirmDuplicate:'Ishod prethodnog testa nije poznat. Novi pokušaj može poslati duplikat. Ipak poslati novu probnu poruku?',
      testSending:'Šalje se jedna probna poruka…', testSent:'Viber je potvrdio prijem probne poruke.',
      testRejected:'Viber je odbio probnu poruku. Automatsko ponavljanje neće biti izvršeno.',
      testUnknown:'Ishod probne poruke nije potvrđen. Podešavanja su osvežena; novi pokušaj može poslati duplikat.',
      testUnknownNoRefresh:'Ishod probne poruke nije potvrđen, a stanje nije osveženo. Ne šaljite test ponovo dok ne proverite status.',
      testSendingState:'Probna poruka se još obrađuje. Osvežite stanje pre novog slanja.',
      testConflict:'Podešavanja su promenjena. Stanje je osveženo; test nije automatski ponovljen.',
      testConflictNoRefresh:'Podešavanja su promenjena, ali stanje nije osveženo. Test nije ponovljen; osvežite stranicu pre novog pokušaja.',
      testUnavailable:'Nije moguće napraviti ID probne poruke. Poruka nije poslata.',
      noTest:'Još nema probnih poruka.', testState_sent:'Poslato i potvrđeno',
      testState_rejected:'Odbijeno', testState_unknown:'Ishod nije potvrđen', testState_sending:'Slanje je u toku',
      conflict:'Podešavanja su promenjena drugde. Osvežite ih pre novog pokušaja.', tokenSaved:'Token je sačuvan. Proverite kanal pre povezivanja.',
      tokenSaveUnknown:'Ishod čuvanja tokena nije potvrđen. Osvežite status pre novog pokušaja.', verified:'Kanal je proveren.',
      toggleRejected:'Izmena je odbijena (HTTP 422). Podešavanja su osvežena; proverite stanje pre novog pokušaja.',
      toggleRejectedNoRefresh:'Izmena je odbijena (HTTP 422), ali podešavanja nisu osvežena. Osvežite stanje pre nove radnje.',
      toggleUnknown:'Ishod izmene nije potvrđen (HTTP {status}). Podešavanja su osvežena; proverite stanje pre novog pokušaja.',
      toggleUnknownNoRefresh:'Ishod izmene nije potvrđen (HTTP {status}). Podešavanja nisu osvežena; ručno proverite stanje pre novog pokušaja.',
      conflictNoRefresh:'Podešavanja su promenjena drugde, ali nisu ponovo učitana. Osvežite stanje pre novog pokušaja.',
      verifyError:'Provera kanala nije potvrđena.', connected:'Webhook je registrovan. Sačekajte potvrdu dolaznog callback-a.',
      connectError:'Webhook nije potvrđeno povezan.', enabled:'Viber dostava je uključena za nova izdanja.', disabled:'Viber dostava je isključena.',
      previewError:'Pregled nije učitan.', selectSender:'Izaberite superadmin pošiljaoca',
      senderRequired:'Izaberite pošiljaoca pa ponovo proverite kanal.', notVerified:'Kanal treba proveriti trenutnim tokenom.',
      webhookPending:'Čeka se potvrda callback-a.', ready:'Spremno', enabledStatus:'Uključeno', disabledStatus:'Isključeno',
      verifiedAt:'Proveren', enabledFrom:'Uključeno od', lastDelivery:'Poslednja dostava', noDelivery:'Još nema dostava',
      partOne:'deo', partFew:'dela', partMany:'delova',
      delivery_waiting_edition:'Čeka se izdanje', delivery_ready:'Spremno za slanje', delivery_sending:'Slanje je u toku',
      delivery_retry_wait:'Čeka se novi pokušaj', delivery_completed:'Dostavljeno', delivery_rejected:'Odbijeno',
      delivery_unknown:'Dostava nije potvrđena', delivery_exhausted:'Iscrpljeni su svi pokušaji',
      delivery_configuration_changed:'Podešavanja su promenjena', delivery_cancelled:'Otkazano',
      partUnit:'UTF-16 jedinica', byteUnit:'JSON bajtova', previewPart:'Deo', budget:'Budžet',
      previewIdRequired:'Unesite ID izdanja.', noSend:'Pregled ne šalje poruke.', retryLoad:'Pokušaj ponovo', errorStatus:'Status nije dostupan.'
    }
  };
  window.viberSettingsText = (key: string): string => viberLabels[locale][key] || key;
  const nativeFetch = window.fetch.bind(window);
  window.serbianCountForm = (number: number, one: string, few: string, many: string): string => {
    const n = Math.abs(Math.trunc(Number(number) || 0));
    const lastTwo = n % 100, last = n % 10;
    return lastTwo >= 11 && lastTwo <= 14 ? many : last === 1 ? one : last >= 2 && last <= 4 ? few : many;
  };
  const srErrors: Record<number, string> = {400:'Proverite unete podatke.',401:'Prijavite se ponovo.',403:'Nemate dozvolu za ovu radnju.',404:'Traženi podatak nije pronađen.',409:'Podaci su promenjeni. Osvežite ih i pokušajte ponovo.',422:'Proverite unete podatke.',429:'Previše zahteva. Pokušajte ponovo kasnije.',503:'Usluga trenutno nije dostupna.'};
  // Backend detail text is matched only against known, source-owned errors.
  // Unknown detail text is never displayed as Serbian presentation copy.
  const knownErrors: Record<string, string> = {
    'Article processing is disabled':'Obrada članaka je isključena.',
    'Telegram delivery is disabled':'Slanje na Telegram je isključeno.',
    'Configure AI before starting processing':'Podesite AI pre pokretanja obrade.',
    'Configure Telegram before starting delivery':'Podesite Telegram pre slanja.',
    'Integration configuration unavailable':'Podešavanja integracije trenutno nisu dostupna.',
    'Mapping was saved but private category cache invalidation failed; do not retry automatically':'Mapiranje je sačuvano, ali osvežavanje keša kategorija nije uspelo. Nemojte automatski ponavljati radnju.',
    'unsupported source type':'Ovaj tip izvora nije podržan.',
    'Article not found':'Članak nije pronađen.',
    'Digest not found':'Izdanje nije pronađeno.',
    'Public data unavailable':'Javni podaci trenutno nisu dostupni.',
    'Search query must be at least 2 characters':'Upit za pretragu mora da sadrži najmanje 2 znaka.',
  };
  const safeCode = (value: unknown): string => typeof value === 'string' && /^[A-Za-z0-9_.-]{1,64}$/.test(value) ? value : '';
  const statusText = (status: number, code: unknown, detail: string): string => (knownErrors[detail] || srErrors[status] || `Zahtev nije uspeo (HTTP ${status}).`) + (safeCode(code) ? ` [${code}]` : '');
  window.presentError = (error: unknown): string => {
    const info = error as {message?: string; code?: unknown} | null | undefined;
    if (locale !== 'sr-Latn') return info && info.message ? info.message : String(error || '');
    const text = info && info.message || '';
    const allowed = [...Object.values(srErrors), ...Object.values(knownErrors)].some(message => text === message || text.startsWith(message + ' [')) || /^Zahtev nije uspeo \(HTTP [0-9]{3}\)\.( \[[A-Za-z0-9_.-]{1,64}\])?$/.test(text);
    return allowed ? text : 'Ishod nije potvrđen. Proverite stanje pre ponovnog pokušaja.' + (safeCode(info?.code) ? ` [${safeCode(info?.code)}]` : '');
  };
  window.presentMessage = (message: string | undefined, code: unknown, success = false): unknown => locale === 'sr-Latn'
    ? (success ? 'Uspešno završeno.' : 'Ishod nije potvrđen. Proverite stanje pre ponovnog pokušaja.' + (safeCode(code) ? ` [${code}]` : ''))
    : (message || code || '');
  window.fetch = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const raw = input instanceof Request ? input.url : String(input);
    const url = new URL(raw, window.location.href);
    if (url.origin === location.origin && url.pathname.startsWith('/api/public/') && !url.pathname.startsWith('/api/public/v2/stories')) {
      url.searchParams.set('locale', locale);
      input = input instanceof Request ? new Request(url, input) : url.toString();
    }
    return nativeFetch(input, init).then(response => {
      if (locale !== 'sr-Latn' || url.origin !== location.origin || response.ok) return response;
      const sanitized = async () => {
        let data: Record<string, unknown> = {};
        try { const parsed = await response.clone().json(); if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) data = parsed as Record<string, unknown>; } catch (_) {}
        const code = safeCode(data.code) || safeCode(data.error_code);
        const message = statusText(response.status, code, typeof data.detail === 'string' ? data.detail : '');
        const copy: Record<string, unknown> & {detail: string; message: string} = {...data, detail: message, message};
        if (typeof copy.error === 'string' && !safeCode(copy.error)) copy.error = message;
        return copy;
      };
      return new Proxy(response, {get(target, property) {
        if (property === 'json') return sanitized;
        if (property === 'text') return async () => {
          const data = await sanitized();
          return (target.headers.get('content-type') || '').includes('json') ? JSON.stringify(data) : data.detail;
        };
        const value = Reflect.get(target, property, target);
        return typeof value === 'function' ? value.bind(target) : value;
      }});
    });
  };
  // Public reading pages carry Serbian in the path (/sr/...); other pages keep ?locale=.
  const publicPage = /^\/(?:$|list$|search$|stories$|article\/|digest\/)/;
  const unprefixed = (path: string): string => path.startsWith('/sr/') ? path.slice(3) : path;
  const localize = (url: URL, target: string): URL => {
    if (url.origin !== location.origin) return url;
    const path = unprefixed(url.pathname);
    if (!publicPage.test(path)) { url.searchParams.set('locale', target); return url; }
    url.searchParams.delete('locale');
    url.pathname = target === 'sr-Latn' ? '/sr' + path : path;
    return url;
  };
  window.localizedURL = (raw: string): string => localize(new URL(raw, location.href), locale).toString();
  type Field = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;
  const saved = new WeakMap<Field, string>();
  const fieldValue = (field: Field) => field.type === 'checkbox' ? String((field as HTMLInputElement).checked) : field.value;
  window.acceptForm = form => {
    form.querySelectorAll<Field>('input, textarea, select').forEach(field => saved.set(field, fieldValue(field)));
  };
  function hasChanges(): boolean {
    // Only persistent editors participate. Filters, previews and immediate switches have no draft.
    const fields = document.querySelectorAll<Field>(
      'form[data-editor] :is(input, textarea, select), #viber-token, #viber-sender, #wizard form :is(input, select, textarea)'
    );
    return Array.from(fields).some(field => {
      if (field.closest('dialog:not([open]), #claim[hidden], #wizard[hidden]')) return false;
      if (field.type === 'password' || field.type === 'file') return Boolean(field.value);
      if (saved.has(field)) return fieldValue(field) !== saved.get(field);
      if (field.type === 'checkbox') {
        const checkbox = field as HTMLInputElement;
        return checkbox.checked !== checkbox.defaultChecked;
      }
      if (field.type === 'select-one') {
        return Array.from((field as HTMLSelectElement).options).some(option => option.defaultSelected) ?
          Array.from((field as HTMLSelectElement).options).some(option => option.defaultSelected !== option.selected) :
          (field as HTMLSelectElement).selectedIndex > 0;
      }
      return field.value !== (field as HTMLInputElement).defaultValue;
    });
  }
  document.addEventListener('click', event => {
    const link = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>('a[href]') : null;
    if (!link) return;
    const url = new URL(link.href, location.href);
    if (url.origin !== location.origin) return;
    const explicit = url.searchParams.get('locale');
    if (publicPage.test(url.pathname)) {
      // A bare reading link follows the current language; an explicit ?locale= picks one.
      const target = explicit === 'ru' || explicit === 'sr-Latn' ? explicit : explicit === null ? locale : '';
      if (target) link.href = localize(url, target).toString();
    } else if (/^\/(?:admin(?:\/|$)|setup$|login$)/.test(url.pathname) && explicit === null) {
      url.searchParams.set('locale', locale); link.href = url.toString();
    }
  }, true);
  document.addEventListener('DOMContentLoaded', () => {
    const themeToggle = document.querySelector<HTMLButtonElement>('#admin-theme-toggle');
    if (themeToggle) {
      const root = document.documentElement;
      const system = window.matchMedia('(prefers-color-scheme: dark)');
      let followSystem = true;
      try { followSystem = !localStorage.getItem('theme'); } catch (_) {}
      const isDark = () => root.hasAttribute('dark-mode') || (!root.hasAttribute('light-mode') && system.matches);
      const syncTheme = () => themeToggle.setAttribute('aria-pressed', String(isDark()));
      themeToggle.addEventListener('click', () => {
        followSystem = false;
        const dark = !isDark();
        root.toggleAttribute('dark-mode', dark);
        root.toggleAttribute('light-mode', !dark);
        try { localStorage.setItem('theme', dark ? 'dark' : 'light'); } catch (_) {}
        syncTheme();
      });
      system.addEventListener('change', () => {
        if (followSystem) root.toggleAttribute('dark-mode', system.matches);
        syncTheme();
      });
      syncTheme();
    }

    const host = document.querySelector<HTMLElement>('[data-language-switch]');
    if (!host) return;
    host.classList.add('lang-switcher');
    host.setAttribute('role', 'group');
    host.setAttribute('aria-label', locale === 'ru' ? 'Язык интерфейса' : 'Jezik interfejsa');
    for (const [value, label, accessibleLabel] of [['ru', 'RU', 'Русский'], ['sr-Latn', 'SR', 'Srpski (latinica)']]) {
      const button = document.createElement('button');
      button.type = 'button';
      button.value = value;
      button.className = 'lang-btn' + (value === locale ? ' active' : '');
      button.textContent = label;
      button.setAttribute('lang', value);
      button.setAttribute('aria-label', accessibleLabel);
      button.setAttribute('aria-pressed', String(value === locale));
      button.addEventListener('click', async () => {
        if (value === locale) return;
        if (hasChanges()) {
          const question = locale === 'ru' ? 'Есть несохранённые изменения. Сменить язык?' : 'Imate nesačuvane izmene. Promeniti jezik?';
          const accepted = window.NewsAggregator ? await window.NewsAggregator.confirmAction(question) : confirm(question);
          if (!accepted) return;
        }
        let url = new URL(location.href);
        if (host.dataset.editionSwitch === 'true') {
          const target = value === 'ru' ? host.dataset.localeRu : host.dataset.localeSr;
          if (!target) { alert(locale === 'ru' ? 'Выпуск на выбранном языке недоступен.' : 'Izdanje na izabranom jeziku nije dostupno.'); return; }
          url = new URL(target, location.href);
        } else { url = localize(url, value); }
        document.cookie = 'news_locale=' + encodeURIComponent(value) + '; Path=/; SameSite=Lax; Max-Age=31536000' + (location.protocol === 'https:' ? '; Secure' : '');
        location.assign(url.toString());
      });
      host.append(button);
    }
  });
})();
