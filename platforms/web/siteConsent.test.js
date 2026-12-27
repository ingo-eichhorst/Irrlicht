import { describe, test, expect } from 'vitest'
import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { extname, join } from 'node:path'
import { JSDOM, VirtualConsole, requestInterceptor } from 'jsdom'
import { WEB_DIR } from './shippedFiles.testutil.js'
import { ignoresObjection, ignoresWithdrawal, loadsUnconditionally } from './siteConsent.mutants.testutil.js'

// Before the visitor agrees, irrlicht.io may contact one address outside itself:
// our own collector (HIT), which gets the page's path and the referring host and
// stores nothing in the browser (#2328). An objection stops that too. Everything
// else waits for a click: the owner's decision of 2026-12-23 on counter.dev,
// § 25 TDDDG and Art. 6 DSGVO. The daily compliance check exempts
// site/assets/consent.js and cannot see whether it really waits, so this suite
// opens the published pages in jsdom, records every request they make and
// drives the banner.
//
// It lives in the dashboard's tree because site/ is deployed as it is and has
// no package.json; site/ is in this gate's --changed trigger for that reason.

const SITE = join(WEB_DIR, '..', '..', 'site')
const ORIGIN = 'https://irrlicht.io'
const COUNTER = 'https://cdn.counter.dev/script.js'
const HIT = 'https://app.aidevelopercards.com/stats/hit'
const VISIT_MS = 4500 // how long an arrival has to stay to count as a visit
const ELSEWHERE = 'https://news.example/item?id=1'
const KEY = 'irrlicht-consent'
const CONSENT_JS = readFileSync(join(SITE, 'assets', 'consent.js'), 'utf8')
const PAGE = 'docs/quickstart.html'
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

