import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BoxIcon, PlusIcon, XIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import type { AiAliases, AiModel, ModelAlias } from '@/lib/types'

const modelsKey = ['ai', 'models'] as const
export const aliasesKey = ['ai', 'aliases'] as const

/**
 * Number cell that saves on blur / Enter when the value changed. While it is not focused it always shows the
 * server value, so a refetch (or a rejected save) is reflected instead of leaving stale text behind.
 */
function PriceInput({ value, label, onSave }: { /** null = no price set. */ value: number | null; label: string; onSave: (n: number) => void }) {
  const [text, setText] = useState<string | null>(null) // null = not editing
  const commit = () => {
    const n = Number.parseFloat(text ?? '')
    setText(null)
    if (!Number.isNaN(n) && n >= 0 && n !== value) onSave(n)
  }
  return (
    <Input
      type="number" min={0} step="any" inputMode="decimal" aria-label={label} placeholder="Not set" className="h-8 w-24 font-mono text-xs"
      value={text ?? String(value ?? '')} onFocus={() => setText(String(value ?? ''))} onChange={(e) => setText(e.target.value)}
      onBlur={commit} onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()}
    />
  )
}

interface AliasRow {
  name: string
  alias: string
  /** true = the upstream name keeps working next to the alias; false = the alias replaces it. */
  fork: boolean
}

// The server omits `fork` when false, so a missing flag means "replaces".
const toRows = (l: ModelAlias[]): AliasRow[] => l.map((a) => ({ name: a.name, alias: a.alias, fork: a.fork === true }))

/**
 * Editor for one channel. Saves the whole alias map (the endpoint replaces it). Each row carries its own `fork`
 * flag, so renaming or editing a row keeps it. New rows keep the original name too: a replacing alias makes the
 * stock model id unknown, which breaks harnesses that ask for it.
 */
function ChannelAliases({ channel, all }: { channel: string; all: AiAliases }) {
  const qc = useQueryClient()
  const saved = all[channel] ?? []
  const [rows, setRows] = useState<AliasRow[]>(() => toRows(saved))
  const dirty = JSON.stringify(rows) !== JSON.stringify(toRows(saved))
  const set = (i: number, patch: Partial<AliasRow>) => setRows(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)))
  const save = useMutation({
    mutationFn: () => {
      const next: ModelAlias[] = rows
        .filter((r) => r.name.trim() && r.alias.trim())
        .map((r) => ({ name: r.name.trim(), alias: r.alias.trim(), fork: r.fork }))
      return api.put<AiAliases>('/api/ai/aliases', { ...all, [channel]: next })
    },
    onSuccess: (data) => {
      qc.setQueryData(aliasesKey, data)
      toast.success('Saved aliases')
    },
    onError: (e) => toast.error(`Couldn't save aliases: ${e.message}`),
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    save.mutate()
  }
  return (
    <form onSubmit={submit} className="space-y-3 rounded-lg border p-4">
      <h4 className="font-mono text-sm font-medium">{channel}</h4>
      <div className="space-y-2">
        {rows.map((r, i) => (
          <div key={i} className="flex items-center gap-2">
            <Input
              value={r.name} onChange={(e) => set(i, { name: e.target.value })} placeholder="upstream model name"
              aria-label={`Model name ${i + 1}`} className="w-2/5 font-mono text-[13px]" autoComplete="off" spellCheck={false}
            />
            <Input
              value={r.alias} onChange={(e) => set(i, { alias: e.target.value })} placeholder="alias"
              aria-label={`Model alias ${i + 1}`} className="flex-1 font-mono text-[13px]" autoComplete="off" spellCheck={false}
            />
            <label className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
              <Checkbox checked={r.fork} onCheckedChange={(v) => set(i, { fork: v === true })} aria-label={`Keep original name too, row ${i + 1}`} />
              Keep original name too
            </label>
            <Button type="button" variant="ghost" size="icon-sm" aria-label={`Remove ${r.name || 'alias'}`} onClick={() => setRows(rows.filter((_, j) => j !== i))}>
              <XIcon />
            </Button>
          </div>
        ))}
        <Button type="button" variant="outline" size="sm" onClick={() => setRows([...rows, { name: '', alias: '', fork: true }])}>
          <PlusIcon /> Add alias
        </Button>
        <p className="text-xs text-muted-foreground">
          Clients send the alias and the proxy forwards the upstream model. With "Keep original name too" the upstream name keeps working as well;
          without it the alias replaces the name, and clients asking for the original name get "unknown model". Rows without both fields are dropped.
        </p>
      </div>
      <Button type="submit" size="sm" disabled={!dirty || save.isPending}>{save.isPending ? 'Saving...' : 'Save aliases'}</Button>
    </form>
  )
}

