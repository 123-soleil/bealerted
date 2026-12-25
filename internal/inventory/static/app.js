import { api, badge, count, h, icon, keepFocus, labelChips, labelFilter, openSettings, search, selecting, since, startTheme, time } from './lib.js'
import { startLogin } from './login.js'

const main = document.getElementById('main')
const root = 'api/ba-inventory/v1/'
// How often the page asks for the changes, in ms.
const interval = 15000

const names = { major: 'Major update', minor: 'Minor update', patch: 'Patch', unknown: 'Unknown', current: 'Up to date', untracked: 'Not tracked' }
const colors = { major: 'firing', minor: 'pending', patch: 'ok', unknown: 'error-state', current: 'inactive', untracked: 'muted' }
const order = Object.keys(names)
// kind joins the state and the size of the update.
const kind = s => s.size || s.state

const notices = h('div', { role: 'status' }), summary = h('div', { class: 'block summary', role: 'group', 'aria-label': 'Filter by state' })
const toolbar = h('div', { class: 'block toolbar' }), content = h('div', {})
main.replaceChildren(notices, summary, toolbar, content)

let params = new URLSearchParams(location.hash.split('?')[1])
let data, text, failedAt, failure
let turn = 0 // Of the last request: an older answer must not replace a newer one.

const get = name => params.get(name) ?? ''
function set(name, value) {
  value ? params.set(name, value) : params.delete(name)
  const query = params.toString()
  history.replaceState(null, '', '#/' + (query ? '?' + query : ''))
  draw()
}

// failed tells that a version is the one of before, or was never read.
const failed = (check, read) => check?.error && h('small', { class: 'failure' }, `${read ? `Not read since ${time(check.readAt)}` : 'Never read'}: ${check.error}`)

function running(s) {
  return [
    s.running.length === 0 && !s.runningCheck.error && h('small', {}, 'Not read yet'),
    s.running.map(one => h('div', {}, h('span', { class: 'version' }, one.version),
      one.instances?.length > 0 && (one.instances.length === 1 && s.running.length === 1 ? undefined
        : h('details', { 'data-instances': s.name + ' ' + one.version }, h('summary', { 'data-key': 'instances ' + s.name + ' ' + one.version }, count(one.instances.length, 'instance')), one.instances.map(name => h('div', {}, name)))))),
    failed(s.runningCheck, s.running.length > 0),
  ]
}

