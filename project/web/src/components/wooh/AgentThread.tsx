import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import remarkGfm from 'remark-gfm'
import {
  AssistantRuntimeProvider,
  AuiIf,
  ComposerPrimitive,
  MessagePrimitive,
  ThreadPrimitive,
  useAuiState,
  useLocalRuntime,
} from '@assistant-ui/react'
import { MarkdownTextPrimitive } from '@assistant-ui/react-markdown'
import type { Components } from 'react-markdown'
import type { ChatModelAdapter, ThreadMessage, ThreadMessageLike } from '@assistant-ui/react'
import { AgentAvatar } from '@/components/wooh/AgentAvatar'
import { AppIcon } from '@/components/wooh/AppIcon'
import { Button } from '@/components/ui/button'
import { toast } from '@/components/ui/toast'
import { cn } from '@/lib/utils'
import { parseChatSteps, upsertChatStep } from '@/lib/dashboard-api'
import type { ChatMessageRecord, ChatStep } from '@/lib/dashboard-api'

// Brand word in the greeting uses the logo face, everything else stays in the UI font.
const brandWord = 'hapiy'

function GreetingTitle({ text }: { text: string }) {
  return (
    <>
      {text.split(/(hapiy)/i).map((part, index) =>
        part.toLowerCase() === brandWord ? (
          <span key={index} className="font-hapiy-logo text-[1.35em] font-normal">
            {part}
          </span>
        ) : (
          <Fragment key={index}>{part}</Fragment>
        ),
      )}
    </>
  )
}

// Assistant prose follows OpenChamber's reading scale: 14px body one step under
// the full text colour, ~10px between blocks, headings the same size as body
// text but in full colour, quiet inline-code chips and unframed tables.
const markdownClass =
  'text-sm leading-relaxed text-foreground/90 [&_p]:my-2.5 [&_p:first-child]:mt-0 [&_p:last-child]:mb-0 ' +
  '[&_ul]:my-2.5 [&_ul]:list-disc [&_ul]:ps-6 [&_ol]:my-2.5 [&_ol]:list-decimal [&_ol]:ps-6 ' +
  '[&_li]:my-0.5 ' +
  '[&_h1]:mt-5 [&_h1]:mb-2 [&_h1]:text-xl [&_h2]:mt-5 [&_h2]:mb-2 [&_h2]:text-lg ' +
  '[&_h3]:mt-5 [&_h3]:mb-2 [&_h3]:text-base [&_h4]:mt-5 [&_h4]:mb-2 [&_h4]:text-sm ' +
  '[&_h5]:mt-5 [&_h5]:mb-2 [&_h5]:text-sm [&_h6]:mt-5 [&_h6]:mb-2 [&_h6]:text-sm ' +
  '[&_h1]:font-semibold [&_h1]:leading-[1.3] [&_h1]:text-foreground ' +
  '[&_h2]:font-semibold [&_h2]:leading-[1.3] [&_h2]:text-foreground ' +
  '[&_h3]:font-semibold [&_h3]:leading-[1.3] [&_h3]:text-foreground ' +
  '[&_h4]:font-semibold [&_h4]:leading-[1.3] [&_h4]:text-foreground ' +
  '[&_h5]:font-semibold [&_h5]:leading-[1.3] [&_h5]:text-foreground ' +
  '[&_h6]:font-semibold [&_h6]:leading-[1.3] [&_h6]:text-foreground ' +
  '[&_pre]:my-2.5 [&_pre]:overflow-x-auto [&_pre]:rounded-lg [&_pre]:border [&_pre]:border-border ' +
  '[&_pre]:bg-muted/40 [&_pre]:p-3 ' +
  '[&_code]:rounded-md [&_code]:bg-muted [&_code]:px-1.5 [&_code]:py-0.5 [&_code]:font-mono [&_code]:text-xs ' +
  '[&_pre_code]:bg-transparent [&_pre_code]:p-0 ' +
  '[&_a]:text-primary [&_a]:no-underline [&_a]:underline-offset-2 [&_a:hover]:underline ' +
  '[&_blockquote]:my-2.5 [&_blockquote]:border-s-2 [&_blockquote]:ps-3 [&_blockquote]:text-muted-foreground ' +
  '[&_hr]:my-3.5 [&_hr]:border-border ' +
  '[&_table]:w-full [&_table]:border-collapse ' +
  '[&_th]:border-b [&_th]:border-border/60 [&_th]:px-4 [&_th]:py-2.5 [&_th]:text-left [&_th]:align-middle ' +
  '[&_th]:font-medium [&_th]:text-foreground ' +
  '[&_td]:border-b [&_td]:border-border/60 [&_td]:px-4 [&_td]:py-2.5 [&_td]:align-middle ' +
  '[&_tbody_tr:last-child_td]:border-b-0'

