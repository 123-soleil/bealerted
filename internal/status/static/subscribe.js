// Asks to know when a product works again, by email or with a notification of the browser.
const dialog = document.getElementById('subscribe')
const inside = name => document.getElementById('subscribe-' + name)
const [ways, answer, browser] = [inside('ways'), inside('answer'), inside('browser')]
const form = dialog.querySelector('form')
// Without the password that the address may have, which fetch refuses.
const base = location.origin + location.pathname
let product

const canNotify = browser && 'PushManager' in window && 'serviceWorker' in navigator && 'Notification' in window
if (browser) browser.hidden = !canNotify
if (form || canNotify) document.body.classList.add('can-subscribe')

const say = (text, over) => {
  answer.textContent = text.replace('{product}', () => product.title)
  // The answer is read again by the readers of screens, and stays alone.
  if (over) { ways.hidden = true; inside('close').focus() }
}

// The customer may choose another product before the end: asked is the one of the request.
async function send(asked, way) {
  const response = await fetch(new URL('subscriptions', base), {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ product: asked.product, ...way }), signal: AbortSignal.timeout(15000),
  })
  if (product !== asked) return
  if (response.status === 409) return say(dialog.dataset.works, true)
  if (!response.ok) throw new Error('status ' + response.status)
  say(dialog.dataset.done, true)
}

async function subscribe() {
  const registration = await navigator.serviceWorker.register(new URL('push.js', base))
  await navigator.serviceWorker.ready
  const key = Uint8Array.from(atob(dialog.dataset.key.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0))
  const options = { userVisibleOnly: true, applicationServerKey: key }
  try {
    return await registration.pushManager.subscribe(options)
  } catch (error) {
    // The browser has a subscription for a key that the server lost.
    const old = await registration.pushManager.getSubscription()
    if (!old) throw error
    await old.unsubscribe()
    return registration.pushManager.subscribe(options)
  }
}

// The same button is not used twice while it works.
async function during(button, work) {
  const asked = product
  button.disabled = true
  answer.textContent = ''
  try {
    await work(asked)
  } catch {
    if (product === asked) say(dialog.dataset.failed)
  } finally {
    button.disabled = false
  }
}

document.getElementById('products').addEventListener('click', event => {
  const button = event.target.closest('.subscribe')
  if (!button) return
  product = { ...button.dataset }
  inside('product').textContent = product.title
  answer.textContent = ''
  ways.hidden = false
  dialog.showModal()
})
inside('close').addEventListener('click', () => dialog.close())
form?.addEventListener('submit', event => {
  event.preventDefault()
  during(form.querySelector('button'), asked => send(asked, { email: inside('email').value }))
})
browser?.addEventListener('click', () => during(browser, async asked => {
  if (await Notification.requestPermission() !== 'granted') return say(dialog.dataset.refused)
  await send(asked, { push: await subscribe() })
}))
