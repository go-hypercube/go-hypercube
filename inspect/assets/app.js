'use strict';
(() => {
  const $ = id => document.getElementById(id);
  const base = location.pathname.replace(/\/$/, '');
  // The bare-prefix document uses explicit asset paths so both mount forms work.
  const params = new URLSearchParams(location.search);
  const categories = ['all','requests','jobs','outbox','schedule','errors','logs','queries','cache','http','mail','sms','notifications','auth','authorization','commands','migrations','seeders','views','framework','events','custom'];
  const category = params.get('category') || 'all';
  let paused = false, busy = false, next = '', relatedNext = '', relatedBy = 'root';
  const entryID = params.get('entry');
  const view = params.get('view') || (entryID ? 'detail' : 'list');
  const text = (tag, value, cls) => { const n = document.createElement(tag); n.textContent = value; if (cls) n.className = cls; return n; };
  const link = (title, values) => { const n = text('a', title); n.href = base + '/?' + new URLSearchParams(values); return n; };
  const duration = ns => ns < 1000000 ? (ns / 1000).toFixed(0) + ' µs' : (ns / 1000000).toFixed(1) + ' ms';
  const time = value => new Date(value).toLocaleString();
  const badge = value => text('span', value, 'badge ' + value);
  const flags = entry => { const n = document.createElement('span'); n.append(badge(entry.Failed ? 'failed' : entry.Status)); if (!entry.Finished) n.append(badge('running')); if (entry.Incomplete) n.append(badge('incomplete')); if (entry.Truncated) n.append(badge('truncated')); return n; };
  const fetchJSON = async path => { const r = await fetch(base + path, {cache:'no-store', credentials:'same-origin'}); if (!r.ok) throw new Error(r.status === 404 ? 'Activity is missing, expired, or pruned.' : 'Connection failed (' + r.status + ').'); return r.json(); };
  $('home').href = base + '/'; $('back').href = base + '/?' + new URLSearchParams({category});
  $('diagnostics-link').href = base + '/?view=diagnostics';
  for (const name of categories) { const n = link(name === 'all' ? 'All activity' : name[0].toUpperCase() + name.slice(1), name === 'all' ? {} : {category:name}); if (view === 'list' && category === name) n.setAttribute('aria-current','page'); $('categories').append(n); }
  if (view === 'diagnostics') $('diagnostics-link').setAttribute('aria-current','page');
  for (const name of ['list','detail','diagnostics']) $(name).hidden = name !== view;
  $('category-title').textContent = category === 'all' ? 'All activity' : category[0].toUpperCase() + category.slice(1);
  $('search').value = params.get('search') || ''; $('status').value = params.get('status') || ''; $('failures').checked = params.get('failures') === 'true';
  $('filters').addEventListener('submit', e => { e.preventDefault(); const p = new URLSearchParams(); if (category !== 'all') p.set('category',category); if ($('search').value) p.set('search',$('search').value); if ($('status').value) p.set('status',$('status').value); if ($('failures').checked) p.set('failures','true'); location.href = base + '/?' + p; });
  $('pause').addEventListener('click', () => { paused = !paused; $('pause').textContent = paused ? 'Resume refresh' : 'Pause refresh'; $('connection').textContent = paused ? 'Refresh paused' : 'Connecting…'; if (!paused) refresh(); });
  async function list(append = false) {
    const q = new URLSearchParams(params); q.delete('view'); q.delete('entry'); if (category === 'all') q.delete('category'); if (append && next) q.set('cursor',next);
    const page = await fetchJSON('/api/entries?' + q);
    if (!append) $('entries').replaceChildren();
    for (const e of page.Entries || []) { const row = document.createElement('tr'); const title = document.createElement('td'); title.append(link(e.Title || e.ID,{entry:e.ID,category})); row.append(title,text('td',e.Category)); const status = document.createElement('td'); status.append(flags(e)); row.append(status,text('td',duration(e.Duration)),text('td',time(e.Time))); $('entries').append(row); }
    next = page.Next; $('next').hidden = !next; $('empty').hidden = $('entries').childElementCount !== 0; $('count').textContent = $('entries').childElementCount + ' entries';
  }
  async function related(append = false) {
    const q = new URLSearchParams({limit:'200',by:relatedBy}); if (append && relatedNext) q.set('cursor',relatedNext);
    const page = await fetchJSON('/api/entries/' + encodeURIComponent(entryID) + '/related?' + q);
    if (!append) $('related').replaceChildren();
    const entries = page.Entries || []; entries.sort((a,b) => new Date(a.Time) - new Date(b.Time));
    const fragment = document.createDocumentFragment();
    for (const e of entries) { const item = document.createElement('li'); item.append(text('time',time(e.Time)),link(e.Title || e.ID,{entry:e.ID,category}),document.createTextNode(' · ' + e.Category + ' · ' + duration(e.Duration) + ' '),flags(e)); fragment.append(item); }
    if (append) $('related').prepend(fragment); else $('related').append(fragment);
    relatedNext = page.Next; $('related-next').hidden = !relatedNext;
  }
  async function detail() {
    const e = await fetchJSON('/api/entries/' + encodeURIComponent(entryID)); const container = $('entry'); container.replaceChildren(); container.append(text('p',e.Category.toUpperCase(),'eyebrow'),text('h1',e.Title || e.ID),flags(e),text('p',time(e.Time) + ' · ' + duration(e.Duration)));
    if (e.Error) container.append(text('pre',e.Error));
    container.append(text('pre',JSON.stringify(e.Data || {},null,2)));
    if (e.Data && e.Data.html) { const button = text('button','Show sandboxed HTML preview'); button.type = 'button'; button.addEventListener('click', () => { const frame = document.createElement('iframe'); frame.title = 'Mail HTML preview'; frame.setAttribute('sandbox',''); frame.referrerPolicy = 'no-referrer'; frame.srcdoc = '<!doctype html><meta http-equiv="Content-Security-Policy" content="default-src &apos;none&apos;; style-src &apos;unsafe-inline&apos;; img-src &apos;none&apos;; form-action &apos;none&apos;">' + e.Data.html; button.replaceWith(frame); }); container.append(button); }
    $('stages').replaceChildren(); for (const s of e.Stages || []) { const item = document.createElement('li'); item.append(text('time',time(s.Time)),badge(s.Status),document.createTextNode((s.Phase ? s.Phase + ' · ' : '') + duration(s.Duration))); if (s.Error) item.append(text('pre',s.Error)); $('stages').append(item); }
    $('message-related').hidden = !e.MessageID;
    await related();
  }
  function diagnostics(d) { $('metrics').replaceChildren(); for (const [name,value] of Object.entries({...d,Bus:undefined,Retention:undefined,...d.Retention,...Object.fromEntries(Object.entries(d.Bus.Total || {}).map(([k,v]) => ['Bus '+k,v]))})) { if (typeof value !== 'number') continue; const metric = text('div','','metric'); metric.append(text('strong',value),text('span',name)); $('metrics').append(metric); } $('listeners').textContent = JSON.stringify(d.Bus.Listeners || [],null,2); }
  async function refresh() {
    if (paused || busy) return; busy = true;
    try {
      const d = await fetchJSON('/api/diagnostics');
      const total = d.Bus.Total || {}; const losses = d.QueueDrops + d.RedactionFailures + d.StorageFailures + (total.Dropped || 0) + (total.Errors || 0) + (total.Panics || 0) + (total.Timeouts || 0) + (d.Retention.HistoryTruncated || 0);
      $('warning').hidden = !losses; $('warning').textContent = 'Collection warning: ' + losses + ' drops or failures. Some activity may be incomplete. See Diagnostics.';
      if (view === 'diagnostics') diagnostics(d); else if (view === 'detail') await detail(); else await list();
      $('connection').textContent = 'Updated ' + new Date().toLocaleTimeString();
    } catch (err) { $('connection').textContent = err.message; $('warning').hidden = false; $('warning').textContent = err.message; }
    finally { busy = false; }
  }
  $('next').addEventListener('click', () => list(true).catch(e => { $('connection').textContent = e.message; }));
  $('related-next').addEventListener('click', () => related(true).catch(e => { $('connection').textContent = e.message; }));
  $('root-related').addEventListener('click', () => { relatedBy = 'root'; related().catch(e => { $('connection').textContent = e.message; }); });
  $('message-related').addEventListener('click', () => { relatedBy = 'message'; related().catch(e => { $('connection').textContent = e.message; }); });
  refresh(); setInterval(refresh,2000);
})();