// visit opens one page the way a browser does. `local` and `session` are what
// the browser kept from earlier pages, `historyState` what it kept of this one
// through a reload, `signals` what navigator says. counter.dev
// is answered by a stand-in that writes the marker the real script writes, and
// jsdom has no fetch, so the page gets one that records; nothing here reaches
// the network. `answer` is what that fetch does after recording.
async function visit(path, {
  local = {}, session = {}, consentJs = CONSENT_JS, html, query = '', referrer, signals = {},
  historyState = null, storageBlocked = false,
  counterFails = false, fetchStandIn = true, answer = () => Promise.resolve(new Response(null, { status: 204 })),
} = {}) {
  const requests = []
  const hits = []
  const reloads = []
  let clock
  const recordingFetch = (url, init = {}) => {
    requests.push(new URL(url, `${ORIGIN}/${path}`).href)
    hits.push({ url, init, body: Object.fromEntries(new URLSearchParams(String(init.body))) })
    return answer()
  }
  const virtualConsole = new VirtualConsole()
  virtualConsole.on('jsdomError', (e) => {
    if (e.type === 'not-implemented' && /navigation/i.test(e.message)) reloads.push(e.message)
  })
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
        if (request.url === COUNTER) {
          if (counterFails) throw new Error('blocked by the browser')
          return new Response('sessionStorage.setItem("_swa", "1")', { headers: { 'Content-Type': 'text/javascript' } })
        }
        if (url.origin !== ORIGIN) return new Response('', { headers: { 'Content-Type': 'text/html' } })
        const body = siteFile(decodeURIComponent(url.pathname.slice(1)), consentJs)
        if (body === null) return new Response('', { status: 404 })
        return new Response(body, { headers: { 'Content-Type': TYPES[extname(url.pathname)] ?? 'application/octet-stream' } })
      })],
    },
    beforeParse(window) {
      for (const [k, v] of Object.entries(local)) window.localStorage.setItem(k, v)
      for (const [k, v] of Object.entries(session)) window.sessionStorage.setItem(k, v)
      for (const [k, v] of Object.entries(signals)) Object.defineProperty(window.navigator, k, { value: v })
      if (storageBlocked) {
        Object.defineProperty(window, 'localStorage', { get() { throw new window.DOMException('denied', 'SecurityError') } })
      }
      if (historyState) window.history.replaceState(historyState, '')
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
  // Without this, a consent.js that never ran would read as "asks first".
  if (!window.irrlichtConsent) throw new Error(`fail-loud: ${path} did not run assets/consent.js`)
  // Without this, "no hit" would also be the result when none can be recorded.
  if (window.fetch !== recordingFetch) throw new Error(`fail-loud: ${path} has no recording fetch, so its hits are invisible`)
  return {
    window,
    requests,
    hits,
    clock,
    reloads,
    document: window.document,
    banner: () => window.document.querySelector('.consent'),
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

// Resolves when the counter.dev script the page has just added fires `event`.
function counterScriptFires(page, event) {
  const script = page.document.querySelector(`script[src="${COUNTER}"]`)
  if (!script) throw new Error('fail-loud: the page added no counter.dev script')
  return new Promise((resolve, reject) => {
    for (const type of ['load', 'error']) {
      script.addEventListener(type, () => (type === event ? resolve() : reject(new Error(`counter.dev's script fired ${type}, not ${event}`))))
    }
  })
}

// The checks, as functions, so that the mutants run through the same ones.
async function assertNoThirdParty(path, options) {
  const page = await visit(path, options)
  page.clock.advance(VISIT_MS) // nor later, while the visitor stays
  expect(thirdParties(page), 'requests to other hosts').toEqual([])
  expect(counterScripts(page), 'counter.dev <script>').toEqual([])
  return page
}

async function assertObjectionHolds(options) {
  const page = await visit(PAGE, { referrer: ELSEWHERE, ...options })
  page.clock.advance(VISIT_MS)
  expect(page.hits, 'hits despite an objection').toEqual([])
  return page
}

async function assertQuickRefusalHolds(options) {
  const page = await visit(PAGE, { referrer: ELSEWHERE, ...options })
  page.clock.advance(VISIT_MS - 1)
  page.click('[data-choice="decline"]')
  page.clock.advance(VISIT_MS)
  expect(kinds(page), 'hits despite an objection').toEqual(['view'])
}

async function assertWithdrawalHolds(options = {}) {
  const page = await visit(PAGE, { ...options, local: { [KEY]: 'accepted' } })
  await until(() => page.kept().session._swa === '1', 'the counter.dev stand-in ran')
  page.click('footer [data-consent-settings]')
  expect(page.banner().querySelector('.consent-state').textContent).toContain('angenommen')
  page.click('[data-choice="decline"]')
  const { local, session } = page.kept()
  expect(Object.values(local), 'stored acceptance').not.toContain('accepted')
  expect(session, 'counter.dev marker').toEqual({})
  // counter.dev reports 4.5 s after it loads; only a reload stops that.
  expect(page.reloads, 'page reload').toHaveLength(1)
  const next = await assertNoThirdParty(PAGE, { ...options, local, session })
  expect(next.hits, 'hits after a refusal').toEqual([])
  expect(next.banner(), 'a refusal is not asked again').toBeNull()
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
    ['a stored "declined"', { local: { [KEY]: 'declined' } }],
    ['Do Not Track', { signals: { doNotTrack: '1' } }],
    ['Global Privacy Control', { signals: { globalPrivacyControl: true } }],
  ])('sends nothing with %s', (_, options) => assertObjectionHolds(options))

  test('sends no visit when "Ablehnen" comes within the 4.5 s', () => assertQuickRefusalHolds())

  test('takes "Ablehnen" also where the browser blocks storage', () => assertQuickRefusalHolds({ storageBlocked: true }))

  test('keeps that refusal through the reload that stops counter.dev', async () => {
    const page = await visit(PAGE, { storageBlocked: true, referrer: ELSEWHERE })
    page.click('[data-choice="accept"]')
    page.click('footer [data-consent-settings]')
    page.click('[data-choice="decline"]')
    expect(page.reloads).toHaveLength(1)
    // jsdom does not reload; a browser hands the page its history.state again.
    await assertObjectionHolds({ storageBlocked: true, historyState: page.window.history.state })
  })

  test.each([
    ['cannot be reached', () => Promise.reject(new TypeError('Failed to fetch'))],
    ['cannot even be called', () => { throw new TypeError('fetch is not a function') }],
  ])('leaves the page alone when the collector %s', async (_, answer) => {
    const page = await visit(PAGE, { answer })
    page.clock.advance(VISIT_MS)
    expect(kinds(page)).toEqual(['view', 'visit'])
    expect(page.banner()).not.toBeNull()
  })
})

