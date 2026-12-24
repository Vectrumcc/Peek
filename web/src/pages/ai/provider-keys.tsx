import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRoundIcon, PlusIcon, Trash2Icon, XIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { KeyValueEditor, type KVRow } from '@/components/key-value-editor'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import type { AiAccount, AiProviderKey, AiProviderKeyBody, KeyKind } from '@/lib/types'
import { accountsKey } from './accounts'
import { aliasesKey } from './models'
import { statusKey } from './status-banner'

export const providerKeysKey = ['ai', 'provider-keys'] as const

const KIND_LABELS: Record<KeyKind, string> = { claude: 'Claude', codex: 'Codex / OpenAI', gemini: 'Gemini', 'openai-compat': 'OpenAI-compatible' }
const KINDS: KeyKind[] = ['claude', 'codex', 'gemini', 'openai-compat']
const URL_PLACEHOLDER: Record<KeyKind, string> = {
  claude: 'Leave empty for the official API',
  codex: 'Leave empty for the official API',
  gemini: 'Leave empty for the official API',
  'openai-compat': 'https://openrouter.ai/api/v1',
}
const NOTICE_KEY = 'peek.ai.v1KeysNoticeDismissed'

function AddDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [kind, setKind] = useState<KeyKind>('claude')
  const [name, setName] = useState('')
  const [baseUrl, setBaseUrl] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [models, setModels] = useState<KVRow[]>([])
  const compat = kind === 'openai-compat'

  const save = useMutation({
    mutationFn: (body: AiProviderKeyBody) => api.post<AiProviderKey>('/api/ai/provider-keys', body),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: providerKeysKey })
      qc.invalidateQueries({ queryKey: statusKey })
      qc.invalidateQueries({ queryKey: ['ai', 'models'] })
      qc.invalidateQueries({ queryKey: aliasesKey })
      toast.success('Added provider key')
      onClose()
    },
    onError: (e) => toast.error(`Couldn't add provider key: ${e.message}`),
  })
  const valid = apiKey.trim() !== '' && (!compat || (name.trim() !== '' && baseUrl.trim() !== ''))
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!valid) return
    save.mutate({
      kind,
      name: name.trim(),
      baseUrl: baseUrl.trim(),
      apiKey: apiKey.trim(),
      models: models.filter((m) => m.key.trim()).map((m) => ({ name: m.key.trim(), alias: m.value.trim() })),
    })
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent keepOpen className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Add provider key</DialogTitle>
          <DialogDescription>Requests for matching models use this key. The key is stored by the proxy and never shown again.</DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-4">
          <div className="space-y-1.5">
            <Label>Kind</Label>
            <Select value={kind} onValueChange={(v) => setKind(v as KeyKind)}>
              <SelectTrigger className="w-full" aria-label="Kind"><SelectValue /></SelectTrigger>
              <SelectContent>{KINDS.map((k) => <SelectItem key={k} value={k}>{KIND_LABELS[k]}</SelectItem>)}</SelectContent>
            </Select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="pk-name">Name{!compat && ' (optional)'}</Label>
            <Input id="pk-name" value={name} onChange={(e) => setName(e.target.value)} placeholder={compat ? 'OpenRouter' : 'Personal key'} maxLength={100} autoFocus />
            {!compat && <p className="text-xs text-muted-foreground">Only OpenAI-compatible keys keep a name.</p>}
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="pk-url">Base URL{compat && ' (required)'}</Label>
            <Input id="pk-url" className="font-mono text-xs" value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} placeholder={URL_PLACEHOLDER[kind]} spellCheck={false} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="pk-key">API key</Label>
            <Input id="pk-key" type="password" autoComplete="off" className="font-mono" value={apiKey} onChange={(e) => setApiKey(e.target.value)} placeholder="sk-..." />
          </div>
          <div className="space-y-1.5">
            <Label>Models (optional)</Label>
            <KeyValueEditor
              rows={models} onChange={setModels} keyLabel="Model" keyPlaceholder="upstream model name" valuePlaceholder="alias (optional)" addLabel="Add model"
              hint="Upstream model names, each with an optional alias clients can send instead."
            />
          </div>
          <Button type="submit" disabled={!valid || save.isPending}>{save.isPending ? 'Adding...' : 'Add provider key'}</Button>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function V1Notice() {
  const [hidden, setHidden] = useState(() => localStorage.getItem(NOTICE_KEY) === '1')
  if (hidden) return null
  return (
    <div className="flex items-start gap-2 rounded-lg border p-3 text-sm">
      <p className="flex-1">Provider keys from v1 were not carried over — add them here.</p>
      <Button
        variant="ghost" size="icon-sm" aria-label="Dismiss notice"
        onClick={() => {
          localStorage.setItem(NOTICE_KEY, '1')
          setHidden(true)
        }}
      ><XIcon /></Button>
    </div>
  )
}

