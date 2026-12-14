(() => { const t = ['transactional \u00b7 rule', 'person \u00b7 your rule'];
  document.querySelectorAll('main.list[data-sections] li.row[data-attn=now]').forEach((r, i) => { if (r.querySelector('.why')) return; const s = document.createElement('span'); s.className = 'why' + (i % 2 ? ' mine' : ''); s.textContent = t[i % 2]; r.querySelector('.date').before(s); });
})();