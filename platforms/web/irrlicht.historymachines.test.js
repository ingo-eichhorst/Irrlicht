import { beforeAll, beforeEach, describe, expect, test, vi } from 'vitest'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { WEB_DIR } from './shippedFiles.testutil.js'

// History over several machines (#2385) on the real page: the shipped markup, the
// Usage charts with and without a relay, and what the tab says when it gets no
// answer. The daemon and the relay are stand-ins for the routes the page uses.
//
// Own file so irrlicht.js loads fresh against this markup and payload.

const head = (chart) => ({
  range: 'custom', chart, group: chart === 'providers' ? 'provider' : 'project', start: 0, end: 7200, bucket_seconds: 3600, bucket_starts: [0, 3600],
})
const machine = (daemon_id, daemon_label, totals, extra) => ({
  daemon_id, daemon_label, state: 'included', totals, series: Object.entries(totals).map(([project, value]) => ({ ts: 0, project, value })), ...extra,
})
const studio = machine('me', 'studio', { app: 2 }, { self: true })
const box = machine('box', 'build-box', { app: 3, 'only-there': 4 })
const laptop = { daemon_id: 'lap', daemon_label: 'laptop', state: 'loading', series: null, totals: null }

const world = { asked: [], daemonUp: true, relayAnswers: true, machines: [], servedByRelay: false, hold: null }
function answer(url, init) {
  const ok = (body) => ({ ok: true, status: 200, json: async () => structuredClone(body) })
  const no = (status) => ({ ok: false, status, json: async () => null })
  // The next answer comes when the test says so.
  if (world.hold && url.includes('/api/v1/history')) {
    const wait = world.hold
    world.hold = null
    const late = answer(url, init)
    return wait.then(() => late)
  }
  if (url.includes('/api/v1/history')) {
    world.asked.push({ url, token: init?.headers?.Authorization })
    const q = new URLSearchParams(url.split('?')[1])
    const chart = q.get('chart')
    if (url.startsWith('http://relay:9')) return world.relayAnswers ? ok({ ...head(chart), machines: world.machines }) : no(500)
    if (!world.daemonUp) return no(500)
    if (world.servedByRelay) return q.get('by_machine') ? ok({ ...head(chart), machines: [box] }) : no(400)
    if (q.get('by_machine')) return ok({ ...head(chart), machines: [studio] })
    if (chart === 'plans') return ok({ start: 0, end: 7200, recording_since: 0, subscriptions: [] })
    if (chart === 'yield') return ok({ range: 'day', chart, projects: [], total_cost: 0 })
    return ok({ ...head(chart), series: [{ ts: 0, project: 'app', value: 1 }], total: 1, api_total: 2, top_contributors: [{ label: 'app', value: 1 }] })
  }
  if (url.includes('/api/v1/sessions')) return ok({ groups: [] })
  if (url.includes('/api/v1/agents')) return ok([])
  return no(404)
}

const settle = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setTimeout(r, 0)) }
const $ = (selector) => document.querySelector(selector)
const text = (selector) => $(selector).textContent.trim()
const note = () => ($('#history-machines-note').hidden ? null : [...$('#history-machines-note').children].map((el) => el.textContent))
const chart = async (name) => { $(`#view-history button[data-chart="${name}"]`).click(); await settle() }
const change = async (el, value) => {
  if (el.type === 'checkbox') el.checked = value; else el.value = value
  el.dispatchEvent(new Event('change', { bubbles: true }))
  await settle()
}
const pick = async (name, on) => {
  const label = [...document.querySelectorAll('#history-machines label')].find((l) => l.textContent.includes(name))
  await change(label.querySelector('input'), on)
}
const useRelay = async (on) => {
  await change($('[data-setting="relayUrl"]'), 'relay:9')
  await change($('[data-setting="relayToken"]'), 'secret')
  await change($('[data-setting="enableRelaySource"]'), on)
}
let sockets
const openRelay = async () => {
  const ws = sockets.filter((s) => s.url.startsWith('ws://relay:9')).at(-1)
  ws.simulateOpen()
  ws.simulateMessage({ type: 'snapshot', daemons: [{ daemon_id: 'me', daemon_label: 'studio' }, { daemon_id: 'box', daemon_label: 'build-box' }] })
  await settle()
  return ws
}

