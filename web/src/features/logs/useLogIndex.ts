import { useQuery } from '@tanstack/react-query'
import { listLogProcesses } from '@/api/logs'

/** 日志的去处：别的页面要链到日志时，按什么筛、某个进程写在哪个文件里。 */
export interface LogIndex {
  /**
   * 承载某个组件日志的组件名（日志页的进程筛选）：组件单独运行时是它自己（runner），serve 部署
   * （二进制、单镜像）全部组件在一个进程里，是 serve——同一种部署只会有其中一种布局。没有日志文件时为空。
   */
  componentLog: (component: string) => string | undefined
  /** 实例（pid@host）写在哪个日志文件里（文件名去掉 .log）；文件尾窗口里没出现过它时为空。 */
  fileOf: (instance: string) => string | undefined
  /** 日志文件（文件名去掉 .log，即 run 记下的执行进程）属于哪个组件；没有这个文件时为空。 */
  componentOfFile: (file: string) => string | undefined
}

/** 与日志页共用同一个查询（同一个键）。 */
export function useLogIndex(): LogIndex {
  const { data } = useQuery({ queryKey: ['log-processes'], queryFn: listLogProcesses })
  const processes = data?.processes ?? []
  const components = new Set(processes.map((p) => p.component))
  return {
    componentLog: (component) => (components.has(component) ? component : components.has('serve') ? 'serve' : undefined),
    fileOf: (instance) => processes.find((p) => p.instances.includes(instance))?.name,
    componentOfFile: (file) => processes.find((p) => p.name === file)?.component,
  }
}