// markdownComponents wraps wide tables in a scroll container so a gateway
// listing cannot stretch the chat column. OpenChamber leaves tables unframed:
// only the header and row rules separate cells.
const markdownComponents: Components = {
  table: ({ node: _node, ...props }) => (
    <div className="my-2.5 w-full overflow-x-auto">
      <table {...props} />
    </div>
  ),
}

// AssistantText renders markdown once tokens arrive and OpenChamber's working
// row while the reply is still empty (our backend answers in one shot, so the
// message exists but stays blank until the request finishes).
function AssistantText() {
  const text = useAuiState((s) => (s.part?.type === 'text' ? s.part.text : ''))
  if (!text) return <WorkingRow />
  return (
    <MarkdownTextPrimitive
      remarkPlugins={[remarkGfm]}
      className={markdownClass}
      components={markdownComponents}
    />
  )
}

// WorkingRow is the empty-reply placeholder in the shape of a tool row: a
// spinning loader and a quiet label, meta type, muted — the same row the
// console's steps take once a turn reports them.
function WorkingRow() {
  const { t } = useTranslation('agentPanel')
  return (
    <div
      role="status"
      aria-live="polite"
      className="flex items-center gap-2 text-[0.78125rem] leading-5 text-muted-foreground"
    >
      <AppIcon name="progress_activity" size={14} className="shrink-0 [&_svg]:animate-spin" />
      <span>{t('working')}</span>
    </div>
  )
}

// formatStepDuration writes a step's elapsed time the way its row shows it: one
// decimal for the seconds a lookup takes, m/s once a console write drags.
function formatStepDuration(ms: number): string {
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  return `${Math.floor(ms / 60_000)}m${Math.round((ms % 60_000) / 1000)}s`
}

// stepIcon picks a row's icon from what the tool touches. A tool this build
// does not know keeps the neutral sparkle.
function stepIcon(name: string): string {
  if (name === 'thinking') return 'auto_fix_high'
  if (name.endsWith('_dialog')) return 'open_in_new'
  if (name.startsWith('ui_')) return 'edit'
  if (name === 'web_search') return 'search'
  if (name.includes('log')) return 'description'
  if (name.includes('usage')) return 'monitoring'
  if (name.includes('topology') || name.includes('workflow')) return 'call_split'
  if (name.includes('disabled')) return 'caution'
  if (name.includes('agent')) return 'robot'
  if (name.includes('provider')) return 'dns'
  if (name.includes('model')) return 'layers'
  return 'auto_fix_high'
}

