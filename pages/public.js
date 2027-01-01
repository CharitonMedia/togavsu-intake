(function () {
  // Choosing how to meet shows its times at once; the button stays for a browser with no scripts.
  const format = document.getElementById('public-format');
  if (!format) return;
  format.querySelector('button').hidden = true;
  format.addEventListener('change', function () { format.submit(); });
})();
(function () {
  const form = document.getElementById('public-payment');
  if (!form) return;
  let saving = false;
  form.addEventListener('submit', async function (event) {
    if (!form.elements.payment_token) return;
    event.preventDefault();
    if (saving) return;
    saving = true;
    const button = form.querySelector('button[type=submit]'), label = button.textContent;
    button.disabled = true;
    try {
      if (!form.elements.payment_token.value) {
        if (form.dataset.processor === 'lawpay') {
          const card = await TogavsuCard.collect({coreOrigin: new URL(document.baseURI).origin, module: 'intake', step: form.dataset.step, purpose: form.dataset.purpose, fill: {name: form.dataset.name, email: form.dataset.email, address: form.dataset.address, postal: form.dataset.postal}});
          form.elements.payment_token.value = card.token_id;
        } else {
          form.elements.payment_token.value = form.elements.processor_token.value;
        }
      }
      button.textContent = 'Paying...';
      const body = new URLSearchParams(new FormData(form));
      body.set('answer', 'next');
      const response = await fetch(form.action, {method: 'POST', credentials: 'include', body: body});
      if (response.ok) { window.location.assign(new URL((await response.json()).next, document.baseURI)); return; }
      if (response.status === 402) {form.elements.payment_token.value = '';if(form.elements.processor_token)form.elements.processor_token.value = '';}
      const markup = await response.text();
      const result = new DOMParser().parseFromString(markup, 'text/html');
      if (result.querySelector('[data-code=consult_fee_changed]') || result.querySelector('[data-code=card_rejected]')) {
        document.open(); document.write(markup); document.close(); return;
      }
      const message = result.querySelector('.problem');
      throw new Error(message ? message.textContent : 'Your appointment could not be confirmed. Retry here; do not pay again.');
    } catch (error) {
      saving = false;
      button.disabled = false;
      button.textContent = label;
      document.getElementById('payment-problem').textContent = error.message;
    }
  });
})();
(function () {
  // A policy written on the page opens where it is named.
  document.querySelectorAll('[data-opens]').forEach(function (link) {
    link.addEventListener('click', function (event) {
      event.preventDefault();
      const text = document.getElementById(link.dataset.opens);
      text.open = true;
      text.scrollIntoView({block: 'nearest', behavior: 'smooth'});
      text.querySelector('summary').focus({preventScroll: true});
    });
  });
})();
(function () {
  // The whole visit on one page. The button records the details, holds the time, and then
  // takes the fee, and only the last of these can charge.
  const visit = document.getElementById('visit');
  const about = document.getElementById('public-about');
  if (!visit || !about) return;
  const set = visit.dataset;
  const wait = document.getElementById('visit-wait');
  const open = document.getElementById('visit-open');
  const days = open.querySelector('.days');
  const times = open.querySelector('fieldset');
  const when = document.getElementById('visit-when');
  const problem = document.getElementById('visit-problem');
  const today = document.getElementById('visit-today');
  const button = document.getElementById('visit-go');
  const site = new URL('/p/intake/', document.baseURI).href;
  let slots = [], zone = 'UTC', day = '', picked = null, asked = 0;
  let saved = '', held = '', card = '', working = false;

  // A page of the firm's website says which one it was, for the firm's own statistics.
  const from = /^#from=([0-9a-f]{24})$/.exec(location.hash);
  if (from) { const code = document.createElement('input'); code.type = 'hidden'; code.name = 'article'; code.value = from[1]; about.append(code); }
  const next = about.querySelector('button[type=submit]');
  // For some help the firm reads the case before it offers a time, so that comes next
  // instead of a day and a fee.
  function readFirst() { return !!about.querySelector('[data-read-first]:checked'); }
  function arrange() {
    visit.hidden = readFirst();
    next.hidden = !visit.hidden;
    next.textContent = 'Next: tell us about your case';
  }
  // What the card window can have filled in already. The card itself is never here.
  function payer() {
    const said = function (name) { return about.elements[name] ? about.elements[name].value.trim() : ''; };
    return {name: (said('first_name') + ' ' + said('last_name')).trim(), email: said('email'), address: said('street_address'), postal: said('postal_code')};
  }
  function tier() { return about.elements.emergency.value === 'true' ? 'emergency' : 'standard'; }
  function format() { return visit.querySelector('[name=visit_format]:checked').value; }
  function say(at, options) { return new Date(at).toLocaleString('en-US', Object.assign({timeZone: zone}, options)); }
  function price() {
    let shown = null;
    visit.querySelectorAll('[data-tier]').forEach(function (box) {
      box.hidden = box.dataset.tier !== tier();
      if (!box.hidden) shown = box;
    });
    button.textContent = set.preview ? 'Continue without paying' : shown && set.card === 'true' ? 'Pay ' + shown.querySelector('.amount').textContent + ' and confirm' : 'Confirm my appointment';
    return shown;
  }
  function pick(slot) {
    picked = slot;
    when.hidden = !slot;
    if (slot) when.querySelector('span').textContent = 'Selected: ' + say(slot.starts_at, {weekday: 'long', month: 'long', day: 'numeric', hour: 'numeric', minute: '2-digit', timeZoneName: 'short'}) + '. We reserve it when you confirm below.';
  }
  function draw() {
    const dates = Array.from(new Set(slots.map(function (s) { return s.date; })));
    if (!dates.includes(day)) day = dates[0] || '';
    open.hidden = !dates.length;
    wait.hidden = !!dates.length;
    wait.textContent = "We don't have any open times for that right now. Please try another way to meet, or call us and we'll find a time together.";
    days.replaceChildren.apply(days, dates.map(function (date) {
      const at = slots.find(function (s) { return s.date === date; }).starts_at;
      const tile = document.createElement('button');
      const name = document.createElement('span');
      tile.type = 'button';
      name.textContent = say(at, {weekday: 'short'});
      tile.append(name, say(at, {month: 'short', day: 'numeric'}));
      if (date === day) tile.setAttribute('aria-current', 'date');
      tile.addEventListener('click', function () { day = date; pick(null); draw(); });
      return tile;
    }));
    const here = slots.filter(function (s) { return s.date === day; });
    times.replaceChildren(times.querySelector('legend'));
    if (here.length) times.querySelector('legend').textContent = say(here[0].starts_at, {weekday: 'long', month: 'long', day: 'numeric'});
    here.forEach(function (slot) {
      const tile = document.createElement('label');
      const input = document.createElement('input');
      input.type = 'radio';
      input.name = 'visit_time';
      input.value = slot.starts_at;
      input.checked = !!picked && picked.starts_at === slot.starts_at;
      input.addEventListener('change', function () { pick(slot); });
      tile.append(input, ' ' + say(slot.starts_at, {hour: 'numeric', minute: '2-digit'}));
      times.append(tile);
    });
  }
  async function load() {
    const mine = ++asked;
    open.hidden = true;
    wait.hidden = false;
    wait.textContent = 'Looking up open times...';
    pick(null);
    try {
      const q = new URLSearchParams({step_token: about.elements.step_token.value, format: format(), emergency: String(tier() === 'emergency')});
      const response = await fetch(site + 'api/public/slots?' + q, {credentials: 'include'});
      if (!response.ok) throw new Error();
      const found = await response.json();
      if (mine !== asked) return;
      slots = found.slots;
      zone = found.time_zone;
      today.hidden = !found.ask_for_today && !today.firstElementChild.hidden;
      draw();
    } catch (_) {
      if (mine === asked) wait.textContent = "We couldn't load our open times, and we're sorry. Please wait a minute and choose how you'd like to meet again, or call us and we'll find a time together.";
    }
  }
  async function send(path, fields, follow) {
    const body = new URLSearchParams(fields);
    ['step_token', 'csrf', 'module_csrf'].forEach(function (name) { body.set(name, about.elements[name].value); });
    // The next page may be the firm's own site, which this page can't read, so the answer
    // is its address.
    if (follow) { body.set('_return', '/start'); body.set('answer', 'next'); } else body.delete('_return');
    const response = await fetch(site + 'api/public/' + path, {method: 'POST', credentials: 'include', body: body});
    if (!response.ok) {
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      const said = page.querySelector('.problem[data-code]');
      const error = new Error(said ? said.textContent : 'Your appointment could not be confirmed. Please press the button again. You will not be charged twice.');
      error.code = said ? said.dataset.code : '';
      error.status = response.status;
      throw error;
    }
    const next = await response.json();
    if (follow) return new URL(next.next, document.baseURI);
    if (!next.step_token) return next;
    about.elements.step_token.value = next.step_token;
    about.elements.module_csrf.value = next.csrf;
    about.elements.lead_id.value = next.lead_id;
    return next;
  }
  function details() {
    const body = new URLSearchParams(new FormData(about));
    ['step_token', 'csrf', 'module_csrf', 'lead_id', '_return'].forEach(function (name) { body.delete(name); });
    return body.toString();
  }

  async function record() {
    const typed = details();
    if (typed === saved) return;
    await send('lead', new FormData(about));
    saved = typed;
    held = '';
  }

  // Asking for today records the details and costs nothing. Every other day stays open.
  async function ask() {
    if (working) return;
    const said = today.querySelector('.problem');
    said.textContent = '';
    if (!about.reportValidity()) return;
    working = true;
    document.getElementById('visit-ask').disabled = true;
    try {
      await record();
      document.getElementById('visit-asked').textContent = (await send('same-day', {lead_id: about.elements.lead_id.value})).message;
      today.firstElementChild.hidden = true;
    } catch (error) {
      said.textContent = error.message === 'Failed to fetch' ? "We couldn't reach our site. Check your connection and press the button again." : error.message;
      document.getElementById('visit-ask').disabled = false;
    }
    working = false;
  }

  async function confirm() {
    if (working) return;
    problem.textContent = '';
    if (!about.reportValidity()) return;
    if (!picked) {
      problem.textContent = 'Please pick a day and time for your consultation.';
      document.getElementById('visit-time').scrollIntoView({behavior: 'smooth'});
      return;
    }
    working = true;
    button.disabled = true;
    const label = button.textContent;
    const cost = price();
    const paying = !!cost && set.card === 'true' && !set.preview;
    let charging = false;
    try {
      // The card window has to open from the press itself. Nothing is charged by it.
      if (paying && !card) {
        if (set.processor === 'lawpay') {
          card = (await TogavsuCard.collect({coreOrigin: new URL(document.baseURI).origin, module: 'intake', step: set.step, purpose: tier() + '_consultation', fill: payer()})).token_id;
        } else {
          card = document.getElementById('visit-token').value;
          if (!card) throw new Error('Please enter your payment token.');
        }
      }
      button.textContent = paying ? 'Booking your time...' : 'Just a moment...';
      await record();
      const choice = picked.starts_at + ' ' + format() + ' ' + tier();
      if (choice !== held) {
        const fields = {lead_id: about.elements.lead_id.value, starts_at: picked.starts_at, format: format(), emergency: tier() === 'emergency' ? 'true' : ''};
        if (set.enabled !== 'true') { window.location.assign(await send('book', fields, true)); return; }
        await send('book', fields);
        held = choice;
      }
      const fee = paying ? {method: 'card', amount_cents: cost.dataset.cents, payment_token: card} : {};
      if (paying) { button.textContent = 'Paying $' + (cost.dataset.cents / 100).toFixed(2) + '...'; charging = true; }
      window.location.assign(await send('pay', Object.assign({lead_id: about.elements.lead_id.value}, fee), true));
    } catch (error) {
      if (error.status === 402 || error.code === 'card_rejected') card = '';
      if (error.code === 'slot_unavailable' || error.code === 'same_day_approval') { held = ''; load(); }
      if (error.code === 'consult_fee_changed') { error.message += ' Please load this page again to see it.'; }
      problem.textContent = error.message === 'Failed to fetch' ? "We couldn't reach our site. Check your connection and press the button again. You won't be charged twice." : error.message;
      if (paying && card && !charging) problem.textContent += ' Your card has not been charged.';
      problem.scrollIntoView({block: 'center', behavior: 'smooth'});
      button.textContent = label;
      button.disabled = false;
      working = false;
    }
  }

  about.addEventListener('submit', function (event) { if (readFirst()) return; event.preventDefault(); document.getElementById('visit-time').scrollIntoView({behavior: 'smooth'}); });
  about.addEventListener('change', function (event) { arrange(); if (event.target.name === 'emergency') { card = ''; price(); load(); } });
  visit.addEventListener('change', function (event) { if (event.target.name === 'visit_format') load(); });
  button.addEventListener('click', confirm);
  document.getElementById('visit-ask').addEventListener('click', ask);
  window.addEventListener('pageshow', function (event) { if (event.persisted) window.location.reload(); });
  arrange();
  price();
  load();
})();
