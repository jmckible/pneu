(() => { const v = document.querySelector('#bar .views'); if (!v) return;
  const b = document.createElement('button'); b.type = 'button'; b.className = 'viewsb'; b.setAttribute('aria-label', 'Views');
  const i = v.querySelector('.ico').cloneNode(true); i.style.display = 'block'; b.append(i);
  document.getElementById('bar').append(b); document.body.dataset.bottom = '';
})();