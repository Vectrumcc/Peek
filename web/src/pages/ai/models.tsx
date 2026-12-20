import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BoxIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { Fragment, useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import type { AiModel, AiProvider } from '@/lib/types'
import { useProviders } from './providers'

const modelsKey = ['ai', 'models'] as const

/** Number cell that saves on blur / Enter when the value changed. */
function PriceInput({ value, label, onSave }: { value: number; label: string; onSave: (n: number) => void }) {
  const [text, setText] = useState(String(value))
  const commit = () => {
    const n = Number.parseFloat(text)
    if (Number.isNaN(n) || n < 0) return setText(String(value))
    if (n !== value) onSave(n)
  }
  return (
    <Input
      type="number" min={0} step="any" inputMode="decimal" aria-label={label} className="h-8 w-24 font-mono text-xs"
      value={text} onChange={(e) => setText(e.target.value)} onBlur={commit} onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()}
    />
  )
}

function AddRow({ provider }: { provider: AiProvider }) {
  const qc = useQueryClient()
  const [model, setModel] = useState('')
  const [alias, setAlias] = useState('')
  const [inP, setInP] = useState('')
  const [outP, setOutP] = useState('')
  const add = useMutation({
    mutationFn: () => api.post<AiModel>('/api/ai/models', { providerId: provider.id, model: model.trim(), alias: alias.trim(), inputPrice: Number(inP) || 0, outputPrice: Number(outP) || 0 }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: modelsKey })
      setModel(''); setAlias(''); setInP(''); setOutP('')
    },
    onError: (e) => toast.error(`Couldn't add model: ${e.message}`),
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (model.trim()) add.mutate()
  }
  const f = `add-${provider.id}`
  return (
    <TableRow className="bg-muted/30 hover:bg-muted/30">
      <TableCell colSpan={5} className="p-2">
        <form id={f} onSubmit={submit} className="flex flex-wrap items-center gap-2">
          <Input aria-label={`Model name for ${provider.name}`} className="h-8 w-56 font-mono text-xs" placeholder="claude-sonnet-4-5" value={model} onChange={(e) => setModel(e.target.value)} />
          <Input aria-label="Alias" className="h-8 w-40 font-mono text-xs" placeholder="alias (optional)" value={alias} onChange={(e) => setAlias(e.target.value)} />
          <Input aria-label="Input price per 1M tokens" type="number" min={0} step="any" className="h-8 w-24 font-mono text-xs" placeholder="in $/1M" value={inP} onChange={(e) => setInP(e.target.value)} />
          <Input aria-label="Output price per 1M tokens" type="number" min={0} step="any" className="h-8 w-24 font-mono text-xs" placeholder="out $/1M" value={outP} onChange={(e) => setOutP(e.target.value)} />
          <Button type="submit" size="sm" variant="outline" disabled={!model.trim() || add.isPending}><PlusIcon /> Add</Button>
        </form>
      </TableCell>
    </TableRow>
  )
}

export default function ModelsTab() {
  const providers = useProviders()
  const models = useQuery({ queryKey: modelsKey, queryFn: () => api.get<AiModel[]>('/api/ai/models') })
  const qc = useQueryClient()
  const patch = useMutation({
    mutationFn: ({ id, ...body }: { id: string; alias?: string; inputPrice?: number; outputPrice?: number }) => api.patch(`/api/ai/models/${id}`, body),
    onSuccess: () => qc.invalidateQueries({ queryKey: modelsKey }),
    onError: (e) => {
      qc.invalidateQueries({ queryKey: modelsKey })
      toast.error(`Couldn't update model: ${e.message}`)
    },
  })
  const remove = useMutation({
    mutationFn: (id: string) => api.del(`/api/ai/models/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: modelsKey }),
    onError: (e) => toast.error(`Couldn't delete model: ${e.message}`),
  })

  if (providers.isPending || models.isPending) return <Skeleton className="h-40 w-full" />
  if (providers.isError || models.isError) return <EmptyState title="Couldn't load models" description={(providers.error ?? models.error)?.message} />
  if (providers.data.length === 0) {
    return <EmptyState icon={BoxIcon} title="Add a provider first" description="Models belong to a provider. Create one on the Providers tab." />
  }
  return (
    <div className="space-y-3">
      <p className="text-xs text-muted-foreground">Prices are USD per 1M tokens and drive the cost shown in Usage. The alias is the name clients send instead of the provider's model name.</p>
      <div className="rounded-lg border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Model</TableHead>
              <TableHead>Alias</TableHead>
              <TableHead>Input $/1M</TableHead>
              <TableHead>Output $/1M</TableHead>
              <TableHead className="w-12" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {providers.data.map((p) => {
              const rows = models.data.filter((m) => m.providerId === p.id)
              return (
                <Fragment key={p.id}>
                  <TableRow className="bg-muted/50 hover:bg-muted/50">
                    <TableCell colSpan={5} className="py-1.5 text-xs font-medium text-muted-foreground">{p.name}{!p.enabled && ' (disabled)'}</TableCell>
                  </TableRow>
                  {rows.map((m) => (
                    <TableRow key={m.id}>
                      <TableCell className="font-mono text-xs">{m.model}</TableCell>
                      <TableCell>
                        <Input aria-label={`Alias for ${m.model}`} defaultValue={m.alias} placeholder="none" className="h-8 w-40 font-mono text-xs"
                          onBlur={(e) => e.target.value.trim() !== m.alias && patch.mutate({ id: m.id, alias: e.target.value })}
                          onKeyDown={(e) => e.key === 'Enter' && e.currentTarget.blur()} />
                      </TableCell>
                      <TableCell><PriceInput value={m.inputPrice} label={`Input price for ${m.model}`} onSave={(n) => patch.mutate({ id: m.id, inputPrice: n })} /></TableCell>
                      <TableCell><PriceInput value={m.outputPrice} label={`Output price for ${m.model}`} onSave={(n) => patch.mutate({ id: m.id, outputPrice: n })} /></TableCell>
                      <TableCell>
                        <ConfirmDialog
                          trigger={<Button variant="ghost" size="icon-sm" aria-label={`Delete ${m.model}`}><Trash2Icon /></Button>}
                          title={`Delete ${m.model}?`}
                          onConfirm={() => remove.mutate(m.id)}
                        />
                      </TableCell>
                    </TableRow>
                  ))}
                  <AddRow provider={p} />
                </Fragment>
              )
            })}
          </TableBody>
        </Table>
      </div>
    </div>
  )
}
