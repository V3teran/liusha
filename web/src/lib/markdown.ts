// markdown 渲染：marked 解析 + DOMPurify 消毒（防 XSS）。代码块不着色（单一正文色）：
// 语法高亮曾接了 highlight.js，但给它上色的样式从未随 React 重写带过来——每段代码都跑一遍
// 分词、打出没有任何样式的 span，白白带着十来个语言包。要恢复高亮，先定一套跟状态色分开的
// 词法配色，再连同样式一起接回来。
import { marked } from 'marked'
import DOMPurify from 'dompurify'

// DOMPurify 放行 copy 按钮需要的属性（button/data-*）——我们把源码存 data-code 供复制。
// 配置设一次：每次净化都带上配置对象的话，它会连配置一起重新解析、深拷贝一遍，实测占 Markdown
// 渲染耗时的四成多。这里是 DOMPurify 的唯一调用处，没有别处要用另一份配置。
DOMPurify.setConfig({ ADD_ATTR: ['data-code', 'data-lang', 'aria-label'] })

// GFM 自动链接的裸 URL 规则会吞掉 URL 后紧跟的所有非空格字符（含中文与全角标点），
// 于是「http://host:port进行全面侦察，产出清单。」被当成一整条超链接。用一个严格的 inline
// 扩展抢在内置 url tokenizer 之前：URL 只接受合法 ASCII 字符（RFC 3986 子集），遇到中文/
// 全角标点即截断；再按 GFM 惯例剥除尾部 ASCII 标点。剩余文字回落为普通文本。
const strictAutolink = {
  name: 'strictAutolink',
  level: 'inline' as const,
  start(src: string) {
    const i = src.search(/https?:\/\//)
    return i < 0 ? undefined : i
  },
  tokenizer(src: string) {
    const m = /^https?:\/\/[A-Za-z0-9._~:/?#[\]@!$&'()*+,;=%-]*/.exec(src)
    if (!m) return undefined
    let url = m[0]
    // 剥除句尾 ASCII 标点（. , ; : ! ?），它们不该并入链接（GFM 同样这么处理）。
    const trail = /[.,;:!?]+$/.exec(url)
    if (trail) url = url.slice(0, url.length - trail[0].length)
    if (url.length <= 'https://'.length) return undefined // 只剩协议头，非有效 URL
    return {
      type: 'link',
      raw: url,
      href: url,
      text: url,
      tokens: [{ type: 'text', raw: url, text: url }],
    }
  },
}

// 原始 HTML 一律按文本输出：agent 的推理与回复里大量出现 payload（`<img src=x onerror=…>`、
// `'></select><script>`），渲染成元素既丢了信息（用户看到裂图而不是 payload），又让浏览器
// 对 src 发出真实请求。块级与行内 html token 都走这里；DOMPurify 仍作纵深防御。
const escapeHtml = (s: string): string =>
  s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;')

marked.use({ extensions: [strictAutolink], renderer: { html: ({ text }) => escapeHtml(text) } })
marked.setOptions({ breaks: true, gfm: true })

// renderMarkdown 把 markdown 文本转成安全 HTML 字符串（供 dangerouslySetInnerHTML）。
// 渲染后给每个代码块外包一层带「复制」按钮的容器（源码存 data-code，供 Markdown 组件事件委托读取），
// 给每张表格外包一层横向滚动容器。
export function renderMarkdown(src: string): string {
  if (!src) return ''
  const raw = marked.parse(src, { async: false }) as string
  const clean = DOMPurify.sanitize(raw) as string
  return wrapBlocks(clean)
}

// 代码块复制按钮的图标（lucide copy/check 的 path）：默认 copy，复制成功由 .copied
// class 切换显示 check。注入路径在 DOMPurify 消毒之后，不经过 React 组件树，故内联 SVG。
const CODE_COPY_ICON =
  '<svg class="icon-copy" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="14" height="14" x="8" y="8" rx="2" ry="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/></svg>'
const CODE_CHECK_ICON =
  '<svg class="icon-check" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>'

// wrapBlocks 用 DOMParser 改写两类块（注入路径在 DOMPurify 消毒之后）：
//   - <pre><code> 包进 .code-block 容器 + 注入复制按钮。按钮纯图标（与全局 CopyButton 同一形态，
//     提示走 title/aria-label），悬浮代码块右上角；不带内联 handler（CSP 友好），复制逻辑由
//     markdown 容器的事件委托处理（见 markdownCopy.ts）。
//   - <table> 包进 .table-scroll 横向滚动容器（见 markdown.css）。
// 两种滚动区（长行的 pre、宽表格的容器）都可聚焦：键盘才能滚动横向溢出的内容（WCAG 2.1.1）。
function wrapBlocks(html: string): string {
  if (!html.includes('<pre') && !html.includes('<table')) return html
  const doc = new DOMParser().parseFromString(html, 'text/html')
  for (const pre of Array.from(doc.querySelectorAll('pre'))) {
    const code = pre.querySelector('code')
    if (!code) continue
    const raw = code.textContent ?? ''
    const wrapper = doc.createElement('div')
    wrapper.className = 'code-block'

    const btn = doc.createElement('button')
    btn.className = 'code-copy'
    btn.type = 'button'
    btn.setAttribute('data-code', raw)
    btn.setAttribute('aria-label', '复制代码')
    btn.setAttribute('title', '复制代码')
    btn.innerHTML = CODE_COPY_ICON + CODE_CHECK_ICON

    pre.setAttribute('tabindex', '0')
    pre.replaceWith(wrapper)
    wrapper.appendChild(pre)
    wrapper.appendChild(btn)
  }
  for (const table of Array.from(doc.querySelectorAll('table'))) {
    const scroller = doc.createElement('div')
    scroller.className = 'table-scroll'
    scroller.setAttribute('tabindex', '0')
    table.replaceWith(scroller)
    scroller.appendChild(table)
  }
  return doc.body.innerHTML
}