export default function ProviderKeysTab() {
  const keys = useQuery({ queryKey: providerKeysKey, queryFn: () => api.get<AiProviderKey[]>('/api/ai/provider-keys') })
  const accounts = useQuery({ queryKey: accountsKey, queryFn: () => api.get<AiAccount[]>('/api/ai/accounts') })
  const qc = useQueryClient()
  const [adding, setAdding] = useState(false)
  const remove = useMutation({
    mutationFn: (k: AiProviderKey) => api.del(`/api/ai/provider-keys/${encodeURIComponent(k.id)}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: providerKeysKey })
      qc.invalidateQueries({ queryKey: statusKey })
      qc.invalidateQueries({ queryKey: ['ai', 'models'] })
      toast.success('Deleted provider key')
    },
    onError: (e) => toast.error(`Couldn't delete provider key: ${e.message}`),
  })
  const add = <Button size="sm" onClick={() => setAdding(true)}><PlusIcon /> Add provider key</Button>
  const nothingYet = keys.data?.length === 0 && accounts.data?.length === 0

  return (
    <div className="space-y-4">
      {adding && <AddDialog onClose={() => setAdding(false)} />}
      {nothingYet && <V1Notice />}
      {keys.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : keys.isError ? (
        <EmptyState title="Couldn't load provider keys" description={keys.error.message} />
      ) : keys.data.length === 0 ? (
        <EmptyState icon={KeyRoundIcon} title="No provider keys yet" description="Add an Anthropic, OpenAI, Gemini or OpenAI-compatible key (OpenRouter, ...) the proxy can use." action={add} />
      ) : (
        <>
          <div className="flex justify-end">{add}</div>
          <div className="rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Kind</TableHead>
                  <TableHead>Name</TableHead>
                  <TableHead>Base URL</TableHead>
                  <TableHead>Key</TableHead>
                  <TableHead>Models</TableHead>
                  <TableHead className="w-12" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {keys.data.map((k) => (
                  <TableRow key={k.id}>
                    <TableCell><Badge variant="secondary">{KIND_LABELS[k.kind] ?? k.kind}</Badge></TableCell>
                    <TableCell className="font-medium">{k.name || <span className="font-normal text-muted-foreground">—</span>}</TableCell>
                    <TableCell className="max-w-56 truncate font-mono text-xs" title={k.baseUrl}>{k.baseUrl || <span className="font-sans text-sm text-muted-foreground">Official API</span>}</TableCell>
                    <TableCell className="font-mono text-xs">{k.keyMasked}</TableCell>
                    <TableCell className="max-w-56 truncate font-mono text-xs" title={k.models.map((m) => (m.alias ? `${m.name} → ${m.alias}` : m.name)).join(', ')}>
                      {k.models.length === 0 ? <span className="font-sans text-sm text-muted-foreground">All</span> : k.models.map((m) => m.alias || m.name).join(', ')}
                    </TableCell>
                    <TableCell>
                      <ConfirmDialog
                        trigger={<Button variant="ghost" size="icon-sm" aria-label={`Delete ${k.name || KIND_LABELS[k.kind]} key ${k.keyMasked}`}><Trash2Icon /></Button>}
                        title="Delete this provider key?"
                        description="Requests stop using it immediately."
                        onConfirm={() => remove.mutate(k)}
                      />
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
