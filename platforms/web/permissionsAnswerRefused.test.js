import { describe, test, expect, beforeEach, afterEach } from 'vitest'

import { initPermissionsWizard, refreshPermissions } from './permissionsWizard.js'

// The daemon takes permission answers from its own machine only and says 403
// to any other. A dashboard open on another device has to say so, or its Apply
// button does nothing visible.
describe('the wizard explains a refused permission answer', () => {
  const pending = {
    mode: 'ask',
    agents: [{
      name: 'claude-code', display_name: 'Claude Code', detected: true,
      permissions: [{ key: 'hooks', kind: 'modify', state: 'pending', title: 'Install hooks' }],
    }],
  }
  const HINT = 'the computer that runs irrlichd'

  let realFetch
  let answerStatus
  let answered
  const intro = () => document.getElementById('permissions-intro').textContent

  beforeEach(async () => {
    document.body.innerHTML = `
      <dialog id="permissions-backdrop">
        <h2 id="permissions-title"></h2>
        <p id="permissions-intro"></p>
        <div id="permissions-body"></div>
        <button id="permissions-apply" type="button">Apply</button>
      </dialog>`
    realFetch = globalThis.fetch
    globalThis.fetch = (url) => {
      if (!String(url).endsWith('/answer')) {
        return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(pending) })
      }
      answered = Promise.resolve({ ok: false, status: answerStatus, json: () => Promise.resolve({}) })
      return answered
    }
    initPermissionsWizard()
    await refreshPermissions()
  })
  afterEach(() => { globalThis.fetch = realFetch })

  const apply = async (status) => {
    answerStatus = status
    answered = null
    document.getElementById('permissions-apply').click()
    expect(answered).not.toBeNull()
    await answered
    await new Promise(resolve => setTimeout(resolve, 0))
  }

  test('a 403 names the computer to answer on, and the wizard stays open', async () => {
    expect(intro()).not.toContain(HINT)
    await apply(403)
    expect(intro()).toContain(HINT)
    expect(document.getElementById('permissions-backdrop').classList.contains('open')).toBe(true)
  })

  test('another failure leaves the text alone', async () => {
    const before = intro()
    await apply(500)
    expect(intro()).toBe(before)
  })
})
