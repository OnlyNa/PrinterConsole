import { describe, expect, it } from 'vitest'
import { renderMarkdown } from './markdown'

describe('renderMarkdown', () => {
  it('renders headings, lists, inline code, links, and code blocks', () => {
    const md = [
      '## v0.2.6',
      '',
      '- 打开 `设置 -> 软件更新` 查看 [说明](https://example.com)',
      '',
      '```bash',
      'echo "<ok>"',
      '```',
    ].join('\n')

    const html = renderMarkdown(md)
    expect(html).toContain('<h2>v0.2.6</h2>')
    expect(html).toContain('<ul><li>打开 <code>设置 -&gt; 软件更新</code> 查看 <a href="https://example.com" target="_blank" rel="noopener noreferrer">说明</a></li></ul>')
    expect(html).toContain('<pre><code>echo &quot;&lt;ok&gt;&quot;</code></pre>')
  })

  it('escapes raw HTML and ignores non-http links', () => {
    const html = renderMarkdown('<script>alert(1)</script> [bad](javascript:alert(1))')
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;alert(1)&lt;/script&gt;')
    expect(html).not.toContain('href="javascript:')
  })
})
