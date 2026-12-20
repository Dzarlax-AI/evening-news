async function readApiResponse(response) {
    if (typeof response.text !== 'function') {
        // Compatibility for test doubles and older embedded callers.
        try { return await response.json(); } catch (_) { return {}; }
    }
    const body = await response.text();
    if (!body) return {};
    try {
        const data = JSON.parse(body);
        return data;
    } catch (_) {
        const message = sharedLabel(`Сервер вернул некорректный ответ (HTTP ${response.status}).`, `Server je vratio neispravan odgovor (HTTP ${response.status}).`);
        if (response.ok) throw new Error(message);
        return {detail: message};
    }
}

async function apiRequest(url, options = {}) {
    const {onJobUpdate, ...request} = options;
    const headers = new Headers(request.headers);
    if (typeof request.body === 'string' && !headers.has('Content-Type')) {
        headers.set('Content-Type', 'application/json');
    }
    const response = await fetch(url, {...request, headers});
    const data = await readApiResponse(response);
    if (!response.ok) {
        throw Object.assign(new Error(data?.detail || 'HTTP ' + response.status), {status: response.status});
    }
    return resolveBackgroundResponse(response, data, onJobUpdate);
}

const backgroundPollControllers = new Set();
window.addEventListener('pagehide', () => {
    for (const controller of backgroundPollControllers) controller.abort();
    backgroundPollControllers.clear();
});

// A static host can serve the original script even on a translated page.
function sharedLabel(ru, sr) {
    return document.documentElement?.lang === 'sr-Latn' ? sr : ru;
}

let workerRevision = 0;
async function checkWorker() {
    const notice = document.getElementById('background-worker-notice');
    if (!notice) return;
    const revision = ++workerRevision;
    notice.textContent = '';
    try {
        const response = await fetch('/api/v1/process/status');
        const data = await readApiResponse(response);
        if (!response.ok || typeof data.worker_available !== 'boolean') throw Error();
        if (workerRevision === revision) updateWorkerNotice(data.worker_available);
    } catch {
        if (workerRevision !== revision) return;
        notice.replaceChildren(sharedLabel('Не удалось проверить обработчик.', 'Nije moguće proveriti pozadinski proces.') + ' ', window.NewsAggregator.button(sharedLabel('Повторить', 'Pokušaj ponovo'), checkWorker));
    }
}

function updateWorkerNotice(available) {
    workerRevision++;
    let notice = document.getElementById('background-worker-notice');
    if (!notice) return;
    notice.textContent = available
        ? ''
        : sharedLabel('Фоновый обработчик не отвечает. Принятые задания останутся в очереди до его восстановления.', 'Pozadinski proces ne odgovara. Prihvaćeni zadaci ostaće u redu čekanja dok se ponovo ne pokrene.');
}

