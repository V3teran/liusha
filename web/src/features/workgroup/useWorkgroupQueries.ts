import { useEffect, useMemo } from 'react'
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import type { Message } from '@/api/types'
import { type Workgroup, deleteAnnouncement, getAnnouncementHistory, getWorkgroup, putAnnouncement } from '@/api/workgroup'
import { ApiError } from '@/api/client'
import { listApprovals } from '@/api/governance'
import { APPROVALS_KEY, PENDING_POLL_MS } from '@/features/governance/useGovernanceQueries'

export const workgroupKey = (id: string) => ['workgroup', id] as const

async function refresh(client: QueryClient, id: string) {
  const queryKey = workgroupKey(id)
  await client.cancelQueries({ queryKey })
  await client.invalidateQueries({ queryKey })
}

export function useWorkgroupQuery(id: string, messages: readonly Message[]) {
  const client = useQueryClient()
  const query = useQuery({ queryKey: workgroupKey(id), queryFn: () => getWorkgroup(id), enabled: !!id })
  const group = id ? query.data : undefined
  const context = useMemo(() => group ? { id, group } : null, [id, group])
  // 补拉可能按序号插入旧消息，一批消息的末条也未必是公告。只观察本会话最新公告。
  const event = useMemo(() => id ? messages.findLast((m) =>
    m.conversation_id === id && m.metadata?.kind === 'announcement',
  ) : undefined, [id, messages])
  const ready = !query.isPending
  useEffect(() => {
    if (!event || !ready) return
    const version = event.metadata?.version
    const cached = client.getQueryData<Workgroup>(workgroupKey(id))
    if (version !== undefined && cached && version <= cached.version) return
    void refresh(client, id)
  }, [client, id, event, ready])
  return { query, context }
}

export function useAnnouncementHistory(id: string) {
  return useQuery({
    queryKey: [...workgroupKey(id), 'history'],
    queryFn: () => getAnnouncementHistory(id),
  })
}

/** 任务里等人决定的审批各是谁申请的（成员状态「等待审批」的依据）；没有任务或任务不在进行中时不取。 */
export function useAwaitingApprovers(taskId: string | null, running: boolean) {
  return useQuery({
    queryKey: [...APPROVALS_KEY, 'list', { status: 'pending', task: taskId ?? '', limit: 100 }],
    queryFn: () => listApprovals({ status: 'pending', task: taskId ?? '', limit: 100 }),
    enabled: !!taskId && running,
    select: (data) => new Set(data.approvals.map((a) => a.requested_by)),
    refetchInterval: PENDING_POLL_MS,
  })
}

export function useAnnouncementChange(id: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ content, version }: { content: string | null; version: number }) =>
      content === null ? deleteAnnouncement(id, version) : putAnnouncement(id, content, version),
    onSettled: (_, error) => {
      if (!error || (error instanceof ApiError && [403, 409].includes(error.status))) {
        return refresh(client, id)
      }
    },
  })
}
