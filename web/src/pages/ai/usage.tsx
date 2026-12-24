import { useQuery } from '@tanstack/react-query'
import { ChartColumnIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { Link } from 'react-router'
import { DailyBars, fillDays } from '@/components/daily-bars'
import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { formatCompact, formatUsd } from '@/lib/format'
import type { AiPrice, UsageResponse, UsageRow } from '@/lib/types'

const RANGES = [7, 30, 90] as const

const useUsage = (days: number, groupBy: 'day' | 'model' | 'device') =>
  useQuery({ queryKey: ['ai', 'usage', days, groupBy], queryFn: () => api.get<UsageResponse>(`/api/ai/usage?days=${days}&groupBy=${groupBy}`), refetchInterval: 30_000 })

function Stat({ label, value, hint }: { label: string; value: ReactNode; hint?: ReactNode }) {
  return (
    <div>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="font-medium tabular-nums">{value}</dd>
      {hint && <dd className="text-xs text-muted-foreground">{hint}</dd>}
    </div>
  )
}

function Panel({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-3">
      <h3 className="text-sm font-medium">{title}</h3>
      {children}
    </section>
  )
}

function UsageTable({ rows, label, unpriced }: { rows: UsageRow[]; label: string; /** Rows whose cost is unknown because the model has no price. */ unpriced?: ReadonlySet<string> }) {
  const errors = rows.some((r) => r.errors > 0)
  return (
    <div className="rounded-lg border">
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{label}</TableHead>
          <TableHead className="text-right">Requests</TableHead>
          <TableHead className="text-right">Input tokens</TableHead>
          <TableHead className="text-right">Output tokens</TableHead>
          <TableHead className="text-right">Cache read</TableHead>
          <TableHead className="text-right">Cache write</TableHead>
          {errors && <TableHead className="text-right">Errors</TableHead>}
          <TableHead className="text-right">Cost</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((r) => (
          <TableRow key={r.key}>
            <TableCell className="max-w-64 truncate font-medium" title={r.key}>{r.key}</TableCell>
            <TableCell className="text-right tabular-nums">{r.requests.toLocaleString()}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.inputTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.outputTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.cacheReadTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.cacheCreationTokens)}</TableCell>
            {errors && <TableCell className="text-right tabular-nums">{r.errors ? <span className="text-destructive">{r.errors}</span> : 0}</TableCell>}
            <TableCell className="text-right font-mono text-xs tabular-nums">{unpriced?.has(r.key) ? <span className="font-sans text-muted-foreground">No price set</span> : formatUsd(r.cost)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
    </div>
  )
}

export default function UsageTab() {
  const [days, setDays] = useState<number>(7)
  const [showTable, setShowTable] = useState(false)
  const byDay = useUsage(days, 'day')
  const byModel = useUsage(days, 'model')
  const byDevice = useUsage(days, 'device')
  const prices = useQuery({ queryKey: ['ai', 'prices'], queryFn: () => api.get<AiPrice[]>('/api/ai/prices'), staleTime: 30_000 })

  if (byDay.isPending || byModel.isPending || byDevice.isPending) return <Skeleton className="h-80 w-full" />
  const err = byDay.error ?? byModel.error ?? byDevice.error
  if (err) return <EmptyState title="Couldn't load usage" description={err.message} />
  const t = byDay.data!.totals
  const priced = new Set((prices.data ?? []).map((p) => p.model))
  const unpriced = new Set(prices.data ? byModel.data!.rows.filter((r) => r.cost === 0 && r.inputTokens + r.outputTokens > 0 && !priced.has(r.key)).map((r) => r.key) : [])
  const points = fillDays(byDay.data!.rows.map((r) => ({ day: r.key, requests: r.requests, cost: r.cost })), days)

  return (
    <div className="space-y-8">
      <div className="flex items-center gap-1" role="group" aria-label="Time range">
        {RANGES.map((r) => (
          <Button key={r} size="sm" variant={days === r ? 'secondary' : 'ghost'} aria-pressed={days === r} onClick={() => setDays(r)}>{r} days</Button>
        ))}
      </div>
      {t.requests === 0 ? (
        <EmptyState icon={ChartColumnIcon} title="No traffic yet" description={`No requests went through the proxy in the last ${days} days.`} />
      ) : (
        <>
          <dl className="flex flex-wrap gap-x-10 gap-y-3 text-sm">
            <Stat label="Requests" value={t.requests.toLocaleString()} />
            <Stat
              label="Cost"
              value={formatUsd(t.cost)}
              hint={unpriced.size > 0 && <><Link to="/ai?tab=models" className="underline underline-offset-2">{unpriced.size === 1 ? '1 model has' : `${unpriced.size} models have`} no price</Link></>}
            />
            {t.errors > 0 && <Stat label="Errors" value={t.errors.toLocaleString()} />}
          </dl>
          <Panel title="Requests per day">
            <DailyBars data={points} />
            <Button variant="link" size="sm" className="h-auto p-0" onClick={() => setShowTable((s) => !s)}>{showTable ? 'Hide table' : 'Show as table'}</Button>
            {showTable && <UsageTable rows={byDay.data!.rows} label="Day" />}
          </Panel>
          <Panel title="By model"><UsageTable rows={byModel.data!.rows} label="Model" unpriced={unpriced} /></Panel>
          <Panel title="By device"><UsageTable rows={byDevice.data!.rows} label="Device" /></Panel>
        </>
      )}
    </div>
  )
}
