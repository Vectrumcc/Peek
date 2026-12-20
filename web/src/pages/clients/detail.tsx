import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { RotateCwIcon, Trash2Icon } from 'lucide-react'
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { api, ApiError } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { Client, McpServer } from '@/lib/types'
import { AccessPicker, accessToBody, type Access } from './access-picker'
import { SnippetTabs } from './snippets'
import { TokenPanel } from './token-panel'

const accessOf = (c: Client): Access => Object.fromEntries(c.servers.map((s) => [s.mcpId, s.disabledTools]))
const sameAccess = (a: Access, b: Access) => JSON.stringify(Object.entries(a).map(([k, v]) => [k, [...v].sort()]).sort()) === JSON.stringify(Object.entries(b).map(([k, v]) => [k, [...v].sort()]).sort())

function Detail({ client, servers }: { client: Client; servers: McpServer[] }) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const [draft, setDraft] = useState<Access | null>(null)
  const [token, setToken] = useState<string | null>(null)
  const saved = accessOf(client)
  const access = draft ?? saved
  const dirty = draft !== null && !sameAccess(draft, saved)

  const save = useMutation({
    mutationFn: () => api.put<Client>(`/api/clients/${client.id}/access`, { servers: accessToBody(access) }),
    onSuccess: (c) => {
      qc.setQueryData(['client', client.id], c)
      qc.invalidateQueries({ queryKey: ['clients'] })
      setDraft(null)
      toast.success('Saved access')
    },
    onError: (e) => toast.error(`Couldn't save access: ${e.message}`),
  })
  const rotate = useMutation({
    mutationFn: () => api.post<{ token: string }>(`/api/clients/${client.id}/rotate`),
    onSuccess: (r) => {
      setToken(r.token)
      toast.success('Rotated token')
    },
    onError: (e) => toast.error(`Couldn't rotate token: ${e.message}`),
  })
  const del = useMutation({
    mutationFn: () => api.del(`/api/clients/${client.id}`),
    onSuccess: () => {
      qc.removeQueries({ queryKey: ['client', client.id] })
      qc.invalidateQueries({ queryKey: ['clients'] })
      toast.success(`Deleted ${client.name}`)
      navigate('/clients')
    },
    onError: (e) => toast.error(`Couldn't delete: ${e.message}`),
  })

  return (
    <>
      <PageHeader
        title={client.name}
        description={`Last used ${timeAgo(client.lastUsedAt)}. Gateway: ${client.url}`}
        actions={
          <>
            <ConfirmDialog
              trigger={<Button variant="outline" size="sm"><RotateCwIcon /> Rotate token</Button>}
              title="Rotate token?"
              description="The current token stops working immediately and open sessions end. You will get a new token to paste into the tool."
              confirmLabel="Rotate"
              destructive
              onConfirm={() => rotate.mutate()}
            />
            <ConfirmDialog
              trigger={<Button variant="outline" size="sm"><Trash2Icon /> Delete</Button>}
              title={`Delete ${client.name}?`}
              description="Its token stops working immediately."
              onConfirm={() => del.mutate()}
            />
          </>
        }
      />

      {token && (
        <section className="mb-8 space-y-3 rounded-lg border p-4">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">New token</h2>
            <Button size="sm" variant="ghost" onClick={() => setToken(null)}>I have saved it</Button>
          </div>
          <TokenPanel clientId={client.id} token={token} />
        </section>
      )}

      <section className="mb-8 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold">Server access</h2>
            <p className="text-xs text-muted-foreground">Only enabled remote servers can be served through the gateway. Expand a server to turn off individual tools for this client.</p>
          </div>
          <div className="flex gap-2">
            {dirty && <Button size="sm" variant="ghost" onClick={() => setDraft(null)}>Discard</Button>}
            <Button size="sm" disabled={!dirty || save.isPending} onClick={() => save.mutate()}>{save.isPending ? 'Saving...' : 'Save access'}</Button>
          </div>
        </div>
        <AccessPicker servers={servers} value={access} onChange={setDraft} />
      </section>

      {!token && (
        <section className="space-y-3">
          <div>
            <h2 className="text-sm font-semibold">Connect a tool</h2>
            <p className="text-xs text-muted-foreground">Replace <span className="font-mono">&lt;TOKEN&gt;</span> with the client's token. Lost it? Rotate the token.</p>
          </div>
          <SnippetTabs clientId={client.id} />
        </section>
      )}
    </>
  )
}

export default function ClientDetailPage() {
  const { id = '' } = useParams()
  const client = useQuery({ queryKey: ['client', id], queryFn: () => api.get<Client>(`/api/clients/${id}`), retry: (n, e) => !(e instanceof ApiError && e.status === 404) && n < 2 })
  const servers = useQuery({ queryKey: ['mcp'], queryFn: () => api.get<McpServer[]>('/api/mcp') })
  if (client.isPending || servers.isPending) return <Skeleton className="h-60 w-full" />
  if (client.isError || servers.isError) {
    const e = client.error ?? servers.error!
    return (
      <EmptyState
        title={e instanceof ApiError && e.status === 404 ? 'Client not found' : "Couldn't load client"}
        description={e.message}
        action={<Button asChild variant="outline" size="sm"><Link to="/clients">Back to clients</Link></Button>}
      />
    )
  }
  return <Detail client={client.data} servers={servers.data} />
}
