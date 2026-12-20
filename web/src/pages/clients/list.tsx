import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { KeyRoundIcon, PlusIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { timeAgo } from '@/lib/format'
import type { Client, ClientCreated, McpServer } from '@/lib/types'
import { AccessPicker, accessToBody, type Access } from './access-picker'
import { TokenPanel } from './token-panel'

function CreateDialog({ open, setOpen }: { open: boolean; setOpen: (o: boolean) => void }) {
  const [name, setName] = useState('')
  const [access, setAccess] = useState<Access>({})
  const qc = useQueryClient()
  const servers = useQuery({ queryKey: ['mcp'], queryFn: () => api.get<McpServer[]>('/api/mcp'), enabled: open })
  const create = useMutation({
    mutationFn: () => api.post<ClientCreated>('/api/clients', { name: name.trim(), servers: accessToBody(access) }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['clients'] }),
    onError: (e) => toast.error(`Couldn't create client: ${e.message}`),
  })
  const created = create.data
  const onOpenChange = (o: boolean) => {
    setOpen(o)
    if (!o) {
      setName('')
      setAccess({})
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
        // The token is shown once: only the explicit Done button may dismiss it.
        onEscapeKeyDown={(e) => created && e.preventDefault()}
        onInteractOutside={(e) => created && e.preventDefault()}
      >
        {created ? (
          <>
            <DialogHeader>
              <DialogTitle>Client created</DialogTitle>
              <DialogDescription>
                Connect <span className="font-medium">{created.name}</span> to the gateway with this token.
              </DialogDescription>
            </DialogHeader>
            <TokenPanel clientId={created.id} token={created.token} />
            <div className="flex gap-2">
              <Button asChild variant="outline"><Link to={`/clients/${created.id}`}>Open client</Link></Button>
              <Button onClick={() => onOpenChange(false)}>Done</Button>
            </div>
          </>
        ) : (
          <>
            <DialogHeader>
              <DialogTitle>Create client</DialogTitle>
              <DialogDescription>A client is a token for a tool outside your devices (an IDE, a script) to use hub-hosted MCP servers through the gateway.</DialogDescription>
            </DialogHeader>
            <form onSubmit={submit} className="space-y-4">
              <div className="space-y-1.5">
                <Label htmlFor="client-name">Name</Label>
                <Input id="client-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="Cursor on laptop" maxLength={100} autoFocus />
              </div>
              <div className="space-y-1.5">
                <Label>Servers it can use</Label>
                {servers.isPending ? <Skeleton className="h-20 w-full" /> : servers.isError ? <p className="text-sm text-destructive">Couldn't load servers: {servers.error.message}</p> : <AccessPicker servers={servers.data} value={access} onChange={setAccess} />}
              </div>
              <Button type="submit" disabled={!name.trim() || create.isPending}>{create.isPending ? 'Creating...' : 'Create client'}</Button>
            </form>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

export default function ClientsListPage() {
  const clients = useQuery({ queryKey: ['clients'], queryFn: () => api.get<Client[]>('/api/clients') })
  const [creating, setCreating] = useState(false)
  const add = <Button size="sm" onClick={() => setCreating(true)}><PlusIcon /> Create client</Button>
  return (
    <>
      {/* One dialog instance outside the list/empty conditional so the one-time token survives the list refetch. */}
      <CreateDialog open={creating} setOpen={setCreating} />
      <PageHeader title="Clients" description="Tokens for tools that use your MCP servers through the gateway." actions={clients.data?.length ? add : undefined} />
      {clients.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : clients.isError ? (
        <EmptyState title="Couldn't load clients" description={clients.error.message} />
      ) : clients.data.length === 0 ? (
        <EmptyState icon={KeyRoundIcon} title="No clients yet" description="Create one to get a token and a ready-to-paste config for your tool." action={add} />
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Client</TableHead>
                <TableHead>Servers</TableHead>
                <TableHead>Last used</TableHead>
                <TableHead>Created</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {clients.data.map((c) => (
                <TableRow key={c.id}>
                  <TableCell><Link to={`/clients/${c.id}`} className="font-medium hover:underline">{c.name}</Link></TableCell>
                  <TableCell className="max-w-xs truncate font-mono text-xs">{c.servers.length ? c.servers.map((s) => s.name).join(', ') : <span className="font-sans text-sm text-muted-foreground">None</span>}</TableCell>
                  <TableCell className="text-sm text-muted-foreground">{timeAgo(c.lastUsedAt)}</TableCell>
                  <TableCell className="text-sm text-muted-foreground">{timeAgo(c.createdAt)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </>
  )
}
