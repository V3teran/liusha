/**
 * 群公告按条读、按条编：公告是分条的约定，正文里一条一行（服务端落库时就这样整理，空行不算条）。
 * 置顶的那一行只露第一条，编辑器一条一个输入框——改一条不必动整份正文。
 */

/** 公告正文里的每一条，去掉首尾空白；只有空白的行不算。 */
export function announcementItems(content: string): string[] {
  return content.split('\n').map((item) => item.trim()).filter(Boolean)
}

/** 把分条的草稿合成公告正文：一条一行，只有空白的条不算。 */
export function announcementText(items: readonly string[]): string {
  return items.map((item) => item.trim()).filter(Boolean).join('\n')
}
