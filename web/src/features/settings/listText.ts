// 系统配置代理过滤规则里，字符串数组用多行文本框编辑（每行一项），
// 状态码数组用逗号/空白分隔单行编辑。转换时去空、保留顺序。

/** string[] → 多行文本（每项一行）。 */
export function listToLines(list: string[]): string {
  return list.join('\n')
}

/** 多行文本 → string[]：按行拆，去首尾空白，丢空行。 */
export function linesToList(text: string): string[] {
  return text
    .split('\n')
    .map((s) => s.trim())
    .filter((s) => s.length > 0)
}

/** number[] → 逗号分隔单行文本。 */
export function codesToText(codes: number[]): string {
  return codes.join(', ')
}

/** HTTP 状态码为 100–599；非法项使整份输入无效，区别于主动清空的 []。 */
export function textToCodes(text: string): number[] | null {
  const parts = text.split(/[\s,]+/).filter(Boolean)
  return parts.every((part) => /^[1-5]\d{2}$/.test(part)) ? parts.map(Number) : null
}
