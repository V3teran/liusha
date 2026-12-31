import { useMemo, useRef, useState, useId } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { errorText } from '@/api/client'
import {
  assignSkill,
  createSkill,
  deleteSkill,
  listDeletedSkills,
  restoreSkill,
  getSkill,
  patchSkill,
  resetSkill,
  type SkillPatch,
} from '@/api/config'
import type { SkillAgent, SkillDetail } from '@/api/types'
import { AgentAssignSection } from '@/components/AgentAssignSection'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { AutoTextarea } from '@/components/ui/AutoTextarea'
import { CHECKBOX_CLASS, INPUT_CLASS } from '@/components/ui/control'
import { ConfigDrawer, Field } from '@/features/config/ConfigDrawer'
import { ConfigListShell, ConfigRow } from '@/features/config/ConfigListShell'
import { DeletedBuiltins } from '@/features/config/DeletedBuiltins'
import { OverrideStatus } from '@/features/config/OverrideStatus'
import { useSkillsPagedList } from '@/features/config/useConfigQueries'
import { useDirtyDraft } from '@/hooks/useDirtyDraft'
import { LoadingState } from '@/components/ui/LoadingState'
import { toast } from '@/components/ui/toast'
import { confirmAction, confirmDiscard } from '@/components/ui/confirm'

// 技能页（/skills）。内置技能的出厂内容随版本更新（没改过的自动跟随新版）：可修改名称、描述、正文、启用，
// 可对比出厂与恢复出厂，可删除（升级不再补回，可在「已删除的内置」里恢复）；自建技能可增删改。同标识时
// 自建技能优先（内置版本被遮蔽）。

interface SkillDraft {
  code: string
  category: string
  name: string
  description: string
  body: string
  enabled: boolean
}

type ContentField = 'name' | 'description' | 'body' | 'enabled'

const EMPTY_DRAFT: SkillDraft = { code: '', category: '', name: '', description: '', body: '', enabled: true }

const draftOf = (d: SkillDetail): SkillDraft => ({
  code: d.skill.code,
  category: d.skill.category,
  name: d.skill.name,
  description: d.skill.description,
  body: d.skill.body,
  enabled: d.skill.enabled,
})

