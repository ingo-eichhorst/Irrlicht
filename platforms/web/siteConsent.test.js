import { describe, test, expect } from 'vitest'
import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { extname, join } from 'node:path'
import { JSDOM, VirtualConsole, requestInterceptor } from 'jsdom'
import { WEB_DIR } from './shippedFiles.testutil.js'
import { ignoresWithdrawal, loadsUnconditionally } from './siteConsent.mutants.testutil.js'

// irrlicht.io must not contact another host before the visitor agrees: the
// owner's decision of 2026-12-23 on counter.dev, § 25 TDDDG and Art. 6 DSGVO.
// The daily compliance check exempts site/assets/consent.js and cannot see
// whether it really waits, so this suite opens the published pages in jsdom,
// records every request they make and drives the banner.
//
// It lives in the dashboard's tree because site/ is deployed as it is and has
// no package.json; site/ is in this gate's --changed trigger for that reason.

const SITE = join(WEB_DIR, '..', '..', 'site')
const ORIGIN = 'https://irrlicht.io'
const COUNTER = 'https://cdn.counter.dev/script.js'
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

// visit opens one page the way a browser does. `storage` is what the browser
// kept from earlier pages. counter.dev is answered by a stand-in that writes
// the marker the real script writes; nothing here reaches the network.
async function visit(path, { local = {}, session = {}, consentJs = CONSENT_JS, html } = {}) {
  const requests = []
  const reloads = []
  const virtualConsole = new VirtualConsole()
  virtualConsole.on('jsdomError', (e) => {
    if (e.type === 'not-implemented' && /navigation/i.test(e.message)) reloads.push(e.message)
  })
  const dom = new JSDOM(html ?? readFileSync(join(SITE, path), 'utf8'), {
    url: `${ORIGIN}/${path}`,
    runScripts: 'dangerously',
    pretendToBeVisual: true,
    virtualConsole,
    resources: {
      interceptors: [requestInterceptor((request) => {
        requests.push(request.url)
        const url = new URL(request.url)
        if (request.url === COUNTER) {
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
  return {
    window,
    requests,
    reloads,
    document: window.document,
    banner: () => window.document.querySelector('.consent'),
    click: (selector) => window.document.querySelector(selector).click(),
    kept: () => ({ local: { ...window.localStorage }, session: { ...window.sessionStorage } }),
  }
}

const offSite = (requests) => requests.filter((url) => new URL(url).origin !== ORIGIN)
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
async function assertNothingLoads(path, options) {
  const page = await visit(path, options)
  expect(offSite(page.requests), 'requests to other hosts').toEqual([])
  expect(counterScripts(page), 'counter.dev <script>').toEqual([])
  return page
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
  const next = await assertNothingLoads(PAGE, { ...options, local, session })
  expect(next.banner(), 'a refusal is not asked again').toBeNull()
}

describe('visitor statistics wait for consent', () => {
  test('without a stored choice nothing loads, nothing is stored and the page asks', async () => {
    const page = await assertNothingLoads(PAGE)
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
    expect(offSite(page.requests)).toEqual([COUNTER])
    expect(page.banner()).toBeNull()
  })

  test('"Ablehnen" loads nothing, on this page and the next, and does not ask again', async () => {
    const page = await visit(PAGE)
    page.click('[data-choice="decline"]')
    expect(offSite(page.requests)).toEqual([])
    expect(page.kept()).toEqual({ local: { [KEY]: 'declined' }, session: {} })
    expect(page.reloads).toEqual([])
    const next = await assertNothingLoads(PAGE, { local: page.kept().local })
    expect(next.banner()).toBeNull()
  })

  test('withdrawing removes the acceptance, and the next page loads nothing', () => assertWithdrawalHolds())

  test('an unknown stored value counts as no choice', async () => {
    const page = await assertNothingLoads(PAGE, { local: { [KEY]: 'yes' } })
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

describe('the checks fail on a site that tracks without consent', () => {
  test('consent.js that loads counter.dev unconditionally', async () => {
    const consentJs = loadsUnconditionally(CONSENT_JS)
    await expect(assertNothingLoads(PAGE, { consentJs })).rejects.toThrow('requests to other hosts')
    await expect(assertNothingLoads(PAGE, { consentJs, local: { [KEY]: 'declined' } })).rejects.toThrow('requests to other hosts')
  })

  test('consent.js that ignores a withdrawal', async () => {
    await expect(assertWithdrawalHolds({ consentJs: ignoresWithdrawal(CONSENT_JS) })).rejects.toThrow('stored acceptance')
  })

  test('a page with the static counter.dev tag it had before', async () => {
    const html = readFileSync(join(SITE, PAGE), 'utf8').replace('</body>', `<script async src="${COUNTER}"></script></body>`)
    await expect(assertNothingLoads(PAGE, { html })).rejects.toThrow('requests to other hosts')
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

  test.each(PAGES)('%s loads only from irrlicht.io, asks first and links the legal pages', async (path) => {
    const page = await assertNothingLoads(path)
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
  const page = await assertNothingLoads('index.html')
  expect(page.document.querySelector('iframe')).toBeNull()
  page.click('.video-consent button')
  await until(() => offSite(page.requests).length > 0, 'the player was requested')
  expect(offSite(page.requests)).toEqual([expect.stringMatching(/^https:\/\/www\.youtube-nocookie\.com\/embed\/wn5irug-fB4\?/)])
  expect(page.document.querySelector('.video-consent')).toBeNull()
})
