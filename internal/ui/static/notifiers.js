import { api, badge, button, count, dialog, facts, fold, h, select } from './lib.js'

export const table = (heads, rows) => h('div', { class: 'scroll' }, h('table', {},
  h('thead', {}, h('tr', {}, heads.map((t, i) => h('th', { scope: 'col', class: i ? 'number' : undefined }, t)))),
  h('tbody', {}, rows.map(row => h('tr', {}, row.map((c, i) => h('td', { class: i ? 'number' : undefined }, typeof c === 'number' ? c.toLocaleString('en') : c)))))))

export const serverTable = servers => table(['Name', 'Sent', 'Waiting', 'Refused', 'Lost', 'Failed requests'],
  servers.map(s => [s.name, s.sent, s.pending, s.refused, s.dropped, s.failedRequests]))

export default {
  title: 'Notifiers',
  load: () => api('api/ui/v1/status'),
  toolbar: () => [],
  draw(page, status) {
    return [
      status.logNotifications && h('p', { class: 'notice' }, 'This bealerted only logs its notifications: nobody receives them.'),
      status.receivers.map(r => {
        const sum = name => r.channels.reduce((n, c) => n + c[name], 0)
        return fold(page, 'receiver ' + r.name, {
          block: true,
          name: [r.name, h('small', {}, r.channels.length ? r.channels.map(c => c.name).join(', ') : 'No channel: its alerts are not notified')],
          badges: [badge(`sent: ${sum('sent')}`, 'ok'), sum('failed') ? badge(`failed: ${sum('failed')}`, 'firing') : null],
          content: () => h('div', { class: 'details' }, r.channels.length > 0 && !status.logNotifications && !status.disabled.includes('receiver_tests') && h('div', { class: 'actions' }, button('Send a test', () => testForm(r))), table(['Channel', 'Resolved alerts', 'Sent', 'Failed', 'Failed attempts'],
            r.channels.map(c => [c.name, c.sendResolved ? 'yes' : 'no', c.sent, c.failed, c.failedRequests]))),
        })
      }),
      status.alertmanagers.length > 0 && h('section', { class: 'block card' }, h('h2', {}, count(status.alertmanagers.length, 'Alertmanager')), serverTable(status.alertmanagers)),
      status.discoveries.length > 0 && h('section', { class: 'block card' }, h('h2', {}, 'Discovery of the Alertmanagers'), h('div', { class: 'details' }, facts(status.discoveries.map(d =>
        [d.name, count(d.servers, 'Alertmanager'), d.error && h('div', { class: 'failure' }, d.error)])))),
      status.receivers.length + status.alertmanagers.length + status.discoveries.length === 0 && h('p', { class: 'block empty' }, 'This bealerted notifies nobody: its alerts are only logged.'),
      h('p', { class: 'totals' }, 'Counted since bealerted started.'),
    ]
  },
}

// testForm sends an alert that is not real, and shows what each channel answered.
function testForm(receiver) {
  let channel = ''
  const results = h('div', { 'aria-live': 'polite' })
  const show = r => [r.channel, r.error ? h('span', { class: 'failure' }, r.error) : r.resolved ? 'Sent, with the end of the alert' : 'Sent']
  dialog('Test ' + receiver.name, box => {
    const send = button('Send', async () => {
      send.disabled = true
      results.replaceChildren(h('p', {}, 'Sending…'))
      try {
        const list = await api('api/ui/v1/receivers/test', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ receiver: receiver.name, channel }) })
        results.replaceChildren(facts(list.map(show)))
      } catch (e) {
        results.replaceChildren(h('p', { class: 'failure' }, e.message))
      }
      send.disabled = false
    }, 'filled')
    return h('div', { class: 'form' },
      h('p', {}, 'The people of this receiver get the alert BealertedTest, then its end if the channel sends resolved alerts. An on-call service may call someone.'),
      select('Channel', [['', 'All'], ...receiver.channels.map(c => [c.name, c.name])], channel, v => { channel = v }),
      results,
      h('div', { class: 'actions' }, button('Close', () => box.close(), 'plain'), send))
  })
}
