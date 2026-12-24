import { describe, test, expect, beforeAll } from 'vitest'

// Hiding one API key's chip from Settings (#2009, over #2163). Drives the real
// strip and the real Settings rows, like irrlicht.hiddenquotaaccounts.test.js,
// over a browser that still holds a key hidden before the daemon's last
// restart: that key's id can never come back.
//
// Own file so irrlicht.js loads fresh (per-file module isolation) against a
// payload crafted for this case.

const agent = (id, quotaId, balance) => ({
  session_id: id, state: 'working', project_name: 'irrlicht', adapter: 'claude-code', first_seen: 1764800000,
  metrics: { rate_limit: {
    provider: 'deepseek', attribution_quality: 'confirmed', quota_scope: 'api_key', quota_id: quotaId,
    sampled_at: 1, windows: [], credits: { has_credits: true, balance, balance_observed: true, currency: 'CNY' },
  } },
})
const payload = {
  groups: [{ name: 'irrlicht', agents: [agent('s1', 'aaaa000000111111', 110), agent('s2', 'bbbb000000222222', 7.5)], costs: {} }],
  provider_costs: {},
}

const KEY = 'hiddenQuotaAccounts'
const LIVE = 'deepseek|api_key:bbbb000000222222'
const DEAD = 'deepseek|api_key:cccc000000333333'
const LATE = 'deepseek|api_key:dddd000000444444'
const IDLE_ACCOUNT = 'anthropic|acct-1234'
const headlines = () => [...document.querySelectorAll('#quota-chips .quota-usage-headline')].map((n) => n.textContent)
const rows = () => [...document.querySelectorAll('#settings-providers input[data-quota-account]')].map((n) => n.dataset.quotaAccount)
const flip = (key, checked) => {
  const box = document.querySelector(`#settings-providers input[data-quota-account="${key}"]`)
  box.checked = checked
  box.dispatchEvent(new Event('change'))
}

let quotaChips
let collectFlatSessions

beforeAll(async () => {
  localStorage.setItem(KEY, JSON.stringify({ [DEAD]: '', [IDLE_ACCOUNT]: 'Claude Max' }))
  global.fetch = (url) => {
    const u = String(url)
    if (u.includes('/api/v1/sessions')) return Promise.resolve({ ok: true, json: () => Promise.resolve(structuredClone(payload)) })
    if (u.includes('/api/v1/agents')) return Promise.resolve({ ok: true, json: () => Promise.resolve([]) })
    return Promise.resolve({ ok: false, json: () => Promise.resolve(null) })
  }
  ;({ collectFlatSessions } = await import('./irrlicht.js'))
  quotaChips = await import('./quotaChips.js')
  for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0))
  quotaChips.refreshProviderSettings()
})

describe('hiding an API key from Settings', () => {
  test('a key hidden before a daemon restart leaves no row; hiding another drops it for good', () => {
    expect(headlines(), 'vacuity: both keys must draw a chip first').toEqual(['110.00 CNY', '7.50 CNY'])
    expect(rows()).toEqual([IDLE_ACCOUNT, 'deepseek|api_key:aaaa000000111111', LIVE])

    flip(LIVE, false)
    expect(headlines()).toEqual(['110.00 CNY'])
    expect(rows(), 'a hidden key that still reports stays listed').toContain(LIVE)
    expect(JSON.parse(localStorage.getItem(KEY))).toEqual({ [IDLE_ACCOUNT]: 'Claude Max', [LIVE]: '' })

    flip(LIVE, true)
    expect(headlines()).toEqual(['110.00 CNY', '7.50 CNY'])
  })

  // Red-first for the review finding that a toggle pruned against the rows as
  // Settings had drawn them, so a hidden key that began to report meanwhile
  // lost its entry and its chip appeared.
  test('a hidden key that starts to report while Settings is open stays hidden', () => {
    const FIRST = 'deepseek|api_key:aaaa000000111111'
    localStorage.setItem(KEY, JSON.stringify({ [LATE]: '' }))
    quotaChips.refreshProviderSettings()
    expect(rows(), 'vacuity: the hidden key must be idle when Settings is drawn').toEqual([FIRST, LIVE])

    const ws = global.lastMockWebSocket
    ws.simulateOpen()
    ws.simulateMessage({ type: 'session_update', session: agent('s3', 'dddd000000444444', 55) })
    expect(quotaChips.bucketChips(collectFlatSessions(), Date.now()).map((c) => c.key), 'vacuity: it reports now').toContain(LATE)
    expect(headlines(), 'still hidden').toEqual(['110.00 CNY', '7.50 CNY'])
    flip(LIVE, false)
    expect(headlines()).toEqual(['110.00 CNY'])
    expect(Object.keys(JSON.parse(localStorage.getItem(KEY))).sort()).toEqual([LIVE, LATE])
  })

  test('Settings says that a hidden key comes back', () => {
    expect(document.querySelector('.provider-accounts-heading').textContent)
      .toContain('A hidden API key shows again after the Irrlicht daemon restarts.')
  })
})