export function SkillsPage() {
  const list = useSkillsPagedList()
  const qc = useQueryClient()
  const deletedSkills = useQuery({ queryKey: ['skills', 'deleted'], queryFn: listDeletedSkills })
  const [confirmDelete, setConfirmDelete] = useState(false)
  const rows = list.rows

  const { draft, patch, open, close, rebase, baseline } = useDirtyDraft<SkillDraft>()
  const [detail, setDetail] = useState<SkillDetail | null>(null)
  const [isNew, setIsNew] = useState(false)
  const categoryListId = useId()
  const [saving, setSaving] = useState(false)
  const [resetting, setResetting] = useState<string | null>(null)
  const [assignAgents, setAssignAgents] = useState<SkillAgent[] | null>(null)
  const [assignSaving, setAssignSaving] = useState<string | null>(null)
  // 抽屉当前展示的技能：详情与装配请求都是异步的，迟到的结果不得覆盖后打开的另一个技能。
  const openCodeRef = useRef<string | null>(null)

  const applyDetail = (d: SkillDetail) => {
    setDetail(d)
    setAssignAgents(d.agents)
  }

  const openSkill = (code: string) => {
    openCodeRef.current = code
    setIsNew(false)
    getSkill(code)
      .then((d) => {
        if (openCodeRef.current !== code) return
        applyDetail(d)
        open(draftOf(d))
      })
      .catch((e: unknown) => toast.error(errorText(e, '加载失败')))
  }

  const openNew = () => {
    openCodeRef.current = null
    setDetail(null)
    setAssignAgents(null)
    setIsNew(true)
    open(EMPTY_DRAFT)
  }

  const closeDrawer = () => {
    openCodeRef.current = null
    setDetail(null)
    setIsNew(false)
    close()
  }

  const changes = useMemo<SkillPatch>(() => {
    if (!draft || !baseline) return {}
    const c: SkillPatch = {}
    if (draft.name !== baseline.name) c.name = draft.name
    if (draft.description !== baseline.description) c.description = draft.description
    if (draft.body !== baseline.body) c.body = draft.body
    if (draft.enabled !== baseline.enabled) c.enabled = draft.enabled
    return c
  }, [draft, baseline])
  const dirty = isNew || Object.keys(changes).length > 0

  const requestClose = async () => {
    const edited = isNew ? JSON.stringify(draft) !== JSON.stringify(EMPTY_DRAFT) : dirty
    if (edited && !(await confirmDiscard())) return
    closeDrawer()
  }

  const createInvalid =
    isNew && (!draft?.name.trim() || !draft?.category.trim() || !draft?.body.trim())

  const onSave = async () => {
    if (!draft) return
    setSaving(true)
    try {
      if (isNew) {
        await createSkill({
          name: draft.name.trim(),
          description: draft.description,
          category: draft.category.trim(),
          body: draft.body,
        })
      } else {
        await patchSkill(draft.code, changes)
      }
      closeDrawer()
      list.reload()
    } catch (e) {
      toast.error(errorText(e, '保存失败'))
    } finally {
      setSaving(false)
    }
  }

  const onDelete = async () => {
    if (!draft) return
    setSaving(true)
    try {
      await deleteSkill(draft.code)
      setConfirmDelete(false)
      closeDrawer()
      list.reload()
    } catch (e) {
      setConfirmDelete(false)
      toast.error(errorText(e, '删除失败'))
    } finally {
      setSaving(false)
    }
  }

  // 恢复出厂是即时的服务端操作；其它字段上未保存的编辑保留。
  const onReset = async (field?: ContentField) => {
    if (!draft || !baseline) return
    const ok = await confirmAction({
      title: field ? '恢复出厂' : '全部恢复出厂',
      message: `把${field ? '该项' : '全部字段'}恢复为出厂值？你的修改会被清除。`,
      confirmLabel: field ? '恢复出厂' : '全部恢复出厂',
    })
    if (!ok) return
    const code = draft.code
    setResetting(field ?? 'all')
    try {
      const fresh = await resetSkill(code, field)
      list.reload()
      // 请求在途时抽屉已关闭或切到别的技能：不重开旧对象、不碰当前草稿。
      if (openCodeRef.current !== code) return
      const newBaseline = draftOf(fresh)
      applyDetail(fresh)
      rebase(newBaseline, (cur) => {
        if (!field) return newBaseline
        const merged = { ...newBaseline }
        for (const k of ['name', 'description', 'body', 'enabled'] as ContentField[]) {
          if (k !== field && cur[k] !== baseline[k]) Object.assign(merged, { [k]: cur[k] })
        }
        return merged
      })
    } catch (e) {
      toast.error(errorText(e, '恢复失败'))
    } finally {
      setResetting(null)
    }
  }

  // 装配胶囊点击：乐观翻转 → assignSkill 回存（失败回滚并提示）。
  const toggleAssign = (agentCode: string, next: boolean) => {
    if (!draft) return
    const skillCode = draft.code
    const flip = (v: boolean) =>
      setAssignAgents((prev) => prev?.map((a) => (a.code === agentCode ? { ...a, involved: v } : a)) ?? prev)
    setAssignSaving(agentCode)
    flip(next)
    assignSkill(skillCode, agentCode, next)
      .catch(() => {
        if (openCodeRef.current === skillCode) flip(!next)
        toast.error('装配状态保存失败')
      })
      .finally(() => {
        if (openCodeRef.current === skillCode) setAssignSaving(null)
      })
  }

  const isBuiltin = !!detail?.skill.is_builtin
  const status = (field: ContentField, long = false) =>
    detail && (
      <OverrideStatus
        state={detail.overrides[field]}
        current={detail.skill[field]}
        long={long}
        busy={resetting === field}
        format={field === 'enabled' ? (v) => (v ? '启用' : '停用') : undefined}
        onReset={() => void onReset(field)}
      />
    )
  const customizedCount = detail ? Object.keys(detail.overrides).length : 0

  return (
    <>
      <ConfigListShell
        onRetry={list.reload}
        title="技能"
        loading={list.loading}
        error={list.error}
        empty={rows.length === 0}
        noun="技能"
        emptyHint="点击「新建」添加自定义技能。"
        search={{ value: list.query, onChange: list.setQuery, onSubmit: list.search, onRefresh: list.refresh, placeholder: '搜索名称、标识、描述…' }}
        server={{
          page: list.page,
          totalPages: list.totalPages,
          count: list.total,
          onPage: list.setPage,
          size: list.size,
          onSize: list.setSize,
        }}
        onNew={openNew}
        headerExtra={
          <DeletedBuiltins
            noun="技能"
            items={deletedSkills.data ?? []}
            onRestore={async (code) => {
              await restoreSkill(code)
              await qc.invalidateQueries({ queryKey: ['skills'] })
            }}
          />
        }
      >
        {rows.map((sk) => (
          <ConfigRow
            key={sk.code}
            name={sk.name}
            description={sk.description}
            onClick={() => openSkill(sk.code)}
            right={
              <div className="flex items-center gap-2 text-xs text-text-tertiary">
                <span>{sk.category}</span>
                <span>{sk.is_builtin ? '内置' : '自建'}</span>
                {sk.customized.length > 0 && <span>已自定义</span>}
                {sk.shadows_builtin && <span>遮蔽同名内置</span>}
                {!sk.enabled && <span className="text-text-secondary">已停用</span>}
              </div>
            }
          />
        ))}
      </ConfigListShell>

      <ConfigDrawer
        open={!!draft}
        title={isNew ? '新建技能' : draft?.name || '技能'}
        onOpenChange={(o) => !o && requestClose()}
        onSave={() => void onSave()}
        onDelete={isNew ? undefined : () => setConfirmDelete(true)}
        saving={saving}
        saveDisabled={saving || !!createInvalid || !dirty || resetting !== null}
        tabs={
          draft
            ? [
                {
                  value: 'info',
                  label: '基本信息',
                  content: (
                    <>
                      {detail?.shadows_builtin && (
                        <p className="text-xs text-status-warning">
                          这个自建技能与同名内置技能冲突，内置版本被遮蔽、不生效。
                        </p>
                      )}
                      <Field label="名称" aside={status('name')}>
                        <input required={isNew} className={INPUT_CLASS} value={draft.name} onChange={(e) => patch({ name: e.target.value })} />
                      </Field>
                      <Field label="分类">
                        <input
                          className={INPUT_CLASS}
                          value={draft.category}
                          disabled={!isNew}
                          required={isNew}
                          list={categoryListId}
                          onChange={(e) => patch({ category: e.target.value })}
                        />
                      </Field>
                      <datalist id={categoryListId}>
                        <option value="vuln">漏洞知识</option>
                        <option value="tool">工具使用知识</option>
                      </datalist>
                      <Field label="描述" aside={status('description', true)}>
                        <AutoTextarea
                          className="min-h-[4rem]"
                          value={draft.description}
                          onChange={(e) => patch({ description: e.target.value })}
                        />
                      </Field>
                      {!isNew && (
                        <Field label="启用" aside={status('enabled')}>
                          <span className="flex items-center gap-2 text-sm text-text">
                            <input
                              type="checkbox"
                              checked={draft.enabled}
                              onChange={(e) => patch({ enabled: e.target.checked })}
                              className={CHECKBOX_CLASS}
                            />
                            {draft.enabled ? '已启用' : '已停用'}
                          </span>
                        </Field>
                      )}
                      {isNew && draft.name.trim() && draft.category.trim() && !draft.body.trim() && (
                        <p role="status" className="text-xs text-text-secondary">请在「知识内容」中填写技能文档。</p>
                      )}
                      {customizedCount > 0 && (
                        <div className="flex items-center justify-between rounded-md border border-border px-3 py-2 text-xs text-text-secondary">
                          <span>已自定义 {customizedCount} 项</span>
                          <button
                            type="button"
                            disabled={resetting !== null}
                            className="underline-offset-2 hover:text-accent hover:underline disabled:opacity-50"
                            onClick={() => void onReset()}
                          >
                            全部恢复出厂
                          </button>
                        </div>
                      )}
                      {!isNew &&
                        (assignAgents === null ? (
                          <LoadingState label="装配状态加载中…" className="justify-start px-0 py-2" />
                        ) : (
                          <AgentAssignSection agents={assignAgents} savingCode={assignSaving} onToggle={toggleAssign} />
                        ))}
                    </>
                  ),
                },
                {
                  value: 'content',
                  label: '知识内容',
                  content: (
                    <div className="flex flex-col gap-2">
                      {status('body', true)}
                      <Field label="技能文档（Markdown）">
                        <AutoTextarea
                          required={isNew}
                          className="min-h-[24rem] font-mono"
                          value={draft.body}
                          onChange={(e) => patch({ body: e.target.value })}
                        />
                      </Field>
                    </div>
                  ),
                },
              ]
            : []
        }
      />
      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title="删除技能"
        message={
          isBuiltin
            ? `删除内置技能「${draft?.name ?? ''}」？各智能体对它的装配会一并移除；升级不会再补回它，可在「已删除的内置」里恢复成出厂内容（你的修改不保留）。`
            : `删除技能「${draft?.name ?? ''}」？不可恢复，各智能体对它的装配也会一并移除。`
        }
        danger
        confirmLabel="确认删除"
        onConfirm={() => void onDelete()}
      />
    </>
  )
}
