import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { PencilIcon, RefreshCwIcon, Trash2Icon, TriangleAlertIcon } from 'lucide-react'
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { toast } from 'sonner'
import { AssignmentMatrix } from '@/components/assignment-matrix'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { StatusDot } from '@/components/status-dot'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api, ApiError } from '@/lib/api'
import { harnessLabel, timeAgo } from '@/lib/format'
import type { Device, ItemResult, Profile } from '@/lib/types'
import { conflictsOf, SyncStatus } from './list'

const NO_PROFILE = 'none'

function RenameButton({ device, onSave }: { device: Device; onSave: (name: string) => void }) {
  const [editing, setEditing] = useState(false)
  const [name, setName] = useState(device.name)
  if (!editing) {
    return (
      <Button variant="outline" size="sm" onClick={() => { setName(device.name); setEditing(true) }}>
        <PencilIcon /> Rename
      </Button>
    )
  }
  const submit = () => {
    const n = name.trim()
    if (n && n !== device.name) onSave(n)
    setEditing(false)
  }
  return (
    <form className="flex items-center gap-1" onSubmit={(e) => { e.preventDefault(); submit() }}>
      <Input autoFocus value={name} onChange={(e) => setName(e.target.value)} onKeyDown={(e) => e.key === 'Escape' && setEditing(false)} className="h-8 w-48" aria-label="Device name" />
      <Button type="submit" size="sm">Save</Button>
      <Button type="button" size="sm" variant="ghost" onClick={() => setEditing(false)}>Cancel</Button>
    </form>
  )
}

function Action({ r }: { r: ItemResult }) {
  if (r.action === 'error') return <StatusDot status="error" label="error" />
  if (r.action === 'conflict' || r.action === 'skipped') return <StatusDot status="warn" label={r.action} />
  return r.action
}

/** What the last sync left alone, and how to let the hub's version in. */
function Conflicts({ device }: { device: Device }) {
  const items = conflictsOf(device)
  if (items.length === 0) return null
  return (
    <section role="alert" className="mb-8 rounded-lg border border-warning/40 bg-warning/10 p-4 text-sm">
      <h2 className="flex items-center gap-2 font-medium">
        <TriangleAlertIcon className="size-4 shrink-0 text-warning" aria-hidden />
        {items.length === 1 ? '1 item was not applied' : `${items.length} items were not applied`}
      </h2>
      <p className="mt-1 max-w-prose">This machine has its own, different version, and Peek never overwrites those. To use the hub's version, remove or rename the one on the machine, then sync again.</p>
      <ul className="mt-2 space-y-1">
        {items.map((r) => (
          <li key={`${r.harness}:${r.kind}:${r.name}`}><span className="font-mono text-xs">{r.name}</span> in {harnessLabel(r.harness)}</li>
        ))}
      </ul>
    </section>
  )
}

