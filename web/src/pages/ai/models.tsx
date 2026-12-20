import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BoxIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { KeyValueEditor, type KVRow } from '@/components/key-value-editor'
import { Button } from '@/components/ui/button'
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
function PriceInput({ value, label, onSave }: { value: number; label: string; onSave: (n: number) => void }) {
  const [text, setText] = useState<string | null>(null) // null = not editing
  const commit = () => {
    const n = Number.parseFloat(text ?? '')
    setText(null)
    if (!Number.isNaN(n) && n >= 0 && n !== value) onSave(n)
  }
  return (
    <Input
      type="number" min={0} step="any" inputMode="decimal" aria-label={label} className="h-8 w-24 font-mono text-xs"
      value={text ?? String(value)} onFocus={() => setText(String(value))} onChange={(e) => setText(e.target.value)}
      onBlur={commit} onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()}
    />
  )
}

const toKV = (l: ModelAlias[]): KVRow[] => l.map((a) => ({ key: a.name, value: a.alias }))

/** Editor for one channel. Saves the whole alias map (the endpoint replaces it), keeping each entry's `fork` flag. */
function ChannelAliases({ channel, all }: { channel: string; all: AiAliases }) {
  const qc = useQueryClient()
  const saved = all[channel] ?? []
  const [rows, setRows] = useState<KVRow[]>(() => toKV(saved))
  const dirty = JSON.stringify(rows) !== JSON.stringify(toKV(saved))
  const save = useMutation({
    mutationFn: () => {
      const fork = new Map(saved.map((a) => [`${a.name}\n${a.alias}`, a.fork]))
      const next: ModelAlias[] = rows
        .filter((r) => r.key.trim() && r.value.trim())
        .map((r) => {
          const a: ModelAlias = { name: r.key.trim(), alias: r.value.trim() }
          const f = fork.get(`${a.name}\n${a.alias}`)
          if (f) a.fork = true
          return a
        })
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
      <KeyValueEditor
        rows={rows} onChange={setRows} keyLabel="Model" keyPlaceholder="upstream model name" valuePlaceholder="alias" addLabel="Add alias"
        hint="Clients send the alias; the proxy forwards the upstream model. Rows without both fields are dropped."
      />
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
    onSettled: () => qc.invalidateQueries({ queryKey: modelsKey }),
    onError: (e) => toast.error(`Couldn't save price: ${e.message}`),
  })

  return (
    <div className="space-y-6">
      <section className="space-y-3">
        <p className="text-xs text-muted-foreground">Prices are USD per 1M tokens and drive the cost shown in Usage. Models without a price count as $0.</p>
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
                  const p = m.price ?? { input: 0, output: 0 }
                  return (
                    <TableRow key={m.id}>
                      <TableCell className="max-w-72 truncate font-mono text-xs" title={m.id}>{m.id}</TableCell>
                      <TableCell className="text-sm text-muted-foreground">{m.ownedBy}</TableCell>
                      <TableCell><PriceInput value={p.input} label={`Input price for ${m.id}`} onSave={(n) => savePrice.mutate({ model: m.id, input: n, output: p.output })} /></TableCell>
                      <TableCell><PriceInput value={p.output} label={`Output price for ${m.id}`} onSave={(n) => savePrice.mutate({ model: m.id, input: p.input, output: n })} /></TableCell>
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
