import { useQuery } from '@tanstack/react-query'
import { MonitorIcon } from 'lucide-react'
import { Link } from 'react-router'
import { CodeBlock } from '@/components/code-block'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { StatusDot } from '@/components/status-dot'
import { Badge } from '@/components/ui/badge'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { harnessLabel, timeAgo } from '@/lib/format'
import type { Dashboard, Device, Profile } from '@/lib/types'

export function SyncStatus({ d }: { d: Device }) {
  if (d.lastSyncAt == null) return <StatusDot status="idle" label="Not synced yet" />
  return d.lastSyncOk ? <StatusDot status="ok" label="Synced" /> : <StatusDot status="error" label="Sync failed" />
}

function InstallHint() {
  const dash = useQuery({ queryKey: ['dashboard'], queryFn: () => api.get<Dashboard>('/api/dashboard'), staleTime: 30_000 })
  return dash.data ? <CodeBlock code={dash.data.installCommand} className="w-full max-w-xl text-left" /> : <Skeleton className="h-12 w-full max-w-xl" />
}

export default function DevicesListPage() {
  const devices = useQuery({ queryKey: ['devices'], queryFn: () => api.get<Device[]>('/api/devices'), refetchInterval: 15_000 })
  const profiles = useQuery({ queryKey: ['profiles'], queryFn: () => api.get<Profile[]>('/api/profiles'), staleTime: 30_000 })
  const profileName = new Map((profiles.data ?? []).map((p) => [p.id, p.name]))

  return (
    <>
      <PageHeader title="Devices" description="Machines running the Peek CLI (peek)." />
      {devices.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : devices.isError ? (
        <EmptyState title="Couldn't load devices" description={devices.error.message} />
      ) : devices.data.length === 0 ? (
        <EmptyState
          icon={MonitorIcon}
          title="No devices yet"
          description="Run this on a Linux machine, then approve it here."
          action={<InstallHint />}
        />
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Device</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Harnesses</TableHead>
                <TableHead>Profile</TableHead>
                <TableHead>Last sync</TableHead>
                <TableHead>CLI</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {devices.data.map((d) => (
                <TableRow key={d.id}>
                  <TableCell>
                    <Link to={`/devices/${d.id}`} className="font-medium hover:underline">
                      {d.name}
                    </Link>
                    <div className="font-mono text-xs text-muted-foreground">{d.hostname}</div>
                  </TableCell>
                  <TableCell>
                    <StatusDot status={d.online ? 'ok' : 'idle'} label={d.online ? 'Online' : 'Offline'} />
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      {d.harnesses.length === 0 ? <span className="text-sm text-muted-foreground">none</span> : d.harnesses.map((h) => (
                        <Badge key={h} variant="outline" className="font-normal">
                          {harnessLabel(h)}
                        </Badge>
                      ))}
                    </div>
                  </TableCell>
                  <TableCell className="text-sm">{(d.profileId && profileName.get(d.profileId)) || <span className="text-muted-foreground">None</span>}</TableCell>
                  <TableCell>
                    <SyncStatus d={d} />
                    <div className="text-xs text-muted-foreground">{timeAgo(d.lastSyncAt)}</div>
                  </TableCell>
                  <TableCell className="font-mono text-xs">{d.cliVersion}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </>
  )
}
