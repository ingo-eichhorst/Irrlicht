import { describe, test, expect } from 'vitest'

// #2210: several sessions on one branch rendered identical rows. A row is now
// labelled with the agent's own session title (metrics.session_title) and
// falls back to the branch; the label's tooltip carries the full title, the
// branch and the session id. Own file for the same reason as
// irrlicht.render.test.js: irrlicht.js renders once at module load, and
// vitest's per-file module isolation gives this payload a fresh import.

const agent = (id, extra) => ({
  session_id: id,
  state: 'ready',
  project_name: 'irrlicht',
  git_branch: 'develop',
  adapter: 'claude-code',
  first_seen: 1764800000,
  metrics: {},
  ...extra,
})

const sessionsPayload = {
  groups: [
    {
      name: 'irrlicht',
      agents: [
        agent('titled-1', { metrics: { session_title: 'Fix the flaky replay test' } }),
        agent('html-2', { metrics: { session_title: '<b>x</b>' } }),
        agent('untitled-3'),
      ],
      costs: { day: 0 },
    },
  ],
  provider_costs: {},
}

const labelOf = (id) =>
  document.querySelector(`#session-list .session-row[data-session-id="${id}"] .row-branch`)

describe('session row label (#2210)', () => {
  test('renders the payload under test', async () => {
    global.fetch = (url) => {
      const u = String(url)
      if (u.includes('/api/v1/sessions')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve(sessionsPayload) })
      }
      if (u.includes('/api/v1/agents')) {
        return Promise.resolve({ ok: true, json: () => Promise.resolve([]) })
      }
      return Promise.resolve({ ok: false, json: () => Promise.resolve(null) })
    }
    await import('./irrlicht.js')
    await new Promise((r) => setTimeout(r, 0))
    // Every assertion below reads these rows; a payload that failed to render
    // must fail here rather than as a null label.
    expect(document.querySelectorAll('#session-list .session-row')).toHaveLength(3)
  })

  test('a titled row shows its title instead of the branch', () => {
    expect(labelOf('titled-1').textContent).toBe('Fix the flaky replay test')
  })

  test('the label tooltip names the title, the branch and the session id', () => {
    expect(labelOf('titled-1').title).toBe('Fix the flaky replay test · develop · titled-1')
  })

  test('a title is text, never markup', () => {
    const el = labelOf('html-2')
    expect(el.textContent).toBe('<b>x</b>')
    expect(el.querySelector('b')).toBeNull()
  })

  test('an untitled row keeps the branch and gains the session id tooltip', () => {
    expect(labelOf('untitled-3').textContent).toBe('develop')
    expect(labelOf('untitled-3').title).toBe('develop · untitled-3')
  })

  test('a title arriving on a later update relabels the row', () => {
    global.lastMockWebSocket.simulateOpen()
    global.lastMockWebSocket.simulateMessage({
      type: 'session_update',
      session: agent('untitled-3', { metrics: { session_title: 'Renamed later' } }),
    })
    expect(labelOf('untitled-3').textContent).toBe('Renamed later')
  })
})
