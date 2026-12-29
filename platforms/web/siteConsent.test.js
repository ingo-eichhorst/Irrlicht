import { describe, test, expect } from 'vitest'
import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { extname, join } from 'node:path'
import { JSDOM, VirtualConsole, requestInterceptor } from 'jsdom'
import { WEB_DIR } from './shippedFiles.testutil.js'
import { forgetsRefusal, ignoresObjection, writesStorage } from './siteConsent.mutants.testutil.js'

// Exercise the published pages, including their scripts, without reaching
// the network. The only off-site request on load may be our collector.
const SITE = join(WEB_DIR, '..', '..', 'site')
const ORIGIN = 'https://irrlicht.io'
const COUNTER = 'https://cdn.counter.dev/script.js'
const HIT = 'https://app.aidevelopercards.com/stats/hit'
const VISIT_MS = 4500 // how long an arrival has to stay to count as a visit
const ELSEWHERE = 'https://news.example/item?id=1'
const CONSENT_JS = readFileSync(join(SITE, 'assets', 'consent.js'), 'utf8')
const KEY = 'irrlicht-consent' // where the former banner kept its answer, and an objection still is
const PAGE = 'docs/quickstart.html'
const NOTICE = 'datenschutz.html'
const TYPES = { '.css': 'text/css', '.js': 'text/javascript', '.html': 'text/html' }

const PAGES = readdirSync(SITE, { recursive: true }).filter((f) => f.endsWith('.html')).sort()

function siteFile(path, consentJs) {
  if (path === 'assets/consent.js') return consentJs
  const file = join(SITE, path)
  return existsSync(file) ? readFileSync(file) : null
}

// A page's setTimeout under the test's control, so that nothing waits 4.5 s.
function pageClock(window) {
  const timers = new Map()
  let now = 0
  let ids = 0
  window.setTimeout = (run, ms = 0, ...args) => {
    timers.set(++ids, { at: now + Math.max(1, ms), run: () => run(...args) })
    return ids
  }
  window.clearTimeout = (id) => timers.delete(id)
  return {
    advance(ms) {
      const end = now + ms
      for (;;) {
        const [id, timer] = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0] ?? []
        if (!timer) break
        timers.delete(id)
        now = timer.at
        timer.run()
      }
      now = end
    },
  }
}

// `local` is what the browser has kept from earlier pages.
async function visit(path, {
  local = {}, storageBlocked = false, consentJs = CONSENT_JS, html, query = '', referrer, signals = {},
  fetchStandIn = true, answer = () => Promise.resolve(new Response(null, { status: 204 })),
} = {}) {
  const requests = []
  const hits = []
  let clock
  const recordingFetch = (url, init = {}) => {
    requests.push(new URL(url, `${ORIGIN}/${path}`).href)
    hits.push({ url, init, body: Object.fromEntries(new URLSearchParams(String(init.body))) })
    return answer()
  }
  const virtualConsole = new VirtualConsole()
  const dom = new JSDOM(html ?? readFileSync(join(SITE, path), 'utf8'), {
    url: `${ORIGIN}/${path}${query}`,
    referrer,
    runScripts: 'dangerously',
    pretendToBeVisual: true,
    virtualConsole,
    resources: {
      interceptors: [requestInterceptor((request) => {
        requests.push(request.url)
        const url = new URL(request.url)
        if (url.origin !== ORIGIN) return new Response('', { headers: { 'Content-Type': 'text/html' } })
        const body = siteFile(decodeURIComponent(url.pathname.slice(1)), consentJs)
        if (body === null) return new Response('', { status: 404 })
        return new Response(body, { headers: { 'Content-Type': TYPES[extname(url.pathname)] ?? 'application/octet-stream' } })
      })],
    },
    beforeParse(window) {
      for (const [k, v] of Object.entries(signals)) Object.defineProperty(window.navigator, k, { value: v })
      for (const [k, v] of Object.entries(local)) window.localStorage.setItem(k, v)
      if (storageBlocked) {
        Object.defineProperty(window, 'localStorage', { get() { throw new window.DOMException('denied', 'SecurityError') } })
      }
      if (fetchStandIn) window.fetch = recordingFetch
      clock = pageClock(window)
    },
  })
  const { window } = dom
  // A script the page adds while it loads delays the load event, so whatever a
  // page requests on its own has been recorded by then.
  if (window.document.readyState !== 'complete') {
    await new Promise((resolve) => window.addEventListener('load', resolve, { once: true }))
  }
  // Without this, "no hit" would also be the result when none can be recorded.
  if (window.fetch !== recordingFetch) throw new Error(`fail-loud: ${path} has no recording fetch, so its hits are invisible`)
  return {
    window,
    requests,
    hits,
    clock,
    document: window.document,
    click: (selector) => window.document.querySelector(selector).click(),
    kept: () => ({ local: { ...window.localStorage }, session: { ...window.sessionStorage } }),
  }
}

