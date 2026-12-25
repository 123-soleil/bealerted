import { api, count, duration, h } from './lib.js'

const [top, notices, main, more] = ['top', 'notices', 'main', 'more'].map(id => document.getElementById(id))
const levels = [['critical', 'critical'], ['high', 'high'], ['medium', 'medium'], ['low', 'low'], ['none', 'without level']]
const name = location.pathname.split('/').at(-1)
const interval = 5000
// The size of a card at the scale 1, and the space between two, in rem.
const card = { width: 21, height: 7 }, gap = 0.75
// The cards are as large as they can be while all of them fit.
const scales = [2.4, 2.1, 1.8, 1.5, 1.25, 1]

let data, lostAt, drawn

// The time of a screen on a wall is the one of its place.
const hour = date => new Date(date).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
const ago = date => {
  const minutes = Math.floor((Date.now() - new Date(date)) / 60000)
  return minutes < 1 ? 'now' : duration(minutes * 60)
}

async function refresh() {
  try {
    const next = await api('api/ba-display/v1/screens/' + name)
    // After an upgrade, the files of the page may be new too. The server answers: it can be read again.
    if (data && next.version !== data.version) return location.reload()
    data = next
    lostAt = undefined
  } catch (e) {
    lostAt ??= { at: Date.now() }
    lostAt.text = e.message
  }
  draw()
}

// fit finds how many cards the screen has room for.
function fit(n) {
  const rem = parseFloat(getComputedStyle(document.documentElement).fontSize)
  const box = main.getBoundingClientRect()
  let room
  for (const scale of scales) {
    const columns = Math.max(1, Math.floor((box.width / rem + gap) / (card.width * scale + gap)))
    const rows = Math.max(1, Math.floor((box.height / rem + gap) / (card.height * scale + gap)))
    room = { scale, columns, cards: columns * rows }
    if (room.cards >= n) break
  }
  return room
}

const tile = one => h('section', { class: 'tile ' + (one.level || 'other') },
  h('header', {}, h('h2', {}, one.name), one.alerts > 1 && h('span', { class: 'number' }, String(one.alerts)), h('span', {}, ago(one.startsAt))),
  h('p', { class: 'text' }, one.text),
  h('p', { class: 'labels' }, one.outdated && h('span', { class: 'outdated' }, 'outdated '),
    [data.servers.length > 1 && one.servers.join(', '), ...one.labels.map(l => `${l.name}: ${l.value}`)].filter(Boolean).join(' · ')))

function draw() {
  const lost = lostAt && h('p', {}, `${lostAt.text} ${data ? `This screen is not up to date since ${hour(lostAt.at)}.` : ''}`)
  document.body.classList.toggle('lost', Boolean(lostAt))
  if (!data) {
    if (lost) { notices.replaceChildren(lost); main.replaceChildren() }
    return
  }
  document.documentElement.dataset.theme = data.theme
  document.title = `${data.alerts ? `(${data.alerts}) ` : ''}${data.title}`
  top.replaceChildren(h('h1', {}, data.title),
    ...levels.filter(([level]) => data.levels[level]).map(([level, text]) => h('span', { class: 'count ' + (level === 'none' ? 'other' : level) }, h('b', {}, String(data.levels[level])), text)),
    h('time', {}, hour(Date.now())))
  const of = state => data.servers.filter(s => s.state === state)
  const down = of('down'), unknown = of('unknown')
  notices.replaceChildren(...[
    lost,
    down.length > 0 && h('p', {}, `${down.map(s => `${s.name} (since ${hour(s.since)})`).join(', ')} ${down.length === 1 ? 'does' : 'do'} not answer: some alerts may be missing or over.`),
  ].filter(Boolean))

  if (!data.cards.length) {
    drawn = undefined
    main.style.gridTemplateColumns = main.style.gridAutoRows = main.style.fontSize = ''
    main.replaceChildren(h('p', { class: 'calm' }, unknown.length ? `Waiting for the first answer of ${unknown.map(s => s.name).join(', ')}…` : down.length ? 'No known alert' : 'No alert',
      !down.length && !unknown.length && h('small', {}, 'All is well.')))
    more.replaceChildren(h('span', {}, data.muted ? `${data.muted} muted` : ''))
    return
  }
  const room = fit(data.cards.length)
  const pages = data.turnPages ? Math.ceil(data.cards.length / room.cards) : 1
  // All the screens with the same configuration show the same page.
  const page = Math.floor(Date.now() / 1000 / (data.turnPages || 1)) % pages
  const shown = data.cards.slice(page * room.cards, (page + 1) * room.cards)
  const next = h('div', {}, shown.map(tile))
  const layout = JSON.stringify([room, next.innerHTML])
  if (layout !== drawn) {
    drawn = layout
    main.style.fontSize = room.scale + 'rem'
    main.style.gridTemplateColumns = `repeat(${Math.min(room.columns, data.cards.length)}, minmax(0, 1fr))`
    main.style.gridAutoRows = card.height * room.scale + 'rem'
    main.replaceChildren(...next.childNodes)
  }
  const others = data.alerts - data.cards.slice(0, room.cards).reduce((sum, one) => sum + one.alerts, 0)
  more.replaceChildren(
    h('span', {}, pages > 1 ? h('b', {}, `Page ${page + 1} of ${pages}`) : others > 0 && h('b', {}, `And ${count(others, 'other alert')} in ${count(data.total - shown.length, 'card')}`)),
    h('span', {}, data.muted ? `${data.muted} muted` : ''))
}

refresh()
setInterval(refresh, interval)
setInterval(draw, 1000) // The clock, the durations and the pages.
addEventListener('resize', draw)
