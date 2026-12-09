// Run with node acceptance/payment_retry_test.js. Uses the shipped scripts and
// successful form controls; card capture and HTTP are local stand-ins.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');

async function staffRetry(code) {
  let written = '', closed = false;
  const markup = '<form id="phone-intake"><input name="idempotency_key" value="new-key"></form>';
  const events = {}, fields = {};
  for (const name of ['method', 'payment_token', 'processor_token', 'emergency', 'format', 'appointment_choice', 'date', 'time', 'context', 'referral_source', 'referral_other']) {
    fields[name] = {name, value: '', checked: false, parentElement: {}};
  }
  fields.method.value = 'card'; fields.format.value = 'in_person'; fields.appointment_choice.value = 'none';
  const nodes = new Map();
  for (const id of ['phone-intake', 'intake-fees', 'consult-fee', 'slot-message', 'appointment-summary', 'date-chips', 'time-chips', 'submit-message', 'hosted-config', 'card-message', 'add-person', 'video-attorney-warning']) {
    nodes.set(id, {textContent: '', replaceChildren() {}, appendChild() {}});
  }
  nodes.get('intake-fees').textContent = JSON.stringify({enabled:true, standard_cents:16300, emergency_cents:42700});
  const form = nodes.get('phone-intake');
  form.elements = {namedItem: name => fields[name]}; form.dataset = {prefix:'/m/intake'};
  form.addEventListener = (name, cb) => events[name] = cb;
  form.querySelectorAll = () => [{disabled:false}];
  const purposes = [], sent = [];
  const window = {}; window.parent = window;
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../pages/staff.js'), 'utf8'), {
    document:{getElementById:id=>nodes.get(id), baseURI:'http://localhost/',open(){},write:html=>written=html,close:()=>closed=true}, window, URL, URLSearchParams, Intl,
    FormData:class {constructor(){return Object.entries(fields).map(([name,f])=>[name,f.value]);}},
    DOMParser:class {parseFromString(){return {querySelector:selector=>code && selector==='[data-code='+code+']'?{}:selector==='.problem'?{textContent:'Check the form and try again.'}:null};}},
    TogavsuCard:{collect:async options=>{purposes.push(options.purpose);return {token_id:'synthetic-'+purposes.length};}},
    fetch:async (url,options)=>{
      if (!options.body) return {ok:true,json:async()=>({slots:[],time_zone:'UTC'})};
      sent.push(new URLSearchParams(options.body).get('payment_token'));
      return {ok:false,status:code==='card_rejected'?402:code==='consult_fee_changed'?409:422,text:async()=>code?markup:'<p class="problem">Check the form and try again.</p>'};
    }
  });
  const submit = () => events.submit({preventDefault(){}});
  if (code) {await submit();assert.equal(written,markup);assert.ok(closed);await submit();assert.equal(sent.length,1);return;}
  await submit(); assert.equal(fields.payment_token.value,'synthetic-1');
  fields.emergency.checked=true; events.change({target:fields.emergency});
  assert.equal(fields.payment_token.value,'');
  await submit(); assert.deepEqual(purposes,['standard_consultation','emergency_consultation']);
  assert.deepEqual(sent,['synthetic-1','synthetic-2']);
  fields.method.value='cash'; events.change({target:fields.method}); assert.equal(fields.payment_token.value,'');
  fields.method.value='card'; events.change({target:fields.method});
  await submit(); assert.equal(purposes.length,3);
}
async function publicDecline() {
  const events = {}, sent = [];
  const form = {elements:{payment_token:{value:''}},dataset:{processor:'lawpay',step:'synthetic-step',purpose:'standard_consultation'},addEventListener:(name,cb)=>events[name]=cb,querySelector:()=>({disabled:false})};
  let collected=0, location='';
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../pages/public.js'), 'utf8'), {
    document:{getElementById:id=>id==='public-payment'?form:{},baseURI:'http://localhost/'},
    URL, URLSearchParams, window:{location:{assign:url=>location=url}},
    FormData:class {constructor(){return [['payment_token',form.elements.payment_token.value]];}},
    DOMParser:class {parseFromString(){return {querySelector:selector=>selector==='.problem'?{textContent:'The card was declined. Try another card.'}:null};}},
    TogavsuCard:{collect:async()=>({token_id:'synthetic-'+(++collected)})},
    fetch:async (_,options)=>{sent.push(new URLSearchParams(options.body).get('payment_token'));return {ok:sent.length===2,status:sent.length===1?402:200,url:'/questionnaire',text:async()=>''};}
  });
  await events.submit({preventDefault(){}}); assert.equal(form.elements.payment_token.value,'');
  await events.submit({preventDefault(){}}); assert.deepEqual(sent,['synthetic-1','synthetic-2']); assert.equal(location,'/questionnaire');
}
async function publicPriceChange() {
  for (const code of ['consult_fee_changed', 'card_rejected']) {
    const events = {};
    let written = '', closed = false, captures = 0;
    const markup = '<p class="problem" data-code="' + code + '">Review the current fee.</p><p>Consultation fee: $191.00.</p>';
    const form = {elements:{payment_token:{value:''}},dataset:{processor:'lawpay',step:'synthetic-step',purpose:'standard_consultation'},addEventListener:(name,cb)=>events[name]=cb,querySelector:()=>({disabled:false})};
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../pages/public.js'), 'utf8'), {
      document:{getElementById:id=>id==='public-payment'?form:{},baseURI:'http://localhost/',open(){},write:html=>written=html,close:()=>closed=true},
      URL, URLSearchParams, window:{location:{assign(){throw new Error('unexpected success');}}},
      FormData:class {constructor(){return [['payment_token',form.elements.payment_token.value]];}},
      DOMParser:class {parseFromString(){return {querySelector:selector=>selector==='[data-code='+code+']'?{}:null};}},
      TogavsuCard:{collect:async()=>({token_id:'synthetic-'+(++captures)})},
      fetch:async()=>({ok:false,status:code==='card_rejected'?402:409,text:async()=>markup})
    });
    await events.submit({preventDefault(){}});
    assert.equal(written,markup); assert.ok(closed); assert.equal(captures,1);
    await events.submit({preventDefault(){}}); assert.equal(captures,1);
  }
}
(async()=>{await staffRetry();for(const code of ['card_rejected','consult_fee_off','consult_fee_unset','consult_fee_changed'])await staffRetry(code);await publicDecline();await publicPriceChange();process.stdout.write('Payment retry script tests passed.\n');})().catch(error=>{console.error(error);process.exitCode=1;});
