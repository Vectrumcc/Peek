import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CloudIcon, PencilIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import type { AiProvider, AiProviderBody, ProviderKind } from '@/lib/types'

export const MASK = '••••'
export const providersKey = ['ai', 'providers'] as const
export const KIND_LABELS: Record<ProviderKind, string> = { openai: 'OpenAI-compatible', anthropic: 'Anthropic' }

const URL_PLACEHOLDER: Record<ProviderKind, string> = {
  openai: 'https://api.openai.com/v1  (OpenRouter: https://openrouter.ai/api/v1)',
  anthropic: 'https://api.anthropic.com/v1',
}

export function useProviders() {
  return useQuery({ queryKey: providersKey, queryFn: () => api.get<AiProvider[]>('/api/ai/providers') })
}

function ProviderDialog({ provider, open, setOpen }: { provider: AiProvider | null; open: boolean; setOpen: (o: boolean) => void }) {
  const qc = useQueryClient()
  const [name, setName] = useState(provider?.name ?? '')
  const [kind, setKind] = useState<ProviderKind>(provider?.kind ?? 'openai')
  const [baseUrl, setBaseUrl] = useState(provider?.baseUrl ?? '')
  const [apiKey, setApiKey] = useState(provider?.apiKey ?? '')
  const [priority, setPriority] = useState(String(provider?.priority ?? 100))
  const [enabled, setEnabled] = useState(provider?.enabled ?? true)
  const [passthrough, setPassthrough] = useState(provider?.passthrough ?? false)

  const save = useMutation({
    mutationFn: (body: AiProviderBody) => (provider ? api.patch<AiProvider>(`/api/ai/providers/${provider.id}`, body) : api.post<AiProvider>('/api/ai/providers', body)),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: providersKey })
      toast.success(provider ? 'Saved provider' : 'Created provider')
      setOpen(false)
    },
    onError: (e) => toast.error(`Couldn't save provider: ${e.message}`),
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    const prio = Number.parseInt(priority, 10)
    save.mutate({ name: name.trim(), kind, baseUrl: baseUrl.trim(), apiKey, enabled, passthrough, priority: Number.isNaN(prio) ? 100 : prio })
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent className="max-h-[90vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{provider ? `Edit ${provider.name}` : 'Add provider'}</DialogTitle>
          <DialogDescription>Requests are forwarded to the provider with this key. Lower priority numbers are tried first.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4">
          <div className="space-y-1.5">
            <Label htmlFor="prov-name">Name</Label>
            <Input id="prov-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="OpenRouter" maxLength={100} autoFocus />
          </div>
          <div className="space-y-1.5">
            <Label>Kind</Label>
            <Select value={kind} onValueChange={(v) => setKind(v as ProviderKind)}>
              <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="openai">{KIND_LABELS.openai}</SelectItem>
                <SelectItem value="anthropic">{KIND_LABELS.anthropic}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="prov-url">Base URL</Label>
            <Input id="prov-url" className="font-mono text-xs" value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} placeholder={URL_PLACEHOLDER[kind]} />
            <p className="text-xs text-muted-foreground">Leave empty for the official API.</p>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="prov-key">API key</Label>
            <Input id="prov-key" type="password" autoComplete="off" className="font-mono" value={apiKey} onChange={(e) => setApiKey(e.target.value)} onFocus={(e) => apiKey === MASK && e.target.select()} placeholder="sk-..." />
            {provider?.apiKey === MASK && <p className="text-xs text-muted-foreground">A key is stored. Leave the dots to keep it, or type a new one. Clear the field to remove it.</p>}
          </div>
          <div className="flex items-end gap-6">
            <div className="space-y-1.5">
              <Label htmlFor="prov-prio">Priority</Label>
              <Input id="prov-prio" type="number" className="w-28" value={priority} onChange={(e) => setPriority(e.target.value)} />
            </div>
            <label className="flex items-center gap-2 pb-2 text-sm"><Switch checked={enabled} onCheckedChange={setEnabled} /> Enabled</label>
          </div>
          <div className="space-y-1">
            <label className="flex items-center gap-2 text-sm">
              <Checkbox checked={passthrough} onCheckedChange={(v) => setPassthrough(v === true)} /> Pass through unknown models
            </label>
            <p className="text-xs text-muted-foreground">Requests for model names that are not listed as a model or alias go here unchanged (no price known, cost shows as $0).</p>
          </div>
          <Button type="submit" disabled={!name.trim() || save.isPending}>{save.isPending ? 'Saving...' : provider ? 'Save' : 'Add provider'}</Button>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export default function ProvidersTab() {
  const providers = useProviders()
  const qc = useQueryClient()
  // dialog: undefined = closed, null = create, provider = edit. Keyed so the form state resets per target.
  const [dialog, setDialog] = useState<AiProvider | null | undefined>(undefined)
  const toggle = useMutation({
    mutationFn: (p: AiProvider) => api.patch(`/api/ai/providers/${p.id}`, { enabled: !p.enabled }),
    onSuccess: () => qc.invalidateQueries({ queryKey: providersKey }),
    onError: (e) => toast.error(`Couldn't update provider: ${e.message}`),
  })
  const remove = useMutation({
    mutationFn: (p: AiProvider) => api.del(`/api/ai/providers/${p.id}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: providersKey })
      qc.invalidateQueries({ queryKey: ['ai', 'models'] })
      toast.success('Deleted provider')
    },
    onError: (e) => toast.error(`Couldn't delete provider: ${e.message}`),
  })
  const add = <Button size="sm" onClick={() => setDialog(null)}><PlusIcon /> Add provider</Button>

  return (
    <div className="space-y-4">
      <ProviderDialog key={dialog?.id ?? 'new'} provider={dialog ?? null} open={dialog !== undefined} setOpen={(o) => !o && setDialog(undefined)} />
      {providers.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : providers.isError ? (
        <EmptyState title="Couldn't load providers" description={providers.error.message} />
      ) : providers.data.length === 0 ? (
        <EmptyState icon={CloudIcon} title="No providers yet" description="Add the upstream API (OpenAI, Anthropic, OpenRouter, ...) the proxy should forward to." action={add} />
      ) : (
        <>
          <div className="flex justify-end">{add}</div>
          <div className="rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Provider</TableHead>
                  <TableHead>Kind</TableHead>
                  <TableHead>Base URL</TableHead>
                  <TableHead>Key</TableHead>
                  <TableHead>Priority</TableHead>
                  <TableHead>Enabled</TableHead>
                  <TableHead className="w-24" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {providers.data.map((p) => (
                  <TableRow key={p.id}>
                    <TableCell className="font-medium">{p.name}{p.passthrough && <Badge variant="outline" className="ml-2 font-normal">pass-through</Badge>}</TableCell>
                    <TableCell><Badge variant="secondary">{KIND_LABELS[p.kind]}</Badge></TableCell>
                    <TableCell className="max-w-56 truncate font-mono text-xs">{p.baseUrl || <span className="font-sans text-sm text-muted-foreground">Official API</span>}</TableCell>
                    <TableCell className="text-sm text-muted-foreground">{p.apiKey ? 'Stored' : 'None'}</TableCell>
                    <TableCell className="text-sm">{p.priority}</TableCell>
                    <TableCell><Switch checked={p.enabled} onCheckedChange={() => toggle.mutate(p)} aria-label={`Enable ${p.name}`} /></TableCell>
                    <TableCell>
                      <div className="flex justify-end gap-1">
                        <Button variant="ghost" size="icon-sm" onClick={() => setDialog(p)} aria-label={`Edit ${p.name}`}><PencilIcon /></Button>
                        <ConfirmDialog
                          trigger={<Button variant="ghost" size="icon-sm" aria-label={`Delete ${p.name}`}><Trash2Icon /></Button>}
                          title={`Delete ${p.name}?`}
                          description="Its models are deleted too. Requests for those models will fail until you add them elsewhere."
                          onConfirm={() => remove.mutate(p)}
                        />
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        </>
      )}
    </div>
  )
}
