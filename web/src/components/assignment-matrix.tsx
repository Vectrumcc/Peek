import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { InfoIcon, PlugIcon, ServerIcon, SparklesIcon } from 'lucide-react'
import { Fragment } from 'react'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
import { harnessLabel } from '@/lib/format'
import type { AssignmentBody, Effect, Harness, ItemKind, Matrix, MatrixCell, McpSummary, SkillVersion } from '@/lib/types'

type Scope = 'device' | 'profile'

const GROUPS: { kind: ItemKind; title: string; icon: typeof SparklesIcon }[] = [
  { kind: 'skill', title: 'Skills', icon: SparklesIcon },
  { kind: 'mcp', title: 'MCP servers', icon: ServerIcon },
  { kind: 'aiproxy', title: 'AI proxy', icon: PlugIcon },
]

const AIPROXY_HINT =
  'Harnesses request their own model names (including background models). Each must exist as a model or alias under AI Proxy, or go to a provider with "Pass through unknown models" enabled.'

export const matrixKey = (scope: Scope, id: string) => ['matrix', scope, id] as const

/** Predicts the cell after a write, for the optimistic update. The server response replaces it. */
function optimisticCell(prev: MatrixCell, body: AssignmentBody, scope: Scope): MatrixCell {
  if (body.effect === 'include') {
    return { effective: true, source: scope, effect: 'include', pinHash: body.pinHash || undefined }
  }
  if (body.effect === 'exclude') return { effective: false, source: 'device', effect: 'exclude' }
  // inherit: device falls back to whatever the profile says (unknown here until refetch).
  return { effective: prev.source === 'profile' ? prev.effective : false, source: prev.source === 'device' ? 'none' : prev.source, effect: 'inherit' }
}

/**
 * Items x harnesses grid shared by device and profile pages.
 * Profile scope: a switch per cell (include / inherit). Device scope: Inherit / On / Off select with the
 * effective state beside it, and a version pin for included skills.
 */