beforeAll(async () => {
  const html = readFileSync(join(WEB_DIR, 'index.html'), 'utf8')
  // A script set through innerHTML never runs; irrlicht.js is imported below.
  document.body.innerHTML = new DOMParser().parseFromString(html, 'text/html').body.innerHTML
  global.fetch = async (url, init) => answer(String(url), init)
  // jsdom draws nothing: a context that takes every call the history chart makes.
  const canvas = new Proxy({}, { get: (_, key) => (key === 'measureText' ? () => ({ width: 0 }) : () => ({ addColorStop() {} })), set: () => true })
  HTMLCanvasElement.prototype.getContext = () => canvas
  sockets = []
  const Mock = global.WebSocket
  global.WebSocket = class extends Mock { constructor(url) { super(url); this.url = url; sockets.push(this) } }
  await import('./irrlicht.js')
  await settle()
  $('#history-tab-toggle').click()
  await settle()
})
beforeEach(async () => {
  Object.assign(world, { servedByRelay: false, hold: null, daemonUp: true, relayAnswers: true, machines: [machine('me', 'studio', { app: 2 }), box] })
  await useRelay(false)
  await chart('cost')
  world.asked.length = 0
})

describe('without a relay', () => {
  test('the page asks the one question of before, and says nothing of machines', async () => {
    await chart('cost')
    expect(world.asked).toHaveLength(1)
    const [path, query] = world.asked[0].url.split('?')
    expect([path, Object.fromEntries(new URLSearchParams(query))])
      .toEqual(['/api/v1/history', { chart: 'cost', group: 'project', forecast: 'true', range: 'day', cost_basis: 'plan' }])
    expect(text('#history-total')).toBe('$1.00')
    expect(note()).toBeNull()
    expect($('#history-machines-row').hidden).toBe(true)
  })

  test.each(['cost', 'tokens', 'yield', 'autonomy'])('%s: a failed request is not "no data", and no old figure stays', async (name) => {
    world.daemonUp = false
    await chart(name)
    expect(text('#history-chart-empty')).toBe('the history could not be loaded')
    expect(text('#history-total')).toBe('—')
    expect(text('#history-contrib')).toBe('')
    world.daemonUp = true
    await chart('cost')
    expect(text('#history-total')).toBe('$1.00')
  })
})