describe('the hit that is compared with counter.dev', () => {
  test('follows 4.5 s after the script has loaded, and only after "Annehmen"', async () => {
    const page = await visit(PAGE, { referrer: ELSEWHERE })
    page.clock.advance(VISIT_MS * 2)
    expect(kinds(page)).toEqual(['view', 'visit'])
    page.click('[data-choice="accept"]')
    const loaded = counterScriptFires(page, 'load')
    page.clock.advance(VISIT_MS * 2)
    expect(kinds(page), 'before the script has loaded').toEqual(['view', 'visit'])
    await loaded
    page.clock.advance(VISIT_MS - 1)
    expect(kinds(page)).toEqual(['view', 'visit'])
    page.clock.advance(1)
    expect(kinds(page)).toEqual(['view', 'visit', 'compare'])
    expect(page.hits[2].body).toEqual({ kind: 'compare', page: `/${PAGE}`, from: 'news.example' })
  })

  test('is sent after "Annehmen" on a page that was declined before', async () => {
    const page = await visit(PAGE)
    page.click('[data-choice="decline"]')
    page.click('footer [data-consent-settings]')
    page.click('[data-choice="accept"]')
    await counterScriptFires(page, 'load')
    page.clock.advance(VISIT_MS)
    expect(kinds(page)).toContain('compare')
  })

  test('is not sent when the script fails to load', async () => {
    const page = await visit(PAGE, { counterFails: true })
    page.click('[data-choice="accept"]')
    await counterScriptFires(page, 'error')
    page.clock.advance(VISIT_MS * 2)
    expect(kinds(page)).toEqual(['view', 'visit'])
  })

  test('is not sent for a click within irrlicht.io', async () => {
    const page = await visit(PAGE, { local: { [KEY]: 'accepted' }, referrer: `${ORIGIN}/` })
    await until(() => page.kept().session._swa === '1', 'the counter.dev stand-in ran')
    page.clock.advance(VISIT_MS * 2)
    expect(kinds(page)).toEqual(['view'])
  })

  test('is not sent with Do Not Track, although counter.dev was accepted', async () => {
    const page = await assertObjectionHolds({ local: { [KEY]: 'accepted' }, signals: { doNotTrack: '1' } })
    expect(thirdParties(page)).toEqual([COUNTER])
  })

  test('is not sent when the acceptance is withdrawn within the 4.5 s', async () => {
    const page = await visit(PAGE, { local: { [KEY]: 'accepted' } })
    await until(() => page.kept().session._swa === '1', 'the counter.dev stand-in ran')
    page.click('footer [data-consent-settings]')
    page.click('[data-choice="decline"]')
    page.clock.advance(VISIT_MS * 2)
    expect(kinds(page)).toEqual(['view'])
  })
})

