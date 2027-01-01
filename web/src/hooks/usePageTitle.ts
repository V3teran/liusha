import { useLayoutEffect } from 'react'

// 只更新入口 HTML 的标题。路由懒加载、跳转和失败期间也要有且只有一个标题。
export function usePageTitle(title: string) {
  useLayoutEffect(() => {
    document.title = `${title} · liusha`
    return () => { document.title = 'liusha' }
  }, [title])
}