describe('with a relay', () => {
  beforeEach(async () => { await useRelay(true) })

  test('until it is connected, the figure is that of this machine, and says so', async () => {
    expect(text('#history-total')).toBe('≥ $1.00')
    expect(note()).toEqual(['This machine only', 'Other machines are not included: the relay is not connected'])
    await openRelay()
    expect(text('#history-total'), 'loaded again by itself').toBe('$9.00')
  })

  test('a project shows what all machines spent, at the API token price', async () => {
    await openRelay()
    expect(text('#history-total')).toBe('$9.00')
    expect($('#history-total').title).toBe('API token price.')
    expect([...document.querySelectorAll('#history-contrib li')].map((li) => li.textContent)).toEqual(['app$5.00', 'only-there$4.00'])
    expect(note()).toEqual(['Machines: studio (this machine), build-box · at the API token price', ''])
    expect(text('#history-machines summary')).toBe('All 2')
    for (const a of world.asked) expect(a.token, a.url).toBe(a.url.startsWith('http://relay:9/') ? 'Bearer secret' : undefined)
  })

  test('any part of the machines can be chosen, and only this one is as without a relay', async () => {
    await openRelay()
    await pick('studio', false)
    expect(text('#history-total')).toBe('$7.00')
    expect(text('#history-machines summary')).toBe('1 of 2')
    await pick('build-box', false)
    for (const name of ['tokens', 'co2', 'cost']) {
      await chart(name)
      expect([text('#history-total'), text('#history-chart-empty'), text('#history-contrib')], name).toEqual(['—', 'No machine is selected', ''])
    }
    await pick('studio', true)
    expect(text('#history-total'), 'at the cost setting').toBe('$1.00')
    expect($('#history-total').title).toContain('share of the plan price')
    expect(note()).toEqual(['This machine only', ''])
    await pick('build-box', true)
    expect(text('#history-total')).toBe('$9.00')
  })

  test('a missing machine is named and makes the total incomplete, in the export too', async () => {
    world.machines = [...world.machines, laptop]
    await openRelay()
    expect(text('#history-total')).toBe('≥ $9.00')
    expect(text('#history-forecast-line')).toContain('projected ≥ $')
    expect(note()[1]).toBe('Not included: laptop (its history is still loading)')
    expect(text('#history-machines .menu')).toContain('laptopits history is still loading')
    const names = []
    URL.createObjectURL = () => 'blob:x'
    URL.revokeObjectURL = () => {}
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function () { names.push(this.download) })
    $('#history-export-csv').click()
    $('#history-export-json').click()
    await pick('laptop', false)
    $('#history-export-csv').click()
    click.mockRestore()
    expect(names).toEqual(['irrlicht-history-day-cost-incomplete.csv', 'irrlicht-history-day-cost-incomplete.json', 'irrlicht-history-day-cost.csv'])
    await pick('laptop', true)
  })

  test('the rest of a history that is still loading comes by itself', async () => {
    world.machines = [...world.machines, laptop]
    await openRelay()
    vi.useFakeTimers()
    try {
      $('#view-history button[data-chart="cost"]').click()
      await vi.advanceTimersByTimeAsync(100)
      world.machines = [machine('me', 'studio', { app: 2 }), box, machine('lap', 'laptop', { app: 1 })]
      await vi.advanceTimersByTimeAsync(6000)
      expect(text('#history-total')).toBe('$10.00')
      const before = world.asked.length
      await vi.advanceTimersByTimeAsync(20000)
      expect(world.asked.filter((a) => a.url.includes('history')).length, 'and then it stops').toBe(before)
    } finally { vi.useRealTimers() }
  })

  test('when the relay goes away, its machines are named', async () => {
    const ws = await openRelay()
    ws.onclose({ code: 1006 })
    await settle()
    expect(text('#history-total')).toBe('≥ $2.00')
    expect(note()).toEqual(['Machines: studio (this machine) · at the API token price', 'Not included: build-box (the relay is not connected)'])
  })

  test('DORA offers the projects of this machine only, whose git repos it reads', async () => {
    await openRelay()
    await chart('dora')
    expect([...$('#history-dora-project').options].map((o) => o.value)).toEqual(['', 'app'])
    await chart('providers')
    expect(text('#history-filter-row details[data-dim="project"] .menu'), 'the filter has all').toContain('only-there')
  })

  test.each(['agents', 'yield', 'autonomy', 'dora', 'plans'])('%s says that it is for this machine only', async (name) => {
    await openRelay()
    await chart(name)
    expect($('#history-machines-row').hidden).toBe(true)
    if (name !== 'autonomy') expect(note()).toEqual(['This machine only', ''])
  })

  // A percentage of a subscription is never added up over machines.
  test('the use of the plans is asked from this machine only', async () => {
    await openRelay()
    world.asked.length = 0
    await chart('plans')
    expect(world.asked.map((a) => a.url)).toEqual(['/api/v1/history?chart=plans&range=day'])
  })

  const exported = async () => {
    let blob
    URL.createObjectURL = (b) => { blob = b; return 'blob:x' }
    URL.revokeObjectURL = () => {}
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    $('#history-export-csv').click()
    click.mockRestore()
    return new Promise((done) => { const r = new FileReader(); r.onload = () => done(r.result.trim().split('\n').slice(1).map((l) => l.replace(/^[^,]*,/, ''))); r.readAsText(blob) })
  }

  test('a name from another machine is no formula in the exported file', async () => {
    world.machines = [machine('box', 'build-box', { '=1+1': 4, '@a,b': 3, '-x': 2, 'y\r=1': 1 })]
    await openRelay()
    expect(await exported()).toEqual(["'=1+1,4.000000", '"\'@a,b",3.000000', "'-x,2.000000", 'app,2.000000', '"y\r=1",1.000000'])
  })

  test('a broken answer of the relay does not stop the tab', async () => {
    await openRelay()
    world.machines = [{ ...box, daemon_label: 7 }]
    await chart('co2')
    expect(text('#history-panel-title')).toContain('CO2')
    expect(note()[1]).toContain('build-box (the relay does not answer)')
  })

  describe('requests that overtake each other', () => {
    const held = () => { let go; world.hold = new Promise((r) => { go = r }); return go }

    test('a late answer changes neither the figures nor the machines', async () => {
      await openRelay()
      const go = held()
      $('#view-history button[data-chart="tokens"]').click()
      world.machines = [machine('me', 'studio', { app: 2 })]
      await chart('cost')
      go()
      await settle()
      expect([text('#history-panel-title'), text('#history-total')]).toEqual(['Cost · Day', '$1.00'])
      expect(text('#history-machines summary')).toBe('All 1')
    })

    test('a late failure does not show at DORA, which asks for nothing yet', async () => {
      await openRelay()
      Object.assign(world, { daemonUp: false, relayAnswers: false })
      const go = held()
      $('#view-history button[data-chart="tokens"]').click()
      await chart('dora')
      go()
      await settle()
      expect([text('#history-chart-empty'), text('#history-contrib')]).toEqual(['select a project to see DORA metrics', 'select a project above'])
    })

    test('a machine that is loading is asked for only while its chart is on screen, and once', async () => {
      world.machines = [...world.machines, laptop]
      await openRelay()
      vi.useFakeTimers()
      try {
        const count = async (ms) => { world.asked.length = 0; await vi.advanceTimersByTimeAsync(ms); return world.asked.filter((a) => a.url.startsWith('/')).length }
        $('#view-history button[data-chart="tokens"]').click()
        $('#view-history button[data-chart="cost"]').click()
        await vi.advanceTimersByTimeAsync(100)
        expect(await count(5000), 'one retry for the two requests').toBe(1)
        $('#view-history button[data-chart="yield"]').click()
        await vi.advanceTimersByTimeAsync(100)
        expect(await count(20000), 'another chart').toBe(0)
        $('#view-history button[data-chart="cost"]').click()
        await vi.advanceTimersByTimeAsync(100)
        $('#history-tab-toggle').click()
        world.asked.length = 0
        expect(await count(20000), 'the tab is closed').toBe(0)
        $('#history-tab-toggle').click()
        await vi.advanceTimersByTimeAsync(100)
      } finally { vi.useRealTimers() }
    })

    test('the tab asks again only when the relay has changed, and for a Usage chart', async () => {
      const ws = await openRelay()
      world.asked.length = 0
      ws.simulateMessage({ type: 'daemon_status', daemon_id: 'box', daemon_label: 'build-box', status: 'connected' })
      await settle()
      expect(world.asked, 'nothing new').toEqual([])
      await chart('yield')
      world.asked.length = 0
      ws.onclose({ code: 1006 })
      await settle()
      expect(world.asked, 'another chart').toEqual([])
    })
  })
})

// Last: the page remembers that a relay serves it.
describe('a page that a relay serves', () => {
  beforeEach(async () => {
    world.servedByRelay = true
    await chart('cost')
  })

  test('shows the machines of that relay, and says so', async () => {
    expect([text('#history-total'), ...note()]).toEqual(['$7.00', 'Machines: build-box · at the API token price', ''])
  })

  test.each(['agents', 'yield', 'dora', 'plans'])('%s is not there, and not "this machine only"', async (name) => {
    await chart(name)
    expect(text('#history-chart-empty')).toBe('a relay does not have this chart: open the dashboard of the machine itself')
    expect(note()).toBeNull()
  })

  test('its live list tells when a machine comes', async () => {
    const ws = sockets.filter((s) => s.url.includes(location.host)).at(-1)
    ws.simulateOpen()
    ws.simulateMessage({ type: 'hello_ack', server: 'irrlichtrelay' })
    await settle()
    world.asked.length = 0
    ws.simulateMessage({ type: 'snapshot', daemons: [{ daemon_id: 'box', daemon_label: 'build-box' }] })
    await settle()
    expect(world.asked.filter((a) => a.url.includes('by_machine=1'))).toHaveLength(1)
  })
})
