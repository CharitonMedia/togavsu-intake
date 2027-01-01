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
  form.addEventListener('submit',async event=>{
    event.preventDefault();if(saving)return;
    if(field('appointment_choice').value==='book' && (!field('date').value||!field('time').value)) {problem.hidden=false;problem.textContent='Choose a date and time, or choose No appointment yet.';return;}
    saving=true;problem.hidden=true;
    const submitter=event.submitter;
    const buttons=form.querySelectorAll('button[type=submit]');buttons.forEach(b=>b.disabled=true);
    try {
      // A card already sent for this intake is recovered by the server; never collect another.
      if(field('method').value==='card' && !form.dataset.cardSent) {
        if(config) {
          if (!field('payment_token').value) {
            const card = await TogavsuCard.collect({coreOrigin: new URL(document.baseURI).origin, module: 'intake', context: field('context').value, purpose: field('emergency').checked ? 'emergency_consultation' : 'standard_consultation'});
            field('payment_token').value = card.token_id;
          }
        } else {field('payment_token').value=field('processor_token').value; if(!field('payment_token').value)throw new Error('Enter a secure token from the linked payment processor.');}
      }
      if(submitter && submitter.name) {const input=document.createElement('input');input.type='hidden';input.name=submitter.name;input.value=submitter.value;form.appendChild(input);}
      const response = await fetch(form.action, {method: 'POST', credentials: 'include', body: new URLSearchParams(new FormData(form))});
      if (response.ok) { window.location.assign(response.url); return; }
      if (response.status === 401) refreshContext();
      const markup = await response.text();
      const result = new DOMParser().parseFromString(markup, 'text/html');
      if (response.status === 402 || result.querySelector('.guard') || result.querySelector('[data-code=card_rejected]') || result.querySelector('[data-code=consult_fee_changed]') || result.querySelector('[data-code=consult_fee_off]') || result.querySelector('[data-code=consult_fee_unset]')) {
        document.open(); document.write(markup); document.close(); return;
      }
      const message = result.querySelector('.problem');
      throw new Error(message ? message.textContent : 'The call could not be saved. Retry with the same details; do not pay again.');
    } catch(error) {saving=false;buttons.forEach(b=>b.disabled=false);problem.hidden=false;problem.textContent=error.message;if(config && !field('payment_token').value)refreshContext();}
  });
  payment();loadSlots(false);
})();
