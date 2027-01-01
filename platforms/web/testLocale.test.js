// vitest.config.js pins the locale of the test workers, so that a host with
// another language (LANG=de_DE.UTF-8) or an empty LC_ALL gets the same dates as
// CI. This fails by name if the pin stops reaching the workers: `--pool=threads`
// runs them inside the vitest process, whose locale was read before the config.
describe('the locale pin in vitest.config.js', () => {
  test('is in the environment of the worker', () => {
    expect(process.env.LC_ALL).toBe('en_US.UTF-8')
  })

  test('is the locale that dates are formatted in', () => {
    expect(new Intl.DateTimeFormat().resolvedOptions().locale).toBe('en-US')
  })
})
