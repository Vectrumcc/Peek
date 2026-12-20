import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from 'recharts'
import { ChartContainer, ChartTooltip, ChartTooltipContent, type ChartConfig } from '@/components/ui/chart'
import { formatCompact, formatUsd } from '@/lib/format'

export interface DayPoint {
  day: string
  requests: number
  cost: number
}

const config = { requests: { label: 'Requests', color: 'var(--primary)' } } satisfies ChartConfig

/** Fills days without traffic with zeros so the x axis is continuous. `day` is YYYY-MM-DD (UTC). */
export function fillDays(points: DayPoint[], days: number, now = new Date()): DayPoint[] {
  const byDay = new Map(points.map((p) => [p.day, p]))
  const out: DayPoint[] = []
  for (let i = days - 1; i >= 0; i--) {
    const d = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate() - i)).toISOString().slice(0, 10)
    out.push(byDay.get(d) ?? { day: d, requests: 0, cost: 0 })
  }
  return out
}

const shortDay = (d: string) => new Date(d + 'T00:00:00Z').toLocaleDateString(undefined, { month: 'short', day: 'numeric', timeZone: 'UTC' })

/** Requests per day as thin columns in the accent colour. `compact` drops the axes (sparkline use). */
export function DailyBars({ data, compact = false, className }: { data: DayPoint[]; compact?: boolean; className?: string }) {
  return (
    <ChartContainer config={config} className={className ?? (compact ? 'h-16 w-full' : 'h-56 w-full')}>
      <BarChart data={data} margin={compact ? { top: 4, right: 0, bottom: 0, left: 0 } : { top: 8, right: 4, bottom: 0, left: 0 }} barCategoryGap={compact ? 2 : '20%'}>
        {!compact && <CartesianGrid vertical={false} stroke="var(--border)" />}
        {!compact && <XAxis dataKey="day" tickLine={false} axisLine={false} tickMargin={8} tickFormatter={shortDay} minTickGap={16} />}
        {!compact && <YAxis tickLine={false} axisLine={false} width={36} allowDecimals={false} tickFormatter={formatCompact} />}
        <ChartTooltip
          cursor={{ fill: 'var(--muted)', opacity: 0.5 }}
          content={
            <ChartTooltipContent
              hideIndicator
              labelFormatter={(_, p) => shortDay(p?.[0]?.payload?.day ?? '')}
              formatter={(v, _n, item) => (
                <div className="flex w-full justify-between gap-4">
                  <span className="text-muted-foreground">{Number(v).toLocaleString()} requests</span>
                  <span className="font-mono">{formatUsd(item.payload.cost)}</span>
                </div>
              )}
            />
          }
        />
        <Bar dataKey="requests" fill="var(--color-requests)" radius={[4, 4, 0, 0]} maxBarSize={24} minPointSize={0} />
      </BarChart>
    </ChartContainer>
  )
}