function latest(s) {
  if (!s.latestCheck) return h('small', {}, 'Not tracked')
  const release = s.latest
  return [
    !release && !s.latestCheck.error && h('small', {}, 'Not read yet'),
    release && h('span', { class: 'version' }, /^https?:\/\//i.test(release.link ?? '') ? h('a', { href: release.link, rel: 'noreferrer' }, release.version) : release.version),
    release?.publishedAt && h('small', { title: time(release.publishedAt) }, `${since(release.publishedAt)} ago`),
    failed(s.latestCheck, release),
  ]
}

const addLabel = (name, value) => {
  const matcher = `${/^[a-zA-Z_][a-zA-Z0-9_]*$/.test(name) ? name : JSON.stringify(name)}=${JSON.stringify(value)}`
  if (!get('filter').includes(matcher)) set('filter', (get('filter') + ' ' + matcher).trim())
  drawToolbar()
}

const row = s => h('tr', {},
  h('td', {}, h('span', { class: 'name' }, s.link ? h('a', { href: s.link, rel: 'noreferrer' }, s.title) : s.title), s.title !== s.name && h('small', {}, s.name), s.labels && labelChips(s.labels, addLabel)),
  h('td', { 'data-label': 'Running' }, running(s)),
  h('td', { 'data-label': 'Latest' }, latest(s)),
  h('td', { 'data-label': 'State' }, badge(names[kind(s)] ?? kind(s), colors[kind(s)]), s.level && h('small', {}, 'Alert: ' + s.level), s.reason && h('small', {}, s.reason)))

function draw() {
  const deaf = (data?.servers ?? []).filter(s => s.error)
  notices.replaceChildren(...deaf.map(s => h('p', { class: 'notice error' }, `${s.name} does not receive the alerts: ${s.error}`)), failure ? h('p', { class: 'notice error' }, `${failure} ${data ? `This is what it said ${since(failedAt)} ago.` : ''}`) : '')
  if (!data || selecting(content)) return
  const opened = new Set([...content.querySelectorAll('details[open]')].map(e => e.dataset.instances))
  const giveBack = [keepFocus(summary), keepFocus(content)]
  let matches = () => true, problem
  try { matches = labelFilter(get('filter')) } catch (e) { problem = 'Invalid filter: ' + e.message }
  const found = data.services.filter(s => matches({ ...s.labels, name: s.name }, s.title, ...s.running.map(one => one.version), s.latest?.version ?? ''))
  const chosen = get('state')
  summary.replaceChildren(...order.map(state => [state, found.filter(s => kind(s) === state).length]).filter(([state, n]) => n > 0 || state === chosen).map(([state, n]) =>
    h('button', { type: 'button', class: 'figure ' + colors[state], 'aria-pressed': String(state === chosen), 'data-key': state, onclick: () => set('state', state === chosen ? '' : state) },
      h('strong', {}, String(n)), h('span', {}, names[state]))))
  const shown = found.filter(s => !chosen || kind(s) === chosen).sort((a, b) => order.indexOf(kind(a)) - order.indexOf(kind(b)))
  content.replaceChildren(
    problem ? h('p', { class: 'notice error' }, problem) : '',
    h('p', { class: 'totals' }, shown.length === data.services.length ? count(shown.length, 'service') : `${shown.length} of ${count(data.services.length, 'service')}`),
    shown.length === 0 ? h('div', { class: 'block empty' }, 'No service matches the filters.')
      : h('div', { class: 'block scroll' }, h('table', { class: 'services' },
        h('thead', {}, h('tr', {}, ['Service', 'Running', 'Latest', 'State'].map(name => h('th', { scope: 'col' }, name)))), h('tbody', {}, shown.map(row)))))
  for (const e of content.querySelectorAll('details')) e.open = opened.has(e.dataset.instances)
  giveBack.forEach(f => f())
  document.getElementById('version').textContent = 'ba-inventory ' + data.version
  const updates = data.services.filter(s => s.state === 'update').length
  document.title = (updates ? `(${updates}) ` : '') + 'ba-inventory'
}

function drawToolbar() {
  toolbar.replaceChildren(search('Filter', 'team="web", or words', get('filter'), value => set('filter', value)))
}

async function refresh() {
  const mine = ++turn
  const failing = failure !== undefined
  try {
    const answer = await api(root + 'services')
    if (mine !== turn) return
    failure = undefined
    failedAt = Date.now()
    const next = JSON.stringify(answer)
    if (next === text && !failing) return
    data = answer
    text = next
  } catch (e) {
    if (mine !== turn) return
    failure = e.message
    failedAt ??= Date.now()
  }
  draw()
}

document.querySelector('.skip').addEventListener('click', e => { e.preventDefault(); main.focus() })
const controls = document.getElementById('controls')
controls.append(h('button', { type: 'button', class: 'icon-button', 'aria-label': 'Settings', title: 'Settings', onclick: () => openSettings(draw) }, icon('gear')))
addEventListener('hashchange', () => { params = new URLSearchParams(location.hash.split('?')[1]); drawToolbar(); draw() })
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh() })
startTheme()
drawToolbar()
const account = h('div', { class: 'controls' })
controls.prepend(account)
const showSession = startLogin(root, start)
async function start() {
  refresh()
  try {
    account.replaceChildren(...showSession(await api(root + 'session')))
  } catch { /* Otherwise the server still knows it. */ }
}
start()
setInterval(refresh, interval)
