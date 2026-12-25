import alerts from './alerts.js'
import history from './history.js'
import home from './home.js'
import { api, button, dialog, h, hideTip, icon, select, settings } from './lib.js'
import notifiers from './notifiers.js'
import digests from './digests.js'
import routes from './routes.js'
import rules from './rules.js'
import silences from './silences.js'
import sources from './sources.js'
import status from './status.js'

const pages = { home, alerts, history, rules, silences, sources, notifiers, routes, digests, status }
const main = document.getElementById('main'), nav = document.getElementById('nav'), menu = document.getElementById('menu')
// How many lines are shown before a button.
const lines = 100

let current // The page that is shown.
let timer
let visit = 0

// Page is one visit to a page: its filters are in the address.
class Page {
  opened = new Set()
  shown = new Map()
  done = new Set()

  constructor(name, path, params, status) {
    Object.assign(this, { name, path, params, status, view: pages[name] })
    this.failure = h('p', { class: 'notice error', role: 'alert', hidden: true })
    this.content = h('div', {}, h('p', { class: 'empty' }, 'Loading…'))
    const tools = this.view.toolbar(this).filter(Boolean)
    this.toolbar = h('div', { class: 'block toolbar' }, tools)
    main.replaceChildren(h('h1', { hidden: true }, this.view.title), ...(tools.length ? [this.toolbar] : []), this.failure, this.content)
  }

  get(name) { return this.params.get(name) ?? '' }

  // set changes filters. The toolbar is only drawn again if they do not come from it.
  set(values, redraw = false) {
    for (const [name, value] of Object.entries(values)) value ? this.params.set(name, value) : this.params.delete(name)
    const query = this.params.toString()
    window.history.replaceState(null, '', '#/' + this.path.join('/') + (query ? '?' + query : ''))
    if (redraw) this.toolbar.replaceChildren(...this.view.toolbar(this).filter(Boolean))
    if (!this.view.remote) return this.draw()
    this.content.setAttribute('aria-busy', 'true')
    clearTimeout(this.typing) // The server filters: wait for the end of a word.
    this.typing = setTimeout(() => { if (current === this) this.refresh() }, 250)
  }

  once(what) { return !this.done.has(what) && Boolean(this.done.add(what)) }

  limit(list, draw, key = '') {
    const count = this.shown.get(key) ?? lines
    return [list.slice(0, count).map(draw), list.length > count && button(`Show more (${list.length - count})`, () => { this.shown.set(key, count + lines); this.draw() }, 'plain')]
  }

  async refresh() {
    const mine = this.asked = (this.asked ?? 0) + 1
    // A slow answer must not replace a newer one.
    const late = () => current !== this || mine < (this.answered ?? 0)
    try {
      const data = await this.view.load(this.status, this)
      if (late()) return
      this.answered = mine
      if (mine === this.asked) this.content.removeAttribute('aria-busy')
      this.fail('')
      // The minute is there for the durations, such as "ends in 2h".
      const text = Math.floor(Date.now() / 60000) + JSON.stringify(data)
      const changed = text !== this.text
      Object.assign(this, { data, text })
      // Do not take away a text that is being selected.
      if (changed && (this.first === undefined || getSelection().isCollapsed)) this.draw()
      else if (changed) this.text = undefined
      if (this.first === undefined) {
        this.first = false
        this.view.start?.(this)
      }
    } catch (e) {
      if (late()) return
      this.content.removeAttribute('aria-busy')
      this.fail(e.message + (this.data ? ' This page is not up to date.' : ''))
    }
  }

  fail(text) {
    this.failure.textContent = text
    this.failure.hidden = !text
  }

  draw() {
    if (!this.data) return
    const restore = keepFocus(this.content)
    let content
    try {
      content = this.view.draw(this, this.data)
    } catch (e) {
      if (!(e instanceof SyntaxError)) throw e
      content = [h('p', { class: 'notice error', role: 'alert' }, 'Invalid filter: ' + e.message)]
    }
    hideTip()
    this.content.replaceChildren(...content.flat(Infinity).filter(Boolean))
    restore()
  }
}