async function resolveBackgroundResponse(response, data, onUpdate) {
    const available = data?.queue_stats?.worker_available ?? data?.worker_available;
    if (typeof available === 'boolean') updateWorkerNotice(available);
    if (response.status !== 202 || !data || !data.job_id || !data.status_url) return data;

    let delay = 1200;
    onUpdate?.({status: 'queued', worker_available: null});
    while (!window.__eveningNewsLeaving) {
        await new Promise(resolve => setTimeout(resolve, delay));
        if (window.__eveningNewsLeaving) break;
        const controller = new AbortController();
        backgroundPollControllers.add(controller);
        let poll;
        try {
            poll = await fetch(data.status_url, {credentials: 'include', signal: controller.signal});
            if (poll.status === 401 || poll.status === 403) throw new Error(sharedLabel('Сеанс администратора истёк во время проверки задания.', 'Administratorska sesija je istekla tokom provere zadatka.'));
            const job = await readApiResponse(poll);
            if (!poll.ok) throw new Error(job.detail || sharedLabel(`Не удалось проверить статус задания (${poll.status}).`, `Provera statusa zadatka nije uspela (${poll.status}).`));
            if (!['queued', 'running', 'interrupted', 'succeeded', 'failed', 'delivery_unknown'].includes(job.status)) {
                throw new Error(sharedLabel(`Некорректный ответ о статусе задания (HTTP ${poll.status}).`, `Neispravan odgovor o statusu zadatka (HTTP ${poll.status}).`));
            }
            if (typeof job.worker_available === 'boolean') updateWorkerNotice(job.worker_available);
            if (job.status === 'interrupted') {
                onUpdate?.({...job, message: sharedLabel('Ожидаем возобновления задания…', 'Čeka se da pozadinski proces nastavi zadatak...')});
                delay = Math.min(8000, Math.round(delay * 1.5));
                continue;
            }
            onUpdate?.(job);
            if (['succeeded', 'failed', 'delivery_unknown'].includes(job.status)) {
                const resultStatus = job.result && job.result.status;
                const processingResult = job.result || {};
                const articleOutcomes = job.result && job.result.article_outcomes;
                const articleFailure = Array.isArray(articleOutcomes) && articleOutcomes.some(
                    item => item && item.state !== 'completed'
                );
                const nonSuccess = ['warning', 'deferred', 'rejected', 'exhausted', 'retry_wait', 'incomplete', 'busy', 'delivery_disabled', 'processing_disabled', 'delivery_unknown', 'dry_run'];
                let message;
                if (job.status === 'delivery_unknown' || resultStatus === 'delivery_unknown') {
                    message = sharedLabel('Результат доставки неизвестен. Сообщение не отправляли повторно.', 'Ishod slanja nije poznat. Poruka nije ponovo poslata.');
                } else if (resultStatus === 'delivery_disabled') {
                    message = sharedLabel('Доставка отключена.', 'Dostava je isključena.');
                } else if (resultStatus === 'processing_disabled') {
                    message = sharedLabel('Обработка отключена.', 'Obrada je isključena.');
                } else if (resultStatus === 'dry_run') {
                    message = sharedLabel('Пробный запуск завершён без изменения статей.', 'Probno pokretanje je završeno bez izmene članaka.');
                } else if (resultStatus === 'retry_wait' || resultStatus === 'busy'
                    || processingResult.retryable === true) {
                    message = sharedLabel('Некоторые статьи нужно обработать повторно.', 'Neki članci zahtevaju novi pokušaj. Pogledajte detalje.');
                } else if (resultStatus === 'deferred') {
                    message = sharedLabel('Задание отложено. Следующая попытка состоится позже.', 'Rad je odložen i biće ponovo pokušan kasnije.');
                } else if (resultStatus === 'rejected' || resultStatus === 'exhausted'
                    || articleFailure) {
                    message = sharedLabel('Часть статей не обработана. Проверьте результаты задания.', 'Zadatak je završen sa ishodima po članku. Pogledajte detalje.');
                } else if (resultStatus === 'warning' || resultStatus === 'incomplete'
                    || processingResult.settled === false) {
                    message = sharedLabel('Задание завершено с предупреждениями или выполнено частично.', 'Zadatak je završen sa upozorenjima ili nepotpunim radom.');
                }
                return {
                    ...job,
                    success: job.status === 'succeeded'
                        && processingResult.success !== false
                        && processingResult.settled !== false
                        && processingResult.retryable !== true
                        && !nonSuccess.includes(resultStatus)
                        && !articleFailure,
                    message,
                };
            }
        } catch (error) {
            if (error.name === 'AbortError' && controller.signal.aborted) break;
            throw error;
        } finally {
            backgroundPollControllers.delete(controller);
        }
        delay = Math.min(8000, Math.round(delay * 1.5));
    }
    return {...data, success: false, status: 'queued', left_while_running: true};
}

window.resolveBackgroundResponse = resolveBackgroundResponse;
window.readApiResponse = readApiResponse;
window.addEventListener('pagehide', () => { window.__eveningNewsLeaving = true; });

window.addEventListener('pageshow', () => { window.__eveningNewsLeaving = false; });