function Aliases() {
  const aliases = useQuery({ queryKey: aliasesKey, queryFn: () => api.get<AiAliases>('/api/ai/aliases') })
  const [channel, setChannel] = useState('')
  const [extra, setExtra] = useState<string[]>([])
  if (aliases.isPending) return <Skeleton className="h-24 w-full" />
  if (aliases.isError) return <EmptyState title="Couldn't load aliases" description={aliases.error.message} />
  const channels = [...new Set([...Object.keys(aliases.data), ...extra])].sort()
  const addChannel = (e: FormEvent) => {
    e.preventDefault()
    const c = channel.trim()
    if (c && !channels.includes(c)) setExtra((x) => [...x, c])
    setChannel('')
  }
  return (
    <section className="space-y-3">
      <h3 className="text-sm font-medium">Aliases</h3>
      <p className="text-xs text-muted-foreground">Aliases are set per channel (provider). Add a channel name such as claude or codex to start one.</p>
      {channels.map((c) => <ChannelAliases key={`${c}:${JSON.stringify(aliases.data[c])}`} channel={c} all={aliases.data} />)}
      <form onSubmit={addChannel} className="flex items-center gap-2">
        <Input aria-label="Channel name" className="h-8 w-48 font-mono text-xs" placeholder="channel, e.g. claude" value={channel} onChange={(e) => setChannel(e.target.value)} />
        <Button type="submit" size="sm" variant="outline" disabled={!channel.trim()}>Add channel</Button>
      </form>
    </section>
  )
}

export default function ModelsTab() {
  const models = useQuery({ queryKey: modelsKey, queryFn: () => api.get<AiModel[]>('/api/ai/models') })
  const qc = useQueryClient()
  const savePrice = useMutation({
    mutationFn: ({ model, input, output }: { model: string; input: number; output: number }) =>
      api.put(`/api/ai/prices/${encodeURIComponent(model)}`, { input, output }),
    onSettled: () => {
      qc.invalidateQueries({ queryKey: modelsKey })
      qc.invalidateQueries({ queryKey: ['ai', 'prices'] })
    },
    onError: (e) => toast.error(`Couldn't save price: ${e.message}`),
  })

  return (
    <div className="space-y-6">
      <section className="space-y-3">
        <p className="text-xs text-muted-foreground">Prices are USD per 1M tokens and drive the cost shown in Usage. Models without a price are left out of the cost; enter 0 for a free one.</p>
        {models.isPending ? (
          <Skeleton className="h-40 w-full" />
        ) : models.isError ? (
          <EmptyState title="Couldn't load models" description={models.error.message} />
        ) : models.data.length === 0 ? (
          <EmptyState icon={BoxIcon} title="No models yet" description="Models appear here once an account or API key is added on the other tabs." />
        ) : (
          <div className="rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Model</TableHead>
                  <TableHead>Owner</TableHead>
                  <TableHead>Input $/1M</TableHead>
                  <TableHead>Output $/1M</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {models.data.map((m) => {
                  const p = m.price
                  return (
                    <TableRow key={m.id}>
                      <TableCell className="max-w-72 truncate font-mono text-xs" title={m.id}>{m.id}</TableCell>
                      <TableCell className="text-sm text-muted-foreground">{m.ownedBy}</TableCell>
                      <TableCell><PriceInput value={p?.input ?? null} label={`Input price for ${m.id}`} onSave={(n) => savePrice.mutate({ model: m.id, input: n, output: p?.output ?? 0 })} /></TableCell>
                      <TableCell><PriceInput value={p?.output ?? null} label={`Output price for ${m.id}`} onSave={(n) => savePrice.mutate({ model: m.id, input: p?.input ?? 0, output: n })} /></TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        )}
      </section>
      <Aliases />
    </div>
  )
}
