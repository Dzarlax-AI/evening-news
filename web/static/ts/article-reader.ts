interface ReaderMedia {
  type?: string;
  url?: string | null;
  filename?: string;
  thumbnail_url?: string;
  thumbnail?: string;
}
interface ReaderCategory {
  name?: string;
  display_name?: string;
  ai_category?: string;
  category?: string;
  confidence?: number;
  color?: string;
  mapped_to?: string;
}
interface ReaderArticle {
  id?: number;
  title?: string;
  summary?: string;
  content?: string;
  source_name?: string;
  published_at?: string;
  url?: string;
  category?: string;
  categories?: ReaderCategory[];
  ai_categories?: ReaderCategory[];
  is_advertisement?: boolean;
  ad_reasoning?: string;
  ad_markers?: string[];
  image_url?: string;
  primary_image?: string;
  media_files?: ReaderMedia[];
}
interface Window {
  articleReader: {
    render(article: ReaderArticle): void;
    reset(): void;
    safeURL(value: unknown): string;
    navigate(direction: number): boolean;
    fullscreen(): void;
  };
  navigateGallery(direction: number): void;
  toggleFullscreen(): void;
  toggleContentSpoiler(): void;
  localizedURL(raw: string): string;
}
(() => {
  const el = (id: string): HTMLElement => document.getElementById(id)!;
  const root = (): HTMLElement => document.querySelector('[data-article-reader]')!;
  let fallback = '';
  let fallbackAttempted = false;
  let failedImages = new Set<string>();
  let activeArticleId: number | null = null;
  let relatedController: AbortController | null = null;
  let relatedGeneration = 0;

  interface RelatedNewsItem {
    id: number;
    title: string;
    source_name?: string;
    published_at?: string;
    article_url: string;
    token: string;
  }

  const isSerbianLocale = (): boolean => document.documentElement.lang === 'sr-Latn';
  const safeInternalArticleURL = (value: unknown): string => {
    if (typeof value !== 'string') return '';
    return /^(?:\/sr)?\/article\/\d+$/.test(value) ? value : '';
  };
  const formatRelatedDate = (raw?: string): string => {
    if (!raw) return '';
    const parsed = new Date(/(?:Z|[+-]\d\d:\d\d)$/i.test(raw) ? raw : raw + 'Z');
    if (isNaN(parsed.valueOf())) return '';
    const pad = (n: number): string => String(n).padStart(2, '0');
    return `${pad(parsed.getUTCDate())}.${pad(parsed.getUTCMonth() + 1)}.${parsed.getUTCFullYear()}`;
  };
  const clearRelated = (preserveRefreshState = false): void => {
    relatedGeneration++;
    if (relatedController) {
      relatedController.abort();
      relatedController = null;
    }
    activeArticleId = null;
    const section = document.getElementById('articleRelated');
    const list = document.getElementById('articleRelatedList');
    const live = document.getElementById('articleRelatedLive');
    const retry = document.querySelector<HTMLButtonElement>('#articleRelatedRetry');
    if (list) list.replaceChildren();
    if (preserveRefreshState) return;
    if (live) {
      live.textContent = '';
      live.hidden = true;
    }
    if (section) section.hidden = true;
    if (retry) {
      retry.hidden = true;
      retry.onclick = null;
    }
  };
  const submitRelatedFeedback = async (
    sourceId: number,
    item: RelatedNewsItem,
    button: HTMLButtonElement,
    statusEl: HTMLElement,
    gen: number,
    signal: AbortSignal
  ): Promise<void> => {
    const sr = isSerbianLocale();
    const live = document.getElementById('articleRelatedLive');
    if (live) {
      live.textContent = '';
      live.hidden = true;
    }
    button.disabled = true;
    statusEl.textContent = sr ? 'Čuvanje…' : 'Сохраняем…';
    statusEl.className = 'article-related-item-status';
    try {
      const response = await fetch(`/api/public/article/${sourceId}/related/feedback`, {
        method: 'POST',
        credentials: 'same-origin',
        cache: 'no-store',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ related_article_id: item.id, token: item.token }),
        signal
      });
      if (signal.aborted || gen !== relatedGeneration || activeArticleId !== sourceId) return;
      if (response.ok) {
        button.dataset.saved = 'true';
        button.textContent = sr ? 'Sačuvano' : 'Отправлено';
        statusEl.textContent = sr ? 'Povratna informacija je sačuvana.' : 'Отзыв сохранён.';
        statusEl.className = 'article-related-item-status is-saved';
        return;
      }
      button.disabled = false;
      if (response.status === 403) {
        const refreshedMsg = sr
          ? 'Veza je istekla — lista je osvežena, kliknite ponovo.'
          : 'Ссылка устарела — список обновлён, нажмите ещё раз.';
        await loadRelated(sourceId, false, refreshedMsg);
        return;
      }
      let errText = sr ? 'Greška pri čuvanju. Pokušajte ponovo.' : 'Не удалось сохранить. Повторите попытку.';
      if (response.status === 429) {
        errText = sr ? 'Previše zahteva. Pokušajte kasnije.' : 'Слишком много запросов. Попробуйте позже.';
      }
      statusEl.textContent = errText;
      statusEl.className = 'article-related-item-status is-error';
    } catch (err) {
      if ((err as Error)?.name === 'AbortError' || signal.aborted || gen !== relatedGeneration || activeArticleId !== sourceId) return;
      button.disabled = false;
      statusEl.textContent = sr ? 'Greška mreže. Pokušajte ponovo.' : 'Ошибка сети. Повторите попытку.';
      statusEl.className = 'article-related-item-status is-error';
    }
  };
  const loadRelated = async (articleId: number, isAd: boolean, notice?: string): Promise<void> => {
    clearRelated(Boolean(notice));
    const section = document.getElementById('articleRelated');
    const list = document.getElementById('articleRelatedList');
    const live = document.getElementById('articleRelatedLive');
    const retry = document.querySelector<HTMLButtonElement>('#articleRelatedRetry');
    if (!section || !list || !Number.isInteger(articleId) || articleId < 1 || isAd) return;
    activeArticleId = articleId;
    const gen = ++relatedGeneration;
    const controller = new AbortController();
    relatedController = controller;
    const sr = isSerbianLocale();
    const endpoint = sr
      ? `/api/public/article/${articleId}/related?locale=sr-Latn`
      : `/api/public/article/${articleId}/related`;
    if (retry) retry.disabled = true;
    try {
      const response = await fetch(endpoint, {
        credentials: 'same-origin',
        cache: 'no-store',
        signal: controller.signal
      });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const data = await response.json() as { items?: RelatedNewsItem[] };
      if (controller.signal.aborted || gen !== relatedGeneration || activeArticleId !== articleId) return;
      const rawItems = Array.isArray(data?.items) ? data.items : [];
      const items = rawItems.filter(item =>
        item &&
        typeof item === 'object' &&
        Number.isInteger(item.id) &&
        item.id > 0 &&
        typeof item.title === 'string' &&
        item.title.trim() !== '' &&
        safeInternalArticleURL(item.article_url) !== '' &&
        typeof item.token === 'string' &&
        item.token !== ''
      ).slice(0, 3);
      if (items.length === 0) {
        if (notice) throw new Error('No replacement recommendations');
        return;
      }

      list.replaceChildren();
      for (const item of items) {
        const li = document.createElement('li');
        li.className = 'article-related-item';

        const main = document.createElement('div');
        main.className = 'article-related-main';

        const link = document.createElement('a');
        link.className = 'article-related-link';
        link.href = safeInternalArticleURL(item.article_url);
        link.textContent = item.title;
        main.append(link);

        const metaParts: string[] = [];
        const dateText = formatRelatedDate(item.published_at);
        if (dateText) metaParts.push(dateText);
        if (typeof item.source_name === 'string' && item.source_name.trim()) {
          metaParts.push(item.source_name.trim());
        }
        if (metaParts.length > 0) {
          const meta = document.createElement('div');
          meta.className = 'article-related-meta';
          meta.textContent = metaParts.join(' · ');
          main.append(meta);
        }

        const actions = document.createElement('div');
        actions.className = 'article-related-actions';

        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'article-related-feedback-btn';
        btn.textContent = sr ? 'Nije povezano' : 'Не связано';
        btn.setAttribute('aria-label', `${sr ? 'Nije povezano' : 'Не связано'}: ${item.title}`);

        const statusEl = document.createElement('span');
        statusEl.className = 'article-related-item-status';
        statusEl.setAttribute('role', 'status');
        statusEl.setAttribute('aria-live', 'polite');

        btn.addEventListener('click', () => {
          if (btn.disabled || btn.dataset.saved === 'true') return;
          void submitRelatedFeedback(articleId, item, btn, statusEl, gen, controller.signal);
        });

        actions.append(btn, statusEl);
        li.append(main, actions);
        list.append(li);
      }
      if (live && notice) {
        live.textContent = notice;
        live.hidden = false;
      }
      if (retry) {
        retry.hidden = true;
        retry.onclick = null;
      }
      section.hidden = false;
    } catch {
      if (!notice || controller.signal.aborted || gen !== relatedGeneration || activeArticleId !== articleId) return;
      if (live) {
        live.textContent = sr ? 'Nije moguće osvežiti listu.' : 'Не удалось обновить список.';
        live.hidden = false;
      }
      if (retry) {
        retry.hidden = false;
        retry.disabled = false;
        retry.onclick = () => void loadRelated(articleId, isAd, notice);
      }
      section.hidden = false;
    }
  };

  const safeURL = (value: unknown): string => {
    if (typeof value !== 'string') return '';
    try {
      const url = new URL(value);
      return (url.protocol === 'http:' || url.protocol === 'https:') && !url.username && !url.password ? url.href : '';
    } catch {
      return '';
    }
  };
  const playable = (type: string, url: string): boolean => {
    const path = new URL(url).pathname.toLowerCase();
    return (type === 'video' && /\.(mp4|webm|ogg)$/.test(path)) ||
      (type === 'audio' && /\.(mp3|wav|m4a|ogg|opus)$/.test(path));
  };
  const select = (index: number): void => {
    el('galleryImages').querySelectorAll('img').forEach((image, i) => {
      image.classList.toggle('active', i === index);
      if (i === index) image.loading = 'eager';
    });
    el('galleryThumbnails').querySelectorAll('button').forEach((button, i) => button.classList.toggle('active', i === index));
  };
  const addImage = (url: string, label: string, thumbnailURL = url): void => {
    const images = el('galleryImages');
    const thumbs = el('galleryThumbnails');
    const index = images.children.length;
    const image = document.createElement('img');
    image.src = url;
    image.alt = label;
    image.loading = index === 0 ? 'eager' : 'lazy';
    image.className = 'gallery-image' + (index === 0 ? ' active' : '');
    images.append(image);
    const button = document.createElement('button');
    button.type = 'button';
    button.dataset.imageIndex = String(index);
    button.className = 'gallery-thumbnail' + (index === 0 ? ' active' : '');
    button.setAttribute('aria-label', label);
    const thumbnail = document.createElement('img');
    thumbnail.src = thumbnailURL;
    thumbnail.loading = 'lazy';
    thumbnail.alt = '';
    button.append(thumbnail);
    thumbs.append(button);
    el('modalGallery').style.display = '';
  };
  const imageFailed = (image: HTMLImageElement): void => {
    const images = Array.from(el('galleryImages').querySelectorAll('img'));
    const index = images.indexOf(image);
    if (index < 0) {
      const button = image.closest<HTMLButtonElement>('button[data-image-index]');
      const original = button ? images[Number(button.dataset.imageIndex)] : null;
      if (original && image.src !== original.src) image.src = original.src;
      else if (button) button.hidden = true;
      return;
    }
    failedImages.add(image.src);
    const active = image.classList.contains('active');
    image.remove();
    el('galleryThumbnails').querySelectorAll('button')[index]?.remove();
    el('galleryThumbnails').querySelectorAll('button').forEach((button, i) => button.dataset.imageIndex = String(i));
    if (el('galleryImages').querySelector('img')) {
      if (active) select(0);
    } else if (!fallbackAttempted && fallback && !failedImages.has(fallback)) {
      fallbackAttempted = true;
      addImage(fallback, 'Image');
    } else {
      el('modalGallery').style.display = 'none';
      el('articleImageError').hidden = false;
    }
  };
  const navigate = (direction: number): boolean => {
    const images = Array.from(el('galleryImages').querySelectorAll('img'));
    if (images.length < 2) return false;
    const current = images.findIndex(image => image.classList.contains('active'));
    select((current + direction + images.length) % images.length);
    return true;
  };
  const fullscreen = (): void => {
    const gallery = el('modalGallery');
    if (document.fullscreenElement) void document.exitFullscreen().catch(() => {});
    else if (gallery.requestFullscreen && gallery.style.display !== 'none') void gallery.requestFullscreen().catch(() => {});
  };
  const init = (): void => {
    const gallery = el('modalGallery');
    if (!gallery || gallery.dataset.ready) return;
    gallery.dataset.ready = 'true';
    document.addEventListener('keydown', event => {
      const modal = document.getElementById('articleModal');
      if (modal && modal.style.display === 'none') return;
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const target = event.target as HTMLElement;
      if (target.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT', 'AUDIO', 'VIDEO'].includes(target.tagName)) return;
      if (!modal && !gallery.contains(target)) return;
      if ((event.key === 'ArrowLeft' || event.key === 'ArrowRight') && navigate(event.key === 'ArrowLeft' ? -1 : 1)) event.preventDefault();
    });
    fallback = safeURL(root().dataset.fallbackImage);
    localizeDate();
    root().addEventListener('click', event => {
      const button = (event.target as Element).closest<HTMLButtonElement>('[data-share-article]');
      if (button) void share(button);
    });
    el('galleryThumbnails').addEventListener('click', event => {
      const button = (event.target as Element).closest<HTMLButtonElement>('button[data-image-index]');
      if (button) select(Number(button.dataset.imageIndex));
    });
    gallery.querySelector('.gallery-fullscreen')?.addEventListener('click', fullscreen);
    gallery.addEventListener('error', event => {
      const image = event.target as HTMLImageElement;
      if (image.tagName === 'IMG') imageFailed(image);
    }, true);
    el('articleMediaLinks').addEventListener('error', event => {
      const media = event.target as HTMLMediaElement;
      if (media.tagName === 'VIDEO' || media.tagName === 'AUDIO') {
        const link = media.querySelector('a');
        if (link) media.replaceWith(link);
      }
    }, true);
    gallery.querySelectorAll<HTMLImageElement>('#galleryImages img').forEach(image => {
      if (image.complete && image.naturalWidth === 0) imageFailed(image);
    });
    const initialId = Number(root().dataset.articleId || '0');
    const initialIsAd = root().dataset.isAd === 'true';
    if (Number.isInteger(initialId) && initialId > 0 && !initialIsAd) {
      void loadRelated(initialId, false);
    }
  };
  const reset = (): void => {
    clearRelated();
    if (document.fullscreenElement === el('modalGallery')) void document.exitFullscreen().catch(() => {});
    (el('modalContentSpoiler') as HTMLDetailsElement).open = false;
    el('modalGallery').style.display = 'none';
    el('articleImageError').hidden = true;
    el('modalCategory').style.removeProperty('background');
    el('modalCategory').style.removeProperty('color');
    el('modalDate').removeAttribute('datetime');
    ['galleryImages', 'galleryThumbnails', 'articleMediaLinks', 'readerSourceLink', 'modalCategory', 'readerMoreCategories', 'modalContent', 'modalFinalCategories', 'originalCategoriesList', 'modalAdReasoningText', 'modalAdMarkersList'].forEach(id => el(id).replaceChildren());
    fallback = '';
    fallbackAttempted = false;
    failedImages = new Set<string>();
    // Until the next article renders, share the address the modal has put in the bar.
    delete root().dataset.articleId;
  };
  const categoryColors = (value: unknown): [string, string] => {
    const color = typeof value === 'string' && /^#[0-9a-fA-F]{6}$/.test(value) ? value : '#6c757d';
    const rgb = parseInt(color.slice(1), 16);
    const luminance = 299 * ((rgb >> 16) & 255) + 587 * ((rgb >> 8) & 255) + 114 * (rgb & 255);
    return [color, luminance > 127500 ? '#000000' : '#ffffff'];
  };
  const renderCategories = (id: string, categories: ReaderCategory[], ai: boolean): void => {
    const container = el(id);
    container.replaceChildren();
    categories.forEach(category => {
      if (!category || typeof category !== 'object' || Array.isArray(category)) return;
      const fields = ai ? [category.ai_category, category.name, category.category] : [category.display_name, category.name, category.category];
      const name = fields.find(value => typeof value === 'string' && value);
      if (!name) return;
      const span = document.createElement('span');
      span.className = ai ? 'category-item' : 'modal-final-category';
      if (!ai) { const [background, text] = categoryColors(category.color); span.style.background = background; span.style.color = text; span.style.borderColor = background; }
      span.textContent = `${name}${ai && category.mapped_to ? ' → ' + category.mapped_to : ''} · ${Math.round((category.confidence || 0) * 100)}%`;
      container.append(span);
    });
  };
  // Dates are shown in the reader's own time zone and language.
  const formatDate = (date: Date): string => date.toLocaleString(isSerbianLocale() ? 'sr-Latn' : 'ru-RU', {
    day: 'numeric', month: 'long', year: date.getFullYear() === new Date().getFullYear() ? undefined : 'numeric', hour: '2-digit', minute: '2-digit',
  });
  const localizeDate = (): void => {
    const time = document.getElementById('modalDate') as HTMLTimeElement | null;
    const date = time?.dateTime ? new Date(time.dateTime) : null;
    if (time && date && !isNaN(date.valueOf())) time.textContent = formatDate(date);
  };
  const articleURL = (): string => {
    const id = Number(root()?.dataset.articleId || 0);
    return id > 0 ? window.localizedURL('/article/' + id) : location.href;
  };
  // Phones get the system share sheet; elsewhere the link is copied.
  const share = async (button: HTMLButtonElement): Promise<void> => {
    const url = articleURL();
    const title = el('modalTitle').textContent || document.title;
    if (navigator.share && matchMedia('(pointer: coarse)').matches) {
      try {
        await navigator.share({title, url});
        return;
      } catch (error) {
        if (error instanceof DOMException && error.name === 'AbortError') return; // the reader closed the sheet
      }
    }
    const label = button.dataset.label || button.textContent || '';
    button.dataset.label = label;
    try {
      await navigator.clipboard.writeText(url);
      button.textContent = isSerbianLocale() ? 'Link je kopiran' : 'Ссылка скопирована';
    } catch {
      window.prompt(isSerbianLocale() ? 'Link do vesti' : 'Ссылка на новость', url);
      return;
    }
    button.classList.add('is-done');
    setTimeout(() => { button.textContent = label; button.classList.remove('is-done'); }, 2000);
  };
  const render = (article: ReaderArticle): void => {
    init();
    reset();
    const categories = Array.isArray(article.categories) ? article.categories : [];
    const aiCategories = Array.isArray(article.ai_categories) ? article.ai_categories : [];
    const firstCategory = categories.find(category => category && typeof category === 'object' && (typeof category.display_name === 'string' && category.display_name || typeof category.name === 'string' && category.name));
    const categoryName = typeof firstCategory?.display_name === 'string' && firstCategory.display_name ? firstCategory.display_name : firstCategory?.name;
    const category = el('modalCategory');
    category.textContent = categoryName || article.category || '';
    const [background, text] = categoryColors(firstCategory?.color);
    category.style.background = background;
    category.style.color = text;
    // Every other category gets its own badge next to the first one.
    const more = el('readerMoreCategories');
    more.replaceChildren();
    categories.filter(c => c !== firstCategory && c && typeof c === 'object').forEach(c => {
      const name = typeof c.display_name === 'string' && c.display_name ? c.display_name : c.name;
      if (typeof name !== 'string' || !name) return;
      const badge = document.createElement('span');
      const [bg, fg] = categoryColors(c.color);
      badge.className = 'modal-category';
      badge.style.background = bg;
      badge.style.color = fg;
      badge.textContent = name;
      more.append(badge);
    });
    renderCategories('modalFinalCategories', categories, false);
    renderCategories('originalCategoriesList', aiCategories, true);
    el('modalOriginalCategories').style.display = categories.length || aiCategories.length ? '' : 'none';
    if (article.id) root().dataset.articleId = String(article.id);
    el('modalAdBadge').style.display = article.is_advertisement ? '' : 'none';
    el('modalAdReasoningText').textContent = article.ad_reasoning || '';
    el('modalAdReasoning').style.display = article.is_advertisement && article.ad_reasoning ? '' : 'none';
    const markers = Array.isArray(article.ad_markers) ? article.ad_markers.filter(marker => typeof marker === 'string') : [];
    for (const marker of markers) { const item = document.createElement('li'); item.textContent = marker; el('modalAdMarkersList').append(item); }
    el('modalAdMarkers').style.display = article.is_advertisement && article.ad_reasoning && markers.length ? '' : 'none';
    el('modalTitle').textContent = article.title || '';
    el('modalSource').textContent = article.source_name || '';
    const rawDate = article.published_at || '';
    const date = rawDate ? new Date(/(?:Z|[+-]\d\d:\d\d)$/i.test(rawDate) ? rawDate : rawDate + 'Z') : null;
    const pad = (n: number): string => String(n).padStart(2, '0');
    const dateElement = el('modalDate') as HTMLTimeElement;
    dateElement.dateTime = date && !isNaN(date.valueOf()) ? date.toISOString().replace('.000Z', 'Z') : rawDate;
    dateElement.textContent = date && !isNaN(date.valueOf()) ? formatDate(date) : '';
    const summary = el('modalSummary');
    summary.replaceChildren();
    summary.style.display = article.summary ? '' : 'none';
    if (article.summary) {
      const paragraph = document.createElement('p');
      paragraph.textContent = article.summary;
      summary.append(paragraph);
    }
    const content = el('modalContent');
    (article.content || '').split('\n').map(line => line.trim()).filter(Boolean).forEach(text => {
      const paragraph = document.createElement('p');
      paragraph.textContent = text;
      content.append(paragraph);
    });
    el('modalContentSpoiler').style.display = article.content ? '' : 'none';
    const sourceURL = safeURL(article.url);
    if (sourceURL) {
      const link = document.createElement('a');
      link.href = sourceURL;
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
      link.className = 'reader-action';
      link.textContent = document.documentElement.lang === 'sr-Latn' ? 'Otvori original' : 'Открыть оригинал';
      el('readerSourceLink').append(link);
    }
    fallback = safeURL(article.image_url) || safeURL(article.primary_image);
    const seen = new Set<string>();
    for (const media of Array.isArray(article.media_files) ? article.media_files : []) {
      if (!media || typeof media !== 'object' || Array.isArray(media)) continue;
      const url = safeURL(media.url);
      if (!url || seen.has(url)) continue;
      if (media.type === 'image') {
        const thumbnail = safeURL(media.thumbnail_url) || safeURL(media.thumbnail) || url;
        addImage(url, media.filename || 'Image', thumbnail);
      } else if (['video', 'audio', 'document', 'gif', 'sticker', 'animated_sticker'].includes(media.type || '')) {
        const link = document.createElement('a');
        link.href = url;
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
        link.textContent = media.filename || media.type || '';
        if (playable(media.type || '', url)) {
          const player = document.createElement(media.type as 'audio' | 'video');
          player.controls = true;
          player.preload = 'none';
          player.src = url;
          player.append(link);
          el('articleMediaLinks').append(player);
        } else {
          el('articleMediaLinks').append(link);
        }
      } else continue;
      seen.add(url);
    }
    if (!el('galleryImages').children.length && fallback) {
      fallbackAttempted = true;
      addImage(fallback, 'Image');
    }
    const renderedId = Number(article.id || 0);
    if (Number.isInteger(renderedId) && renderedId > 0 && !article.is_advertisement) {
      void loadRelated(renderedId, false);
    }
  };
  window.articleReader = {render, reset, safeURL, navigate, fullscreen};
  window.navigateGallery = direction => { navigate(direction); };
  window.toggleFullscreen = fullscreen;
  window.toggleContentSpoiler = () => {
    const details = el('modalContentSpoiler') as HTMLDetailsElement;
    details.open = !details.open;
  };
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  else init();
})();
