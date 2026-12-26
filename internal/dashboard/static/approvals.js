import { api, button, confirm, h, labelChips, since, time, toast } from './lib.js'
import { app, canEdit } from './state.js'

// Of the alerts of a run, as one condition can match hundreds of them.
const shown = 5

async function answer(one, approve) {
  try {
    await api('api/ba-dashboard/v1/approvals', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ server: one.server, id: one.id, approve }) })
    toast(`${one.title} is ${approve ? 'approved' : 'refused'}.`)
  } catch (e) {
    toast(e.message)
  }
  app.refresh()
}

// The buttons say what they are about, as several runs can wait.
function press(text, one, style, run) {
  const element = button(text, run, style)
  element.setAttribute('aria-label', `${text} ${one.title}`)
  element.dataset.key = `${text} ${one.server} ${one.id}`
  return element
}

function card(one) {
  const { servers } = app.data.actions
  const where = servers.length > 1 ? ` on ${one.server}` : ''
  return h('section', { class: 'block approval' },
    h('div', {},
      h('h2', {}, one.title),
      h('p', {}, `It would run ${one.does}${where}. It has waited for `, h('span', { title: time(one.since) }, since(one.since)), '.'),
      one.reasons.map(text => h('small', {}, text)),
      one.alerts.slice(0, shown).map(labels => labelChips(labels)),
      one.alerts.length > shown && h('p', {}, `And ${one.alerts.length - shown} more alerts.`)),
    canEdit() && h('div', { class: 'actions' },
      press('Refuse', one, 'plain', () => confirm(`Refuse ${one.title}?`, 'It does not ask again until its conditions have not been met for a while.', 'Refuse', () => answer(one, false))),
      press('Approve', one, 'filled', () => confirm(`Run ${one.title}?`, `It runs ${one.does}${where} now.`, 'Run', () => answer(one, true)))))
}

// approvals shows the runs of ba-action that wait for someone, above the alerts.
export const approvals = () => app.data.actions.waiting.length > 0 && h('div', { class: 'approvals', role: 'group', 'aria-label': 'Actions that wait for an approval' }, app.data.actions.waiting.map(card))