export function AssignmentMatrix({ scope, scopeId }: { scope: Scope; scopeId: string }) {
  const qc = useQueryClient()
  const base = scope === 'device' ? `/api/devices/${scopeId}` : `/api/profiles/${scopeId}`
  const key = matrixKey(scope, scopeId)
  const matrix = useQuery({ queryKey: key, queryFn: () => api.get<Matrix>(`${base}/matrix`) })
  const mcps = useQuery({ queryKey: ['mcp'], queryFn: () => api.get<McpSummary[]>('/api/mcp'), staleTime: 30_000 })

  const mutation = useMutation({
    mutationFn: (body: AssignmentBody) => api.put(`${base}/assignments`, body),
    onMutate: async (body) => {
      await qc.cancelQueries({ queryKey: key })
      const prev = qc.getQueryData<Matrix>(key)
      if (prev) {
        qc.setQueryData<Matrix>(key, {
          ...prev,
          rows: prev.rows.map((r) => {
            if (r.itemKind !== body.itemKind || r.itemId !== body.itemId) return r
            const cell = r.cells[body.harness]
            return cell ? { ...r, cells: { ...r.cells, [body.harness]: optimisticCell(cell, body, scope) } } : r
          }),
        })
      }
      return { prev }
    },
    onError: (e, _body, ctx) => {
      if (ctx?.prev) qc.setQueryData(key, ctx.prev)
      toast.error(`Couldn't update assignment: ${e.message}`)
    },
    onSettled: () => qc.invalidateQueries({ queryKey: key }),
  })

  if (matrix.isPending) return <Skeleton className="h-64 w-full" />
  if (matrix.isError) return <EmptyState title="Couldn't load assignments" description={matrix.error.message} />
  const { harnesses, rows } = matrix.data

  if (harnesses.length === 0) {
    return (
      <EmptyState
        icon={ServerIcon}
        title="No harnesses detected"
        description={
          <>
            Install Claude Code, Codex or OpenCode on this machine, then run <code className="font-mono text-xs">aihead sync</code> so it reports them.
          </>
        }
      />
    )
  }

  const modeById = new Map((mcps.data ?? []).map((m) => [m.id, m.mode]))
  const set = (r: { itemKind: ItemKind; itemId: string }, harness: Harness, effect: Effect, pinHash?: string) =>
    mutation.mutate({ harness, itemKind: r.itemKind, itemId: r.itemId, effect, pinHash: pinHash || undefined })

  return (
    <div className="rounded-lg border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead className="w-1/3">Item</TableHead>
            {harnesses.map((h) => (
              <TableHead key={h}>
                <span className="inline-flex items-center gap-1">
                  {harnessLabel(h)}
                  {h === 'opencode' && (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <InfoIcon className="size-3.5 text-muted-foreground" aria-label="OpenCode also loads Claude Code skills" />
                      </TooltipTrigger>
                      <TooltipContent>OpenCode also loads Claude Code skills</TooltipContent>
                    </Tooltip>
                  )}
                </span>
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {GROUPS.map(({ kind, title, icon: Icon }) => {
            const group = rows.filter((r) => r.itemKind === kind)
            return (
              <Fragment key={kind}>
                <TableRow className="bg-muted/40 hover:bg-muted/40">
                  <TableCell colSpan={harnesses.length + 1} className="py-1.5 text-xs font-medium text-muted-foreground">
                    <span className="inline-flex items-center gap-1.5">
                      <Icon className="size-3.5" aria-hidden /> {title}
                    </span>
                  </TableCell>
                </TableRow>
                {group.length === 0 && (
                  <TableRow>
                    <TableCell colSpan={harnesses.length + 1} className="text-sm text-muted-foreground">
                      {kind === 'skill' ? 'No skills yet.' : kind === 'mcp' ? 'No MCP servers yet.' : 'Not available.'}
                    </TableCell>
                  </TableRow>
                )}
                {group.map((r) => (
                  <TableRow key={`${r.itemKind}:${r.itemId}`}>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <span className="truncate font-medium">{r.name}</span>
                        {kind === 'aiproxy' && (
                          <Tooltip>
                            <TooltipTrigger asChild>
                              <InfoIcon className="size-3.5 shrink-0 text-muted-foreground" aria-label={AIPROXY_HINT} />
                            </TooltipTrigger>
                            <TooltipContent className="max-w-xs">{AIPROXY_HINT}</TooltipContent>
                          </Tooltip>
                        )}
                        {kind === 'mcp' && modeById.get(r.itemId) && (
                          <Badge variant="outline" className="font-normal">
                            {modeById.get(r.itemId) === 'remote' ? 'remote via hub' : 'local'}
                          </Badge>
                        )}
                      </div>
                    </TableCell>
                    {harnesses.map((h) => {
                      const cell = r.cells[h]
                      return (
                        <TableCell key={h}>
                          {cell &&
                            (scope === 'profile' ? (
                              <Switch
                                size="sm"
                                checked={cell.effect === 'include'}
                                onCheckedChange={(v) => set(r, h, v ? 'include' : 'inherit')}
                                aria-label={`${r.name} for ${harnessLabel(h)}`}
                              />
                            ) : (
                              <DeviceCell row={r} harness={h} cell={cell} onChange={(effect, pin) => set(r, h, effect, pin)} />
                            ))}
                        </TableCell>
                      )
                    })}
                  </TableRow>
                ))}
              </Fragment>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

const EFFECT_LABEL: Record<Effect, string> = { inherit: 'Inherit', include: 'On', exclude: 'Off' }

function effectiveText(c: MatrixCell): string {
  if (c.effective) return c.source === 'profile' ? 'on via profile' : 'on'
  return c.source === 'device' ? 'off' : 'off by default'
}

function DeviceCell({
  row,
  harness,
  cell,
  onChange,
}: {
  row: { itemKind: ItemKind; itemId: string; name: string }
  harness: Harness
  cell: MatrixCell
  onChange: (effect: Effect, pinHash?: string) => void
}) {
  return (
    <div className="flex flex-col gap-1">
      <Select value={cell.effect} onValueChange={(v) => onChange(v as Effect)}>
        <SelectTrigger size="sm" className="w-24" aria-label={`${row.name} for ${harnessLabel(harness)}`}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {(['inherit', 'include', 'exclude'] as Effect[]).map((e) => (
            <SelectItem key={e} value={e}>
              {EFFECT_LABEL[e]}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
        <span className={`size-1.5 rounded-full ${cell.effective ? 'bg-success' : 'bg-subtle'}`} aria-hidden />
        {effectiveText(cell)}
      </span>
      {row.itemKind === 'skill' && cell.effect === 'include' && (
        <PinSelect skillId={row.itemId} value={cell.pinHash ?? ''} onChange={(pin) => onChange('include', pin)} />
      )}
    </div>
  )
}

/** Version pin for an included skill. Versions load only once the selector is rendered. */
function PinSelect({ skillId, value, onChange }: { skillId: string; value: string; onChange: (pinHash: string) => void }) {
  const versions = useQuery({ queryKey: ['skill-versions', skillId], queryFn: () => api.get<SkillVersion[]>(`/api/skills/${skillId}/versions`), staleTime: 30_000 })
  const list = versions.data ?? []
  return (
    <Select value={value || 'latest'} onValueChange={(v) => onChange(v === 'latest' ? '' : v)}>
      <SelectTrigger size="sm" className="w-24 font-mono text-xs" aria-label="Pinned version">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="latest">latest</SelectItem>
        {value && !list.some((v) => v.hash === value) && (
          <SelectItem value={value} className="font-mono text-xs">
            {value.slice(0, 8)}
          </SelectItem>
        )}
        {list.map((v, i) => (
          <SelectItem key={v.hash} value={v.hash} className="font-mono text-xs">
            {v.hash.slice(0, 8)}
            {i === 0 ? ' (newest)' : ''}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
