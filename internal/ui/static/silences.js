import { api, badge, button, confirm, count, dialog, duration, facts, field, fold, fromAPI, fromField, h, icon, labelChips, matcherChips, matcherText, operators, parseFilter, search, select, settings, time, toAPI, toast, toField } from './lib.js'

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

const durations = [['30m', 30], ['1h', 60], ['2h', 120], ['4h', 240], ['8h', 480], ['1d', 1440], ['1w', 10080]]

export function silenceForm(page, values) {
  const now = new Date()
  const starts = new Date(values.startsAt ?? now), ends = new Date(values.endsAt ?? now.getTime() + 2 * 3600000)
  const input = (value, props = {}) => h('input', { value, required: true, autocomplete: 'off', ...props })
  const [start, end] = [input(toField(starts), { type: 'datetime-local' }), input(toField(ends), { type: 'datetime-local' })]
  const author = input(values.createdBy ?? settings.get('author', ''))
  const comment = h('textarea', { required: true }, values.comment ?? '')
  const rows = h('div'), preview = h('div'), failure = h('p', { class: 'failure', role: 'alert' })
  const addRow = (m = { name: '', op: '=', value: '' }) => {
    const row = h('div', { class: 'matcher' },
      field('Label', input(m.name, { class: 'label-name', spellcheck: 'false' })),
      field('Operator', h('select', { value: m.op }, operators.map(op => h('option', { value: op }, op)))),
      field('Value', input(m.value, { required: false, class: 'label-value', spellcheck: 'false' }), 'value'),
      h('button', { type: 'button', 'aria-label': 'Remove the matcher', onclick: () => { row.remove(); if (!rows.children.length) addRow() } }, icon('close')))
    rows.append(row)
  }
  ;(values.matchers?.length ? values.matchers : [undefined]).forEach(m => addRow(m))
  const read = () => [...rows.children].map(row => ({ name: row.querySelector('.label-name').value.trim(), op: row.querySelector('select').value, value: row.querySelector('.label-value').value }))
  // The seconds are not in the fields: without a change, keep the exact time.
  const exact = (field, original, given) => given && field.value === toField(original) ? given : fromField(field.value).toISOString()

  dialog(values.id ? 'Edit the silence' : 'New silence', box => {
    const save = h('button', { type: 'submit', class: 'button filled' }, values.id ? 'Save' : 'Create')
    return h('form', {
      class: 'form',
      onsubmit: async e => {
        e.preventDefault()
        save.disabled = true
        failure.textContent = ''
        settings.set('author', author.value)
        try {
          await api('api/v2/silences', {
            method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
              id: values.id, matchers: read().map(toAPI), createdBy: author.value, comment: comment.value, annotations: values.annotations,
              startsAt: values.startsAt || start.value !== toField(starts) ? exact(start, starts, values.startsAt) : new Date().toISOString(), endsAt: exact(end, ends, values.endsAt ?? ends.toISOString()),
            }),
          })
          box.close()
          toast(values.id ? 'The silence is changed.' : 'The silence is created.')
          page.refresh()
        } catch (error) {
          failure.textContent = error.message
          save.disabled = false
        }
      },
    },
    h('div', { class: 'row' }, field('Start', start), field('End', end)),
    h('div', { class: 'chips', role: 'group', 'aria-label': 'Duration' }, durations.map(([text, minutes]) => h('button', {
      type: 'button', class: 'chip', onclick: () => { end.value = toField(new Date(fromField(start.value).getTime() + minutes * 60000)) },
    }, text))),
    h('fieldset', {}, h('legend', {}, 'Alerts to mute: those that match all these labels'), rows, button('Add a label', () => addRow(), 'plain', 'plus')),
    h('div', { class: 'row' }, field('Created by', author)),
    field('Comment', comment),
    preview, failure,
    h('div', { class: 'actions' }, button('Preview the alerts', () => preview.replaceChildren(affected(read())), 'plain'), button('Cancel', () => box.close()), save))
  })
}
