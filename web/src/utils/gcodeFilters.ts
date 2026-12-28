export type ConsoleFilterMatchType = 'contains' | 'starts_with' | 'regex'

export interface ConsoleFilterRule {
  id: string
  name: string
  type: ConsoleFilterMatchType
  pattern: string
  enabled: boolean
  builtin?: boolean
}

export interface ConsoleFilterConfig {
  enabled: boolean
  rules: ConsoleFilterRule[]
}

const STORAGE_KEY = 'pc-gcode-console-filters'

export const BUILTIN_CONSOLE_FILTER_RULES: readonly ConsoleFilterRule[] = [
  {
    id: 'builtin-temp-report',
    name: '温度周期回报 (T:/B:)',
    type: 'regex',
    pattern: String.raw`^(ok\s+)?(B|T\d*):\s*-?\d+(\.\d+)?\s*/\s*-?\d+`,
    enabled: true,
    builtin: true,
  },
  {
    id: 'builtin-busy-wait',
    name: 'Busy / Wait 心跳',
    type: 'regex',
    pattern: String.raw`^(echo:\s*)?(busy:\s*processing|wait\s*)$`,
    enabled: true,
    builtin: true,
  },
  {
    id: 'builtin-m105-echo',
    name: 'M105 查温指令回显',
    type: 'regex',
    pattern: String.raw`^M105(\s|$)`,
    enabled: false,
    builtin: true,
  },
]

export function getDefaultConsoleFilterConfig(): ConsoleFilterConfig {
  return {
    enabled: true,
    rules: BUILTIN_CONSOLE_FILTER_RULES.map((r) => ({ ...r })),
  }
}

export function loadConsoleFilterConfig(): ConsoleFilterConfig {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return getDefaultConsoleFilterConfig()
    const parsed = JSON.parse(raw) as Partial<ConsoleFilterConfig>
    const enabled = typeof parsed.enabled === 'boolean' ? parsed.enabled : true
    const storedRules = Array.isArray(parsed.rules) ? parsed.rules : []

    const storedById = new Map<string, ConsoleFilterRule>()
    for (const r of storedRules) {
      if (r && typeof r.id === 'string' && typeof r.pattern === 'string') {
        storedById.set(r.id, r)
      }
    }

    // Keep built-in rules up to date while preserving user enabled toggles.
    const merged: ConsoleFilterRule[] = BUILTIN_CONSOLE_FILTER_RULES.map((b) => {
      const saved = storedById.get(b.id)
      return {
        ...b,
        enabled: typeof saved?.enabled === 'boolean' ? saved.enabled : b.enabled,
      }
    })

    // Append custom rules.
    for (const r of storedRules) {
      if (!r || typeof r.id !== 'string' || r.builtin || BUILTIN_CONSOLE_FILTER_RULES.some((b) => b.id === r.id)) {
        continue
      }
      const matchType: ConsoleFilterMatchType =
        r.type === 'starts_with' || r.type === 'regex' ? r.type : 'contains'
      if (!r.pattern || typeof r.pattern !== 'string') continue
      merged.push({
        id: r.id,
        name: typeof r.name === 'string' && r.name.trim() ? r.name.trim() : r.pattern,
        type: matchType,
        pattern: r.pattern,
        enabled: Boolean(r.enabled),
        builtin: false,
      })
    }

    return { enabled, rules: merged }
  } catch {
    return getDefaultConsoleFilterConfig()
  }
}

export function saveConsoleFilterConfig(config: ConsoleFilterConfig): void {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(config))
  } catch {
    // Ignore storage quota errors
  }
}

export function validateFilterPattern(type: ConsoleFilterMatchType, pattern: string): string | null {
  const trimmed = pattern.trim()
  if (!trimmed) return '匹配表达式不能为空'
  if (type === 'regex') {
    try {
      new RegExp(trimmed, 'i')
    } catch (err: any) {
      return `无效的正则表达式: ${err?.message || '语法错误'}`
    }
  }
  return null
}

export function compileConsoleFilterMatcher(config: ConsoleFilterConfig): (text: string) => boolean {
  if (!config.enabled) {
    return () => false
  }
  const matchers: Array<(text: string) => boolean> = []
  for (const rule of config.rules) {
    if (!rule.enabled) continue
    const pat = rule.pattern.trim()
    if (!pat) continue
    if (rule.type === 'contains') {
      const needle = pat.toLowerCase()
      matchers.push((text) => text.toLowerCase().includes(needle))
    } else if (rule.type === 'starts_with') {
      const prefix = pat.toLowerCase()
      matchers.push((text) => text.trimStart().toLowerCase().startsWith(prefix))
    } else if (rule.type === 'regex') {
      try {
        const re = new RegExp(pat, 'i')
        matchers.push((text) => re.test(text))
      } catch {
        // Ignore invalid regex rule safely
      }
    }
  }
  if (matchers.length === 0) {
    return () => false
  }
  return (text: string) => {
    for (const fn of matchers) {
      if (fn(text)) return true
    }
    return false
  }
}

/**
 * Builds a Klipper G-code macro invocation string from a macro name and parameter values.
 * Empty values are omitted so Klipper uses the macro's built-in defaults.
 */
export function buildMacroCommand(macroName: string, paramValues: Record<string, string>): string {
  const parts: string[] = [macroName.trim()]
  for (const [rawKey, rawVal] of Object.entries(paramValues)) {
    const key = rawKey.trim().toUpperCase()
    const val = (rawVal ?? '').trim()
    if (!key || !val) continue
    if (/\s/.test(val)) {
      const escaped = val.replace(/"/g, '\\"')
      parts.push(`${key}="${escaped}"`)
    } else {
      parts.push(`${key}=${val}`)
    }
  }
  return parts.join(' ')
}
