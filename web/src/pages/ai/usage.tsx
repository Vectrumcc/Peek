import { useQuery } from '@tanstack/react-query'
import { ChartColumnIcon } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { Bar, BarChart, LabelList, XAxis, YAxis } from 'recharts'
import { DailyBars, fillDays } from '@/components/daily-bars'
import { EmptyState } from '@/components/empty-state'
import { Button } from '@/components/ui/button'
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from '@/components/ui/chart'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { formatCompact, formatUsd } from '@/lib/format'
import type { UsageResponse, UsageRow } from '@/lib/types'

const RANGES = [7, 30, 90] as const
const costConfig = { cost: { label: 'Cost', color: 'var(--primary)' } } satisfies ChartConfig

const useUsage = (days: number, groupBy: 'day' | 'model' | 'device') =>
  useQuery({ queryKey: ['ai', 'usage', days, groupBy], queryFn: () => api.get<UsageResponse>(`/api/ai/usage?days=${days}&groupBy=${groupBy}`), refetchInterval: 30_000 })

function Tile({ label, value }: { label: string; value: ReactNode }) {
  return (
    <div className="rounded-lg border p-4">
      <p className="text-xs text-muted-foreground">{label}</p>
      <p className="mt-1 text-2xl font-semibold tracking-tight tabular-nums">{value}</p>
    </div>
  )
}

function Panel({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-3 rounded-lg border p-4">
      <h3 className="text-sm font-medium">{title}</h3>
      {children}
    </section>
  )
}

function UsageTable({ rows, label, showProvider = false }: { rows: UsageRow[]; label: string; showProvider?: boolean }) {
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{label}</TableHead>
          {showProvider && <TableHead>Provider</TableHead>}
          <TableHead className="text-right">Requests</TableHead>
          <TableHead className="text-right">Input tokens</TableHead>
          <TableHead className="text-right">Output tokens</TableHead>
          <TableHead className="text-right">Cache read</TableHead>
          <TableHead className="text-right">Cache write</TableHead>
          <TableHead className="text-right">Errors</TableHead>
          <TableHead className="text-right">Cost</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((r) => (
          <TableRow key={r.key}>
            <TableCell className="max-w-64 truncate font-medium" title={r.key}>{r.key}</TableCell>
            {showProvider && <TableCell className="text-sm text-muted-foreground">{r.provider || 'mixed'}</TableCell>}
            <TableCell className="text-right tabular-nums">{r.requests.toLocaleString()}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.inputTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.outputTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.cacheReadTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{formatCompact(r.cacheCreationTokens)}</TableCell>
            <TableCell className="text-right tabular-nums">{r.errors ? <span className="text-destructive">{r.errors}</span> : 0}</TableCell>
            <TableCell className="text-right font-mono text-xs tabular-nums">{formatUsd(r.cost)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

const TICK_CHARS = 22

/** Axis label that truncates long model names with an ellipsis; the full name is in the native tooltip. */
function ModelTick({ x, y, payload }: { x?: number; y?: number; payload?: { value: string } }) {
  const v = payload?.value ?? ''
  return (
    <text x={x} y={y} dy={4} textAnchor="end" className="fill-muted-foreground" fontSize={12}>
      <title>{v}</title>
      {v.length > TICK_CHARS ? v.slice(0, TICK_CHARS - 1) + '…' : v}
    </text>
  )
}

/** Horizontal bars of cost per model, top 8, value at the tip. */
function CostByModel({ rows }: { rows: UsageRow[] }) {
  const data = rows.filter((r) => r.cost > 0).slice(0, 8)
  if (data.length === 0) return <p className="text-sm text-muted-foreground">No cost recorded. Set model prices on the Models tab.</p>
  return (
    <ChartContainer config={costConfig} className="w-full" style={{ height: data.length * 36 + 16 }}>
      <BarChart data={data} layout="vertical" margin={{ top: 0, right: 56, bottom: 0, left: 0 }} barCategoryGap="30%">
        <XAxis type="number" hide />
        <YAxis type="category" dataKey="key" tickLine={false} axisLine={false} width={160} tick={<ModelTick />} />
        <ChartTooltip cursor={{ fill: 'var(--muted)', opacity: 0.5 }} content={<ChartTooltipContent hideIndicator formatter={(v) => <span className="font-mono">{formatUsd(Number(v))}</span>} />} />
        <Bar dataKey="cost" fill="var(--color-cost)" radius={[0, 4, 4, 0]} maxBarSize={24}>
          <LabelList dataKey="cost" position="right" className="fill-foreground text-xs" formatter={(v: unknown) => formatUsd(Number(v))} />
        </Bar>
      </BarChart>
    </ChartContainer>
  )
}

export default function UsageTab() {
  const [days, setDays] = useState<number>(7)
  const [showTable, setShowTable] = useState(false)
  const byDay = useUsage(days, 'day')
  const byModel = useUsage(days, 'model')
  const byDevice = useUsage(days, 'device')

  if (byDay.isPending || byModel.isPending || byDevice.isPending) return <Skeleton className="h-80 w-full" />
  const err = byDay.error ?? byModel.error ?? byDevice.error
  if (err) return <EmptyState title="Couldn't load usage" description={err.message} />
  const t = byDay.data!.totals
  const points = fillDays(byDay.data!.rows.map((r) => ({ day: r.key, requests: r.requests, cost: r.cost })), days)

  return (
    <div className="space-y-4">
      <div className="flex items-center gap-1" role="group" aria-label="Time range">
        {RANGES.map((r) => (
          <Button key={r} size="sm" variant={days === r ? 'secondary' : 'ghost'} aria-pressed={days === r} onClick={() => setDays(r)}>{r} days</Button>
        ))}
      </div>
      {t.requests === 0 ? (
        <EmptyState icon={ChartColumnIcon} title="No traffic yet" description={`No requests went through the proxy in the last ${days} days.`} />
      ) : (
        <>
          <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
            <Tile label="Requests" value={t.requests.toLocaleString()} />
            <Tile label="Cost" value={formatUsd(t.cost)} />
            <Tile label="Tokens in / out" value={`${formatCompact(t.inputTokens)} / ${formatCompact(t.outputTokens)}`} />
            <Tile label="Errors" value={t.errors.toLocaleString()} />
          </div>
          <Panel title="Requests per day">
            <DailyBars data={points} />
            <Button variant="link" size="sm" className="h-auto p-0" onClick={() => setShowTable((s) => !s)}>{showTable ? 'Hide table' : 'Show as table'}</Button>
            {showTable && <UsageTable rows={byDay.data!.rows} label="Day" />}
          </Panel>
          <Panel title="Cost by model"><CostByModel rows={byModel.data!.rows} /></Panel>
          <Panel title="By model"><UsageTable rows={byModel.data!.rows} label="Model" showProvider /></Panel>
          <Panel title="By device"><UsageTable rows={byDevice.data!.rows} label="Device" /></Panel>
        </>
      )}
    </div>
  )
}
