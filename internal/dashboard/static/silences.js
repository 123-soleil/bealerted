import { annotated, api, badge, button, confirm, count, duration, facts, fold, fromAPI, h, labelChips, labelFilter, matcherChips, matcherText, search, select, time, toast } from './lib.js'
import { silenceForm } from './silenceform.js'
import { app, canEdit, canSilence } from './state.js'

const states = { active: 'firing', pending: 'pending' }

// change does something on several servers. It throws an error if one of them refuses: done has
// those that did it, which must not do it again.
async function change(path, targets, body, done = new Set()) {
  const results = await api('api/ba-dashboard/v1/' + path, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ...body, targets }),
  })
  results.filter(r => !r.error).forEach(r => done.add(r.server))
  app.refresh()
  const failed = results.filter(r => r.error)
  if (failed.length) throw new Error(failed.map(r => `${r.server}: ${r.error}`).join('\n') + (done.size ? `\nDone on ${[...done].join(', ')}.` : ''))
}

const matching = matchers => {
  const matches = labelFilter(matchers.map(matcherText).join(', '))
  return app.data.alerts.filter(a => matches(a.labels))
}

function preview(matchers) {
  let alerts
  try {
    alerts = matching(matchers)
  } catch (e) {
    return h('p', { class: 'failure' }, e.message)
  }
  return h('div', { 'aria-live': 'polite' }, h('h3', {}, `${count(alerts.length, 'current alert')} ${alerts.length === 1 ? 'matches' : 'match'}`),
    alerts.slice(0, 20).map(a => h('div', { class: 'item firing' }, h('div', { class: 'details' }, labelChips(a.labels)))),
    alerts.length > 20 && h('p', {}, `And ${alerts.length - 20} more.`))
}

// askSilence creates a silence. The servers are chosen at first, and shown is how many alerts
// the person looks at: the labels may match others.
export function askSilence({ matchers = [], servers, shown }) {
  const all = app.data.servers.filter(s => s.canSilence).map(s => s.name)
  const done = new Set()
  const boxes = all.map(name => h('input', { type: 'checkbox', value: name, checked: !servers || servers.includes(name) }))
  const total = matchers.length ? matching(matchers).length : 0
  silenceForm({ matchers }, {
    author: app.user, preview,
    extra: [
      shown && total > shown && h('p', { class: 'notice' }, `These labels match ${count(total, 'current alert')}, not only the ${shown} of the card.`),
      all.length > 1 && h('fieldset', {}, h('legend', {}, 'Servers'), h('div', { class: 'targets' }, boxes.map(box => h('label', {}, box, box.value)))),
    ],
    async save(silence) {
      const targets = boxes.filter(box => box.checked && !done.has(box.value)).map(box => ({ server: box.value, id: '' }))
      if (!targets.length) throw new Error('Choose at least one server.')
      try {
        await change('silences', targets, silence, done)
      } finally {
        boxes.forEach(box => { if (done.has(box.value)) box.disabled = true })
      }
    },
  })
}

function editSilence(s) {
  const done = new Set()
  silenceForm({ ...s, id: s.targets[0].id, matchers: s.matchers.map(fromAPI) }, {
    author: app.user, preview,
    extra: s.targets.length > 1 && h('p', {}, 'Servers: ' + s.targets.map(t => t.server).join(', ')),
    save: silence => change('silences', s.targets.filter(t => !done.has(t.server)), silence, done),
  })
}

const endSilence = s => confirm('End the silence', `The alerts that it mutes will be notified again${s.targets.length > 1 ? ' by ' + s.targets.map(t => t.server).join(', ') : ''}.`, 'End now', async () => {
  try {
    await change('silences/end', s.targets, { createdBy: app.user })
    toast('The silence is ended.')
  } catch (e) { toast(e.message) }
})

export const newSilenceButton = () => canSilence() && button('New silence', () => askSilence({}), 'filled', 'mute')

export const silencesView = {
  title: 'Silences',
  toolbar: () => [
    select('State', [['', 'All'], ['active', 'Active'], ['pending', 'Pending']], app.get('state'), v => app.set({ state: v })),
    app.data?.servers.length > 1 && select('Server', [['', 'All'], ...app.data.servers.map(s => [s.name, s.name])], app.get('server'), v => app.set({ server: v })),
    search('Search', 'Filter by matcher, author or comment', app.get('search'), v => app.set({ search: v })),
    app.data && newSilenceButton(),
  ],
  draw() {
    const { silences, alerts, servers } = app.data
    const [id, state, server] = [app.get('id'), app.get('state'), app.get('server')]
    const words = app.get('search').toLowerCase().split(/\s+/).filter(Boolean)
    const kept = silences.filter(s => {
      if (id) return s.targets.some(t => t.id === id)
      const all = [s.createdBy, s.comment, ...s.matchers.map(m => matcherText(fromAPI(m))), ...s.targets.map(t => t.id)].join('\n').toLowerCase()
      return (!state || s.state === state) && (!server || s.targets.some(t => t.server === server)) && words.every(word => all.includes(word))
    })
    const muted = new Map()
    for (const a of alerts) for (const one of new Set(a.servers.flatMap(s => s.silences.map(x => x.id)))) muted.set(one, (muted.get(one) ?? new Set()).add(a.id))
    return [
      id && h('p', { class: 'notice' }, 'Only one silence. ', h('a', { href: '#/silences' }, 'Show all the silences')),
      h('p', { class: 'totals' }, h('b', {}, count(kept.length, 'silence'))),
      kept.length === 0 && h('p', { class: 'block empty' }, id ? 'This silence is over.' : silences.length ? 'No silence matches the filters.' : 'No silence.'),
      kept.map(s => {
        const n = new Set(s.targets.flatMap(t => [...muted.get(t.id) ?? []])).size
        const away = value => duration((new Date(value) - Date.now()) / 1000)
        return fold(app.page, 'silence ' + (id || s.targets[0].id), {
          block: true,
          name: [matcherChips(s.matchers.map(fromAPI)), h('small', {}, `${s.createdBy}: ${s.comment}`), servers.length > 1 && h('small', { class: 'servers' }, s.targets.map(t => t.server).join(', '))],
          badges: [h('span', {}, s.state === 'pending' ? 'starts in ' + away(s.startsAt) : 'ends in ' + away(s.endsAt)), n > 0 && badge(count(n, 'alert') + ' muted'), badge(s.state, states[s.state])],
          content: () => h('div', { class: 'details' },
            canEdit() && h('div', { class: 'actions' }, button('Edit', () => editSilence(s)), button('End now', () => endSilence(s), 'danger')),
            facts([['Starts', time(s.startsAt)], ['Ends', time(s.endsAt)], ['Created by', s.createdBy], ['Comment', annotated(s.comment)],
              ...s.targets.map(t => [servers.length > 1 ? 'Identifier on ' + t.server : 'Identifier', t.id])])),
        })
      }),
    ]
  },
}
