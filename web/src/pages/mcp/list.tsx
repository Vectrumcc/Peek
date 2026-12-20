import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BracesIcon, PlusIcon, ServerIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { Link, useNavigate } from 'react-router'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { StatusDot } from '@/components/status-dot'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import { api } from '@/lib/api'
import type { McpBody, McpImportResult, McpServer } from '@/lib/types'
import { McpForm } from './form'

export function McpStatus({ s }: { s: McpServer }) {
  if (!s.enabled) return <StatusDot status="idle" label="Disabled" />
  if (s.mode === 'local') return <StatusDot status="idle" label="On devices" />
  if (s.status === 'ok') return <StatusDot status="ok" label="Connected" />
  if (s.status === 'needs_reauth') return <StatusDot status="warn" label="Sign-in needed" />
  if (s.status === 'error') return <StatusDot status="error" label="Error" />
  return <StatusDot status="idle" label="Not tested" />
}

function AddDialog({ trigger }: { trigger: ReactNode }) {
  const [open, setOpen] = useState(false)
  const qc = useQueryClient()
  const navigate = useNavigate()
  const create = useMutation({
    mutationFn: (b: McpBody) => api.post<McpServer>('/api/mcp', b),
    onSuccess: (s) => {
      qc.invalidateQueries({ queryKey: ['mcp'] })
      toast.success(`Added ${s.name}`)
      setOpen(false)
      navigate(`/mcp-servers/${s.id}`)
    },
    onError: (e) => toast.error(`Couldn't add server: ${e.message}`),
  })
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Add MCP server</DialogTitle>
          <DialogDescription>Choose where it runs and how to reach it.</DialogDescription>
        </DialogHeader>
        <McpForm submitLabel="Add server" pending={create.isPending} onSubmit={(b) => create.mutate(b)} />
      </DialogContent>
    </Dialog>
  )
}

const PLACEHOLDER = `{
  "mcpServers": {
    "github": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": { "GITHUB_TOKEN": "..." }
    }
  }
}`

function PasteDialog({ trigger }: { trigger: ReactNode }) {
  const [open, setOpen] = useState(false)
  const [text, setText] = useState('')
  const qc = useQueryClient()
  const imp = useMutation({
    mutationFn: () => api.post<McpImportResult>('/api/mcp/import-json', { json: text }),
    onSuccess: (r) => {
      qc.invalidateQueries({ queryKey: ['mcp'] })
      if (r.created.length) toast.success(`Imported ${r.created.length} server${r.created.length === 1 ? '' : 's'}`)
    },
    onError: (e) => toast.error(`Import failed: ${e.message}`),
  })
  const close = (o: boolean) => {
    setOpen(o)
    if (!o) {
      setText('')
      imp.reset()
    }
  }
  const r = imp.data
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Paste JSON</DialogTitle>
          <DialogDescription>
            Paste a <span className="font-mono">{'{"mcpServers": {...}}'}</span> config, or just the map of servers. Imported servers are remote (run on the hub).
          </DialogDescription>
        </DialogHeader>
        {r ? (
          <div className="space-y-3 text-sm">
            <p>
              <span className="font-medium">{r.created.length}</span> created, <span className="font-medium">{r.skipped.length}</span> skipped, <span className="font-medium">{r.renamed.length}</span> renamed.
            </p>
            {r.created.length > 0 && (
              <ul className="space-y-1">
                {r.created.map((s) => (
                  <li key={s.id}>
                    <Link to={`/mcp-servers/${s.id}`} className="font-mono hover:underline">{s.name}</Link>
                  </li>
                ))}
              </ul>
            )}
            {r.renamed.length > 0 && (
              <ul className="space-y-1 text-muted-foreground">
                {r.renamed.map((x) => (
                  <li key={x.from}>
                    <span className="font-mono">{x.from}</span> renamed to <span className="font-mono">{x.to}</span>
                  </li>
                ))}
              </ul>
            )}
            {r.skipped.length > 0 && (
              <ul className="space-y-1 text-muted-foreground">
                {r.skipped.map((x) => (
                  <li key={x.name}>
                    <span className="font-mono">{x.name}</span> skipped: {x.reason}
                  </li>
                ))}
              </ul>
            )}
            <Button variant="outline" onClick={() => close(false)}>Done</Button>
          </div>
        ) : (
          <div className="space-y-3">
            <Textarea value={text} onChange={(e) => setText(e.target.value)} rows={12} placeholder={PLACEHOLDER} className="font-mono text-[13px]" spellCheck={false} aria-label="MCP servers JSON" />
            <Button disabled={!text.trim() || imp.isPending} onClick={() => imp.mutate()}>
              {imp.isPending ? 'Importing...' : 'Import'}
            </Button>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

export default function McpListPage() {
  const servers = useQuery({ queryKey: ['mcp'], queryFn: () => api.get<McpServer[]>('/api/mcp'), refetchInterval: 15_000 })
  const add = <AddDialog trigger={<Button size="sm"><PlusIcon /> Add server</Button>} />
  const paste = <PasteDialog trigger={<Button size="sm" variant="outline"><BracesIcon /> Paste JSON</Button>} />
  return (
    <>
      <PageHeader title="MCP servers" description="Upstream tools, run on the hub or on each device." actions={<>{paste}{add}</>} />
      {servers.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : servers.isError ? (
        <EmptyState title="Couldn't load MCP servers" description={servers.error.message} />
      ) : servers.data.length === 0 ? (
        <EmptyState icon={ServerIcon} title="No MCP servers yet" description="Add a server, or paste the JSON config you already use." action={add} />
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Server</TableHead>
                <TableHead>Runs</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Tools</TableHead>
                <TableHead>Used by</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {servers.data.map((s) => (
                <TableRow key={s.id}>
                  <TableCell>
                    <Link to={`/mcp-servers/${s.id}`} className="font-mono text-sm font-medium hover:underline">{s.name}</Link>
                    <div className="max-w-xs truncate font-mono text-xs text-muted-foreground">{s.transport === 'http' ? s.url : [s.command, ...s.args].join(' ')}</div>
                  </TableCell>
                  <TableCell>
                    <Badge variant="outline" className="font-normal">{s.mode === 'remote' ? 'Hub' : 'Device'} · {s.transport}</Badge>
                  </TableCell>
                  <TableCell><McpStatus s={s} /></TableCell>
                  <TableCell className="text-sm">{s.tools.length || <span className="text-muted-foreground">-</span>}</TableCell>
                  <TableCell className="text-sm text-muted-foreground">
                    {s.usedBy.devices} device{s.usedBy.devices === 1 ? '' : 's'}, {s.usedBy.clients} client{s.usedBy.clients === 1 ? '' : 's'}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </>
  )
}
