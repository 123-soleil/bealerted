// Shows the screens of ba-display in Firefox, on a real bealerted: make test-ui.
// With SHOTS=directory, it also writes images of the screens.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import http from 'node:http'
import os from 'node:os'
import path from 'node:path'
import { freePort, open, sleep, tools } from './browser.mjs'

const programs = path.resolve(process.argv[2] ?? 'bin')
const directory = fs.mkdtempSync(path.join(os.tmpdir(), 'ba-display-'))
const file = (name, content) => { fs.writeFileSync(path.join(directory, name), content); return path.join(directory, name) }
const children = {}
async function start(name, program, port, ...args) {
  const child = children[name] = spawn(path.join(programs, program), ['run', ...args], { cwd: directory, stdio: ['ignore', 'ignore', 'pipe'] })
  child.stderr.on('data', data => fs.appendFileSync(path.join(directory, 'log'), name + ' ' + data))
  for (let i = 0; i < 100; i++) {
    if (await fetch(`http://127.0.0.1:${port}/-/ready`).then(r => r.ok, () => false)) return
    await sleep(50)
  }
  throw new Error(name + ' does not start: ' + fs.readFileSync(path.join(directory, 'log')))
}

const [server, port] = [await freePort(), await freePort()]
const attack = '<img src=x onerror="document.title=1">'
const alert = (labels, summary, minutes, end = 60) => ({
  labels, annotations: { summary }, startsAt: new Date(Date.now() - minutes * 60000).toISOString(), endsAt: new Date(Date.now() + end * 60000).toISOString(),
})
const post = alerts => fetch(`http://127.0.0.1:${server}/api/v2/alerts`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(alerts) }).then(r => assert(r.ok))
const some = [
  alert({ alertname: 'HostDown', level: 'critical', team: 'infra', host: 'web-3' }, 'web-3 no longer answers', 4),
  ...[1, 2, 3].map(i => alert({ alertname: 'DiskFull', level: 'critical', team: 'infra', host: 'db-' + i }, `The disk of db-${i} is full at 9${i}%`, 200 + i)),
  alert({ alertname: 'QueueStuck', level: 'high', team: 'web', queue: 'orders' }, '1,204 orders wait since the last update of the program that reads them, and customers start to call', 31),
  alert({ alertname: 'HighLatency', severity: 'warning', team: 'web', service: 'checkout' }, 'The checkout takes 2.4s', 12),
  alert({ alertname: 'Strange', team: 'web', note: attack }, attack, 70),
]
const many = Array.from({ length: 80 }, (_, i) => alert({ alertname: 'Extra' + String(i).padStart(2, '0'), level: 'low', team: 'extra' }, 'One of many', 600 + i))
const routing = file('routing.yml', 'route: {receiver: ops, group_wait: 1h}\nreceivers: [{name: ops}]\n')
const config = file('ba-display.yml', `servers: [{name: paris, url: "http://127.0.0.1:${server}"}]
refresh_interval: 1s
screens:
  - {name: office, title: Office}
  - {name: web, title: Web team, matchers: ['team="web"'], theme: light}
  - {name: turning, turn_pages: 5s}
widgets:
  - {name: web, title: Web team, matchers: ['team="web"']}
  - {name: closed, sites: ['https://other.example.com']}
images: [{name: web, label: Web shop, matchers: ['team="web"']}, {name: lab, matchers: ['team="lab"']}]
web: {listen: "127.0.0.1:${port}"}
`)

let page, has, hasNot
const titles = () => page.js(`[...document.querySelectorAll('.tile h2')].map(e => e.innerText)`)
const shot = name => process.env.SHOTS && page.shot(path.join(process.env.SHOTS, 'display-' + name + '.png'))
const visit = name => page.go(`http://127.0.0.1:${port}/ba-display/${name}`)
// Nothing is cut, nothing scrolls and no card is on another one.
const fits = () => page.js(`(() => {
  const main = document.getElementById('main').getBoundingClientRect()
  const root = document.documentElement
  const boxes = [...document.querySelectorAll('.tile')].map(e => e.getBoundingClientRect())
  return root.scrollHeight <= innerHeight && root.scrollWidth <= innerWidth &&
    [...document.querySelectorAll('header, footer')].every(e => { const b = e.getBoundingClientRect(); return b.left >= 0 && b.right <= innerWidth + 1 && b.bottom <= innerHeight + 1 }) &&
    boxes.every((a, i) => a.right <= main.right + 1 && a.bottom <= main.bottom + 1 && boxes.every((b, j) => i === j || a.right <= b.left || b.right <= a.left || a.bottom <= b.top || b.bottom <= a.top))
})()`)

