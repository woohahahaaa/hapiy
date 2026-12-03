// AgentThread 的独立预览页：assistant-ui 的线程/输入框、空会话居中态、
// 以及发送后 700ms 的本地假回复。用来确认视觉与交互，不连后端。
import { StrictMode, useState } from 'react'
import { createRoot } from 'react-dom/client'

import '@/index.css'
import '@/i18n/i18n'
import { AgentThread } from '@/components/wooh/AgentThread'
import { AgentModelPicker } from '@/components/wooh/AgentModelPicker'
import type { ChatMessageRecord } from '@/lib/dashboard-api'

function record(
  id: string,
  role: 'user' | 'assistant',
  content: string,
  createdAt: string,
  providerName = '',
  steps = '',
): ChatMessageRecord {
  return {
    id,
    threadId: 'preview',
    role,
    content,
    model: 'gpt-5',
    providerId: providerName ? 'p1' : '',
    providerName,
    error: '',
    steps,
    createdAt,
  }
}

const previewSteps = JSON.stringify([
  {
    id: 's1',
    name: 'query_logs',
    title: '按模型、供应商、令牌、状态',
    detail: 'from=2026-10-21T12:00status=failed',
    status: 'ok',
    duration_ms: 412,
    arguments: '{"status":"failed","from":"2026-10-21T12:00:00Z"}',
    result: '{"ok":true,"total":7,"rows":[{"provider":"Backup-GPT","status":false}]}',
  },
  {
    id: 's2',
    name: 'ui_set_provider_status',
    title: '启用或停用供应商（渠道级开关）',
    detail: 'name=Backup-GPT status=true',
    status: 'ok',
    duration_ms: 1840,
    arguments: '{"name":"Backup-GPT","status":true}',
    result: '{"ok":true,"provider":{"name":"Backup-GPT","status":true}}',
  },
])

const seed: readonly ChatMessageRecord[] = [
  record('m1', 'assistant', '早上好。想看哪段时间的数据？', '2026-10-22T08:56:00Z', 'hapiy'),
  record('m2', 'user', '昨天下午的调用，顺便看看有没有失败率偏高的渠道。', '2026-10-22T09:01:00Z'),
  record(
    'm3',
    'assistant',
    '昨天 12:00–18:00 共 **1,284** 次请求，失败 7 次（0.54%）。失败集中在 `Backup-GPT` 这个渠道，其余正常。\n\n| 渠道 | 失败 |\n| --- | --- |\n| Backup-GPT | 7 |\n| 其他 | 0 |',
    '2026-10-22T09:02:00Z',
    'hapiy',
    previewSteps,
  ),
]

function wait(ms: number) {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

function Demo({ dark, empty }: { dark: boolean; empty: boolean }) {
  const [key] = useState(0)
  return (
    <div className={dark ? 'dark' : undefined}>
      <div className="flex h-[700px] flex-col gap-2 rounded-2xl border border-border bg-background p-3">
        <div className="px-1 text-xs text-muted-foreground">
          {dark ? '深色' : '浅色'} · {empty ? '空会话（输入框居中）' : '有历史消息'}
        </div>
        <div className="min-h-0 flex-1">
          <AgentThread
            key={`${key}-${empty}`}
            title="Agent"
            controls={
              <AgentModelPicker
                models={[
                  {
                    model: 'DeepSeek',
                    providers: [
                      {
                        id: 'p1', name: 'opencode go', autoDisabled: false, workflowEnabled: true, status: true,
                        providerDisabled: false, disabledBaseURLs: 0, totalBaseURLs: 1, disabledKeys: 3, totalKeys: 4,
                      },
                      {
                        id: 'p2', name: 'Backup-GPT', autoDisabled: true, workflowEnabled: true, status: true,
                        providerDisabled: false, disabledBaseURLs: 0, totalBaseURLs: 1, disabledKeys: 4, totalKeys: 4,
                      },
                    ],
                  },
                  {
                    model: 'gpt-5',
                    providers: [
                      {
                        id: 'p3', name: 'OpenAI', autoDisabled: false, workflowEnabled: true, status: true,
                        providerDisabled: false, disabledBaseURLs: 0, totalBaseURLs: 1, disabledKeys: 0, totalKeys: 1,
                      },
                    ],
                  },
                ]}
                model="DeepSeek"
                onChange={() => {}}
              />
            }
            initialMessages={empty ? [] : seed}
            onSend={async (text) => {
              await wait(700)
              return `收到：${text}\n\n这是预览页的假回复；真实回复由 /v1/chat/completions 返回。`
            }}
          />
        </div>
      </div>
    </div>
  )
}

function PreviewApp() {
  return (
    <div className="min-h-screen bg-neutral-100 p-6 text-foreground dark:bg-neutral-950">
      <div className="mx-auto max-w-6xl">
        <h1 className="mb-1 text-lg font-semibold">AgentThread · assistant-ui</h1>
        <p className="mb-5 text-xs text-muted-foreground">
          左上：空会话；右上：有历史；下方：同一组件的浅色渲染。可以真的输入发送，700ms 后出假回复。
        </p>
        <div className="grid gap-5 lg:grid-cols-3">
          <Demo dark empty />
          <Demo dark empty={false} />
          <Demo dark={false} empty={false} />
        </div>
      </div>
    </div>
  )
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <PreviewApp />
  </StrictMode>,
)
