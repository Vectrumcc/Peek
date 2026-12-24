import { useInfiniteQuery } from '@tanstack/react-query'
import { HistoryIcon } from 'lucide-react'
import { useState } from 'react'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { formatDateTime, timeAgo } from '@/lib/format'
import type { ActivityEntry, ActivityPage } from '@/lib/types'

const PAGE = 50
const KINDS = ['device', 'sync', 'skill', 'mcp', 'mcp-call', 'client', 'ai', 'auth']
const ALL = 'all'

/** Internal IDs and what the message already says. */
const HIDDEN_META = /Id$|^(scope|harness|itemKind|effect)$/

/** Compact "key=value" rendering of a meta object; nested values are JSON. */
function metaText(meta: ActivityEntry['meta']): string {
  if (!meta || typeof meta !== 'object') return ''
  return Object.entries(meta)
    .filter(([k]) => !HIDDEN_META.test(k))
    .map(([k, v]) => `${k}=${typeof v === 'string' ? v : JSON.stringify(v)}`)
    .join(' ')
}

export default function ActivityPage() {
  const [kind, setKind] = useState(ALL)
  const q = useInfiniteQuery({
    queryKey: ['activity', kind],
    initialPageParam: '',
    queryFn: ({ pageParam }) => {
      const p = new URLSearchParams({ limit: String(PAGE) })
      if (kind !== ALL) p.set('kind', kind)
      if (pageParam) p.set('before', pageParam)
      return api.get<ActivityPage>(`/api/activity?${p}`)
    },
    // The server returns an opaque (ts, id) cursor; "" means no more pages.
    getNextPageParam: (last) => last.nextBefore || undefined,
    refetchInterval: 30_000,
  })
  const rows = q.data?.pages.flatMap((p) => p.items) ?? []
  return (
    <>
      <PageHeader
        title="Activity"
        description="What changed on the hub and its devices in the last 30 days."
        actions={
          <Select value={kind} onValueChange={setKind}>
            <SelectTrigger size="sm" className="w-36" aria-label="Filter by kind"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL}>All kinds</SelectItem>
              {KINDS.map((k) => <SelectItem key={k} value={k}>{k}</SelectItem>)}
            </SelectContent>
          </Select>
        }
      />
      {q.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : q.isError ? (
        <EmptyState title="Couldn't load activity" description={q.error.message} />
      ) : rows.length === 0 ? (
        <EmptyState icon={HistoryIcon} title="No activity" description={kind === ALL ? 'Changes will show up here as they happen.' : `Nothing of kind ${kind} yet.`} />
      ) : (
        <div className="space-y-3">
          <div className="rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-28">When</TableHead>
                  <TableHead className="w-24">Kind</TableHead>
                  <TableHead>Event</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((e) => {
                  const meta = metaText(e.meta)
                  return (
                    <TableRow key={e.id}>
                      <TableCell className="whitespace-nowrap text-sm text-muted-foreground"><time dateTime={new Date(e.ts).toISOString()} title={formatDateTime(e.ts)}>{timeAgo(e.ts)}</time></TableCell>
                      <TableCell><Badge variant="secondary" className="font-mono">{e.kind}</Badge></TableCell>
                      <TableCell className="whitespace-normal">
                        <p className="text-sm"><span className="font-medium">{e.subject}</span>{e.subject && e.message ? ' ' : ''}<span className="text-muted-foreground">{e.message}</span></p>
                        {meta && <p className="mt-0.5 break-all font-mono text-xs text-muted-foreground">{meta}</p>}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
          {q.hasNextPage && (
            <div className="flex justify-center">
              <Button variant="outline" size="sm" onClick={() => q.fetchNextPage()} disabled={q.isFetchingNextPage}>{q.isFetchingNextPage ? 'Loading...' : 'Load more'}</Button>
            </div>
          )}
        </div>
      )}
    </>
  )
}
