import { api, button, count, dialog, field, h, settings, toast } from './lib.js'
import { app, canEdit, levelNames } from './state.js'

export const canCreateIncident = () => canEdit() && Boolean(app.data.incidents)

// The open incident of each alert, computed once for each answer.
let from, byAlert
export function incidentOf(alert) {
  if (from !== app.data) {
    from = app.data
    byAlert = new Map((from.incidents?.open ?? []).flatMap(i => i.alerts.map(id => [id, i])))
  }
  return byAlert.get(alert.id)
}

// address is nothing if the configuration does not tell where people open ba-incident.
const address = id => app.data.incidents?.externalURL && `${app.data.incidents.externalURL}/ba-incident/#/incidents/${id}`

export function incidentBadge({ id, title }) {
  const text = `Incident #${id}: ${title}`, href = address(id)
  return h('span', { class: 'incident-link' }, href ? h('a', { href, rel: 'noreferrer' }, text) : text)
}

export function incidentNotices() {
  const error = app.data?.incidents?.error
  return error ? [h('p', { class: 'notice error' }, h('b', {}, 'ba-incident does not answer. '), 'The incidents of the alerts may have changed. ', h('span', { class: 'cause' }, error))] : []
}

const nameOf = a => a.labels.alertname ?? '(no name)'

// askIncident creates an incident with some of these alerts. Those of another open incident cannot
// be chosen: two teams would solve them.
export function askIncident(alerts, name = nameOf(alerts[0])) {
  const free = alerts.filter(a => !incidentOf(a))
  const summary = free.length === 1 && free[0].annotations.summary
  const title = h('input', { required: true, maxlength: 200, autocomplete: 'off', value: (summary || name).slice(0, 200) })
  // The alerts are sorted by level.
  const level = h('select', { value: free[0].level || 'none' }, Object.entries(levelNames).map(([key, text]) => h('option', { value: key }, text)))
  const text = h('textarea', { maxlength: 20000 })
  const author = !app.user && h('input', { value: settings.get('author', ''), required: true, maxlength: 100, autocomplete: 'name' })
  const boxes = new Map(alerts.map(a => [a, h('input', { type: 'checkbox', value: a.id, checked: !incidentOf(a), disabled: Boolean(incidentOf(a)) })]))
  const failure = h('p', { class: 'failure', role: 'alert' })
  const submit = h('button', { type: 'submit', class: 'button filled' }, 'Create')
  dialog('New incident', box => h('form', {
    class: 'form', oninput: () => { failure.textContent = '' },
    onsubmit: async e => {
      e.preventDefault()
      failure.textContent = ''
      const chosen = [...boxes.values()].filter(one => one.checked).map(one => one.value)
      if (!chosen.length) {
        failure.textContent = 'Choose at least one alert.'
        return
      }
      if (author) settings.set('author', author.value)
      submit.disabled = true
      try {
        const { id } = await api('api/ba-dashboard/v1/incidents', {
          method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ title: title.value, level: level.value === 'none' ? '' : level.value, text: text.value, alerts: chosen, createdBy: author ? author.value : '' }),
        })
        box.close()
        toast(`The incident #${id} is created.`)
      } catch (error) {
        failure.textContent = error.message.charAt(0).toUpperCase() + error.message.slice(1)
      } finally {
        submit.disabled = false
        app.refresh()
      }
    },
  },
  field('Title', title), field('Level', level), field('First message, for the team (optional)', text), author && field('Your name', author),
  h('fieldset', {}, h('legend', {}, count(alerts.length, 'alert')), h('div', { class: 'choose' }, [...boxes].map(([a, one]) => h('label', {}, one, h('span', {}, a.annotations.summary || nameOf(a),
    a.annotations.summary && h('small', {}, nameOf(a)), incidentOf(a) && h('small', {}, `Already in the incident #${incidentOf(a).id}`)))))),
  failure, h('div', { class: 'actions' }, button('Cancel', () => box.close(), 'plain'), submit)))
  title.focus()
}
