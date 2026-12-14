(() => {
  const b = document.body;
  if (!b.hasAttribute('data-phone')) return;
  const line = document.querySelector('#bar .line');
  setTimeout(() => { if (line && !line.textContent.trim()) line.textContent = 'Updated just now'; }, 900);
  const text = (html) => { const d = new DOMParser().parseFromString(html, 'text/html'); d.querySelectorAll('style,script,title').forEach((e) => e.remove()); return d.body ? d.body.textContent : ''; };
  document.querySelectorAll('li.row').forEach(async (row) => {
    try {
      const doc = new DOMParser().parseFromString(await (await fetch(row.dataset.url)).text(), 'text/html');
      const arts = [...doc.querySelectorAll('article.message')];
      const a = arts[arts.length - 1];
      if (!a) return;
      let t = (a.querySelector('.body pre') || a.querySelector('.snip') || {}).textContent || '';
      const u = a.querySelector('.body') && a.querySelector('.body').dataset.bodyUrl;
      if (!t && u) { const r = await (await fetch(u)).text(); try { const j = JSON.parse(r); t = text(j.html || j.body || ''); } catch { t = text(r); } }
      t = t.replace(/\s+/g, ' ').trim().slice(0, 170);
      if (!t) return;
      const s = document.createElement('span');
      s.className = 'snip';
      s.textContent = t;
      row.querySelector('.subject').after(s);
    } catch {}
  });
  document.querySelectorAll('article.message > header').forEach((h) => {
    const n = ((h.querySelector('.name') || {}).textContent || '?').trim();
    const av = document.createElement('span');
    av.className = 'av';
    av.setAttribute('aria-hidden', 'true');
    av.textContent = n.split(/\s+/).slice(0, 2).map((w) => w[0]).join('').toUpperCase();
    h.prepend(av);
  });
  const v = document.querySelector('#bar .views .nm');
  if (v) {
    const m = document.createElement('div');
    m.id = 'mini';
    m.textContent = v.textContent;
    b.append(m);
    const on = () => b.classList.toggle('scrolled', scrollY > 52);
    addEventListener('scroll', on, { passive: true });
    on();
  }
})();
