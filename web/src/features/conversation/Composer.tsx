import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { AtSign, FileText, GitBranch, Loader2, Paperclip, Send, Users, X } from 'lucide-react'
import { ApiError, errorText } from '@/api/client'
import { followUp, postDiscussion, startConversation } from '@/api/conversations'
import { uploadAttachment } from '@/api/attachments'
import type { AssistantChoice, AttachmentRef } from '@/api/types'
import { useConversationStore } from '@/stores/conversation'
import { humanBytes } from '@/lib/format'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/Button'
import { Select } from '@/components/ui/Select'
import { toast } from '@/components/ui/toast'
import { MemberAvatar } from '@/features/workgroup/MemberAvatar'
import { useMembers } from '@/features/workgroup/useWorkgroup'
import { WorkItemPicker } from '@/features/workgroup/WorkItemPicker'
import { MAX_REFS, workItemKindLabel, type PickableNode } from '@/features/workgroup/workItem'
import { ScenarioSelect } from '@/features/scenarios/ScenarioSelect'
import { insertMention, matchesQuery, mentionTrigger, type MentionTrigger } from './mentionTrigger'
import { AssistantModelSelect } from './AssistantModelSelect'
import { messageCategory, messagePreview } from './messageKind'
import { DEFAULT_ASSISTANT_CHOICE, isDefaultChoice, useSetAssistantModel } from './useAssistantModels'

interface ComposerProps {
  convId?: string
  /** 禁用态：框架仍在（会话界面不随数据缺失消失），输入与发送关闭。 */
  disabled?: boolean
  /** 禁用态的输入框占位文案（缺省走通用文案）。 */
  placeholder?: string
  /** 场景控件：pick = 会话未绑定任务，由用户选（助手按它带着场景背景，消息被判为要执行时按它建任务）；
   *  locked = 已绑定任务，只读展示该任务建时快照的场景（场景随任务固定，不可更改）。 */
  scenarioControl?: { mode: 'pick' } | { mode: 'locked'; label: string }
  /** 这份会话上一次选定的场景（null = 从没选过，跟随缺省场景）。场景跟着会话走：刷新、隔天再来输入框里
   *  显示的仍是它，没带选择的发送也沿用它。会话详情还没到时不传。 */
  scenarioChoice?: string | null
  /** 这份会话给助手选的模型与思考深度（缺 = 跟随缺省）。选择跟着会话走：已有会话里改了当场记到会话上，
   *  会话还没建立时由输入框自己留着、随首条消息发出。会话详情还没到时不传。 */
  assistantChoice?: AssistantChoice
  /** 会话绑定的任务：工作项都在任务的探索图上，有了它才有「引用工作项」。 */
  taskId?: string
  onStarted: (convId: string) => void
  onAppended: (afterSeq: number) => void
}

/**
 * Composer - 消息输入组件（含附件）：📎 选择即上传（逐个落位），
 * 芯片挂在输入框上方可摘除；发送时随消息提交引用，服务端收口进任务工作区。
 * 会话未创建（新会话首条）时上传落 pending 暂存区，随 startConversation 一并认领——
 * 「先传字典再一句话下发」的主流程不打断。条数上界与服务端同源（10 条）：
 * 发送按钮在「上传进行中」禁用——部分已传的引用先发出去会让用户误以为
 * 全部附件随行。
 */
