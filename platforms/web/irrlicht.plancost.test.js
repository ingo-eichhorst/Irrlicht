import { beforeAll, beforeEach, describe, expect, test } from 'vitest'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { WEB_DIR } from './shippedFiles.testutil.js'
import cases from './snapshots/planCostCases.json'

// Issue #2369 on the real page: the shipped markup, the setting, the price
// fields and every cost that follows them. The daemon is a stand-in that
// answers the routes the page uses.
//
// Own file so irrlicht.js loads fresh against this markup and payload.

const USAGE = { provider: 'anthropic', account_ref: 'acct-1234abcd', month_share: 0.01 }
const daemon = {
  price: 100,
  putStatus: 200,
  lists: true,
  sharesSent: true,
  requests: [],
  sessions() {
    const priced = this.price !== null
    return {
      groups: [
        { name: 'alpha',
          agents: [{ session_id: 's1', state: 'ready', project_name: 'alpha', adapter: 'claude-code', first_seen: 1,
            metrics: { estimated_cost_usd: 12.34 },
            ...(this.sharesSent ? { plan_usage: priced ? { ...USAGE, cost_usd: this.price / 100 } : USAGE } : {}) }],
          costs: { day: 12.34 }, ...(priced ? { plan_costs: { day: this.price / 100 } } : {}) },
        { name: 'beta',
          agents: [{ session_id: 's2', state: 'ready', project_name: 'beta', adapter: 'pi', first_seen: 2,
            metrics: { estimated_cost_usd: 7 } }],
          costs: { day: 7 }, ...(priced ? { plan_costs: { day: 7 } } : {}) },
      ],
      provider_costs: {},
    }
  },
  prices() {
    return { accounts: [{ ...USAGE, product: 'claude_max', monthly_usd: this.price }] }
  },
  history(url) {
    const onPlan = url.includes('cost_basis=plan')
    return {
      range: 'day', chart: 'cost', group: 'project', start: 0, end: 7200, bucket_seconds: 3600, bucket_starts: [0, 3600],
      series: [], top_contributors: [], total: onPlan ? 8 : 19.34, ...(onPlan ? { api_total: 19.34 } : {}),
    }
  },
  async answer(url, init) {
    this.requests.push([init?.method || 'GET', url, init?.body])
    const ok = (body) => ({ ok: true, status: 200, json: async () => structuredClone(body) })
    const no = (status) => ({ ok: false, status, json: async () => null })
    if (url.includes('/api/v1/plan-prices')) {
      if (!this.lists) return no(404)
      if (init?.method === 'PUT') {
        if (this.putStatus !== 200) return no(this.putStatus)
        this.price = JSON.parse(init.body).monthly_usd
      }
      return ok(this.prices())
    }
    if (url.includes('/api/v1/sessions')) return ok(this.sessions())
    if (url.includes('/api/v1/history')) return ok(this.history(url))
    if (url.includes('/api/v1/agents')) return ok([])
    return no(404)
  },
}

const settle = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setTimeout(r, 0)) }
const $ = (selector) => document.querySelector(selector)
const rowCost = (id) => $(`[data-session-id="${id}"] .row-cost`)
const groupCost = (i) => document.querySelectorAll('.group-cost')[i]
const fields = () => $('#settings-plan-prices')
const change = async (el, value) => { el.value = value; el.dispatchEvent(new Event('change', { bubbles: true })); await settle() }
const sent = (method, part) => daemon.requests.filter(([m, url]) => m === method && url.includes(part))
const openSettings = async () => { $('#settings-toggle').click(); await settle() }

beforeAll(async () => {
  const html = readFileSync(join(WEB_DIR, 'index.html'), 'utf8')
  // A script set through innerHTML never runs; irrlicht.js is imported below.
  document.body.innerHTML = new DOMParser().parseFromString(html, 'text/html').body.innerHTML
  global.fetch = (url, init) => daemon.answer(String(url), init)
  // jsdom draws nothing: a context that takes every call the history chart makes.
  const canvas = new Proxy({}, { get: (_, key) => (key === 'measureText' ? () => ({ width: 0 }) : () => ({ addColorStop() {} })), set: () => true })
  HTMLCanvasElement.prototype.getContext = () => canvas
  await import('./irrlicht.js')
  await settle()
})
beforeEach(async () => {
  Object.assign(daemon, { price: 100, putStatus: 200, lists: true, sharesSent: true })
  const irr = await import('./irrlicht.js')
  await irr.rehydratePoll()
  await openSettings()
  await change($('[data-setting="subscriptionCostBasis"]'), 'plan')
  daemon.requests.length = 0
})

