import { beforeEach, describe, expect, it } from 'vitest'
import {
  buildMacroCommand,
  compileConsoleFilterMatcher,
  getDefaultConsoleFilterConfig,
  loadConsoleFilterConfig,
  saveConsoleFilterConfig,
  validateFilterPattern,
} from '../utils/gcodeFilters'

describe('gcodeFilters utilities', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('filters default temperature and busy/wait spam lines while preserving normal output', () => {
    const matcher = compileConsoleFilterMatcher(getDefaultConsoleFilterConfig())
    expect(matcher('ok T:210.5 /210.0 B:60.0 /60.0')).toBe(true)
    expect(matcher('B:60.0 /60.0 T0:205.2 /210.0')).toBe(true)
    expect(matcher('echo:busy: processing')).toBe(true)
    expect(matcher('wait')).toBe(true)
    expect(matcher('// Klipper state: Ready')).toBe(false)
    expect(matcher('G28')).toBe(false)
  })

  it('supports contains, starts_with, and regex rules and handles invalid regex safely', () => {
    const matcher = compileConsoleFilterMatcher({
      enabled: true,
      rules: [
        { id: 'r1', name: 'c', type: 'contains', pattern: 'mesh', enabled: true },
        { id: 'r2', name: 's', type: 'starts_with', pattern: 'echo: ', enabled: true },
        { id: 'r3', name: 're', type: 'regex', pattern: '^foo\\d+$', enabled: true },
        { id: 'r4', name: 'bad', type: 'regex', pattern: '[unclosed', enabled: true },
      ],
    })
    expect(matcher('Bed Mesh loaded')).toBe(true)
    expect(matcher('  echo: hello')).toBe(true)
    expect(matcher('FOO42')).toBe(true)
    expect(matcher('normal line')).toBe(false)

    const disabledMatcher = compileConsoleFilterMatcher({
      enabled: false,
      rules: [{ id: 'r1', name: 'c', type: 'contains', pattern: 'mesh', enabled: true }],
    })
    expect(disabledMatcher('Bed Mesh loaded')).toBe(false)
  })

  it('validates filter patterns and persists custom rules in localStorage', () => {
    expect(validateFilterPattern('contains', '   ')).toBeTruthy()
    expect(validateFilterPattern('regex', '[invalid')).toBeTruthy()
    expect(validateFilterPattern('regex', '^ok\\s+T:')).toBeNull()

    const cfg = getDefaultConsoleFilterConfig()
    cfg.rules.push({
      id: 'custom-1',
      name: 'Hide status',
      type: 'starts_with',
      pattern: 'STATUS',
      enabled: true,
    })
    saveConsoleFilterConfig(cfg)

    const reloaded = loadConsoleFilterConfig()
    expect(reloaded.rules.some((r) => r.id === 'custom-1')).toBe(true)
  })

  it('builds Klipper macro invocations omitting empty parameters and quoting spaces', () => {
    expect(buildMacroCommand('START_PRINT', { bed: '60', extruder: '210', empty: '  ' })).toBe(
      'START_PRINT BED=60 EXTRUDER=210',
    )
    expect(buildMacroCommand('SHOW_MSG', { msg: 'hello world' })).toBe('SHOW_MSG MSG="hello world"')
  })
})
