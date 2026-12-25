import { count, h } from './lib.js'
import { ago, calm, details, follow } from './view.js'

const [top, main, more] = ['top', 'main', 'more'].map(id => document.getElementById(id))
const most = 100 // More than what an iframe has room for.

const row = data => one => h('section', { class: 'tile ' + (one.level || 'other') },
  h('header', {}, h('h2', {}, one.name), one.alerts > 1 && h('span', { class: 'number' }, String(one.alerts)), h('span', {}, ago(one.startsAt))),
  one.text && h('p', { class: 'text' }, one.text), h('p', { class: 'labels' }, details(one, data)))

let drawn
follow('../api/ba-display/v1/widgets/' + location.pathname.split('/').at(-1), data => {
  top.replaceChildren(h('h1', {}, data.title), h('b', {}, count(data.alerts, 'alert')))
  const next = h('div', {}, data.cards.length ? data.cards.slice(0, most).map(row(data)) : calm(data))
  const content = JSON.stringify([innerWidth, innerHeight, document.getElementById('notices').childElementCount, next.innerHTML, data.total])
  if (content === drawn) return
  drawn = content
  main.replaceChildren(...next.childNodes)
  // The last ones, the least serious, leave until the others fit.
  let shown = Math.min(data.cards.length, most)
  const tell = () => {
    const others = data.alerts - data.cards.slice(0, shown).reduce((sum, one) => sum + one.alerts, 0)
    more.textContent = others ? `And ${count(others, 'other alert')}` : ''
  }
  tell()
  while (shown > 1 && main.scrollHeight > main.clientHeight) {
    main.lastElementChild.remove()
    shown--
    tell()
  }
})