const offSite = (requests) => requests.filter((url) => new URL(url).origin !== ORIGIN)
const thirdParties = (page) => offSite(page.requests).filter((url) => url !== HIT)
const kinds = (page) => page.hits.map((hit) => hit.body.kind)
const counterScripts = (page) => [...page.document.querySelectorAll('script')].map((s) => s.src).filter((s) => s.includes('counter.dev'))

async function until(condition, what) {
  const start = Date.now()
  while (!condition()) {
    if (Date.now() - start > 5000) throw new Error(`${what}: not after ${Date.now() - start} ms`)
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
}

// What a page's markup makes a browser fetch or connect to before any script
// runs. jsdom loads no images and opens no preconnects, so these are read from
// the parsed page instead of from the recorded requests.
const LOADING_RELS = /\b(stylesheet|preconnect|dns-prefetch|preload|modulepreload|prefetch|icon|apple-touch-icon|manifest)\b/i
function offSiteMarkup(document) {
  const urls = []
  for (const el of document.querySelectorAll('[src]')) urls.push(el.getAttribute('src'))
  for (const el of document.querySelectorAll('[poster]')) urls.push(el.getAttribute('poster'))
  for (const el of document.querySelectorAll('object[data]')) urls.push(el.getAttribute('data'))
  for (const el of document.querySelectorAll('[srcset]')) {
    urls.push(...el.getAttribute('srcset').split(',').map((part) => part.trim().split(/\s+/)[0]))
  }
  for (const el of document.querySelectorAll('link[href]')) if (LOADING_RELS.test(el.rel)) urls.push(el.getAttribute('href'))
  const css = [...document.querySelectorAll('style')].map((s) => s.textContent)
  css.push(...[...document.querySelectorAll('[style]')].map((e) => e.getAttribute('style')))
  for (const m of css.join('\n').matchAll(/(?:url\(\s*|@import\s+)["']?([^"')\s]+)/g)) urls.push(m[1])
  return urls.map((u) => new URL(u, document.baseURI)).filter((u) => /^https?:$/.test(u.protocol) && u.origin !== ORIGIN).map(String)
}

// The checks, as functions, so that the mutants run through the same ones.
async function assertNoThirdParty(path, options) {
  const page = await visit(path, options)
  page.clock.advance(VISIT_MS) // nor later, while the visitor stays
  expect(thirdParties(page), 'requests to other hosts').toEqual([])
  expect(counterScripts(page), 'counter.dev <script>').toEqual([])
  expect(page.kept(), 'browser storage').toEqual({ local: {}, session: {} })
  expect(page.document.cookie).toBe('')
  return page
}

async function assertObjectionHolds(options) {
  const page = await visit(PAGE, { referrer: ELSEWHERE, ...options })
  page.clock.advance(VISIT_MS)
  expect(page.hits, 'hits despite an objection').toEqual([])
  return page
}

describe('our own count', () => {
  test('sends a view at once and a visit after 4.5 s, without a choice, and stores nothing', async () => {
    const page = await visit(PAGE, { referrer: ELSEWHERE })
    expect(kinds(page)).toEqual(['view'])
    page.clock.advance(VISIT_MS - 1)
    expect(kinds(page)).toEqual(['view'])
    page.clock.advance(1)
    expect(page.hits.map((hit) => hit.body)).toEqual([
      { kind: 'view', page: `/${PAGE}`, from: 'news.example' },
      { kind: 'visit', page: `/${PAGE}`, from: 'news.example' },
    ])
    expect(offSite(page.requests)).toEqual([HIT, HIT])
    expect(page.kept()).toEqual({ local: {}, session: {} })
    expect(page.document.cookie).toBe('')
  })

  test('is a simple POST without credentials that names only the site as its referrer', async () => {
    const [{ url, init }] = (await visit(PAGE)).hits
    expect(url).toBe(HIT)
    const { body, ...rest } = init
    expect(rest).toEqual({ method: 'POST', credentials: 'omit', keepalive: true, referrerPolicy: 'origin' })
    // A form body and no header of our own: no preflight request.
    expect(Object.prototype.toString.call(body)).toBe('[object URLSearchParams]')
  })

  test('counts an arrival without a referrer as a visit', async () => {
    const page = await visit(PAGE)
    page.clock.advance(VISIT_MS)
    expect(page.hits.map((hit) => hit.body)).toEqual([
      { kind: 'view', page: `/${PAGE}`, from: '' },
      { kind: 'visit', page: `/${PAGE}`, from: '' },
    ])
  })

  test('leaves the query and the fragment of the address out', async () => {
    const page = await visit(PAGE, { query: '?email=a@b.example#part' })
    expect(page.hits[0].body.page).toBe(`/${PAGE}`)
  })

  test('sends no visit for a click within irrlicht.io', async () => {
    const page = await visit(PAGE, { referrer: `${ORIGIN}/docs/index.html` })
    page.clock.advance(VISIT_MS)
    expect(kinds(page)).toEqual(['view'])
  })

  test.each([
    // Pressing "Ablehnen" in the former banner was promised to end this count too.
    ['a stored "declined"', { local: { [KEY]: 'declined' } }],
    ['Do Not Track', { signals: { doNotTrack: '1' } }],
    ['Global Privacy Control', { signals: { globalPrivacyControl: true } }],
  ])('sends nothing with %s', (_, options) => assertObjectionHolds(options))

  test.each([
    ['cannot be reached', () => Promise.reject(new TypeError('Failed to fetch'))],
    ['cannot even be called', () => { throw new TypeError('fetch is not a function') }],
  ])('leaves the page alone when the collector %s', async (_, answer) => {
    const page = await visit(PAGE, { answer })
    page.clock.advance(VISIT_MS)
    expect(kinds(page)).toEqual(['view', 'visit'])
  })
})

describe('the objection in the privacy notice', () => {
  const BUTTON = '[data-count-objection]'
  const state = (page) => page.document.querySelector('[data-count-state]').textContent

  test('stops the visit that is still due, and every later page', async () => {
    const page = await visit(NOTICE, { referrer: ELSEWHERE })
    expect(page.document.querySelector(BUTTON).hidden).toBe(false)
    expect(state(page)).toBe('')
    page.click(BUTTON)
    page.clock.advance(VISIT_MS)
    expect(kinds(page)).toEqual(['view'])
    expect(page.kept()).toEqual({ local: { [KEY]: 'declined' }, session: {} })
    expect(state(page)).toContain('nicht mehr')
    await assertObjectionHolds({ local: page.kept().local })
  })

  test('is shown on the next visit and can be taken back, which leaves nothing stored', async () => {
    const page = await visit(NOTICE, { local: { [KEY]: 'declined' } })
    expect(page.hits).toEqual([])
    expect(state(page)).toContain('nicht mehr')
    page.click(BUTTON)
    expect(page.kept()).toEqual({ local: {}, session: {} })
    expect(kinds(await visit(PAGE, { local: page.kept().local }))).toEqual(['view'])
  })

  test('says so where the browser blocks storage, and still holds for this page', async () => {
    const page = await visit(NOTICE, { storageBlocked: true, referrer: ELSEWHERE })
    page.click(BUTTON)
    page.clock.advance(VISIT_MS)
    expect(kinds(page)).toEqual(['view'])
    expect(state(page)).toContain('Do Not Track')
  })

  test('offers no button where the browser already objects, and says why', async () => {
    const page = await visit(NOTICE, { signals: { globalPrivacyControl: true } })
    expect(page.document.querySelector(BUTTON).hidden).toBe(true)
    expect(state(page)).toContain('Global Privacy Control')
  })

  test('an acceptance of counter.dev from before loads nothing any more', async () => {
    const page = await visit(PAGE, { local: { [KEY]: 'accepted' } })
    page.clock.advance(VISIT_MS)
    expect(offSite(page.requests)).toEqual([HIT, HIT])
  })
})

describe('the checks fail on a site that stores data or ignores an objection', () => {
  test('a script that stores a marker', async () => {
    await expect(assertNoThirdParty(PAGE, { consentJs: writesStorage(CONSENT_JS) })).rejects.toThrow('browser storage')
  })

  test('a script that ignores an objection', async () => {
    const consentJs = ignoresObjection(CONSENT_JS)
    await expect(assertObjectionHolds({ consentJs, signals: { doNotTrack: '1' } })).rejects.toThrow('hits despite an objection')
  })

  test('a script that forgets who declined before', async () => {
    const consentJs = forgetsRefusal(CONSENT_JS)
    await expect(assertObjectionHolds({ consentJs, local: { [KEY]: 'declined' } })).rejects.toThrow('hits despite an objection')
  })

  test('a page whose hits cannot be recorded', async () => {
    await expect(assertObjectionHolds({ fetchStandIn: false })).rejects.toThrow('fail-loud')
  })

  test('a page with the static counter.dev tag it had before', async () => {
    const html = readFileSync(join(SITE, PAGE), 'utf8').replace('</body>', `<script async src="${COUNTER}"></script></body>`)
    await expect(assertNoThirdParty(PAGE, { html })).rejects.toThrow('requests to other hosts')
  })

  test('markup that jsdom itself does not fetch: preconnect, image, srcset, CSS', () => {
    const at = (body) => offSiteMarkup(new JSDOM(body, { url: `${ORIGIN}/` }).window.document)
    expect(at('<link rel="preconnect" href="https://fonts.gstatic.com">')).toHaveLength(1)
    expect(at('<img src="https://img.shields.io/x.svg">')).toHaveLength(1)
    expect(at('<img srcset="a.png 1x, https://a.example/b.png 2x">')).toHaveLength(1)
    expect(at('<style>@import "https://a.example/c.css"; p{background:url(https://a.example/d.png)}</style>')).toHaveLength(2)
    expect(at('<a href="https://github.com/">x</a><link rel="canonical" href="https://a.example/"><img src="b.png">')).toEqual([])
  })
})

describe('every page of site/', () => {
  test('is found', () => {
    expect(PAGES).toEqual(expect.arrayContaining(['index.html', 'impressum.html', 'datenschutz.html', 'docs/index.html', join('landscape', 'compare', 'index.html')]))
  })

  test.each(PAGES)('%s contacts only our own count besides irrlicht.io, links the legal pages', async (path) => {
    const page = await assertNoThirdParty(path)
    expect(page.hits.map((hit) => hit.body)).toEqual(['view', 'visit'].map((kind) => ({ kind, page: `/${path}`, from: '' })))
    expect(offSiteMarkup(page.document)).toEqual([])
    expect(page.document.querySelector('.consent')).toBeNull()
    const links = [...page.document.querySelectorAll('footer a')].map((a) => [a.textContent, a.href, a.hasAttribute('data-consent-settings')])
    expect(links).toEqual(expect.arrayContaining([
      ['Impressum', `${ORIGIN}/impressum.html`, false],
      ['Datenschutz', `${ORIGIN}/datenschutz.html`, false],
    ]))
  })
})

test('the demo video loads from YouTube only after the click', async () => {
  const page = await assertNoThirdParty('index.html')
  expect(page.document.querySelector('iframe')).toBeNull()
  page.click('.video-consent button')
  await until(() => thirdParties(page).length > 0, 'the player was requested')
  expect(thirdParties(page)).toEqual([expect.stringMatching(/^https:\/\/www\.youtube-nocookie\.com\/embed\/wn5irug-fB4\?/)])
  expect(page.document.querySelector('.video-consent')).toBeNull()
})