function ReportTable({ device }: { device: Device }) {
  const report = device.lastReport
  if (!report) return <EmptyState title="No sync report yet" description="The device reports after its first sync." />
  const results = report.results ?? []
  return (
    <div className="space-y-2">
      <p className="text-xs text-muted-foreground">
        Revision <span className="font-mono">{report.revision.slice(0, 8)}</span>, CLI <span className="font-mono">{report.cliVersion}</span>, {timeAgo(device.lastSyncAt)}
      </p>
      {results.length === 0 ? (
        <p className="text-sm text-muted-foreground">Nothing was installed or changed.</p>
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Harness</TableHead>
                <TableHead>Kind</TableHead>
                <TableHead>Name</TableHead>
                <TableHead>Action</TableHead>
                <TableHead>Message</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {results.map((r, i) => (
                <TableRow key={i}>
                  <TableCell>{harnessLabel(r.harness)}</TableCell>
                  <TableCell>{r.kind}</TableCell>
                  <TableCell className="font-mono text-xs">{r.name}</TableCell>
                  <TableCell><Action r={r} /></TableCell>
                  <TableCell className="whitespace-normal text-xs text-muted-foreground">{r.message}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  )
}

export default function DeviceDetailPage() {
  const { id = '' } = useParams()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const key = ['devices', id]
  const device = useQuery({ queryKey: key, queryFn: () => api.get<Device>(`/api/devices/${id}`), refetchInterval: 15_000 })
  const profiles = useQuery({ queryKey: ['profiles'], queryFn: () => api.get<Profile[]>('/api/profiles'), staleTime: 30_000 })

  const patch = useMutation({
    mutationFn: (body: { name?: string; profileId?: string }) => api.patch<Device>(`/api/devices/${id}`, body),
    onSuccess: (d) => {
      qc.setQueryData(key, d)
      qc.invalidateQueries({ queryKey: ['devices'] })
      qc.invalidateQueries({ queryKey: ['matrix', 'device', id] })
      toast.success('Saved')
    },
    onError: (e) => toast.error(`Couldn't save device: ${e.message}`),
  })
  const sync = useMutation({
    mutationFn: () => api.post<{ connected: boolean }>(`/api/devices/${id}/sync`),
    onSuccess: (r) => (r.connected ? toast.success('Sync requested') : toast.info("This device isn't connected. It syncs as soon as it is back.")),
    onError: (e) => toast.error(`Couldn't request sync: ${e.message}`),
  })
  const revoke = useMutation({
    mutationFn: () => api.del(`/api/devices/${id}`),
    onSuccess: () => {
      qc.removeQueries({ queryKey: key })
      qc.invalidateQueries({ queryKey: ['devices'] })
      toast.success('Device revoked')
      navigate('/devices')
    },
    onError: (e) => toast.error(`Couldn't revoke device: ${e.message}`),
  })

  if (device.isPending) return <Skeleton className="h-40 w-full" />
  if (device.isError) {
    const gone = device.error instanceof ApiError && device.error.status === 404
    return (
      <EmptyState
        title={gone ? 'Device not found' : "Couldn't load device"}
        description={gone ? 'It may have been revoked.' : device.error.message}
        action={<Button asChild variant="outline" size="sm"><Link to="/devices">Back to devices</Link></Button>}
      />
    )
  }
  const d = device.data

  return (
    <>
      <PageHeader
        title={d.name}
        description={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <StatusDot status={d.online ? 'ok' : 'idle'} label={d.online ? 'Online' : `Offline, seen ${timeAgo(d.lastSeenAt)}`} />
            <SyncStatus d={d} />
            <span className="font-mono text-xs">{d.hostname} · {d.os}/{d.arch} · {d.cliVersion}</span>
          </span>
        }
        actions={
          <>
            <RenameButton device={d} onSave={(name) => patch.mutate({ name })} />
            <Button variant="outline" size="sm" disabled={sync.isPending} onClick={() => sync.mutate()}>
              <RefreshCwIcon /> Sync now
            </Button>
            <ConfirmDialog
              trigger={<Button variant="outline" size="sm"><Trash2Icon /> Revoke</Button>}
              title={`Revoke ${d.name}?`}
              description="The device loses access immediately and its assignments are deleted. Skills and MCP entries already installed stay on the machine until you run peek logout there."
              confirmLabel="Revoke"
              onConfirm={() => revoke.mutate()}
            />
          </>
        }
      />

      <div className="mb-8 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
        <label className="flex items-center gap-2">
          <span className="text-muted-foreground">Profile</span>
          <Select value={d.profileId ?? NO_PROFILE} onValueChange={(v) => patch.mutate({ profileId: v === NO_PROFILE ? '' : v })}>
            <SelectTrigger size="sm" className="w-48" aria-label="Profile">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={NO_PROFILE}>No profile</SelectItem>
              {(profiles.data ?? []).map((p) => (
                <SelectItem key={p.id} value={p.id}>
                  {p.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </label>
        <span className="flex items-center gap-1.5">
          <span className="text-muted-foreground">Harnesses</span>
          {d.harnesses.length === 0 ? 'none' : d.harnesses.map((h) => <Badge key={h} variant="outline" className="font-normal">{harnessLabel(h)}</Badge>)}
        </span>
      </div>

      <Conflicts device={d} />

      <section className="mb-8">
        <h2 className="mb-1 text-sm font-semibold">Assignments</h2>
        <p className="mb-3 text-xs text-muted-foreground">{d.profileId ? 'Inherit follows the profile. On and Off override it for this device.' : 'Switch on what each harness on this machine should get.'}</p>
        <AssignmentMatrix scope="device" scopeId={id} profileId={d.profileId} />
      </section>

      <section>
        <h2 className="mb-3 text-sm font-semibold">Last sync report</h2>
        <ReportTable device={d} />
      </section>
    </>
  )
}