// StepRow is one tool call of a turn, in OpenChamber's shape: icon, label,
// duration and a one-line digest, with the arguments and output behind a
// click — a console agent's steps are worth auditing.
function StepRow({ step }: { readonly step: ChatStep }) {
  const { t } = useTranslation('agentPanel')
  const [open, setOpen] = useState(false)
  const running = step.status === 'running'
  const hasDetail = step.arguments !== '' || step.result !== ''
  return (
    <div className="flex min-w-0 flex-col">
      <button
        type="button"
        onClick={() => {
          if (hasDetail) setOpen((value) => !value)
        }}
        aria-expanded={hasDetail ? open : undefined}
        className={cn(
          'group/step flex w-full min-w-0 items-start gap-2 rounded-md px-1 py-1 text-left text-[0.78125rem] leading-5',
          hasDetail && 'hover:bg-muted/50',
        )}
      >
        <AppIcon
          name={stepIcon(step.name)}
          size={14}
          className={cn('shrink-0 text-muted-foreground', running && '[&_svg]:animate-spin')}
        />
        <span
          className={cn(
            'shrink-0 font-medium',
            step.status === 'error' ? 'text-destructive' : 'text-foreground/90',
          )}
        >
          {t(`step.${step.name}`, { defaultValue: step.title || step.name })}
        </span>
        {!running && step.durationMs > 0 && (
          <span className="shrink-0 tabular-nums text-muted-foreground/70">
            {formatStepDuration(step.durationMs)}
          </span>
        )}
        {!open && step.detail !== '' && (
          <span
            className={cn(
              'min-w-0 text-muted-foreground',
              // A tool digest is a label, so it ellipsizes on one line. A
              // thinking row's text is prose: it wraps onto a second line
              // instead of disappearing off the end.
              step.name === 'thinking' ? 'line-clamp-2' : 'truncate',
            )}
          >
            {step.detail}
          </span>
        )}
        {hasDetail && (
          <AppIcon
            name={open ? 'expand_less' : 'expand_more'}
            size={14}
            className="ms-auto shrink-0 self-center text-muted-foreground opacity-0 transition-opacity group-hover/step:opacity-100"
          />
        )}
      </button>
      {open && hasDetail && (
        <div className="ms-6 mb-1 flex flex-col gap-2 rounded-md border border-border bg-muted/30 p-2">
          {step.arguments !== '' && (
            <div className="flex flex-col gap-1">
              <span className="text-[0.6875rem] text-muted-foreground">{t('stepArguments')}</span>
              <pre className="max-h-40 overflow-auto break-words whitespace-pre-wrap font-mono text-[0.6875rem] leading-5">
                {step.arguments}
              </pre>
            </div>
          )}
          {step.result !== '' && (
            <div className="flex flex-col gap-1">
              <span className="text-[0.6875rem] text-muted-foreground">
                {step.name === 'thinking' ? t('stepThinking') : t('stepResult')}
              </span>
              <pre
                className={cn(
                  'max-h-60 overflow-auto break-words whitespace-pre-wrap text-[0.6875rem] leading-5',
                  step.name !== 'thinking' && 'font-mono',
                )}
              >
                {step.result}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  )
}

// StepList draws a turn's tool calls in the order they ran. It takes the full
// column width: the message row is a flex item that sizes to content, so
// without it a long row would run past the transcript's edge.
function StepList({ steps }: { readonly steps: readonly ChatStep[] }) {
  return (
    <div className="mb-1 flex w-full min-w-0 flex-col">
      {steps.map((step) => (
        <StepRow key={step.id} step={step} />
      ))}
    </div>
  )
}

// messageSteps reads the trace carried on an assistant message: history seeds
// and live runs both put it in metadata.custom.
function messageSteps(message: ThreadMessage): readonly ChatStep[] {
  const value = message.metadata?.custom?.steps
  return Array.isArray(value) ? (value as readonly ChatStep[]) : []
}

// messageText flattens the text parts so the copy action works for both the
// user's own turns and the assistant's markdown reply.
function messageText(message: ThreadMessage): string {
  return message.content
    .filter((part) => part.type === 'text')
    .map((part) => (part.type === 'text' ? part.text : ''))
    .join('')
}

function MessageRow({
  role,
  message,
}: {
  readonly role: 'user' | 'assistant' | 'system'
  readonly message: ThreadMessage
}) {
  const { t } = useTranslation('agentPanel')
  const outgoing = role === 'user'
  const steps = messageSteps(message)

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(messageText(message))
      toast(t('copied'))
    } catch {
      toast(t('copyFailed'))
    }
  }

  return (
    <MessagePrimitive.Root
      className={cn(
        'group flex min-w-0 flex-col',
        outgoing ? 'items-end pt-4' : 'items-start pt-1 pb-2',
      )}
    >
      {!outgoing && steps.length > 0 && <StepList steps={steps} />}
      <div
        className={cn(
          'min-w-0',
          outgoing
            ? 'max-w-[85%] rounded-2xl bg-muted px-4 py-2.5 text-foreground'
            : 'w-full text-foreground',
        )}
      >
        <MessagePrimitive.Parts components={{ Text: AssistantText }} />
      </div>
      {/* OpenChamber keeps the actions in the flow: right-aligned under a
          prompt, left-aligned under an answer, quiet icons that fade in with
          the message instead of a menu button. */}
      <div
        role="group"
        aria-label={t('messageActions')}
        className={cn(
          'mb-1 flex w-full items-center gap-1.5',
          outgoing ? 'justify-end pt-2' : 'mt-2 justify-start',
        )}
      >
        <Button
          size="icon-xs"
          variant="ghost"
          onClick={() => void copy()}
          aria-label={t('copy')}
          className="pointer-events-none h-6 w-6 shrink-0 text-muted-foreground opacity-0 transition-opacity hover:bg-transparent hover:text-foreground focus-visible:pointer-events-auto focus-visible:bg-transparent focus-visible:text-foreground focus-visible:opacity-100 group-hover:pointer-events-auto group-hover:opacity-100 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100"
        >
          <AppIcon name="content_copy" size={13} />
        </Button>
      </div>
    </MessagePrimitive.Root>
  )
}

function Composer({
  toolbar,
  controls,
}: {
  readonly toolbar?: ReactNode
  readonly controls?: ReactNode
}) {
  const { t } = useTranslation('agentPanel')
  return (
    <ComposerPrimitive.Root
      className={
        // Two rows in one box: the input grows upward, while the tool row keeps
        // the mode switch, model/thinking chips and the send button in a fixed
        // line at the bottom.
        'flex w-full flex-col rounded-2xl border border-border bg-background p-2 shadow-sm'
      }
    >
      <ComposerPrimitive.Input
        placeholder={t('placeholder')}
        rows={1}
        className="min-h-10 w-full resize-none bg-transparent px-2 py-1.5 text-[15px] leading-6 outline-none placeholder:text-muted-foreground"
      />
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5">{toolbar}</div>
        <div className="flex shrink-0 items-center gap-1.5">
          {controls}
          <ComposerPrimitive.Send asChild>
            <Button size="icon-sm" className="shrink-0 rounded-full" aria-label={t('send')}>
              <AppIcon name="expand_less" size={16} strokeWidth={5} />
            </Button>
          </ComposerPrimitive.Send>
        </div>
      </div>
    </ComposerPrimitive.Root>
  )
}

function lastUserText(messages: readonly ThreadMessage[]): string {
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    const message = messages[index]
    if (message.role !== 'user') continue
    return message.content
      .filter((part) => part.type === 'text')
      .map((part) => (part.type === 'text' ? part.text : ''))
      .join('')
  }
  return ''
}

export type AgentThreadProps = {
  /** Used as the accessible name only; the header shows the avatar. */
  readonly title: string
  /** Composer controls on the right of the tool row (chat/execute switch). */
  readonly controls?: ReactNode
  readonly initialMessages: readonly ChatMessageRecord[]
  /** Sends the turn through the backend; resolves with the assistant text. */
  readonly onSend: (text: string, sinks?: AgentSendSinks) => Promise<string>
  /** Rendered on the left of the tool row on both composers (model/thinking chips). */
  readonly composerToolbar?: ReactNode
  readonly actions?: ReactNode
}

// AgentSendSinks are the live channels a turn reports through while it runs:
// onStep fires per tool call (twice per call: as it starts and as it returns).
export type AgentSendSinks = {
  readonly onStep?: (step: ChatStep) => void
}

// Empty-state prompts: the three intro questions answer "what is this, how
// does it compare, and how does it differ from connecting an agent directly".
const suggestions: readonly string[] = ['intro1', 'intro2', 'intro3']

// AgentThread is the ChatGPT-style transcript + composer, built on
// assistant-ui primitives. The backend stays the source of truth: history is
// passed in as initialMessages and each run is sent through onSend.
export function AgentThread({ title, controls, initialMessages, onSend, composerToolbar, actions }: AgentThreadProps) {
  const { t } = useTranslation('agentPanel')
  const sendRef = useRef(onSend)
  useEffect(() => {
    sendRef.current = onSend
  }, [onSend])

  const seeds = useMemo<readonly ThreadMessageLike[]>(
    () =>
      initialMessages.map((message) => {
        const steps = message.role === 'assistant' ? parseChatSteps(message.steps) : []
        return {
          id: message.id,
          role: message.role,
          content: [{ type: 'text', text: message.content }],
          createdAt: new Date(message.createdAt),
          ...(steps.length > 0 ? { metadata: { custom: { steps } } } : {}),
        }
      }),
    [initialMessages],
  )

  const chatModel = useMemo<ChatModelAdapter>(
    () => ({
      async *run({ messages, abortSignal }) {
        const text = lastUserText(messages)
        if (!text.trim()) return
        try {
          // Tool steps arrive while the request is still open, so the run
          // yields them as they land: the rows appear, then the same id comes
          // back with its duration. Waiting for the reply would show the whole
          // trace only at the end.
          let steps: readonly ChatStep[] = []
          let settled = false
          const pending = sendRef.current(text, {
            onStep: (step) => {
              steps = upsertChatStep(steps, step)
            },
          })
          // Mark the rejection handled here; the loop below awaits it later.
          pending.catch(() => {})
          void pending.then(
            () => {
              settled = true
            },
            () => {
              settled = true
            },
          )
          while (!settled) {
            if (abortSignal.aborted) return
            yield { content: [{ type: 'text', text: '' }], metadata: { custom: { steps } } }
            await new Promise((resolve) => setTimeout(resolve, 120))
          }
          const reply = await pending
          // Typewriter effect: the backend answers in one shot, so grow the
          // assistant message over a few hundred frames instead of dropping the
          // whole block in at once. Long replies use bigger steps so the total
          // reveal stays under ~4s.
          const chars = Array.from(reply)
          const revealStep = Math.max(1, Math.ceil(chars.length / 200))
          for (let end = revealStep; end < chars.length; end += revealStep) {
            if (abortSignal.aborted) return
            yield {
              content: [{ type: 'text', text: chars.slice(0, end).join('') }],
              metadata: { custom: { steps } },
            }
            await new Promise((resolve) => setTimeout(resolve, 18))
          }
          yield { content: [{ type: 'text', text: reply }], metadata: { custom: { steps } } }
        } catch (error) {
          const message = error instanceof Error ? error.message : String(error)
          yield {
            content: [{ type: 'text', text: `⚠ ${message}` }],
            status: { type: 'incomplete', reason: 'error' },
          }
        }
      },
    }),
    [],
  )

  const runtime = useLocalRuntime(chatModel, { initialMessages: seeds })

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <section
        className="flex h-full min-h-0 flex-col overflow-hidden rounded-xl border border-border bg-card text-card-foreground"
        aria-label={title}
      >
        <header className="flex items-center gap-3 border-b border-border px-4 py-3">
          <AgentAvatar size={36} className="shrink-0" />
          <div className="flex min-w-0 flex-1" />
          {actions && <div className="flex shrink-0 items-center gap-1">{actions}</div>}
        </header>

        <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
          <AuiIf condition={(state) => state.thread.isEmpty}>
            <div className="flex min-h-0 flex-1 flex-col">
              <div className="flex min-h-0 flex-1 overflow-y-auto px-4 py-4">
                <div className="m-auto w-full max-w-lg text-center">
                  <h2 className="text-[28px] leading-tight font-semibold tracking-tight text-balance">
                    <GreetingTitle text={t('greetingTitle')} />
                  </h2>
                  <p className="mt-3 text-sm leading-6 text-muted-foreground">
                    {t('greetingSubtitle')}
                  </p>
                  <div className="mt-4">
                    <div className="flex flex-wrap justify-center gap-2">
                      {suggestions.map((key) => (
                        <ThreadPrimitive.Suggestion
                          key={key}
                          prompt={t(key)}
                          send
                          className="max-w-full whitespace-normal rounded-lg border border-border bg-background px-3 py-2 text-center text-sm text-foreground transition-colors hover:bg-accent"
                        >
                          {t(key)}
                        </ThreadPrimitive.Suggestion>
                      ))}
                    </div>
                  </div>
                </div>
              </div>
              <div className="px-4 pb-3">
                <div className="mx-auto w-full max-w-2xl">
                  <Composer toolbar={composerToolbar} controls={controls} />
                </div>
              </div>
            </div>
          </AuiIf>

          <AuiIf condition={(state) => !state.thread.isEmpty}>
            <ThreadPrimitive.Viewport className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4 py-4">
              <div className="mx-auto w-full max-w-2xl">
                <ThreadPrimitive.Messages>
                  {({ message }) => (
                    <MessageRow role={message.role} message={message} />
                  )}
                </ThreadPrimitive.Messages>
              </div>
            </ThreadPrimitive.Viewport>
            <div className="px-4 py-3">
              <div className="mx-auto w-full max-w-2xl">
                <Composer toolbar={composerToolbar} controls={controls} />
              </div>
            </div>
          </AuiIf>
        </ThreadPrimitive.Root>
      </section>
    </AssistantRuntimeProvider>
  )
}
