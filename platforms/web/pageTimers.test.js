import { describe, test, expect, vi, afterEach } from 'vitest'
import { setInterval as nodeInterval, clearInterval as nodeClearInterval } from 'node:timers'

// irrlicht.js starts a 1 s tick when it is imported and never stops it. vitest
// removes `document` at the end of a test file, and a tick after that threw
// "document is not defined", which failed a run whose tests had all passed.
// vitest.setup.js keeps the callbacks of page timers from running without a page.
describe('page timers in vitest.setup.js', () => {
  afterEach(() => { vi.unstubAllGlobals() })

  // Waits for ticks of a Node timer, which the setup does not touch. They prove
  // that timers were firing while the page timers stayed quiet.
  const nodeTicks = (count) => new Promise((resolve) => {
    let seen = 0
    const id = nodeInterval(() => {
      if (++seen < count) return
      nodeClearInterval(id)
      resolve()
    }, 5)
  })

  test('run while there is a page, and get their arguments', async () => {
    const tick = vi.fn()
    const once = vi.fn()
    const id = setInterval(tick, 1, 'a', 'b')
    setTimeout(once, 1, 'c')
    await nodeTicks(3)
    clearInterval(id)
    expect(tick).toHaveBeenCalledWith('a', 'b')
    expect(once.mock.calls).toEqual([['c']])
  })

  test('stay quiet once the page is gone', async () => {
    const tick = vi.fn()
    const once = vi.fn()
    const id = setInterval(tick, 1)
    setTimeout(once, 1)
    vi.stubGlobal('document', undefined)
    await nodeTicks(3)
    clearInterval(id)
    expect(tick).not.toHaveBeenCalled()
    expect(once).not.toHaveBeenCalled()
  })
})
