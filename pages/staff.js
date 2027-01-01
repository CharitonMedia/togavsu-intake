(function () {
  const form = document.getElementById('phone-intake');
  if (!form) return;
  const field = name => form.elements.namedItem(name);
  // A section the viewer hid stays in the form under Hidden sections; open it when one of its fields needs an answer.
  form.addEventListener('invalid', event => { const held = event.target.closest('details.layout-held'); if (held) held.open = true; }, true);
  const feeData = JSON.parse(document.getElementById('intake-fees').textContent);
  const feeText = document.getElementById('consult-fee');
  const slotMessage = document.getElementById('slot-message');
  const summary = document.getElementById('appointment-summary');
  const dates = document.getElementById('date-chips');
  const times = document.getElementById('time-chips');
  let slots = [], zone = '', loadNumber = 0, saving = false;
  const problem = document.getElementById('submit-message');
  const config = document.getElementById('hosted-config');
  const cardMessage = document.getElementById('card-message');
  const dollars = n => '$' + (n / 100).toFixed(2);
  function refreshContext() {
    if (window.parent === window) return;
    const coreOrigin = new URL(document.baseURI).origin;
    const entropy = new Uint8Array(16); crypto.getRandomValues(entropy);
    const requestID = Array.from(entropy, n => n.toString(16).padStart(2, '0')).join('');
    function receive(event) {
      if (event.source !== window.parent || event.origin !== coreOrigin || !event.data || event.data.request_id !== requestID) return;
      if (event.data.type === 'togavsu:context.token' && typeof event.data.token === 'string') {
        field('context').value = event.data.token;
        window.removeEventListener('message', receive);
      } else if (event.data.type === 'togavsu:context.error') {
        window.removeEventListener('message', receive);
        problem.hidden = false; problem.textContent = 'Sign in through Togavsu and open Intake again.';
      }
    }
    window.addEventListener('message', receive);
    window.parent.postMessage({type: 'togavsu:context.refresh', request_id: requestID}, coreOrigin);
  }

  function payment() {
    const method = field('method').value;
    const cardFields = document.getElementById('card-fields');
    if (cardFields) cardFields.hidden = method !== 'card';
    const noFee = method === 'waived' || method === 'pro_bono' || method === 'none';
    const amount = feeData[field('emergency').checked ? 'emergency_cents' : 'standard_cents'];
    feeText.textContent = !feeData.enabled ? '' : noFee ? 'No consultation fee.' : amount > 0 ? 'Consultation fee: ' + dollars(amount) + '.' : 'Set the consultation fee in Admin > Payments.';
    const other = field('referral_source').value === 'Other';
    field('referral_other').disabled = !other;
    field('referral_other').parentElement.hidden = !other;
  }

  function clearSlot() { field('date').value = ''; field('time').value = ''; summary.textContent = ''; }
  function showTimes(date) {
    times.replaceChildren();
    slots.filter(s => s.date === date).forEach(s => {
      const button = document.createElement('button'); button.type = 'button';
      button.textContent = new Intl.DateTimeFormat(undefined, {hour:'numeric',minute:'2-digit',timeZone:zone}).format(new Date(s.starts_at));
      button.setAttribute('aria-pressed', String(field('time').value === s.time && field('date').value === date));
      button.onclick = () => {
        field('date').value = date; field('time').value = s.time; field('appointment_choice').value = 'book';
        summary.textContent = date + ' at ' + button.textContent + ', ' + s.duration_minutes + ' minutes (' + zone + ').';
        showTimes(date);
      };
      times.appendChild(button);
    });
  }
  function showDates() {
    dates.replaceChildren(); times.replaceChildren();
    [...new Set(slots.map(s => s.date))].forEach(date => {
      const button = document.createElement('button');button.type='button';
      button.textContent=new Intl.DateTimeFormat(undefined,{weekday:'short',month:'short',day:'numeric',timeZone:'UTC'}).format(new Date(date+'T12:00:00Z'));
      button.onclick=()=>{field('appointment_choice').value='book'; field('time').value=''; field('date').value=date; summary.textContent='Choose a time for '+date+'.';showTimes(date);};
      dates.appendChild(button);
    });
    if (field('date').value) showTimes(field('date').value);
  }
  async function loadSlots(clear) {
    const n = ++loadNumber;
    const videoWarning = document.getElementById('video-attorney-warning');
    if (videoWarning) videoWarning.hidden = field('format').value !== 'video' || !!form.dataset.defaultAttorney;
    if (clear) clearSlot();
    slotMessage.textContent='Loading available dates and times.';
    dates.replaceChildren();times.replaceChildren();
    if (field('format').value === 'video' && !form.dataset.defaultAttorney) {
      slotMessage.textContent='Set the default booking attorney in Intake settings to book video.';return;
    }
    const query = new URLSearchParams({context:field('context').value,format:field('format').value,emergency:String(field('emergency').checked)});
    try {
      const response=await fetch(form.dataset.prefix+'/api/slots?'+query.toString(),{credentials:'include'});
      const data=await response.json();if(n!==loadNumber)return;
      if (response.status===503 && data.message) {slotMessage.textContent=data.message;return;}
      if (!response.ok) throw new Error();
      slots=data.slots || [];zone=data.time_zone;
      slotMessage.textContent=slots.length ? 'Times are in '+zone+'. Video-only dates are available when Video is selected.' : 'No times are available for this format. Choose another format or save with no appointment yet.';
      showDates();
    } catch (_) {if(n===loadNumber) slotMessage.textContent='Available times could not load. Try the format again, or save with no appointment yet.';}
  }
  document.getElementById('add-person').onclick=()=>{
    const label=document.createElement('label');label.textContent='Name ';
    const input=document.createElement('input');input.name='others';label.appendChild(input);
    document.getElementById('other-people').insertBefore(label,document.getElementById('add-person'));input.focus();
  };
  form.addEventListener('change',event=>{
    if (event.target.name==='emergency'||event.target.name==='method') {if(field('payment_token'))field('payment_token').value='';if(field('processor_token'))field('processor_token').value='';}
    if (event.target.name==='format'||event.target.name==='emergency') loadSlots(true);
    if (event.target.name==='appointment_choice' && event.target.value==='none') {clearSlot();times.replaceChildren();}
    payment();
  });
  // Who is calling, and which matter: asked before a card is taken, in the background once
  // the details are in, so the card window can open from the press on Save the call.
  const question = document.getElementById('caller-question');
  const save = document.getElementById('save-call');
  const saveLabel = save.textContent;
  const caller = ['first_name', 'last_name', 'email', 'phone', 'practice_area_id'];
  const choices = ['contact_id', 'new_contact', 'attach_matter_id', 'force_matter'];
  const started = !!document.getElementById('unfinished-note');
  let checked = {about: '', answer: null}, asked = false;
  function choose(name, value) {
    let input = form.querySelector('input[type=hidden][name=' + name + ']');
    if (!input) { input = document.createElement('input'); input.type = 'hidden'; input.name = name; form.appendChild(input); }
    input.value = value;
  }
  function entered() {
    const body = new URLSearchParams(new FormData(form));
    ['_return', 'payment_token', 'notes', 'situation'].forEach(name => body.delete(name));
    return body;
  }
  function check() {
    const body = entered(), about = body.toString();
    if (checked.about === about) return checked.answer;
    checked = {about: about, answer: fetch(form.dataset.prefix + '/api/phone-intake/check', {method: 'POST', credentials: 'include', body: body}).then(async response => {
      const answer = await response.json().catch(() => ({}));
      if (response.ok) return {ready: true};
      if (response.status === 409 && (answer.contacts || answer.matters)) return answer;
      checked.about = '';
      if (response.status === 401) refreshContext();
      throw new Error(answer.message || 'The caller could not be checked. Nothing was saved or charged. Try again.');
    }, () => { checked.about = ''; throw new Error('Togavsu could not be reached. Nothing was saved or charged. Try again.'); })};
    return checked.answer;
  }
  function ask(answer) {
    return new Promise(resolve => {
      const legend = document.createElement('legend');
      const people = answer.contacts;
      legend.textContent = people ? 'Is this someone you already have?' : 'This caller already has a matter here';
      question.replaceChildren(legend);
      const option = (text, hint, name, value) => {
        const line = document.createElement('p'), button = document.createElement('button');
        button.type = 'button'; button.textContent = text;
        button.onclick = () => { choose(name, value); question.hidden = true; question.replaceChildren(); resolve(); };
        line.appendChild(button); if (hint) line.append(' ' + hint);
        question.appendChild(line);
      };
      if (people) {
        people.forEach(p => option('Use ' + p.name, p.shares, 'contact_id', p.id));
        option('None of these: a new person', '', 'new_contact', 'true');
      } else {
        answer.matters.forEach(m => option('Add to ' + m.number + ' ' + m.name, '', 'attach_matter_id', m.id));
        option('Open a new matter', '', 'force_matter', 'true');
      }
      question.hidden = false;
      question.scrollIntoView({block: 'center'});
      question.querySelector('button').focus({preventScroll: true});
    });
  }
  async function settle() {
    for (;;) { const answer = await check(); if (answer.ready) return; save.textContent = 'Answer above to go on'; await ask(answer); }
  }
  const filled = () => caller.every(name => field(name).value && field(name).checkValidity());
  form.addEventListener('change', event => {
    if (saving || !caller.includes(event.target.name)) return;
    choices.forEach(name => form.querySelectorAll('input[type=hidden][name=' + name + ']').forEach(input => input.remove()));
    if (!started && filled()) check().catch(() => {});
  });
  const cardNote = text => { if (cardMessage) cardMessage.textContent = text; };
  const price = () => dollars(feeData[field('emergency').checked ? 'emergency_cents' : 'standard_cents']);
  async function card() {
    const open = () => TogavsuCard.collect({coreOrigin: new URL(document.baseURI).origin, module: 'intake', context: field('context').value, purpose: field('emergency').checked ? 'emergency_consultation' : 'standard_consultation', fill: {name: (field('first_name').value + ' ' + field('last_name').value).trim(), email: field('email').value}});
    // A browser lets a page open a window only right after a press.
    if (navigator.userActivation && !navigator.userActivation.isActive) {
      await new Promise(resolve => {
        save.type = 'button'; save.disabled = false; save.textContent = 'Enter the card'; save.focus();
        save.onclick = () => { save.onclick = null; save.type = 'submit'; resolve(); };
      });
    }
    save.disabled = true; save.textContent = 'Waiting for the card';
    return (await open()).token_id;
  }
  function failed(message) {
    saving = false; form.querySelectorAll('button[type=submit]').forEach(b => { b.disabled = false; }); save.textContent = saveLabel;
    problem.hidden = false; problem.textContent = message; problem.scrollIntoView({block: 'center'});
  }
  form.addEventListener('submit', async event => {
    event.preventDefault(); if (saving) return;
    if (field('appointment_choice').value === 'book' && (!field('date').value || !field('time').value)) { failed('Choose a date and time, or choose No appointment yet.'); return; }
    saving = true; problem.hidden = true;
    const submitter = event.submitter;
    if (submitter && submitter.name) choose(submitter.name, submitter.value);
    form.querySelectorAll('button[type=submit]').forEach(b => { b.disabled = true; });
    // A card already sent for this intake is recovered by the server; never collect another.
    const paying = field('method').value === 'card' && !form.dataset.cardSent;
    let sent = false;
    try {
      if (!started) { save.textContent = 'Checking the caller'; await settle(); }
      if (paying && config && !field('payment_token').value) field('payment_token').value = await card();
      if (paying && !config) { field('payment_token').value = field('processor_token').value; if (!field('payment_token').value) throw new Error('Enter a secure token from the linked payment processor.'); }
      save.textContent = paying ? 'Paying ' + price() : 'Saving the call';
      if (paying) cardNote('Paying ' + price() + ' and saving the call. Keep this page open.');
      sent = true;
      const response = await fetch(form.action, {method: 'POST', credentials: 'include', body: new URLSearchParams(new FormData(form))});
      if (response.ok) { save.textContent = paying ? 'Paid ' + price() : 'Saved'; cardNote(''); window.location.assign(response.url); return; }
      if (response.status === 401) refreshContext();
      const markup = await response.text();
      const result = new DOMParser().parseFromString(markup, 'text/html');
      const told = result.querySelector('.problem'), code = told ? told.dataset.code : '';
      if (response.status === 402 || ['card_rejected', 'consult_fee_changed', 'consult_fee_off', 'consult_fee_unset'].includes(code)) {
        document.open(); document.write(markup); document.close();
        const shown = document.querySelector('.problem'); if (shown) shown.scrollIntoView({block: 'center'});
        return;
      }
      if (result.querySelector('.guard') && !asked) {
        asked = true;
        // Someone added the same person or matter since the check. Nothing was charged, and
        // the card entered stays with the form.
        checked.about = ''; saving = false; save.disabled = false; save.type = 'submit';
        cardNote(paying ? 'The card is entered and has not been charged.' : '');
        form.requestSubmit(save); return;
      }
      const refusal = new Error(told ? told.textContent : 'The call could not be saved. Retry with the same details; do not pay again.');
      refusal.kept = told && ['slot_unavailable', 'validation_failed'].includes(code);
      throw refusal;
    } catch (error) {
      const unsure = sent && error instanceof TypeError;
      const entered = paying && !!field('payment_token').value;
      cardNote(!paying ? '' : entered && (!sent || error.kept) ? 'The card is entered and has not been charged. Saving again uses it.' : sent ? '' : 'Nothing was charged. A secure card window opens when you save the call.');
      failed(unsure ? 'The connection dropped while saving. Press Save the call again with the same details. It will not charge twice.' : error.message);
      if (config && !field('payment_token').value) refreshContext();
    }
  });
  payment();loadSlots(false);
})();