describe('counter.dev waits for consent', () => {
  test('without a stored choice only our own count is contacted, nothing is stored and the page asks', async () => {
    const page = await assertNoThirdParty(PAGE)
    expect(page.requests).toContain(`${ORIGIN}/assets/consent.js`)
    expect(page.kept()).toEqual({ local: {}, session: {} })
    expect(page.banner().getAttribute('role')).toBe('region')
    expect(page.document.getElementById(page.banner().getAttribute('aria-labelledby')).textContent).toContain('Besucherstatistik')
    const buttons = [...page.banner().querySelectorAll('button')]
    expect(buttons.map((b) => b.firstChild.textContent.trim())).toEqual(['Annehmen', 'Ablehnen'])
    // Equal weight: the same element without a style or class of its own.
    for (const b of buttons) expect([b.className, b.getAttribute('style')]).toEqual(['', null])
    expect(page.banner().querySelector('input')).toBeNull()
    expect([...page.banner().querySelectorAll('a')].map((a) => a.href)).toEqual([`${ORIGIN}/datenschutz.html`, `${ORIGIN}/impressum.html`])
    // The question is about counter.dev; the banner has to say what else a refusal ends.
    expect(page.banner().textContent).toContain('„Ablehnen“ beendet auch unsere eigene Zählung.')
    expect(page.banner().textContent).toContain('“Ablehnen” (decline) also ends our own count.')
  })

  test('"Annehmen" stores the choice and loads counter.dev, once, with the site\'s id', async () => {
    const page = await visit(PAGE)
    page.click('[data-choice="accept"]')
    await until(() => page.requests.includes(COUNTER), 'counter.dev requested')
    expect(page.kept().local).toEqual({ [KEY]: 'accepted' })
    expect(page.banner()).toBeNull()
    expect(counterScripts(page)).toEqual([COUNTER])
    const script = page.document.querySelector(`script[src="${COUNTER}"]`)
    expect(script.dataset).toMatchObject({ id: '2d845c2a-ed61-4410-8850-e6339766176f', utcoffset: '1' })
  })

  test('a stored acceptance loads counter.dev without asking again', async () => {
    const page = await visit(PAGE, { local: { [KEY]: 'accepted' } })
    expect(thirdParties(page)).toEqual([COUNTER])
    expect(page.banner()).toBeNull()
  })

  test('"Ablehnen" loads nothing, on this page and the next, and does not ask again', async () => {
    const page = await visit(PAGE)
    page.click('[data-choice="decline"]')
    expect(thirdParties(page)).toEqual([])
    expect(page.kept()).toEqual({ local: { [KEY]: 'declined' }, session: {} })
    expect(page.reloads).toEqual([])
    const next = await assertNoThirdParty(PAGE, { local: page.kept().local })
    expect(next.hits).toEqual([])
    expect(next.banner()).toBeNull()
  })

  test('withdrawing removes the acceptance, and the next page loads nothing', () => assertWithdrawalHolds())

  test('an unknown stored value counts as no choice', async () => {
    const page = await assertNoThirdParty(PAGE, { local: { [KEY]: 'yes' } })
    expect(page.banner()).not.toBeNull()
  })

  test('the footer link moves the focus to the banner; Escape closes it and returns the focus', async () => {
    const page = await visit(PAGE, { local: { [KEY]: 'declined' } })
    const link = page.document.querySelector('footer [data-consent-settings]')
    link.click()
    expect(page.document.activeElement).toBe(page.banner())
    page.banner().dispatchEvent(new page.window.KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    expect(page.banner()).toBeNull()
    expect(page.document.activeElement).toBe(link)
    expect(page.kept().local).toEqual({ [KEY]: 'declined' })
  })

  test('Escape does not dismiss the first question', async () => {
    const page = await visit(PAGE)
    page.banner().dispatchEvent(new page.window.KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    expect(page.banner()).not.toBeNull()
  })
})

describe('the checks fail on a site that tracks without consent or despite an objection', () => {
  test('consent.js that loads counter.dev unconditionally', async () => {
    const consentJs = loadsUnconditionally(CONSENT_JS)
    await expect(assertNoThirdParty(PAGE, { consentJs })).rejects.toThrow('requests to other hosts')
    await expect(assertNoThirdParty(PAGE, { consentJs, local: { [KEY]: 'declined' } })).rejects.toThrow('requests to other hosts')
  })

  test('consent.js that ignores a withdrawal', async () => {
    await expect(assertWithdrawalHolds({ consentJs: ignoresWithdrawal(CONSENT_JS) })).rejects.toThrow('stored acceptance')
  })

  test('consent.js that ignores an objection', async () => {
    const consentJs = ignoresObjection(CONSENT_JS)
    for (const objection of [{ local: { [KEY]: 'declined' } }, { signals: { doNotTrack: '1' } }, { signals: { globalPrivacyControl: true } }]) {
      await expect(assertObjectionHolds({ consentJs, ...objection })).rejects.toThrow('hits despite an objection')
    }
    await expect(assertQuickRefusalHolds({ consentJs })).rejects.toThrow('hits despite an objection')
  })

  test('a page whose hits cannot be recorded', async () => {
    await expect(assertObjectionHolds({ fetchStandIn: false, local: { [KEY]: 'declined' } })).rejects.toThrow('fail-loud')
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

  test.each(PAGES)('%s contacts only our own count besides irrlicht.io, asks first and links the legal pages', async (path) => {
    const page = await assertNoThirdParty(path)
    expect(page.hits.map((hit) => hit.body)).toEqual(['view', 'visit'].map((kind) => ({ kind, page: `/${path}`, from: '' })))
    expect(offSiteMarkup(page.document)).toEqual([])
    expect(page.banner()).not.toBeNull()
    const links = [...page.document.querySelectorAll('footer a')].map((a) => [a.textContent, a.href, a.hasAttribute('data-consent-settings')])
    expect(links).toEqual(expect.arrayContaining([
      ['Impressum', `${ORIGIN}/impressum.html`, false],
      ['Datenschutz', `${ORIGIN}/datenschutz.html`, false],
      ['Datenschutz-Einstellungen', `${ORIGIN}/datenschutz.html#einstellungen`, true],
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
