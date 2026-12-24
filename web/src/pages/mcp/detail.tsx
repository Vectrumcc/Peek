import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { PlugZapIcon, Trash2Icon } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ItemAssignments } from '@/components/item-assignments'
import { PageHeader } from '@/components/page-header'
import { StatusDot } from '@/components/status-dot'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api, ApiError } from '@/lib/api'
import type { McpBody, McpServer, McpTool } from '@/lib/types'
import { McpForm } from './form'
import { OAuthCard } from './oauth-card'

function ToolsTable({ server, tools }: { server: McpServer; tools: McpTool[] }) {
  const qc = useQueryClient()
  const save = useMutation({
    mutationFn: (disabledTools: string[]) => api.put<McpServer>(`/api/mcp/${server.id}/tools`, { disabledTools }),
    onSuccess: (s) => {
      qc.setQueryData(['mcp', server.id], s)
      qc.invalidateQueries({ queryKey: ['mcp'], exact: true })
    },
    onError: (e) => toast.error(`Couldn't update tools: ${e.message}`),
  })
  const off = new Set(server.disabledTools)
  const toggle = (name: string, on: boolean) => {
    const next = new Set(off)
    if (on) next.delete(name)
    else next.add(name)
    save.mutate([...next])
  }
  return (
    <div className="rounded-lg border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Tool</TableHead>
            <TableHead>Description</TableHead>
            <TableHead className="w-20 text-right">Enabled</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {tools.map((t) => (
            <TableRow key={t.name}>
              <TableCell className="font-mono text-sm">{t.name}</TableCell>
              <TableCell className="max-w-lg whitespace-normal text-sm text-muted-foreground">{t.description}</TableCell>
              <TableCell className="text-right">
                <Switch size="sm" checked={!off.has(t.name)} disabled={save.isPending} onCheckedChange={(v) => toggle(t.name, v)} aria-label={`Enable ${t.name}`} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function Detail({ server }: { server: McpServer }) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const [tested, setTested] = useState<McpTool[] | null>(null)
  const [formKey, setFormKey] = useState(0)
  const remote = server.mode === 'remote'
  const refresh = () => {
    qc.invalidateQueries({ queryKey: ['mcp', server.id] })
    qc.invalidateQueries({ queryKey: ['mcp'], exact: true })
  }
  const test = useMutation({
    mutationFn: () => api.post<{ tools: McpTool[] }>(`/api/mcp/${server.id}/test`),
    onSuccess: (r) => {
      setTested(r.tools)
      toast.success(`Connected: ${r.tools.length} tool${r.tools.length === 1 ? '' : 's'}`)
      refresh()
    },
    onError: (e) => {
      toast.error(`Test failed: ${e.message}`)
      refresh()
    },
  })
  // A server that was just added is tested once, so its tools show up without another click.
  const location = useLocation()
  const autoTest = useRef(Boolean((location.state as { test?: boolean } | null)?.test))
  useEffect(() => {
    if (!autoTest.current) return
    autoTest.current = false
    navigate(location.pathname, { replace: true, state: null }) // not again on reload
    test.mutate()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  const update = useMutation({
    mutationFn: (b: Partial<McpBody>) => api.patch<McpServer>(`/api/mcp/${server.id}`, b),
    onSuccess: (s) => {
      qc.setQueryData(['mcp', server.id], s)
      qc.invalidateQueries({ queryKey: ['mcp'], exact: true })
      setTested(null)
      toast.success('Saved')
    },
    onError: (e) => toast.error(`Couldn't save: ${e.message}`),
  })
  const del = useMutation({
    mutationFn: () => api.del(`/api/mcp/${server.id}`),
    onSuccess: () => {
      qc.removeQueries({ queryKey: ['mcp', server.id] })
      qc.invalidateQueries({ queryKey: ['mcp'] })
      toast.success(`Deleted ${server.name}`)
      navigate('/mcp-servers')
    },
    onError: (e) => toast.error(`Couldn't delete: ${e.message}`),
  })

  const tools = tested ?? server.tools
  const { devices, clients } = server.usedBy
  const status = !server.enabled ? <StatusDot status="idle" label="Disabled" /> : !remote ? <StatusDot status="idle" label="Runs on devices" /> : server.status === 'ok' ? <StatusDot status="ok" label="Connected" /> : server.status === 'needs_reauth' ? <StatusDot status="warn" label="Sign-in needed" /> : server.status === 'error' ? <StatusDot status="error" label="Error" /> : <StatusDot status="idle" label="Not tested yet" />

  return (
    <>
      <PageHeader
        title={server.name}
        description={
          <span className="flex flex-wrap items-center gap-2">
            <Badge variant="outline" className="font-normal">{remote ? 'Remote (hub)' : 'Local (device)'}</Badge>
            <Badge variant="outline" className="font-normal">{server.transport}</Badge>
          </span>
        }
        actions={
          <>
            <label className="flex items-center gap-2 text-sm">
              <Switch checked={server.enabled} disabled={update.isPending} onCheckedChange={(v) => update.mutate({ enabled: v })} aria-label="Enabled" />
              Enabled
            </label>
            <ConfirmDialog
              trigger={<Button variant="outline" size="sm"><Trash2Icon /> Delete</Button>}
              title={`Delete ${server.name}?`}
              description={`It is used by ${devices} device${devices === 1 ? '' : 's'} and ${clients} client${clients === 1 ? '' : 's'}; they lose access on their next sync.`}
              onConfirm={() => del.mutate()}
            />
          </>
        }
      />

      {remote && server.auth === 'oauth' && <OAuthCard server={server} />}

      <ItemAssignments kind="mcp" id={server.id} name={server.name} />

      <section className="mb-8 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold">Status and tools</h2>
            <div className="mt-1">{status}</div>
          </div>
          {remote && (
            <Button size="sm" variant="outline" disabled={test.isPending || !server.enabled} onClick={() => test.mutate()}>
              <PlugZapIcon /> {test.isPending ? 'Testing...' : 'Test connection'}
            </Button>
          )}
        </div>
        {remote && server.status === 'error' && server.lastError && (
          <p className="rounded-md border border-destructive/30 bg-destructive/5 p-2.5 font-mono text-xs text-destructive">{server.lastError}</p>
        )}
        {server.toolsError && (
          <p role="alert" className="rounded-md border border-warning/40 bg-warning/5 p-2.5 text-xs text-foreground">
            <span className="font-medium">Tool settings couldn't be read.</span> <span className="font-mono">{server.toolsError}</span>
          </p>
        )}
        {tools.length > 0 ? (
          remote ? (
            <ToolsTable server={server} tools={tools} />
          ) : (
            <>
              <div className="rounded-lg border">
                <Table>
                  <TableHeader><TableRow><TableHead>Tool</TableHead><TableHead>Description</TableHead></TableRow></TableHeader>
                  <TableBody>
                    {tools.map((t) => (
                      <TableRow key={t.name}>
                        <TableCell className="font-mono text-sm">{t.name}</TableCell>
                        <TableCell className="whitespace-normal text-sm text-muted-foreground">{t.description}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            </>
          )
        ) : remote ? (
          <p className="text-sm text-muted-foreground">{test.isPending ? 'Connecting to list its tools...' : 'No tools known yet. Test the connection to list them.'}</p>
        ) : (
          <p className="text-sm text-muted-foreground">Local servers run on devices, so tools are discovered there and not by the hub.</p>
        )}
      </section>

      <section className="max-w-xl space-y-3">
        <h2 className="text-sm font-semibold">Configuration</h2>
        <McpForm key={formKey} initial={server} submitLabel="Save changes" pending={update.isPending} onSubmit={(b) => update.mutate(b, { onSuccess: () => setFormKey((k) => k + 1) })} />
      </section>
    </>
  )
}

export default function McpDetailPage() {
  const { id = '' } = useParams()
  const q = useQuery({ queryKey: ['mcp', id], queryFn: () => api.get<McpServer>(`/api/mcp/${id}`), retry: (n, e) => !(e instanceof ApiError && e.status === 404) && n < 2 })
  if (q.isPending) return <Skeleton className="h-60 w-full" />
  if (q.isError) {
    return (
      <EmptyState
        title={q.error instanceof ApiError && q.error.status === 404 ? 'Server not found' : "Couldn't load server"}
        description={q.error.message}
        action={<Button asChild variant="outline" size="sm"><Link to="/mcp-servers">Back to MCP servers</Link></Button>}
      />
    )
  }
  return <Detail server={q.data} />
}
