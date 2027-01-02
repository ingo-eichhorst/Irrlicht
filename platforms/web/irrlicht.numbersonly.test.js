import { describe, test, expect, beforeAll } from 'vitest'
import { numbersOnlyNote } from './formatters.js'
import table from './snapshots/numbersOnlyNotes.json'

// #2372: a session in a numbers-only folder arrives without text and with a
// reason code in `numbers_only`. Its row shows a lock and says why. Own file
// for the same reason as irrlicht.render.test.js: irrlicht.js renders once at
// module load.

const agent = (id, extra) => ({
  session_id: id,
  state: 'working',
  project_name: 'irrlicht',
  git_branch: 'develop',
  adapter: 'claude-code',
  first_seen: 1764800000,
  metrics: {},
  ...extra,
})

const tasks = (subject) => [{ id: '1', status: 'pending', subject }]

const sessionsPayload = {
  groups: [
    {
      name: 'irrlicht',
      agents: [
        agent('covered-1', { numbers_only: 'folder' }),
        agent('open-2', { metrics: { session_title: 'Fix the parser', tasks: tasks('Read the parser') } }),
        agent('early-3', { numbers_only: 'unknown' }),
      ],
      costs: { day: 0 },
    },
  ],
  provider_costs: {},
}

const labelOf = (id) =>
  document.querySelector(`#session-list .session-row[data-session-id="${id}"] .row-branch`)
const isLocked = (id) => labelOf(id).classList.contains('is-numbers-only')
const update = (session) => global.lastMockWebSocket.simulateMessage({ type: 'session_update', session })

describe('numbers-only sessions (#2372)', () => {
  beforeAll(async () => {
    global.fetch = (url) => {
      const u = String(url)
      const body = u.includes('/api/v1/sessions') ? sessionsPayload : u.includes('/api/v1/agents') ? [] : null
      return Promise.resolve({ ok: body !== null, json: () => Promise.resolve(body) })
    }
    await import('./irrlicht.js')
    await new Promise((r) => setTimeout(r, 0))
    expect(document.querySelectorAll('#session-list .session-row')).toHaveLength(3)
    global.lastMockWebSocket.simulateOpen()
  })

  test('a covered row has the lock, the branch as its label, and the reason', () => {
    expect(isLocked('covered-1')).toBe(true)
    expect(labelOf('covered-1').textContent).toBe('develop')
    expect(labelOf('covered-1').title).toBe('develop · covered-1 · Numbers only: its folder is on your numbers-only list')
  })

  test('an ordinary row has no lock', () => {
    expect(isLocked('open-2')).toBe(false)
    expect(labelOf('open-2').title).toBe('Fix the parser · develop · open-2')
  })

  // The daemon leaves the field out for an ordinary session, and the page
  // merges an update into the row it has.
  test('the lock goes once the folder is known and not listed', () => {
    expect(isLocked('early-3')).toBe(true)
    update(agent('early-3', { metrics: { session_title: 'Now known' } }))
    expect(isLocked('early-3')).toBe(false)
    expect(labelOf('early-3').title).toBe('Now known · develop · early-3')
  })

  test('a session that moves into a listed folder loses every text the row had', () => {
    const list = () => document.querySelector('#session-list')
    expect(list().innerHTML).toContain('Read the parser')
    update(agent('open-2', { numbers_only: 'folder', metrics: { tasks: [{ id: '1', status: 'pending' }] } }))
    expect(isLocked('open-2')).toBe(true)
    expect(list().innerHTML).not.toContain('Read the parser')
    expect(list().innerHTML).not.toContain('Fix the parser')
    expect(list().innerHTML).not.toContain('undefined')
  })

  test('every reason has its words, and an unknown one still counts', () => {
    const reasons = Object.keys(table.notes)
    expect(reasons).toEqual(expect.arrayContaining(['folder', 'parent', 'unknown', 'settings', 'from-a-later-daemon']))
    expect(Object.fromEntries(reasons.map((r) => [r, numbersOnlyNote(r)]))).toEqual(table.notes)
    expect(numbersOnlyNote(undefined)).toBe('')
  })
})
