// Shows the page of ba-status in Firefox, on a real bealerted: make test-ui.
// With SHOTS=directory, it also writes images of the page.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { freePort, open, sleep, tools } from './browser.mjs'

const programs = path.resolve(process.argv[2] ?? 'bin')
const directory = fs.mkdtempSync(path.join(os.tmpdir(), 'ba-status-'))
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
const started = new Date(Date.now() - 90 * 60000)
const alert = (labels, over) => ({ labels, startsAt: started.toISOString(), endsAt: new Date(Date.now() + (over ? -1000 : 3600000)).toISOString() })
const post = (...alerts) => fetch(`http://127.0.0.1:${server}/api/v2/alerts`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(alerts) }).then(r => assert(r.ok))
const routing = file('routing.yml', 'route: {receiver: ops, group_wait: 1h}\nreceivers: [{name: ops}]\n')
const configuration = page => `servers: [{name: paris, url: "http://127.0.0.1:${server}"}]
refresh_interval: 1s
products:
  - name: shop
    title: Online shop
    description: Orders and payments
    delay: 2s
    unavailable: [{matchers: [alertname="ShopDown"]}]
    degraded: [{matchers: [alertname="ShopSlow"]}]
  - {name: api, title: API, delay: 2s, degraded: [{matchers: [alertname="ApiErrors"]}]}
  - {name: strange, title: '${attack}', delay: 2s, degraded: [{matchers: [alertname="Never"]}]}
page:
${page}
web: {listen: "127.0.0.1:${port}"}
`
const config = file('ba-status.yml', configuration('  title: Example status'))
const servers = ['server', 'bealerted', server, '--alertmanager-config', routing, '--listen', `127.0.0.1:${server}`, '--storage-path', '']

let page, has, hasNot
const shot = name => process.env.SHOTS && page.shot(path.join(process.env.SHOTS, 'status-' + name + '.png'))
const states = () => page.js(`[...document.querySelectorAll('.state p:first-child')].map(e => e.innerText)`)
// A page in the background, then in front again, does not wait for the next interval.
const refresh = () => page.js(`void document.dispatchEvent(new Event('visibilitychange'))`)
async function becomes(text) {
  for (let i = 0; i < 60; i++) {
    await refresh()
    await sleep(150)
    if (await page.js(`document.body.innerText.includes(${JSON.stringify(text)})`)) return
  }
  throw new Error(`the page has no ${text}: ${await page.js('document.body.innerText')}`)
}

try {
  page = await open({ width: 1000, height: 760 })
  ;({ has, hasNot } = tools(page))
  await start(...servers)
  await start('status', 'ba-status', port, '--config', config)

  const steps = {
    async 'all is well, no HTML'() {
      await page.go(`http://127.0.0.1:${port}/`)
      await becomes('All products are operational')
      assert.equal(await page.js('location.pathname'), '/ba-status/')
      assert.deepEqual(await states(), ['Operational', 'Operational', 'Operational'])
      assert.equal(await page.js('document.title'), 'Example status')
      assert.equal(await page.js('document.querySelectorAll("img").length'), 0)
      await has(attack)
      await shot('operational')
    },
    async 'the page changes by itself, with the time of the customer'() {
      await post(alert({ alertname: 'ApiErrors', host: 'db-7' }))
      await becomes('Some products are degraded')
      await post(alert({ alertname: 'ShopDown', host: 'db-7' }))
      await becomes('Some products are unavailable')
      assert.deepEqual(await states(), ['Unavailable', 'Degraded', 'Operational'])
      const time = await page.js(`new Intl.DateTimeFormat('en', { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(${+started}))`)
      await has('since ' + time)
      assert(!(await page.js('document.documentElement.outerHTML')).match(/db-7|ShopDown|paris/), 'the page shows the alerts')
      await shot('unavailable')
    },
    async 'on a phone, nothing is cut'() {
      for (const width of [320, 375]) {
        await page.size(width, 760)
        assert(await page.js('document.documentElement.scrollWidth <= innerWidth'), `cut at ${width}`)
      }
      await shot('phone')
      await page.size(1000, 760)
    },
    async 'the end of the alerts'() {
      await post(alert({ alertname: 'ShopDown', host: 'db-7' }, true), alert({ alertname: 'ApiErrors', host: 'db-7' }, true))
      await becomes('All products are operational')
      await hasNot('since')
    },
    async 'a bealerted that stops: nobody knows'() {
      children.server.kill()
      await becomes('The state of some products is unknown')
      assert.deepEqual(await states(), ['Unknown', 'Unknown', 'Unknown'])
      await shot('unknown')
      await start(...servers)
      await becomes('All products are operational')
    },
    async 'ba-status stops, then comes back in another language'() {
      children.status.kill()
      await becomes('This page is not up to date since')
      await has('All products are operational')
      assert(await page.js('getComputedStyle(document.getElementById("summary")).opacity < 0.5'), 'an old state looks like the current one')
      await shot('lost')
      file('ba-status.yml', configuration('  title: État des services\n  language: fr\n  texts:\n    all_operational: Tous les services fonctionnent\n    since: depuis le {time}'))
      await start('status', 'ba-status', port, '--config', config)
      await becomes('Tous les services fonctionnent')
      await hasNot('not up to date')
      assert.equal(await page.js('document.title'), 'État des services')
      await post(alert({ alertname: 'ShopSlow' }))
      await page.go(`http://127.0.0.1:${port}/ba-status/`)
      await becomes('depuis le')
      const time = await page.js(`new Intl.DateTimeFormat('fr', { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(${+started}))`)
      await has('depuis le ' + time)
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
  // What the browser says of the server that is stopped on purpose.
  assert.deepEqual(page.problems.filter(p => !/NetworkError|Cross-Origin|can.t establish/.test(p)), [])
} finally {
  await page?.close()
  await Promise.all(Object.values(children).map(child => child.exitCode ?? child.signalCode ?? new Promise(resolve => { child.on('exit', resolve); child.kill() })))
  fs.rmSync(directory, { recursive: true, force: true })
}
