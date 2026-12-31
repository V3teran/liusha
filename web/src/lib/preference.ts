// 浏览器可能拒绝访问存储，也可能只拒绝写入。写不进去时，本窗口的选择优先于磁盘上的旧值。
export function preference(key: string) {
  let local: string | undefined
  return {
    read(): string | null {
      if (local !== undefined) return local
      try {
        return localStorage.getItem(key)
      } catch {
        return null
      }
    },
    write(value: string) {
      try {
        localStorage.setItem(key, value)
        local = undefined
      } catch {
        local = value
      }
    },
  }
}