// keepFocus returns a function that gives the focus back to the same control, once the content is
// new: the one with its key, or else at the same place of the same opened line.
function keepFocus(content) {
  const active = document.activeElement
  if (!active || !content.contains(active)) return () => {}
  const byKey = key => [...content.querySelectorAll('[data-key]')].find(e => e.dataset.key === key)
  const controls = area => [...area.querySelectorAll('a[href], button, input, select, textarea, [tabindex]')]
  const { key } = active.dataset
  const line = key ? undefined : active.closest('.open')
  const lineKey = line?.querySelector('[data-key]')?.dataset.key
  const place = controls(line ?? content).indexOf(active), text = active.textContent
  return () => {
    let next = key && byKey(key)
    if (!key) {
      const head = lineKey && byKey(lineKey)
      const all = controls(head?.parentElement ?? content)
      next = all[place]?.textContent === text ? all[place] : all.find(e => text && e.textContent === text) ?? head
    }
    next?.focus({ preventScroll: true })
  }
}

async function route() {
  const mine = ++visit
  document.querySelector('dialog')?.close()
  hideTip()
  const [path, query] = location.hash.replace(/^#\/?/, '').split(/\?(.*)/s)
  const parts = path.split('/').map(part => { try { return decodeURIComponent(part) } catch { return part } })
  let state
  try {
    state = await api('api/ui/v1/status')
  } catch (e) {
    if (mine !== visit) return
    current = undefined
    main.replaceChildren(h('p', { class: 'notice error', role: 'alert' }, e.message))
    return
  }
  if (mine !== visit) return // Another page was opened meanwhile.
  const visible = Object.keys(pages).filter(name => (name !== 'silences' || state.notifications) && (!['rules', 'sources'].includes(name) || state.rules) && (name !== 'history' || state.history) && (name !== 'routes' || state.notifications && !state.disabled.includes('route_simulator')) && (name !== 'digests' || state.notifications && state.history && !state.disabled.includes('digests')) && (name !== 'home' || !state.disabled.includes('home_page')))
  if (!visible.includes(parts[0])) parts.splice(0, parts.length, visible[0])
  const name = parts[0]
  nav.replaceChildren(...visible.map(p => h('a', { href: '#/' + p, 'aria-current': p === name ? 'page' : undefined }, pages[p].title)))
  document.getElementById('version').textContent = 'bealerted ' + state.version
  document.title = pages[name].title + ' - ba-ui'
  toggleMenu(false)
  current = new Page(name, parts, new URLSearchParams(query ?? ''), state)
  await current.refresh()
}

function toggleMenu(open) {
  nav.classList.toggle('open', open)
  menu.setAttribute('aria-expanded', String(open))
}

function plan() {
  clearInterval(timer)
  const seconds = Number(settings.get('refresh', '30'))
  if (seconds) timer = setInterval(() => { if (!document.hidden) current ? current.refresh() : route() }, seconds * 1000)
}

const systemTheme = matchMedia('(prefers-color-scheme: dark)')
function applyTheme() {
  const theme = settings.get('theme', 'system')
  document.documentElement.dataset.theme = theme === 'system' ? (systemTheme.matches ? 'dark' : 'light') : theme
}

function openSettings() {
  dialog('Settings', () => h('div', { class: 'form' },
    select('Theme', [['system', 'Same as the system'], ['light', 'Light'], ['dark', 'Dark']], settings.get('theme', 'system'), v => { settings.set('theme', v); applyTheme() }),
    select('Time zone', [['local', 'This browser: ' + Intl.DateTimeFormat().resolvedOptions().timeZone], ['UTC', 'UTC']], settings.get('timezone', 'local'), v => { settings.set('timezone', v); current?.view.remote ? current.refresh() : current?.draw() })), 'small')
}

document.querySelector('.skip').addEventListener('click', e => { e.preventDefault(); main.focus() })
menu.append(icon('menu'))
menu.addEventListener('click', () => toggleMenu(!nav.classList.contains('open')))
document.getElementById('controls').append(
  h('label', { class: 'control' }, h('span', { class: 'wide' }, 'Refresh'), h('select', {
    'aria-label': 'Refresh interval', value: settings.get('refresh', '30'), onchange: e => { settings.set('refresh', e.target.value); plan() },
  }, [['0', 'Off'], ['5', '5s'], ['10', '10s'], ['30', '30s'], ['60', '1m'], ['300', '5m']].map(([value, text]) => h('option', { value }, text)))),
  h('button', { type: 'button', class: 'icon-button', 'aria-label': 'Refresh now', title: 'Refresh now', onclick: () => current ? current.refresh() : route() }, icon('refresh')),
  h('button', { type: 'button', class: 'icon-button', 'aria-label': 'Settings', title: 'Settings', onclick: openSettings }, icon('gear')))
systemTheme.addEventListener('change', applyTheme)
addEventListener('hashchange', route)
document.addEventListener('visibilitychange', () => { if (!document.hidden) current?.refresh() })
applyTheme()
plan()
route()