describe('the cost of subscription sessions (#2369)', () => {
  test('the share of the plan is the default, and the setting switches every cost', async () => {
    expect(rowCost('s1').textContent).toBe('$1.00')
    expect(rowCost('s1').title).toContain('API token price: $12.34.')
    expect(rowCost('s2').textContent).toBe('$7.00')
    expect(groupCost(0).textContent).toBe('$1.00/d')
    expect(groupCost(0).title).toMatch(/an estimate\. API token price: \$12\.34\..* Click to cycle time frame\.$/)
    expect(groupCost(1).title).toBe('API token price. There is no share of a plan price to show. Click to cycle time frame.')

    await change($('[data-setting="subscriptionCostBasis"]'), 'api')
    expect(rowCost('s1').textContent).toBe('$12.34')
    expect(rowCost('s1').title).toContain('Share of the plan price, an estimate: $1.00.')
    expect(groupCost(0).textContent).toBe('$12.34/d')
    expect(JSON.parse(localStorage.getItem('irrlicht_settings')).subscriptionCostBasis).toBe('api')
  })

  test('a figure of 0 is printed alike in a row and in a group', async () => {
    const irr = await import('./irrlicht.js')
    daemon.price = 0
    await irr.rehydratePoll()
    expect(rowCost('s1').textContent).toBe(cases.sessions.find((c) => c.usd === 0).text)
    expect(groupCost(0).textContent).toBe(cases.totals.find((c) => c.usd === 0).text + '/d')
  })

  test('a poll takes plan costs over, and their absence too', async () => {
    const irr = await import('./irrlicht.js')
    daemon.price = 200
    await irr.rehydratePoll()
    expect(groupCost(0).textContent).toBe('$2.00/d')
    daemon.price = null
    await irr.rehydratePoll()
    expect(groupCost(0).textContent).toBe('$12.34/d')
  })

  // The daemon leaves plan_usage out once the account is lost (a changed login,
  // a withdrawn consent) and the session had no share.
  test('a share that the daemon no longer sends is gone, by push and by poll', async () => {
    const irr = await import('./irrlicht.js')
    const { plan_usage: _, ...plain } = daemon.sessions().groups[0].agents[0]
    expect(rowCost('s1').textContent).toBe('$1.00')
    irr.dispatchRawFrame({ type: 'session_updated', session: plain })
    expect(rowCost('s1').textContent).toBe('$12.34')
    expect(rowCost('s1').title).toContain('No share of a plan is recorded for this session.')

    await irr.rehydratePoll()
    expect(rowCost('s1').textContent).toBe('$1.00')
    daemon.sharesSent = false
    await irr.rehydratePoll()
    expect(rowCost('s1').textContent).toBe('$12.34')
  })

  test('the history asks for the plan basis, and again when the setting changes', async () => {
    $('#history-tab-toggle').click()
    await settle()
    expect(sent('GET', '/api/v1/history').at(-1)[1]).toContain('cost_basis=plan')
    expect($('#history-total').textContent).toBe('$8.00')
    expect($('#history-total').title).toContain('API token price: $19.34.')

    const before = sent('GET', '/api/v1/history').length
    await change($('[data-setting="subscriptionCostBasis"]'), 'api')
    expect(sent('GET', '/api/v1/history')).toHaveLength(before + 1)
    expect(sent('GET', '/api/v1/history').at(-1)[1]).not.toContain('cost_basis')
    expect($('#history-total').textContent).toBe('$19.34')
    expect($('#history-total').title).toBe('API token price.')

    // Tokens are no cost: neither the parameter nor the tooltip stays.
    $('#history-chart-sel button[data-chart="tokens"]').click()
    await settle()
    await change($('[data-setting="subscriptionCostBasis"]'), 'plan')
    expect(sent('GET', '/api/v1/history').at(-1)[1]).not.toContain('cost_basis')
    expect($('#history-total').title).toBe('')
    $('#history-chart-sel button[data-chart="cost"]').click()
    $('#history-tab-toggle').click()
    await settle()
  })
})

describe('the plan price fields', () => {
  test('a price is sent, and an empty field removes it', async () => {
    const input = fields().querySelector('input')
    expect(fields().textContent).toContain('Anthropic · Claude Max · Account …abcd')
    expect(input.value).toBe('100')

    await change(input, '200')
    await change(input, '')
    expect(sent('PUT', '/api/v1/plan-prices').map(([, , body]) => JSON.parse(body))).toEqual([
      { provider: 'anthropic', account_ref: 'acct-1234abcd', monthly_usd: 200 },
      { provider: 'anthropic', account_ref: 'acct-1234abcd', monthly_usd: null },
    ])
    expect(groupCost(0).textContent).toBe('$12.34/d')
  })

  test('a value that is no amount is refused without a request', async () => {
    await change(fields().querySelector('input'), 'a hundred')
    expect(sent('PUT', '/api/v1/plan-prices')).toHaveLength(0)
    expect(fields().textContent).toContain('Not saved: enter an amount above 0')
  })

  test('another computer may look but not change a price', async () => {
    daemon.putStatus = 403
    await change(fields().querySelector('input'), '50')
    expect(fields().textContent).toContain('can only be changed on the computer that runs Irrlicht')
  })

  test('no known account and no answer each say so', async () => {
    daemon.prices = () => ({ accounts: [] })
    await openSettings()
    expect(fields().textContent).toContain('No subscription account is known yet.')
    delete daemon.prices
    daemon.lists = false
    await openSettings()
    expect(fields().textContent).toBe('Plan prices could not be read from the Irrlicht daemon.')
  })
})