window.NewsAggregator = (() => {
    function el(tag, text, className) {
        const element = document.createElement(tag);
        if (text != null) element.textContent = String(text);
        if (className) element.className = className;
        return element;
    }

    function button(label, action, className = 'btn btn--secondary') {
        const control = el('button', label, className);
        control.type = 'button';
        control.addEventListener('click', action);
        return control;
    }

    function loadError(container, retry) {
        container.replaceChildren(el('span', sharedLabel('Не удалось загрузить данные.', 'Podaci nisu učitani.'), 'danger'), button(sharedLabel('Повторить', 'Pokušaj ponovo'), retry));
    }

    let dismiss;
    function showNotification(message, type) {
        const notice = document.getElementById('admin-notification');
        if (!notice) return;
        clearTimeout(dismiss);
        notice.dataset.type = type || 'info';
        notice.textContent = message;
        dismiss = setTimeout(() => { notice.textContent = ''; }, 6000);
    }

    function confirmAction(message, option) {
        const dialog = document.getElementById('action-confirm');
        if (dialog.open) return Promise.resolve(false);
        const checkbox = dialog.querySelector('input');
        checkbox.checked = false;
        checkbox.parentElement.hidden = !option;
        checkbox.nextElementSibling.textContent = option?.label || '';
        dialog.querySelector('p').textContent = message;
        dialog.returnValue = '';
        return new Promise(resolve => {
            dialog.addEventListener('close', () => {
                if (option) option.checked = checkbox.checked;
                resolve(dialog.returnValue === 'confirm');
            }, {once: true});
            dialog.showModal();
        });
    }

    function formatTime(value, compact = false) {
        if (!value || String(value).startsWith('0001-')) return '—';
        // The repositories return UTC timestamps without an offset.
        const date = new Date(/[zZ]|[+-]\d\d:\d\d$/.test(value) ? value : value + 'Z');
        if (!Number.isFinite(date.getTime())) return '—';
        const locale = document.documentElement.lang;
        if (!compact) return date.toLocaleString(locale, {dateStyle: 'short', timeStyle: 'short'});
        const day = date.toDateString() === new Date().toDateString() ? sharedLabel('сегодня', 'danas') :
            date.toLocaleDateString(locale, {day: 'numeric', month: 'short'}).replace(/\.$/, '');
        return day + ', ' + date.toLocaleTimeString(locale, {hour: '2-digit', minute: '2-digit'});
    }

    const dollars = new Intl.NumberFormat('en-US', {
        minimumFractionDigits: 2, maximumFractionDigits: 2, useGrouping: false
    });
    function formatUSD(value) {
        if (!Number.isFinite(value)) return '—';
        return value > 0 && value < .01 ? '< $0.01' : '$' + dollars.format(value);
    }

    function taskName(name) {
        return ({
            news_processing: sharedLabel('Сбор новостей', 'Prikupljanje vesti'), news_digest: sharedLabel('Сбор и выпуск', 'Prikupljanje i izdavanje'),
            telegram_digest: sharedLabel('Рассылка дайджеста', 'Slanje pregleda'),
            reprocess_failed: sharedLabel('Повторная обработка', 'Ponovna obrada')
        })[name] || name;
    }

    function sourceHasError(source) {
        return source.error_count > 0 || Boolean(source.last_error?.trim());
    }

    function httpURL(raw) {
        try {
            const url = new URL(raw);
            if (url.protocol === 'http:' || url.protocol === 'https:') return url.href;
        } catch { /* Keep malformed URLs as plain text. */ }
        return null;
    }

    // Associate compact table rows with visible field names on narrow screens.
    function tableRow(table, values) {
        const row = el('tr');
        values.forEach((value, index) => {
            const cell = el('td');
            cell.dataset.label = table.tHead.rows[0].cells[index].textContent;
            cell.append(value ?? '—');
            row.append(cell);
        });
        return row;
    }

    return {apiRequest, readApiResponse, resolveBackgroundResponse, showNotification, loadError,
        el, button, confirmAction, formatTime, compactTime: value => formatTime(value, true), formatUSD, taskName, sourceHasError, httpURL, tableRow};
})();

document.addEventListener('DOMContentLoaded', () => {
    function revealSelection() {
        for (const selector of ['.admin-sections', '.admin-tabs']) {
            const menu = document.querySelector(selector);
            const active = menu?.querySelector('[aria-current="page"], [aria-current="location"]');
            if (active && menu.scrollWidth > menu.clientWidth) {
                const rect = active.getBoundingClientRect();
                const bounds = menu.getBoundingClientRect();
                if (rect.left < bounds.left || rect.right > bounds.right) {
                    menu.scrollLeft += rect.left - bounds.left - (bounds.width - rect.width) / 2;
                }
            }
        }
    }
    const sections = document.querySelector('.admin-sections');
    const tools = document.querySelector('.admin-tools');
    if (sections && tools) {
        const compact = window.matchMedia('(max-width: 1120px)');
        const alignNavigation = () => {
            const focused = document.activeElement;
            if (compact.matches) sections.before(tools);
            else sections.after(tools);
            if (tools.contains(focused)) focused.focus({preventScroll: true});
        };
        alignNavigation();
        compact.addEventListener('change', alignNavigation);
        void checkWorker();
        window.addEventListener('load', revealSelection);
        window.addEventListener('hashchange', () => requestAnimationFrame(revealSelection));
    }
    document.querySelectorAll('a[href^="#"]').forEach(anchor => {
        anchor.addEventListener('click', event => {
            if (event.defaultPrevented || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
            const target = document.getElementById(anchor.hash.slice(1));
            if (!target) return;
            event.preventDefault();
            const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
            target.scrollIntoView({behavior: reduced ? 'instant' : 'smooth', block: 'start'});
        });
    });
});
