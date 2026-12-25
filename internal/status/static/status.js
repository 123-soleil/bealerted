// The server writes the whole page. This keeps it up to date, and tells when it no longer is.
const interval = 30000
const lost = document.getElementById('lost')
const parts = ['summary', 'incidents', 'products', 'planned', 'history']
let updatedAt = new Date()

// The times are those of the customer.
const format = new Intl.DateTimeFormat(document.documentElement.lang, { dateStyle: 'medium', timeStyle: 'short' })
const setLost = yes => { lost.hidden = !yes; document.body.classList.toggle('lost', yes) }
const localize = inside => inside.querySelectorAll('time[datetime]').forEach(t => { t.textContent = format.format(new Date(t.dateTime)) })

async function refresh() {
  try {
    // Without the password that the address may have, which fetch refuses.
    const response = await fetch(location.origin + location.pathname, { signal: AbortSignal.timeout(15000) })
    const next = new DOMParser().parseFromString(await response.text(), 'text/html')
    // A proxy may answer with its own page.
    if (!response.ok || parts.some(id => !next.getElementById(id))) throw new Error('not the page')
    localize(next)
    for (const id of parts) {
      const [now, then] = [document.getElementById(id), next.getElementById(id)]
      // What the customer opened stays open.
      const opened = new Set([...now.querySelectorAll('details[open]')].map(e => e.dataset.id))
      then.querySelectorAll('details').forEach(e => { e.open = opened.has(e.dataset.id) })
      if (now.innerHTML !== then.innerHTML) now.replaceChildren(...then.childNodes)
    }
    document.title = next.title
    updatedAt = new Date()
    setLost(false)
  } catch {
    lost.querySelector('time').textContent = format.format(updatedAt)
    setLost(true)
  }
}

localize(document)
setInterval(refresh, interval)
// A browser stops the pages that nobody looks at.
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh() })
