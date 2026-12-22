/** 邮箱、账号、网址里会出现的字符（ASCII）。这样的字符紧挨在「@」前面时，那个「@」不是点名。 */
const isAddressRune = (c: string) => /[a-zA-Z0-9._%+-]/.test(c)

/** 正在输入的点名：「@」在正文里的位置、光标位置，以及「@」之后到光标已输入的字（查询串）。 */
export interface MentionTrigger {
  start: number
  end: number
  query: string
}

/**
 * 找出光标前正在输入的点名：「@」加上其后到光标已输入的字，中间没有空白。「@」前面紧挨着邮箱、账号、
 * 网址里的字符时不算（a@b.com 不是点名）——与服务端识别手敲点名的规则是同一条：手敲得出的点名，输入的
 * 时候就有选择器。没有正在输入的点名返回 null。
 */
export function mentionTrigger(text: string, caret = text.length): MentionTrigger | null {
  const at = text.lastIndexOf('@', caret - 1)
  if (at < 0 || (at > 0 && isAddressRune(text[at - 1]))) return null
  const query = text.slice(at + 1, caret)
  return /\s/.test(query) ? null : { start: at, end: caret, query }
}

/**
 * 在光标处起一处点名：插入「@」，交出新的正文、光标该在的位置与这处点名。前面紧挨着邮箱、账号里的字符
 * 时先补一个空格——不补的话这个「@」按上面那条规则算不上点名。
 */
export function insertMention(text: string, caret = text.length): { text: string; caret: number; trigger: MentionTrigger } {
  const lead = caret > 0 && isAddressRune(text[caret - 1]) ? ' ' : ''
  const start = caret + lead.length
  return { text: text.slice(0, caret) + lead + '@' + text.slice(caret), caret: start + 1, trigger: { start, end: start + 1, query: '' } }
}

/** 成员与查询串对不对得上：名字里含有它，或者成员代码以它开头（代码是英文，打代码也找得到）。 */
export function matchesQuery(member: { code: string; name: string }, query: string): boolean {
  const q = query.trim()
  return q === '' || member.name.includes(q) || member.code.toLowerCase().startsWith(q.toLowerCase())
}
