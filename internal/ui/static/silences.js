import { api, badge, button, confirm, count, duration, facts, fold, fromAPI, h, labelChips, matcherChips, matcherText, parseFilter, search, select, time, toast } from './lib.js'
import { silenceForm as askSilence } from './silenceform.js'

const states = { active: 'firing', pending: 'pending', expired: 'muted' }
const remaining = s => {
  const seconds = value => (new Date(value) - Date.now()) / 1000
  return { active: () => 'ends in ' + duration(seconds(s.endsAt)), pending: () => 'starts in ' + duration(seconds(s.startsAt)), expired: () => 'ended ' + duration(seconds(s.endsAt)) + ' ago' }[s.status.state]()
}

export default {
  title: 'Silences',
  load: () => api('api/v2/silences'),
  toolbar: page => [
    select('State', [['', 'Active and pending'], ['active', 'Active'], ['pending', 'Pending'], ['expired', 'Expired'], ['all', 'All']], page.get('state'), v => page.set({ state: v })),
    search('Search', 'Filter by matcher, author or comment', page.get('search'), v => page.set({ search: v })),
    button('New silence', () => silenceForm(page, {}), 'filled', 'plus'),
  ],
  // Links to #/silences/new are those of Alertmanager.
  start(page) {
    if (page.path[1] === 'new') silenceForm(page, { matchers: parseFilter(page.get('filter')).matchers, comment: page.get('comment') })
  },
  draw(page, silences) {
    const id = page.get('id') || (page.path[1] !== 'new' && page.path[1]) || ''
    const state = page.get('state'), words = page.get('search').toLowerCase().split(/\s+/).filter(Boolean)
    if (id && page.once('link')) page.opened.add('silence ' + id)
    const kept = silences.filter(s => {
      if (id) return s.id === id
      const all = [s.id, s.createdBy, s.comment, ...s.matchers.map(m => matcherText(fromAPI(m)))].join('\n').toLowerCase()
      return (state === 'all' || (state ? s.status.state === state : s.status.state !== 'expired')) && words.every(word => all.includes(word))
    })
    return [
      id && h('p', { class: 'notice' }, 'Only one silence. ', h('a', { href: '#/silences' }, 'Show all the silences')),
      h('p', { class: 'totals' }, h('span', {}, 'Silences: ', h('b', {}, String(kept.length))), h('span', {}, 'Total: ', h('b', {}, String(silences.length)))),
      kept.length === 0 && h('p', { class: 'block empty' }, id ? 'This silence does not exist, or it was forgotten.' : 'No silence.'),
      page.limit(kept, s => fold(page, 'silence ' + s.id, {
        block: true,
        name: [matcherChips(s.matchers.map(fromAPI)), h('small', {}, `${s.createdBy}: ${s.comment}`)],
        badges: [h('span', {}, remaining(s)), badge(s.status.state, states[s.status.state])],
        content: () => details(page, s),
      })),
    ]
  },
}

function details(page, s) {
  const values = { matchers: s.matchers.map(fromAPI), comment: s.comment, createdBy: s.createdBy, annotations: s.annotations }
  return h('div', { class: 'details' },
    h('div', { class: 'actions' }, s.status.state === 'expired'
      ? button('Create again', () => silenceForm(page, values), '', 'plus')
      : [button('Edit', () => silenceForm(page, { ...values, id: s.id, startsAt: s.startsAt, endsAt: s.endsAt })),
          button('End now', () => confirm('End the silence', 'The alerts that it mutes will be notified again.', 'End now', async () => {
            try {
              await api('api/v2/silence/' + encodeURIComponent(s.id), { method: 'DELETE' })
              toast('The silence is ended.')
            } catch (e) { toast(e.message) }
            page.refresh()
          }), 'danger')]),
    facts([['Starts', time(s.startsAt)], ['Ends', time(s.endsAt)], ['Created by', s.createdBy], ['Comment', s.comment], ['Updated', time(s.updatedAt)], ['Identifier', s.id]]),
    s.status.state !== 'expired' && affected(values.matchers, kept(page, s)))
}

// kept returns the same box each time that the page is drawn, so that it does not blink.
const boxes = new WeakMap()
function kept(page, s) {
  if (!boxes.has(page)) boxes.set(page, new Map())
  const all = boxes.get(page), key = `${s.id} ${s.updatedAt}`
  if (!all.has(key)) all.set(key, h('div', { 'aria-live': 'polite' }))
  return all.get(key)
}

// affected shows the current alerts that match, as the server understands the matchers.
function affected(matchers, box = h('div', { 'aria-live': 'polite' })) {
  api('api/v2/alerts?' + new URLSearchParams(matchers.map(m => ['filter', matcherText(m)]))).then(alerts => {
    const text = JSON.stringify(alerts.map(a => a.labels))
    if (box.shown === text) return // Nothing to announce again.
    box.shown = text
    box.replaceChildren(h('h3', {}, `${count(alerts.length, 'current alert')} ${alerts.length === 1 ? 'matches' : 'match'}`),
      ...alerts.slice(0, 20).map(a => h('div', { class: 'item firing' }, h('div', { class: 'details' }, labelChips(a.labels)))),
      alerts.length > 20 ? h('p', {}, `And ${alerts.length - 20} more.`) : '')
  }, e => {
    box.shown = undefined
    box.replaceChildren(h('p', { class: 'failure' }, e.message))
  })
  return box
}

// silenceForm creates or changes a silence of this bealerted.
export const silenceForm = (page, values) => askSilence(values, {
  preview: matchers => affected(matchers),
  async save(silence) {
    await api('api/v2/silences', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: values.id, ...silence }) })
    page.refresh()
  },
})
