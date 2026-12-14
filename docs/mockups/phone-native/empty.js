(() => { const ol = document.querySelector('main.list ol'); if (!ol) return;
  ol.querySelectorAll('li').forEach((e) => e.remove());
  const d = document.createElement('div'); d.className = 'home-empty';
  const m = document.createElement('span'); m.className = 'm'; const p = document.createElement('p'); p.className = 't'; p.textContent = 'Nothing wants you';
  d.append(m, p); ol.after(d);
})();