// 表单弹层打开时焦点落在第一个字段上。Radix 缺省把焦点交给 DOM 里第一个可聚焦的元素，而标题栏右上角的
// 关闭按钮排在字段前面：一打开焦点就在「关闭」上，要先 Tab 过它才能输入。
//
// 用法：传给 Dialog.Content 的 onOpenAutoFocus。弹层里没有看得见的字段时照 Radix 缺省；字段自带
// autoFocus 时焦点已在弹层里，Radix 不触发这个事件，以 autoFocus 为准。

const FIELD = 'input:not([type="hidden"]):not(:disabled), textarea:not(:disabled), select:not(:disabled)'

/** 能放插入点的输入类型：其余类型（复选框、文件、数字、邮箱……）不支持 setSelectionRange。 */
const CARET_INPUT = new Set(['text', 'search', 'url', 'tel', 'password'])

export function focusFirstField(event: Event) {
  const root = event.currentTarget
  if (!(root instanceof HTMLElement)) return
  // 按文档顺序逐个判断：不拿多组选择器的查询结果当顺序（有的实现按选择器分组返回）
  const field = Array.from(root.querySelectorAll<HTMLElement>('*')).find(
    (el) => el.matches(FIELD) && (el.checkVisibility?.() ?? true),
  )
  if (!field) return
  event.preventDefault()
  field.focus({ preventScroll: true })
  // 带着内容打开的（如调整目标时的原目标）：插入点放在末尾，接着写，而不是从开头插进去
  if (field instanceof HTMLTextAreaElement || (field instanceof HTMLInputElement && CARET_INPUT.has(field.type))) {
    const end = field.value.length
    field.setSelectionRange(end, end)
  }
}