const MAX_ATTACHMENTS = 10
const UNDO_MS = 5000
type Mode = 'assistant' | 'discussion' | 'auto'
export function Composer({ convId, disabled = false, placeholder, scenarioControl, scenarioChoice, assistantChoice, taskId, onStarted, onAppended }: ComposerProps) {
  const team = useMembers(convId)
  const [mode, setMode] = useState<Mode>('assistant')
  const [mentions, setMentions] = useState<string[]>([])
  const [replyTo, setReplyTo] = useState<number>()
  const reply = useConversationStore((s) => replyTo ? s.messages.find(m => m.seq === replyTo && m.conversation_id === convId) : undefined)
  // 成员选择器开着时对应的正文片段：光标前正在输入的那处点名（「@」与它之后已输入的字）。选中成员时这一段
  // 不留在正文里；为 null 即选择器没开。
  const [trigger, setTrigger] = useState<MentionTrigger | null>(null)
  // 选择器里上下键停在的成员
  const [active, setActive] = useState(0)
  const pickerId = useId()
  const closePicker = () => setTrigger(null)
  // 引用的工作项：选中的那一刻记下标题，摘除只认编号；发给服务端的是编号，标题由它对着探索图取定
  const [refs, setRefs] = useState<PickableNode[]>([])
  const [refPicker, setRefPicker] = useState(false)
  const refTrigger = useRef<HTMLButtonElement>(null)
  const [pending, setPending] = useState(false)
  const [seconds, setSeconds] = useState(UNDO_MS / 1000)
  useEffect(() => {
    if (!pending) return
    const ticker = window.setInterval(() => setSeconds((v) => Math.max(1, v - 1)), 1000)
    return () => window.clearInterval(ticker)
  }, [pending])
  // 切到别的会话再切回来也算新的一代，前一代的上传和发送回执不清理新草稿。
  const generation = useRef(0)
  const timer = useRef<number | null>(null)
  const textarea = useRef<HTMLTextAreaElement>(null)
  // 选中一个成员之后光标回到「@」原来在的地方：正文删掉了那一段，受控的输入框会把光标放到末尾；底部按钮
  // 插入「@」之后同理
  const caretAfterMention = useRef<number | null>(null)
  useLayoutEffect(() => {
    if (caretAfterMention.current === null || !textarea.current) return
    const at = caretAfterMention.current
    caretAfterMention.current = null
    textarea.current.setSelectionRange(at, at)
  })
  // 关联了任务才有「所有人」：普通会话里只有助手一个成员，提及它用不上全体
  const members = team.length > 1 ? [{ code: 'all', name: '所有人', description: '工作群里的全体成员' }, ...team] : team
  const selectable = (query: string) => members.filter((m) => matchesQuery(m, query))
  const beginAwaitingReply = useConversationStore((s) => s.beginAwaitingReply)
  const [brief, setBrief] = useState('')
  const [busyMsg, setBusyMsg] = useState('')
  const [receipt, setReceipt] = useState('')
  const [sending, setSending] = useState(false)
  const [attachments, setAttachments] = useState<AttachmentRef[]>([])
  const [uploadingCount, setUploadingCount] = useState(0)
  const savedScenario = convId ? scenarioChoice : undefined // 新建态没有会话详情，选择只来自本地草稿
  const [scenario, setScenario] = useState<string | null>(savedScenario ?? null) // null = 未选，服务端落定缺省场景
  // 新会话的选择只随首条消息发出。已有会话读自己的详情；切换后可能有多份保存同时在途，
  // 不能用最后一次请求的 isPending 判断当前会话的选择和锁定状态。
  const [draftChoice, setDraftChoice] = useState<AssistantChoice>(DEFAULT_ASSISTANT_CHOICE)
  const [savingChoices, setSavingChoices] = useState<{ convId: string; choice: AssistantChoice }[]>([])
  const savingChoice = savingChoices.find((save) => save.convId === convId)?.choice
  const choice = convId ? savingChoice ?? assistantChoice ?? draftChoice : draftChoice
  const saveChoice = useSetAssistantModel()
  // 光标前正在输入的点名（没有就是 null）
  const caretMention = () => (textarea.current ? mentionTrigger(brief, textarea.current.selectionStart ?? brief.length) : null)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const convIdRef = useRef(convId)
  convIdRef.current = convId
  // 本输入框刚发起的对话：首条消息建出对话后 convId 随之变化，那是同一份草稿的延续，场景选择保留。
  const startedConvRef = useRef<string | null>(null)

  // 消息发布之前仅是本地草稿。离开会话不能让旧草稿在后台发出。
  useEffect(() => () => {
    generation.current++
    if (timer.current !== null) window.clearTimeout(timer.current)
    timer.current = null
  }, [convId, disabled])
  useEffect(() => {
    setSending(false)
    setUploadingCount(0)
    if (disabled) setPending(false)
  }, [disabled])
  useEffect(() => {
    setMode('assistant')
    setReceipt('')
    setBrief('')
    setMentions([])
    setReplyTo(undefined)
    setPending(false)
    closePicker()
    setRefPicker(false)
    setRefs([])
    setAttachments([])
    setSending(false)
    setUploadingCount(0)
    setBusyMsg('')
  }, [convId])
  // 切换时在绘制前重置选择。本输入框刚发起的会话在详情到达前沿用首条消息的选择。
  useLayoutEffect(() => {
    if (convId !== startedConvRef.current) setScenario(savedScenario ?? null)
  }, [convId, savedScenario])
  useLayoutEffect(() => {
    if (convId !== startedConvRef.current) setDraftChoice(DEFAULT_ASSISTANT_CHOICE)
    startedConvRef.current = null
  }, [convId])

  const removeAttachment = (path: string) =>
    setAttachments((prev) => prev.filter((a) => a.path !== path))

  // 选择即上传：逐文件落位（成功追加芯片，失败就地报错不中断其余文件）。
  // 上传途中切了会话的迟到引用直接丢弃——落进了旧会话的暂存区，追加到
  // 新会话的芯片只会制造下一次发送的非法引用。
  const onFilesPicked = async (files: FileList | null) => {
    if (!files || files.length === 0) return
    setBusyMsg('')
    const epoch = generation.current
    setUploadingCount((n) => n + files.length)
    for (const f of Array.from(files)) {
      if (generation.current !== epoch) return
      try {
        const ref = await uploadAttachment(f, convId)
        if (generation.current === epoch) setAttachments((prev) => [...prev, ref])
      } catch (e) {
        if (generation.current === epoch) setBusyMsg(errorText(e, '上传失败'))
      } finally {
        if (generation.current === epoch) setUploadingCount((n) => n - 1)
      }
    }
    if (generation.current === epoch && fileInputRef.current) fileInputRef.current.value = '' // 允许重选同一文件
  }

  const locked = disabled || sending || pending
  const discussion = mode === 'discussion'
  const chooseMode = (next: Mode) => {
    setMode(next)
    setReceipt('')
    closePicker()
    setRefPicker(false)
    setMentions([])
    setReplyTo(undefined)
    setBusyMsg('')
  }
  // 点名是投递地址，不改消息的用途：点到工作成员，谁来回应、怎么处理由服务层按用途定（问助手、
  // 公开讨论是它公开回应；任务 / 自动识别走正式的入口）。问助手与任务这两种用途下点助手就是问
  // 助手，不必再挂芯片；公开讨论里助手不是缺省的回答者，要挂。
  const mention = (code: string) => {
    if (locked || !members.some((m) => m.code === code)) return
    if (code === 'assistant' && !discussion) {
      setMode('assistant')
      setReceipt('')
      setBusyMsg('')
    } else {
      setMentions((current) => code === 'all' ? ['all'] : [...new Set([...current.filter((c) => c !== 'all'), code])])
    }
    // 正在输入的那处点名（「@」和其后已输入的字）是写给选择器的，不留在正文里，光标回到「@」原来在的
    // 地方。选择器开着时就是它对应的那一处；从成员抽屉直接提及时选择器没开，看光标前。没有就不动正文。
    const typed = trigger ?? caretMention()
    closePicker()
    if (typed) {
      setBrief((v) => v.slice(0, typed.start) + v.slice(typed.end))
      caretAfterMention.current = typed.start
    }
    textarea.current?.focus()
  }
  // 底部的「@」按钮：光标前已经在一处点名上，选择器就对着它；否则在光标处起一处——之后的筛选、选中与
  // 手敲「@」是同一条路。对不上任何成员的查询串不算，重新起一处。点了按钮焦点会落在按钮上，交回输入框。
  const openPicker = () => {
    const caret = textarea.current?.selectionStart ?? brief.length
    const typing = mentionTrigger(brief, caret)
    if (typing && selectable(typing.query).length > 0) {
      setActive(0)
      setTrigger(typing)
    } else {
      const started = insertMention(brief, caret)
      setBrief(started.text)
      caretAfterMention.current = started.caret
      setActive(0)
      setTrigger(started.trigger)
    }
    setRefPicker(false)
    textarea.current?.focus()
  }

  useEffect(() => {
    const onMention = (event: Event) => {
      const { code, conversationId } = (event as CustomEvent).detail
      if (conversationId === convId) mention(code)
    }
    const onReply = (event: Event) => {
      const { conversationId, seq } = (event as CustomEvent).detail
      if (locked || !convId || conversationId !== convId) return
      if (attachments.length || uploadingCount) {
        setBusyMsg('引用回复仅支持文字，请先移除附件')
        return
      }
      setMode('discussion')
      setReplyTo(seq)
      closePicker()
      textarea.current?.focus()
    }
    window.addEventListener('workgroup:mention', onMention)
    window.addEventListener('workgroup:reply', onReply)
    return () => {
      window.removeEventListener('workgroup:mention', onMention)
      window.removeEventListener('workgroup:reply', onReply)
    }
  })

  const toggleRef = (node: PickableNode) =>
    setRefs((current) =>
      current.some((r) => r.id === node.id)
        ? current.filter((r) => r.id !== node.id)
        : current.length >= MAX_REFS ? current : [...current, node])
  const closeRefPicker = () => {
    setRefPicker(false)
    refTrigger.current?.focus()
  }

  const canSend = !locked && !trigger && !refPicker && !uploadingCount && (!!brief.trim() || attachments.length > 0)
  const publish = async () => {
    if (timer.current === null || convIdRef.current !== convId) return
    window.clearTimeout(timer.current)
    timer.current = null
    setPending(false)
    const epoch = generation.current
    setSending(true)
    const beforeSeq = useConversationStore.getState().lastSeq
    const selected = scenarioControl?.mode === 'pick' ? scenario ?? undefined : undefined
    const refIds = refs.map((r) => r.id)
    try {
      if (convId) {
        if (discussion) {
          const msg = await postDiscussion(convId, brief, mentions, replyTo, refIds)
          if (generation.current !== epoch) return
          useConversationStore.getState().ingest(msg)
          setReceipt('讨论已发布')
        } else {
          await followUp(convId, brief, attachments, selected, mode === 'assistant', refIds, mentions)
          if (generation.current !== epoch) return
          const state = useConversationStore.getState()
          setReceipt('消息已保存')
          if (!state.messages.some(m => m.seq > beforeSeq && m.role === 'assistant' && m.metadata?.kind !== 'announcement') && !state.liveOrder.length) beginAwaitingReply(convId)
        }
        onAppended(beforeSeq)
      } else {
        const { conversation_id } = await startConversation(brief, attachments, selected, mode === 'assistant', isDefaultChoice(choice) ? undefined : choice)
        if (generation.current !== epoch) return
        startedConvRef.current = conversation_id
        beginAwaitingReply(conversation_id)
        onStarted(conversation_id)
      }
      setBrief('')
      setAttachments([])
      setMentions([])
      setReplyTo(undefined)
      setRefs([])
      if (mode === 'auto') setMode('assistant')
    } catch (e) {
      if (generation.current === epoch) setBusyMsg(e instanceof ApiError && e.detail ? `发送失败：${e.detail}` : '发送失败')
    } finally {
      if (generation.current === epoch) setSending(false)
    }
  }
  // 给助手换模型：输入框当场换成新的，随后记到会话上（不随某条消息走：别的窗口里发来的提问也照它）。
  // 记不上就退回原来的并说明原因——选不了的原因服务端写得清楚（模型已停用、没有密钥……）。
  // 会话还没建立时没什么可记的，随首条消息发出。
  const changeAssistant = async (next: AssistantChoice) => {
    if (!convId) {
      setDraftChoice(next)
      return
    }
    const save = { convId, choice: next }
    setSavingChoices((current) => [...current, save])
    try {
      await saveChoice.mutateAsync(save)
    } catch (err) {
      if (convIdRef.current === convId) toast.error(errorText(err, '给助手换模型没成功'))
    } finally {
      setSavingChoices((current) => current.filter((item) => item !== save))
    }
  }
  const send = () => {
    if (!canSend || timer.current !== null) return
    setBusyMsg('')
    setReceipt('')
    setSeconds(UNDO_MS / 1000)
    setPending(true)
    textarea.current?.focus()
    timer.current = window.setTimeout(() => void publish(), UNDO_MS)
  }
  const undo = () => {
    if (timer.current === null) return
    window.clearTimeout(timer.current)
    timer.current = null
    setPending(false)
    textarea.current?.focus()
  }

  // 选择器开着的这几步只属于它：上下键换人、Enter 选中。此时 Enter 不是发送——点名选到一半就把消息发出去，
  // 多半不是本意。
  const options = trigger ? selectable(trigger.query) : []
  const highlighted = Math.min(active, options.length - 1)
  const activeCode = options[highlighted]?.code
  const activeId = activeCode ? `${pickerId}-${activeCode}` : undefined
  useLayoutEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: 'nearest' })
  }, [activeId])
  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    // 输入法组字中的 Enter 是选词上屏，不是发送（Safari 在组字结束后补发的那次按键 keyCode 为 229）
    if (e.nativeEvent.isComposing || e.keyCode === 229) return
    if (e.key === 'Escape') { closePicker(); setRefPicker(false); undo(); return }
    if (options.length > 0 && (e.key === 'ArrowDown' || e.key === 'ArrowUp' || (e.key === 'Enter' && !e.shiftKey))) {
      e.preventDefault()
      if (e.key === 'Enter') mention(options[highlighted].code)
      else setActive((highlighted + (e.key === 'ArrowDown' ? 1 : options.length - 1)) % options.length)
      return
    }
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      void send()
    }
  }

  const effectivePlaceholder = placeholder ?? (convId
    ? '继续提问 / 追加指令…'
    : '输入任务目标…')

  // 这条消息会走到哪：按用途与点名说清，点名改变了处理方式的地方都要看得见。
  const working = mentions.filter((c) => c !== 'assistant' && c !== 'all')
  const broadcast = mentions.includes('all')
  const memberNames = working.map((c) => members.find((m) => m.code === c)?.name ?? c).join('、')
  let hint = ''
  if (discussion) {
    hint = mentions.length
      ? '公开记录，不改变任务。@ 到的成员会公开回应。'
      : '公开记录，不改变任务。@ 成员即请它回应；不 @ 就由助手回答。'
  } else if (mode === 'assistant') {
    hint = broadcast ? '向全体提问：由助手汇总回答，不逐个打扰工作成员。'
      : working.length ? `向${memberNames}提问，它会公开回应；只看图面与记录，不执行操作。`
      : '向助手提问，不会改变任务。'
  } else if (broadcast) {
    hint = '通知全体：要执行的作为对团队的要求，提问的由助手汇总回答。'
  } else if (working.length === 1 && working[0] === 'executor') {
    hint = '点到执行者：要执行的消息作为指令直接指派给它，提问的由它回应。'
  } else if (working.length === 1 && working[0] === 'monitor') {
    hint = '只点到监察者：要执行的消息是请它复核当前的工作，提问的由它回应。'
  } else if (working.length) {
    hint = `系统识别意图：要执行的按点名进入正式入口（${memberNames}），提问的由被点到的成员回应。`
  } else {
    hint = '系统将识别意图，可能创建、追加或续接任务。'
  }
  if (working.length && attachments.length) hint += ' 工作成员的回应读不到附件。'
  // 回复一条还在等回应的求答：这是在作答，等回应的那个成员自己会读到
  const answeringAsk = reply?.metadata?.ask?.state === 'waiting'

  return (
    <div className="flex flex-shrink-0 flex-col gap-3 border-t border-border bg-surface px-5 py-4">
      {/* 输入区域：1px 边框（与全站 INPUT_CLASS/弹层同一权重，border-2 是体系外的异类），
          focus 走 accent 描边；错误态整体转红。 */}
      <div
        className={cn(
          'relative rounded-xl border bg-background transition-[border-color,box-shadow] duration-(--duration-fast)',
          'focus-within:border-accent focus-within:focus-ring',
          busyMsg ? 'border-status-error' : 'border-border'
        )}
      >
        {busyMsg && <p role="alert" className="px-3 pt-2 text-xs text-status-error">{busyMsg}</p>}
        {pending && (
          <div role="status" className="flex flex-wrap items-center gap-3 border-b border-border px-3 py-2 text-xs text-text-secondary">
            <span>{seconds} 秒后发送，切换会话将取消</span>
            <button type="button" className="text-accent" onClick={undo}>撤销发送</button>
            <button type="button" className="ml-auto text-accent" onClick={() => void publish()}>立即发送</button>
          </div>
        )}
        {replyTo && (
          <div className="flex items-center gap-2 border-b border-border px-3 py-2 text-xs text-text-secondary">
            <span className="truncate">
              {answeringAsk ? '回答求答：' : '回复：'}
              {reply && (reply.metadata?.kind === 'finding' || reply.metadata?.kind === 'reasoning') && `${messageCategory(reply)} · `}
              {reply ? messagePreview(reply) || '无正文' : '原消息不可用'}
            </span>
            {answeringAsk && <span className="flex-shrink-0 text-accent">发出去，等回应的成员就会读到</span>}
            <button type="button" disabled={locked} aria-label="取消引用" onClick={() => setReplyTo(undefined)}><X size={14} /></button>
          </div>
        )}
        {mentions.length > 0 && <div className="flex flex-wrap gap-1 px-3 pt-2">
          {mentions.map(code => <button type="button" key={code} disabled={locked} className="inline-flex items-center gap-1 rounded-md bg-accent-soft px-2 py-1 text-xs text-accent" onClick={() => setMentions(mentions.filter(c => c !== code))}>
            @{members.find(m => m.code === code)?.name ?? code}<X size={12} />
          </button>)}
        </div>}
        {refs.length > 0 && <div className="flex flex-wrap gap-1.5 px-3 pt-2">
          {refs.map((ref) => (
            <span
              key={ref.id}
              className="inline-flex max-w-[280px] items-center gap-1.5 rounded-md bg-surface-2 px-2 py-1 text-xs text-text-secondary"
              title={ref.title}
            >
              <span className="flex-shrink-0 text-accent">{workItemKindLabel(ref.kind)}</span>
              <span className="truncate">{ref.title}</span>
              <button type="button" disabled={locked} aria-label={`移除引用 ${ref.title}`} onClick={() => toggleRef(ref)} className="ml-0.5 flex-shrink-0 rounded text-text-tertiary hover:text-status-error">
                <X size={12} />
              </button>
            </span>
          ))}
        </div>}
        {attachments.length > 0 && (
          <div className="flex flex-wrap gap-1.5 border-b border-border px-3 py-2">
            {attachments.map((a) => (
              <span
                key={a.path}
                className="inline-flex max-w-[240px] items-center gap-1 rounded-md bg-surface-2 px-2 py-1 text-xs text-text-secondary"
                title={`${a.name}（${humanBytes(a.size)}）· ${a.path}`}
              >
                <FileText className="h-3 w-3 flex-shrink-0 text-text-tertiary" />
                <span className="truncate">{a.name}</span>
                <span className="flex-shrink-0 tabular-nums text-text-tertiary">{humanBytes(a.size)}</span>
                <button
                  type="button"
                  aria-label={`移除附件 ${a.name}`}
                  disabled={locked}
                  onClick={() => removeAttachment(a.path)}
                  className="ml-0.5 flex-shrink-0 rounded text-text-tertiary hover:text-status-error"
                >
                  <X className="h-3 w-3" />
                </button>
              </span>
            ))}
          </div>
        )}

        <textarea
          ref={textarea}
          disabled={disabled || sending}
          readOnly={pending}
          aria-label="消息输入"
          aria-controls={trigger ? pickerId : undefined}
          aria-activedescendant={activeId}
          value={brief}
          onChange={(e) => {
            setReceipt('')
            setBrief(e.target.value)
            // 光标前正在输入的点名带出选择器，之后打的字就是筛选；对不上任何成员时收起，删回去又会出来
            const next = mentionTrigger(e.target.value, e.target.selectionStart ?? e.target.value.length)
            setTrigger(next && selectable(next.query).length > 0 ? next : null)
            setActive(0)
          }}
          onKeyDown={onKeyDown}
          placeholder={placeholder ?? (discussion ? '输入公开讨论，@ 成员请它回应…' : mode === 'assistant' ? '向助手提问，不会改变任务…' : effectivePlaceholder)}
          className={cn(
            'w-full min-h-[72px] max-h-[240px] resize-y bg-transparent px-4 pt-3 pb-2',
            'text-sm max-sm:text-base leading-relaxed text-text placeholder:text-text-tertiary',
            'outline-none disabled:opacity-50 disabled:cursor-not-allowed'
          )}
        />

        {/* 选择器里每个成员带头像、名字与一句职责：@ 之前先知道 @ 的是谁。开着时上下键换人、Enter 选中。
            小屏上浮在输入区上方、不占输入区的高度：内嵌的一列比剩下的空间高，会把时间线挤没、输入框被吸顶的
            筛选栏盖住；sm 起内嵌在输入框下面，同样有高度上限（矮窗口里不重演这一幕）。 */}
        {trigger && (
          <div className="app-popover absolute inset-x-0 bottom-full mb-1 max-h-[50vh] overflow-y-auto rounded-xl border border-border bg-surface px-3 py-2 shadow-lg sm:static sm:mb-0 sm:max-h-[40vh] sm:rounded-none sm:border-0 sm:border-t sm:shadow-none">
            <div role="listbox" id={pickerId} aria-label="选择提及成员" className="grid gap-1 sm:grid-cols-2">
              {options.map(({ code, name, description }, index) => (
                <div
                  key={code}
                  role="option"
                  id={`${pickerId}-${code}`}
                  aria-selected={index === highlighted}
                  aria-label={`@${name}`}
                  title={description}
                  onClick={() => mention(code)}
                  onMouseEnter={() => setActive(index)}
                  className={cn(
                    'flex min-w-0 cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-surface-2',
                    index === highlighted && 'bg-surface-2',
                  )}
                >
                  {code === 'all' ? (
                    <span aria-hidden className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-surface-2 text-text-secondary"><Users size={16} /></span>
                  ) : (
                    <MemberAvatar code={code} />
                  )}
                  <span className="min-w-0">
                    <span className="block text-sm text-text">@{name}</span>
                    <span className="block truncate text-xs text-text-tertiary">{description}</span>
                  </span>
                </div>
              ))}
            </div>
            <button type="button" aria-label="关闭成员选择" className="mt-1 flex h-8 w-8 items-center justify-center rounded-md hover:bg-surface-2" onClick={closePicker}><X size={14} /></button>
          </div>
        )}
        {/* 引用工作项：列的是这个任务探索图上的节点，选中的随消息一起发出（问助手、公开讨论、任务指令都带） */}
        {refPicker && taskId && (
          <WorkItemPicker taskId={taskId} selected={refs.map((r) => r.id)} onToggle={toggleRef} onDone={closeRefPicker} />
        )}
        {(discussion || mode === 'auto' || mentions.length > 0) && <p className="px-3 pb-2 text-xs text-text-tertiary">{hint}</p>}
        {/* 底部操作栏：状态一行收口，优先级 错误 > 上传中 > 字数 > 快捷键提示。
            📎 附件按钮贴输入（业界 IM 惯例位置），点击即唤起文件选择。 */}
        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border px-3 py-2">
          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
            <Select size="sm" aria-label="消息用途" value={mode} disabled={locked} onChange={e => chooseMode(e.target.value as Mode)}>
              <option value="assistant">问助手</option>
              {convId && <option value="discussion" disabled={attachments.length > 0 || uploadingCount > 0}>公开讨论</option>}
              <option value="auto">任务 / 自动识别</option>
            </Select>
            <button type="button" aria-label="提及成员" aria-expanded={trigger !== null} disabled={locked} onClick={() => { trigger ? closePicker() : openPicker() }} className="rounded-md p-1 text-text-secondary hover:bg-surface-2"><AtSign size={16} /></button>
            {taskId && (
              <button
                type="button"
                ref={refTrigger}
                aria-label="引用工作项"
                aria-expanded={refPicker}
                disabled={locked}
                onClick={() => { closePicker(); setRefPicker(!refPicker) }}
                title="引用探索图上的工作项（动作、观察、结果），随消息一起发出，点一下能回到图上"
                className={cn(
                  'flex-shrink-0 rounded-md p-1 transition-colors hover:bg-surface-2 hover:text-text',
                  locked ? 'cursor-not-allowed text-text-disabled opacity-50' : 'text-text-secondary',
                )}
              >
                <GitBranch className="h-4 w-4" />
              </button>
            )}
            <input
              ref={fileInputRef}
              type="file"
              multiple
              aria-label="选择附件文件"
              className="hidden"
              onChange={(e) => void onFilesPicked(e.target.files)}
            />
            <button
              type="button"
              disabled={locked || discussion || attachments.length >= MAX_ATTACHMENTS}
              onClick={() => fileInputRef.current?.click()}
              aria-label="添加附件"
              title={
                attachments.length >= MAX_ATTACHMENTS
                  ? `单条消息最多 ${MAX_ATTACHMENTS} 个附件`
                  : '添加附件（随消息发给智能体，任务可直接读取）'
              }
              className={cn(
                'flex-shrink-0 rounded-md p-1 transition-colors hover:bg-surface-2 hover:text-text',
                locked || discussion || attachments.length >= MAX_ATTACHMENTS
                  ? 'cursor-not-allowed text-text-disabled opacity-50'
                  : 'text-text-secondary'
              )}
            >
              <Paperclip className="h-4 w-4" />
            </button>
            {scenarioControl?.mode === 'locked' ? (
              // 只读展示：值是任务建时的场景快照名，与场景库的现状无关（已删除的场景照显示快照名）。
              <Select
                size="sm"
                disabled
                aria-label="任务场景（已随任务固定）"
                title="场景在建任务时选定并快照到任务，不可更改"
                className="max-w-[9rem] flex-shrink-0"
                value="locked"
                onChange={() => {}}
              >
                <option value="locked">{scenarioControl.label || '无场景'}</option>
              </Select>
            ) : scenarioControl?.mode === 'pick' ? (
              <ScenarioSelect
                size="sm"
                value={scenario}
                onChange={setScenario}
                disabled={locked}
                aria-label="任务场景"
                className="max-w-[9rem] flex-shrink-0"
              />
            ) : null}
            <AssistantModelSelect value={choice} onChange={changeAssistant} disabled={locked} saving={!!savingChoice} />
            <div className="min-w-0 flex-1 truncate text-xs text-text-tertiary">
              {receipt && !brief && !attachments.length && !uploadingCount ? (
                <span role="status">{receipt}</span>
              ) : uploadingCount > 0 ? (
                <span className="inline-flex items-center gap-1">
                  <Loader2 className="h-3 w-3 animate-spin" aria-hidden /> 上传中…
                </span>
              ) : brief.length > 0 ? (
                <span className="tabular-nums">{brief.length} 字符</span>
              ) : (
                <span>
                  <kbd className="rounded bg-surface-2 px-1.5 py-0.5 font-mono text-xs">Enter</kbd> 发送 ·
                  <kbd className="ml-1.5 rounded bg-surface-2 px-1.5 py-0.5 font-mono text-xs">Shift+Enter</kbd> 换行
                </span>
              )}
            </div>
          </div>

          {/* 发送按钮 */}
          <Button disabled={disabled || !canSend} onClick={() => void send()}>
            {sending ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" />
                发送中
              </>
            ) : (
              <>
                <Send className="h-4 w-4" />
                发送
              </>
            )}
          </Button>
        </div>
      </div>
    </div>
  )
}
