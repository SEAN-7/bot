// Loaded only by the cloud server. The homepage stays mounted through checkout.
(async () => {
  const {issuer, key} = JSON.parse(document.querySelector('#cloud').textContent)
  const $ = selector => document.querySelector(selector)
  $('.top nav').insertAdjacentHTML('beforeend', '<button id="login" disabled>sign in</button><div hidden id="account"></div>')
  $('.term').insertAdjacentHTML('beforebegin', `
    <section id="launch">
      <button class="action" disabled>start chatting →</button>
      <p>Hosted on AWS · Bring your own Anthropic or OpenAI key</p>
    </section>
    <section id="workspace" hidden>
      <div id="billing" hidden>
        <h1>host your bot<span class="cur"></span></h1>
        <p>Your subscription covers a dedicated AWS machine. Anthropic or OpenAI bills you separately for model usage.</p>
        <div id="plans"></div>
      </div>
      <form id="connect" hidden>
        <h1>connect a model<span class="cur"></span></h1>
        <label>Provider<select id="provider"><option value="anthropic">Anthropic · Claude Sonnet 4.6</option><option value="openai">OpenAI · GPT-5 mini</option></select></label>
        <label>API key<input id="secret" type="password" required pattern="sk-[a-zA-Z0-9_\\-]{12,512}" autocomplete="off" placeholder="sk-…"></label>
        <p>Your key stays on your VM after setup. Your provider bills you for usage. The provider is fixed for this machine.</p>
        <button class="action">save key →</button> <button type="button" hidden id="cancel">cancel</button>
      </form>
      <section id="chat" hidden>
        <div class="chatbar"><span>bot<span class="cur"></span></span><button id="change"></button></div>
        <div id="messages" role="log" tabindex="0" aria-label="Recent conversation"></div>
        <form id="composer"><span aria-hidden="true">›</span><textarea rows="2" required maxlength="4000" aria-label="Message bot" placeholder="Message bot…"></textarea><button class="action" aria-label="Send message">↑</button></form>
      </section>
      <p id="status" role="status"></p><button id="retry" hidden>refresh ↻</button>
    </section>`)
  const launch = $('#launch button'), login = $('#login'), status = $('#status')
  const input = $('textarea'), secret = $('#secret'), provider = $('#provider')
  function load(path) {
    return new Promise((resolve, reject) => {
      const script = document.createElement('script')
      script.crossOrigin = 'anonymous'
      script.src = issuer + '/npm/@clerk/' + path
      script.dataset.clerkPublishableKey = key
      script.onload = resolve
      script.onerror = reject
      document.head.append(script)
    })
  }
  try {
    await load('ui@1/dist/ui.browser.js')
    await load('clerk-js@6/dist/clerk.browser.js')
    await Clerk.load({
      ui: {ClerkUI: window.__internal_ClerkUICtor},
      appearance: {variables: {colorBackground:'#161d1b', colorForeground:'#e6efe9', colorPrimary:'#5cf2a0',
        colorPrimaryForeground:'#0d1110', colorInput:'#0d1110', colorInputForeground:'#e6efe9', borderRadius:'4px'}}
    })
  } catch {
    launch.textContent = 'retry sign in ↻'
    launch.disabled = false
    launch.onclick = () => location.reload()
    return
  }
  login.disabled = launch.disabled = false
  launch.onclick = () => Clerk.openSignUp()
  login.onclick = () => Clerk.openSignIn()
  let session, timer, queued, busy = false, editing = false, plans = false, previous = ''
  function show(id) {
    for (const name of ['chat','connect','billing']) $('#' + name).hidden = name !== id
  }
  function render(data) {
    status.textContent = ''
    if (data.Status === 'subscribe') {
      show('billing')
      if (!plans) {
        Clerk.mountPricingTable($('#plans'))
        plans = true
      }
      return
    }
    if (plans) {
      Clerk.unmountPricingTable($('#plans'))
      plans = false
    }
    if (data.Status === 'starting') {
      show('')
      status.textContent = 'Starting your AWS machine… This can take a few minutes.'
      return
    }
    if (data.Status === 'key') {
      show('connect')
      editing = true
      return
    }
    show('chat')
    provider.value = data.Provider
    provider.disabled = true
    $('#change').textContent = data.Provider + ' · replace key'
    $('#cancel').hidden = false
    const log = $('#messages')
    const messages = data.Messages || []
    const content = JSON.stringify(messages)
    if (previous !== content) {
      previous = content
      const follow = log.scrollHeight - log.scrollTop - log.clientHeight < 60
      log.replaceChildren()
      if (!messages.length) log.textContent = 'Your bot is ready. What should it work on?'
      for (const {Role,Text} of messages) {
        const line = document.createElement('div'), label = document.createElement('b')
        label.textContent = Role
        line.append(label, document.createTextNode(Text))
        log.append(line)
      }
      if (follow) log.scrollTop = log.scrollHeight
    }
    status.textContent = ({
      working: 'bot is working…',
      provider_error: 'Provider request failed. Check your key, model access and usage limits.',
      interrupted: 'The last run stopped early. Send a message to continue.'
    })[data.Status] || ''
  }
  async function refresh(body = {}) {
    if (!session) return
    if (busy) {
      if (body.Message && !input.disabled) queued = body
      return
    }
    busy = true
    clearTimeout(timer)
    $('#retry').hidden = true
    const controls = body.Message || body.Key
      ? [input, secret, provider, $('#change'), $('#cancel'), ...document.querySelectorAll('#workspace .action')]
      : [$('#change')]
    for (const el of controls) el.disabled = true
    if (body.Message) status.textContent = 'Sending…'
    if (body.Key) status.textContent = 'Connecting…'
    let delay = 6000
    try {
      const token = await Clerk.session.getToken()
      const res = await fetch('/api/bot', {method:'POST', headers:{Authorization:'Bearer ' + token,'Content-Type':'application/json'}, body:JSON.stringify(body)})
      if (!res.ok) throw new Error()
      const data = await res.json()
      if (body.Key) { secret.value = ''; editing = false }
      if (body.Message && !['starting','subscribe','key'].includes(data.Status)) input.value = ''
      if (!editing) render(data)
      if (body.Message && data.Status === 'ready' && data.Messages?.at(-1)?.Text !== body.Message) status.textContent = 'Sent · waiting for bot…'
      if (data.Status === 'ready' && !body.Message) delay = 20000
    } catch {
      status.textContent = body.Message ? 'Delivery uncertain. Refresh before sending again.' : 'Could not connect. Please try again.'
      $('#retry').hidden = false
    } finally {
      busy = false
      for (const el of controls) el.disabled = false
      provider.disabled = !$('#cancel').hidden
      if (queued) {
        const next = queued
        queued = null
        if (input.value.trim() === next.Message && !$('#chat').hidden) refresh(next)
      }
      if (body.Message) input.focus()
      if (!busy && !editing && $('#retry').hidden) timer = setTimeout(() => refresh(), delay)
    }
  }
  $('#retry').onclick = () => { editing = false; refresh() }
  $('#change').onclick = () => { clearTimeout(timer); editing = true; show('connect'); secret.focus() }
  $('#cancel').onclick = () => { editing = false; secret.value = ''; show('chat'); refresh() }
  $('#connect').onsubmit = e => { e.preventDefault(); refresh({Provider:provider.value, Key:secret.value.trim()}) }
  $('#composer').onsubmit = e => { e.preventDefault(); if (input.value.trim()) refresh({Message:input.value.trim()}) }
  input.onkeydown = e => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); $('#composer').requestSubmit() }
  }
  Clerk.addListener(({user, session:active}) => {
    if (session && session !== active?.id) {
      document.body.replaceChildren()
      return location.reload()
    }
    if (!user || !active || session) return
    session = active.id
    document.body.classList.add('signed')
    login.hidden = true
    $('#account').hidden = $('#workspace').hidden = false
    Clerk.mountUserButton($('#account'))
    status.textContent = 'Checking your subscription…'
    refresh()
  })
})()
