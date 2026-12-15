import { describe, it, expect } from 'vitest'
import { renderMarkdown } from './markdown'

describe('renderMarkdown', () => {
  it('空输入返回空串', () => {
    expect(renderMarkdown('')).toBe('')
  })

  it('普通文本渲染成段落', () => {
    expect(renderMarkdown('hello world')).toContain('<p>hello world</p>')
  })

  it('代码块外包 .code-block 容器 + 注入图标复制按钮（无文字）', () => {
    const html = renderMarkdown('```bash\nnmap -sV target\n```')
    expect(html).toContain('code-block')
    expect(html).toContain('code-copy')
    // 复制按钮把源码存 data-code
    expect(html).toContain('data-code')
    expect(html).toContain('nmap -sV target')
    // 纯图标形态：copy/check 双图标 + aria-label 提示，按钮本体不渲染「复制」文字
    expect(html).toContain('icon-copy')
    expect(html).toContain('icon-check')
    expect(html).toContain('aria-label="复制代码"')
    expect(html).not.toContain('>复制<')
  })

  it('代码块标出语言、正文原样保留', () => {
    const html = renderMarkdown('```bash\ncurl http://x\n```')
    expect(html).toContain('language-bash')
    expect(html).toContain('curl http://x')
  })

  it('原始 HTML 作为文本显示，不执行也不渲染（payload 原样可读）', () => {
    const html = renderMarkdown('<script>alert(1)</script>正常文本')
    expect(html).not.toContain('<script>')
    expect(html).toContain('&lt;script&gt;alert(1)&lt;/script&gt;')
    expect(html).toContain('正常文本')
  })

  it('行内 payload（img onerror / 闭合 select）显示为文本，不产生元素', () => {
    const doc = new DOMParser().parseFromString(
      renderMarkdown("参数可用 <img src=x onerror=alert(1)> 或 '></select><script> 闭合"),
      'text/html',
    )
    expect(doc.querySelector('img')).toBeNull()
    expect(doc.querySelector('select, option, script')).toBeNull()
    expect(doc.body.textContent).toContain('<img src=x onerror=alert(1)>')
    expect(doc.body.textContent).toContain("'></select><script>")
  })

  it('代码块的 pre 可聚焦（键盘可滚动横向溢出的长行）', () => {
    const doc = new DOMParser().parseFromString(renderMarkdown('```\nlong line\n```'), 'text/html')
    expect(doc.querySelector('pre')?.getAttribute('tabindex')).toBe('0')
  })

  // 表格按内容宽度排版、放不下时在自己的容器里横向滚动：原先表格压到容器宽度，窄屏上短的中文
  // 标签被逐字拆成竖排（「待深挖线索」占了五行）。滚动容器可聚焦，键盘也能左右滚。
  it('表格包在可聚焦的横向滚动容器里', () => {
    const doc = new DOMParser().parseFromString(renderMarkdown('| 状态 | 数量 |\n| --- | --- |\n| 待深挖线索 | 3 |'), 'text/html')
    const table = doc.querySelector('table')
    expect(table?.parentElement?.classList.contains('table-scroll')).toBe(true)
    expect(table?.parentElement?.getAttribute('tabindex')).toBe('0')
  })

  it('行内代码不被包 code-block（只包围栏代码块）', () => {
    const html = renderMarkdown('这是 `inline` 代码')
    expect(html).not.toContain('code-block')
    expect(html).toContain('<code>inline</code>')
  })

  it('裸 URL 后紧跟中文时，链接在 URL 处截断（不吞中文）', () => {
    const html = renderMarkdown('对http://203.0.113.40:34280进行全面侦察，产出清单。')
    // 链接 href 只到端口，中文不并入
    expect(html).toContain('href="http://203.0.113.40:34280"')
    expect(html).not.toContain('34280进行')
    // 中文以普通文本保留
    expect(html).toContain('进行全面侦察')
  })

  it('裸 URL 尾部 ASCII 标点不并入链接', () => {
    const html = renderMarkdown('见 http://example.com/path.')
    expect(html).toContain('href="http://example.com/path"')
    expect(html).not.toContain('path."')
  })

  it('带查询串的裸 URL 完整保留', () => {
    const html = renderMarkdown('访问 http://a.com/x?y=1&z=2 看看')
    expect(html).toContain('href="http://a.com/x?y=1&amp;z=2"')
  })

  it('显式 markdown 链接语法不受影响', () => {
    const html = renderMarkdown('[目标](http://t.com/login.php) 页面')
    expect(html).toContain('href="http://t.com/login.php"')
    expect(html).toContain('>目标</a>')
  })
})
