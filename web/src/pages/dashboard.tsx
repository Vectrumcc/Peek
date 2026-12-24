import { useQuery } from '@tanstack/react-query'
import { CheckCircle2Icon, CircleIcon, TriangleAlertIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { CodeBlock } from '@/components/code-block'
import { DailyBars, fillDays } from '@/components/daily-bars'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { StatusDot } from '@/components/status-dot'
import { Skeleton } from '@/components/ui/skeleton'
import { api } from '@/lib/api'
import { formatUsd, timeAgo } from '@/lib/format'
import type { Dashboard } from '@/lib/types'
import { conflictLabel } from '@/pages/devices/list'

function Tile({ label, value, hint, to }: { label: string; value: ReactNode; hint?: string; to: string }) {
  return (
    <Link to={to} className="rounded-lg border p-4 outline-none transition-colors hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring">
      <p className="text-xs text-muted-foreground">{label}</p>
      <p className="mt-1 text-2xl font-semibold tracking-tight tabular-nums">{value}</p>
      {hint && <p className="mt-0.5 text-xs text-muted-foreground">{hint}</p>}
    </Link>
  )
}

function Step({ n, done, children }: { n: number; done?: boolean; children: ReactNode }) {
  return (
    <li className="flex gap-3">
      {done ? <CheckCircle2Icon className="mt-0.5 size-4 shrink-0 text-success" aria-label="Done" /> : <CircleIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-label="To do" />}
      <div className="min-w-0 flex-1 space-y-2 text-sm">
        <p><span className="sr-only">Step {n}: </span>{children}</p>
      </div>
    </li>
  )
}

function Checklist({ d }: { d: Dashboard }) {
  const { mcp, skill, device, assigned } = d.checklist
  const link = 'font-medium underline-offset-4 hover:underline'
  return (
    <section className="space-y-4 rounded-lg border p-4">
      <div>
        <h2 className="text-sm font-medium">Get started</h2>
        <p className="text-xs text-muted-foreground">From an empty hub to skills and MCP servers on your first machine.</p>
      </div>
      <ol className="space-y-4">
        <Step n={1} done={mcp}><Link to="/mcp-servers" className={link}>Add an MCP server</Link></Step>
        <Step n={2} done={skill}><Link to="/skills" className={link}>Add a skill</Link></Step>
        <Step n={3} done={device}>
          Install the CLI on a machine and log in
          {!device && <CodeBlock code={d.installCommand} className="mt-2" />}
        </Step>
        <Step n={4} done={device}><Link to="/devices" className={link}>Approve the device</Link> with the code the CLI shows</Step>
        <Step n={5} done={assigned}><Link to="/devices" className={link}>Choose what the device gets</Link> on its page, then the CLI syncs it</Step>
      </ol>
    </section>
  )
}

export default function DashboardPage() {
  const q = useQuery({ queryKey: ['dashboard'], queryFn: () => api.get<Dashboard>('/api/dashboard'), refetchInterval: 30_000 })
  if (q.isPending) return <><PageHeader title="Dashboard" /><Skeleton className="h-96 w-full" /></>
  if (q.isError) return <><PageHeader title="Dashboard" /><EmptyState title="Couldn't load dashboard" description={q.error.message} /></>
  const d = q.data
  const setupDone = d.checklist.mcp && d.checklist.skill && d.checklist.device && d.checklist.assigned
  const week = fillDays(d.usage7d, 7)
  const requests = week.reduce((s, p) => s + p.requests, 0)
  const cost = week.reduce((s, p) => s + p.cost, 0)
  const errors = d.syncErrors ?? []
  const syncs = d.recentSyncs ?? []

  return (
    <>
      <PageHeader title="Dashboard" description="Fleet health at a glance." />
      <div className="space-y-6">
        {errors.length > 0 && (
          <section role="alert" className="rounded-lg border border-destructive/40 bg-destructive/10 p-4">
            <h2 className="flex items-center gap-2 text-sm font-medium"><TriangleAlertIcon className="size-4 text-destructive" aria-hidden /> {errors.length === 1 ? '1 device failed its last sync' : `${errors.length} devices failed their last sync`}</h2>
            <ul className="mt-2 space-y-1 text-sm">
              {errors.map((e) => (
                <li key={e.deviceId} className="flex flex-wrap gap-x-2">
                  <Link to={`/devices/${e.deviceId}`} className="font-medium hover:underline">{e.name}</Link>
                  <span className="text-muted-foreground">{timeAgo(e.lastSyncAt)}</span>
                  {e.message && <span className="w-full font-mono text-xs text-muted-foreground sm:w-auto">{e.message}</span>}
                </li>
              ))}
            </ul>
          </section>
        )}

        {!setupDone && <Checklist d={d} />}

        <div className="grid grid-cols-2 gap-3 lg:grid-cols-5">
          <Tile to="/devices" label="Devices" value={d.counts.devices} hint={`${d.counts.devicesOnline} online`} />
          <Tile to="/skills" label="Skills" value={d.counts.skills} />
          <Tile to="/mcp-servers" label="MCP servers" value={d.counts.mcps} />
          <Tile to="/clients" label="Clients" value={d.counts.clients} />
          <Tile to="/ai" label="AI accounts" value={d.counts.aiAccounts} />
        </div>

        <div className="grid gap-6 lg:grid-cols-2">
          <section className="space-y-3 rounded-lg border p-4">
            <div className="flex items-baseline justify-between gap-3">
              <h2 className="text-sm font-medium">AI proxy, last 7 days</h2>
              <Link to="/ai?tab=usage" className="text-xs text-muted-foreground hover:underline">Details</Link>
            </div>
            <div className="flex gap-8">
              <div><p className="text-xs text-muted-foreground">Requests</p><p className="text-2xl font-semibold tracking-tight tabular-nums">{requests.toLocaleString()}</p></div>
              <div><p className="text-xs text-muted-foreground">Cost</p><p className="text-2xl font-semibold tracking-tight tabular-nums">{formatUsd(cost)}</p></div>
            </div>
            <DailyBars data={week} compact />
          </section>

          <section className="space-y-3 rounded-lg border p-4">
            <h2 className="text-sm font-medium">Recent syncs</h2>
            {syncs.length === 0 ? (
              <p className="text-sm text-muted-foreground">No device has synced yet.</p>
            ) : (
              <ul className="divide-y">
                {syncs.map((s) => (
                  <li key={s.deviceId} className="flex items-center justify-between gap-3 py-2 text-sm">
                    <Link to={`/devices/${s.deviceId}`} className="truncate font-medium hover:underline">{s.name}</Link>
                    <span className="flex shrink-0 items-center gap-3">
                      {s.ok && s.conflicts > 0 ? <StatusDot status="warn" label={conflictLabel(s.conflicts)} /> : <StatusDot status={s.ok ? 'ok' : 'error'} label={s.ok ? 'OK' : 'Failed'} />}
                      <span className="w-20 text-right text-muted-foreground">{timeAgo(s.lastSyncAt)}</span>
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </div>
      </div>
    </>
  )
}
