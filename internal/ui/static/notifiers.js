import { api, badge, count, facts, fold, h } from './lib.js'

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
          content: () => h('div', { class: 'details' }, table(['Channel', 'Resolved alerts', 'Sent', 'Failed', 'Failed attempts'],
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
