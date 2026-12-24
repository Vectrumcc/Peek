import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRoundIcon, PlusIcon, Trash2Icon, TriangleAlertIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'
import { CodeBlock, CopyField } from '@/components/code-block'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { AiKey, AiKeyCreated, Settings } from '@/lib/types'

const keysKey = ['ai', 'keys'] as const

export function useHubUrl() {
  const s = useQuery({ queryKey: ['settings'], queryFn: () => api.get<Settings>('/api/settings'), staleTime: 30_000 })
  return s.data?.effectivePublicUrl ?? window.location.origin
}

/** Usage hints. The key is only placed in the text while it is on screen (just created). */
function KeyHints({ hub, token }: { hub: string; token: string }) {
  return (
    <div className="space-y-3">
      <div className="space-y-1.5">
        <p className="text-sm font-medium">Claude Code</p>
        <CodeBlock code={`export ANTHROPIC_BASE_URL=${hub}\nexport ANTHROPIC_AUTH_TOKEN=${token}`} />
      </div>
      <div className="space-y-1.5">
        <p className="text-sm font-medium">OpenAI-compatible tools</p>
        <CodeBlock code={`base URL: ${hub}/v1\nAPI key:  ${token}`} />
      </div>
    </div>
  )
}

function CreateDialog({ open, setOpen }: { open: boolean; setOpen: (o: boolean) => void }) {
  const [name, setName] = useState('')
  const qc = useQueryClient()
  const hub = useHubUrl()
  const create = useMutation({
    mutationFn: () => api.post<AiKeyCreated>('/api/ai/keys', { name: name.trim() }),
    onSuccess: () => qc.invalidateQueries({ queryKey: keysKey }),
    onError: (e) => toast.error(`Couldn't create key: ${e.message}`),
  })
  const created = create.data
  const onOpenChange = (o: boolean) => {
    setOpen(o)
    if (!o) {
      setName('')
      create.reset()
    }
  }
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (name.trim()) create.mutate()
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="max-h-[90vh] overflow-y-auto sm:max-w-xl"
        showCloseButton={!created}
        // The key is shown once: only the explicit Done button may dismiss it.
        onEscapeKeyDown={(e) => created && e.preventDefault()}
        onInteractOutside={(e) => created && e.preventDefault()}
      >
        {created ? (
          <>
            <DialogHeader>
              <DialogTitle>Key created</DialogTitle>
              <DialogDescription>Use <span className="font-medium">{created.name}</span> to call the AI proxy.</DialogDescription>
            </DialogHeader>
            <div className="space-y-4">
              <div className="flex gap-2 rounded-md border border-warning/40 bg-warning/10 p-3 text-sm">
                <TriangleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
                <p>Copy this key now. It is shown only once and cannot be retrieved later.</p>
              </div>
              <CopyField value={created.key} />
              <KeyHints hub={hub} token={created.key} />
              <Button onClick={() => onOpenChange(false)}>Done</Button>
            </div>
          </>
        ) : (
          <>
            <DialogHeader>
              <DialogTitle>Create key</DialogTitle>
              <DialogDescription>A manual key for a tool outside your devices, such as an IDE plugin or a script.</DialogDescription>
            </DialogHeader>
            <form onSubmit={submit} className="space-y-4">
              <div className="space-y-1.5">
                <Label htmlFor="key-name">Name</Label>
                <Input id="key-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="Zed on laptop" maxLength={100} autoFocus />
              </div>
              <Button type="submit" disabled={!name.trim() || create.isPending}>{create.isPending ? 'Creating...' : 'Create key'}</Button>
            </form>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

export default function KeysTab() {
  const keys = useQuery({ queryKey: keysKey, queryFn: () => api.get<AiKey[]>('/api/ai/keys') })
  const qc = useQueryClient()
  const hub = useHubUrl()
  const [creating, setCreating] = useState(false)
  const remove = useMutation({
    mutationFn: (id: string) => api.del(`/api/ai/keys/${id}`),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: keysKey })
      toast.success('Revoked key')
    },
    onError: (e) => toast.error(`Couldn't revoke key: ${e.message}`),
  })
  const add = <Button size="sm" onClick={() => setCreating(true)}><PlusIcon /> Create key</Button>
  return (
    <div className="space-y-4">
      {/* Outside the list/empty conditional so the one-time key survives the list refetch. */}
      <CreateDialog open={creating} setOpen={setCreating} />
      <p className="text-sm text-muted-foreground">Peek keys let your devices and tools use this proxy. Devices get their own key automatically when 'AI proxy' is enabled for a harness on the device page.</p>
      {keys.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : keys.isError ? (
        <EmptyState title="Couldn't load keys" description={keys.error.message} />
      ) : keys.data.length === 0 ? (
        <EmptyState icon={KeyRoundIcon} title="No keys yet" description="Keys appear here when a device enables the AI proxy. Create one for any other tool." action={add} />
      ) : (
        <>
          <div className="flex justify-end">{add}</div>
          <div className="rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Name</TableHead>
                  <TableHead>Key</TableHead>
                  <TableHead>Device</TableHead>
                  <TableHead>Last used</TableHead>
                  <TableHead>Created</TableHead>
                  <TableHead className="w-12" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {keys.data.map((k) => (
                  <TableRow key={k.id}>
                    <TableCell className="font-medium">{k.name}</TableCell>
                    <TableCell className="font-mono text-xs">{k.prefix ? `${k.prefix}...` : ''}</TableCell>
                    <TableCell className="text-sm">{k.deviceId ? <Link to={`/devices/${k.deviceId}`} className="hover:underline">{k.deviceName || 'Device'}</Link> : <span className="text-muted-foreground">Manual</span>}</TableCell>
                    <TableCell className="text-sm text-muted-foreground">{timeAgo(k.lastUsedAt)}</TableCell>
                    <TableCell className="text-sm text-muted-foreground">{timeAgo(k.createdAt)}</TableCell>
                    <TableCell>
                      <ConfirmDialog
                        trigger={<Button variant="ghost" size="icon-sm" aria-label={`Revoke ${k.name}`}><Trash2Icon /></Button>}
                        title={`Revoke ${k.name}?`}
                        description={k.deviceId ? 'The device stops working with the proxy until its next sync issues a new key.' : 'Anything using this key stops working immediately.'}
                        confirmLabel="Revoke"
                        onConfirm={() => remove.mutate(k.id)}
                      />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        </>
      )}
      <div className="space-y-2 pt-2">
        <h3 className="text-sm font-medium">Using a key</h3>
        <KeyHints hub={hub} token="<KEY>" />
      </div>
    </div>
  )
}