try {
  page = await open({ width: 1920, height: 1080 })
  ;({ has, hasNot } = tools(page))
  await start('server', 'bealerted', server, '--alertmanager-config', routing, '--listen', `127.0.0.1:${server}`, '--storage-path', '')
  await start('display', 'ba-display', port, '--config', config)

  const steps = {
    async 'no alert'() {
      await page.go(`http://127.0.0.1:${port}/`)
      await has('No alert')
      await has('All is well.')
      assert.equal(await page.js('location.pathname'), '/ba-display/')
      assert.equal(await page.js('document.documentElement.dataset.theme'), 'dark')
      await shot('quiet')
    },
    async 'the alerts appear, the most serious first, no HTML'() {
      await post(some)
      await has('HostDown')
      assert.deepEqual(await titles(), ['HostDown', 'DiskFull', 'QueueStuck', 'HighLatency', 'Strange'])
      assert.equal(await page.js('document.title'), '(7) Office')
      assert.equal(await page.js('document.querySelectorAll("main img").length'), 0)
      assert.deepEqual(await page.js(`[...document.querySelectorAll('.count')].map(e => e.innerText.replace('\\n', ' ').replace(/\\s+/g, ' '))`), ['4 critical', '1 high', '1 medium', '1 without level'])
      assert(await fits())
      await shot('some')
    },
    async 'one screen for a team, in another theme'() {
      await visit('web')
      await has('QueueStuck')
      assert.deepEqual(await titles(), ['QueueStuck', 'HighLatency', 'Strange'])
      assert.equal(await page.js('document.documentElement.dataset.theme'), 'light')
      assert(await fits())
      await shot('team')
    },
    async 'widgets and images in the page of another site'() {
      const base = `http://127.0.0.1:${port}/ba-display`
      const site = http.createServer((_, response) => response.writeHead(200, { 'Content-Type': 'text/html' }).end(`<!DOCTYPE html><title>Wiki</title>
        <h1>Our wiki</h1><p><img src="${base}/images/web.svg"> <img src="${base}/images/lab.svg"></p>
        <iframe src="${base}/widgets/web" width="420" height="330"></iframe> <iframe src="${base}/widgets/web" width="420" height="150"></iframe>
        <iframe src="${base}/widgets/closed" width="420" height="150"></iframe>`))
      await new Promise(resolve => site.listen(0, '127.0.0.1', resolve))
      try {
        await page.go(`http://127.0.0.1:${site.address().port}/`)
        await page.until(`[...document.images].every(i => i.complete && i.naturalHeight === 20 && i.naturalWidth > 40)`)
        await page.until('window.length === 3')
        await sleep(1500)
        await shot('wiki')
      } finally {
        site.close()
        site.closeAllConnections()
      }
      for (const [width, height, rows, more] of [[420, 330, 3, ''], [420, 150, 1, 'And 2 other alerts']]) {
        await page.size(width, height)
        await page.go(`${base}/widgets/web`)
        await has('QueueStuck')
        assert.deepEqual([(await titles()).length, await page.js('document.getElementById("more").innerText')], [rows, more], `${width}x${height}`)
        assert(await fits(), `the widget does not fit in ${width}x${height}`)
      }
      assert.equal(await page.js('document.querySelectorAll("main img").length'), 0)
      await page.size(1920, 1080)
    },
    async 'too many alerts: the most serious ones and a number'() {
      await post(many)
      for (const [width, height] of [[1920, 1080], [3840, 2160], [1080, 1920], [1280, 720], [800, 480]]) {
        await page.size(width, height)
        await visit('office')
        await has('low')
        const shown = await titles()
        assert.equal(shown[0], 'HostDown')
        assert(await fits(), `does not fit in ${width}x${height}`)
        const text = await page.js('document.getElementById("more").innerText')
        const alerts = 87 - (shown.length + 2) // DiskFull has three of them.
        assert(shown.length < 85 && text.includes(`And ${alerts} other alerts in ${85 - shown.length} cards`), `${width}x${height}: ${shown.length} cards, ${text}`)
        if (width === 1920 || width === 1080) await shot('many-' + width)
      }
      await page.size(1920, 1080)
    },
    async 'pages that turn show all of them'() {
      await visit('turning')
      await has('Page ')
      const pages = Number((await page.js('document.getElementById("more").innerText')).match(/of (\d+)/)[1])
      const seen = new Set()
      for (let i = 0; i < pages; i++) {
        const now = await page.js('document.querySelector("#more b").innerText')
        ;(await titles()).forEach(t => seen.add(t))
        assert(await fits())
        await page.until(`document.querySelector("#more b").innerText !== ${JSON.stringify(now)}`)
      }
      assert.equal(seen.size, 85)
    },
    async 'a server that stops'() {
      await visit('web')
      await has('QueueStuck')
      children.server.kill()
      await has('paris (since ')
      await has('does not answer: some alerts may be missing or over.')
      await has('QueueStuck')
      await has('outdated')
      assert(await fits())
      await shot('down')
    },
    async 'ba-display stops, then comes back'() {
      children.display.kill()
      await has('This page is not up to date since')
      await has('QueueStuck')
      await start('server', 'bealerted', server, '--alertmanager-config', routing, '--listen', `127.0.0.1:${server}`, '--storage-path', '')
      await start('display', 'ba-display', port, '--config', config)
      await hasNot('not up to date')
      await has('All is well.')
    },
    async 'after an upgrade, the page loads the new files'() {
      await page.js(`(() => {
        window.old = true
        const real = window.fetch
        window.fetch = async (...args) => new Response((await (await real(...args)).text()).replace(/"version":"[^"]*"/, '"version":"new"'))
      })()`)
      await page.until('window.old === undefined')
      await has('All is well.')
    },
  }
  for (const [name, step] of Object.entries(steps)) {
    try {
      await step()
    } catch (error) {
      error.message = `${name}: ${error.message}`
      throw error
    }
    console.log('ok  ', name)
  }
  // What the browser says of the servers that are stopped on purpose.
  assert.deepEqual(page.problems.filter(p => !/NetworkError|Cross-Origin|can.t establish|other\\.example\\.com|frame-ancestors/.test(p)), [])
} finally {
  await page?.close()
  await Promise.all(Object.values(children).map(child => child.exitCode ?? child.signalCode ?? new Promise(resolve => { child.on('exit', resolve); child.kill() })))
  fs.rmSync(directory, { recursive: true, force: true })
}
