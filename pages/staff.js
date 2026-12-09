(function () {
  const form = document.getElementById('phone-intake');
  if (!form) return;
  const field = name => form.elements.namedItem(name);
  const feeData = JSON.parse(document.getElementById('intake-fees').textContent);
  const feeText = document.getElementById('consult-fee');
  const slotMessage = document.getElementById('slot-message');
  const summary = document.getElementById('appointment-summary');
  const dates = document.getElementById('date-chips');
  const times = document.getElementById('time-chips');
  let slots = [], zone = '', loadNumber = 0, saving = false, hosted = null, cardLoading = false;
  const problem = document.getElementById('submit-message');
  const config = document.getElementById('hosted-config');
  const cardMessage = document.getElementById('card-message');
  const dollars = n => '$' + (n / 100).toFixed(2);
  function payment() {
    const method = field('method').value;
    const cardFields = document.getElementById('card-fields');
    if (cardFields) cardFields.hidden = method !== 'card';
    const noFee = method === 'waived' || method === 'pro_bono';
    const prices = feeData[field('practice_area_id').value];
    const feeSettings = method === 'card' && config ? 'Admin > Payments' : 'Admin > Modules > Intake settings';
    let amount = prices && prices[field('emergency').checked ? 'emergency' : 'standard'];
    if (method === 'card' && config) amount = Number(field('emergency').checked ? config.dataset.emergency : config.dataset.standard);
    feeText.textContent = noFee ? 'No consultation fee.' : prices && prices.message && !(method === 'card' && config) ? prices.message : amount > 0 ? 'Consultation fee: ' + dollars(amount) + '.' : 'No consultation fee is set. Set it in '+feeSettings+', or choose waived or pro bono.';
    const other = field('referral_source').value === 'Other';
    field('referral_other').disabled = !other;
    field('referral_other').parentElement.hidden = !other;
    if (method === 'card' && config && !hosted && !cardLoading) {
      cardLoading = true;
      const script = document.createElement('script');
      script.src = config.dataset.url;
      script.onload = function () {
        try {
          hosted = window.AffiniPay.HostedFields.initializeFields({publicKey: config.dataset.key, fields: [
            {selector: '#card-number', input: {type: 'credit_card_number'}},
            {selector: '#card-cvv', input: {type: 'cvv'}}
          ]}, state => { cardMessage.textContent = state.isReady ? 'Secure card fields ready.' : 'Enter the card details.'; });
        } catch (_) { cardMessage.textContent = 'Secure card fields could not load. Choose another payment method or reload this call.'; }
      };
      script.onerror = () => { cardMessage.textContent = 'Secure card fields could not load. Choose another payment method or reload this call.'; };
      document.head.appendChild(script);
    }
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
      if (!response.ok) throw new Error();
      const data=await response.json();if(n!==loadNumber)return;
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
      if(field('method').value==='card') {
        if(config) {
          const state = hosted && hosted.getState();
          if(!state || !state.isReady) throw new Error('Enter the card details and wait for secure card fields to be ready.');
          const month=document.getElementById('exp-month').value,year=document.getElementById('exp-year').value;
          if(!month||!year)throw new Error('Enter the expiration month and year.');
          const token=await hosted.getPaymentToken({name:field('first_name').value+' '+field('last_name').value,email:field('email').value,address1:document.getElementById('billing-address').value,postal_code:document.getElementById('billing-zip').value,exp_month:month,exp_year:year});
          field('payment_token').value=token.id;
        } else {field('payment_token').value=field('processor_token').value; if(!field('payment_token').value)throw new Error('Enter a secure token from the linked payment processor.');}
      }
      if(submitter && submitter.name) {const input=document.createElement('input');input.type='hidden';input.name=submitter.name;input.value=submitter.value;form.appendChild(input);}
      HTMLFormElement.prototype.submit.call(form);
    } catch(error) {saving=false;buttons.forEach(b=>b.disabled=false);problem.hidden=false;problem.textContent=error.message;}
  });
  payment();loadSlots(false);
})();
