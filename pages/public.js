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
    const button = form.querySelector('button[type=submit]');
    button.disabled = true;
    try {
      if (!form.elements.payment_token.value) {
        if (form.dataset.processor === 'lawpay') {
          const card = await TogavsuCard.collect({coreOrigin: new URL(document.baseURI).origin, module: 'intake', step: form.dataset.step, purpose: form.dataset.purpose});
          form.elements.payment_token.value = card.token_id;
        } else {
          form.elements.payment_token.value = form.elements.processor_token.value;
        }
      }
      const response = await fetch(form.action, {method: 'POST', credentials: 'include', body: new URLSearchParams(new FormData(form))});
      if (response.ok) { window.location.assign(response.url); return; }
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
      document.getElementById('payment-problem').textContent = error.message;
    }
  });
})();
