import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { MonitorIcon } from 'lucide-react'
import { Link } from 'react-router'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { allOn, effectFor, isOn, toChange } from '@/lib/assign'
import { harnessLabel } from '@/lib/format'
import { ALL_HARNESSES, type AssignmentTarget, type Harness, type MatrixCell } from '@/lib/types'

/** "Assigned to" section of a skill or MCP server page: every profile and device, with a switch per harness. */
export function ItemAssignments({ kind, id, name }: { kind: 'skill' | 'mcp'; id: string; name: string }) {
  const qc = useQueryClient()
  const key = ['targets', kind, id]
  const targets = useQuery({ queryKey: key, queryFn: () => api.get<AssignmentTarget[]>(`/api/assignments/${kind}/${id}`) })
  const save = useMutation({
    mutationFn: async ({ target, cells, on }: { target: AssignmentTarget; cells: [Harness, MatrixCell][]; on: boolean }) => {
      for (const [harness, cell] of cells) {
        await api.put(`/api/${target.scope}s/${target.id}/assignments`, { harness, itemKind: kind, itemId: id, effect: effectFor(cell, on) })
      }
    },
    onError: (e) => toast.error(`Couldn't update assignment: ${e.message}`),
    // Awaited, so the switches stay disabled until they show the saved state.
    onSettled: () => Promise.all(['targets', 'matrix', 'skills', 'skill', 'mcp', 'dashboard'].map((k) => qc.invalidateQueries({ queryKey: [k] }))),
  })

  const busy = (t: AssignmentTarget) => save.isPending && save.variables.target.id === t.id
  const shown = (t: AssignmentTarget, h: Harness, c: MatrixCell) =>
    busy(t) && save.variables!.cells.some(([x]) => x === h) ? save.variables!.on : isOn(c)

  return (
    <section className="mb-8 space-y-3">
      <div>
        <h2 className="text-sm font-semibold">Assigned to</h2>
        <p className="text-xs text-muted-foreground">Changes reach connected devices right away. A profile applies to every device that uses it.</p>
      </div>
      {targets.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : targets.isError ? (
        <EmptyState title="Couldn't load assignments" description={targets.error.message} action={<Button variant="outline" size="sm" onClick={() => targets.refetch()}>Try again</Button>} />
      ) : targets.data.length === 0 ? (
        <EmptyState icon={MonitorIcon} title="No devices yet" description="Connect a machine first, then choose here which of its harnesses get this." action={<Button asChild size="sm"><Link to="/devices">Add a device</Link></Button>} />
      ) : (
        <div className="rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-1/3">Device or profile</TableHead>
                <TableHead className="w-16">All</TableHead>
                {ALL_HARNESSES.map((h) => <TableHead key={h}>{harnessLabel(h)}</TableHead>)}
              </TableRow>
            </TableHeader>
            <TableBody>
              {targets.data.map((t) => (
                <TableRow key={`${t.scope}:${t.id}`}>
                  <TableCell>
                    <span className="flex items-center gap-2">
                      <Link to={`/${t.scope}s/${t.id}`} className="truncate font-medium hover:underline">{t.name}</Link>
                      {t.scope === 'profile' && <Badge variant="secondary" className="font-normal">Profile</Badge>}
                    </span>
                    {t.profile && <span className="text-xs text-muted-foreground">uses {t.profile}</span>}
                  </TableCell>
                  <TableCell>
                    {Object.keys(t.cells).length > 0 && (
                      <Switch size="sm" checked={allOn(t.cells)} disabled={save.isPending} onCheckedChange={(on) => save.mutate({ target: t, cells: toChange(t.cells, on), on })} aria-label={`${name} for all harnesses of ${t.name}`} />
                    )}
                  </TableCell>
                  {ALL_HARNESSES.map((h) => {
                    const c = t.cells[h]
                    return (
                      <TableCell key={h}>
                        {c ? (
                          <span className="flex items-center gap-2">
                            <Switch size="sm" checked={shown(t, h, c)} disabled={save.isPending} onCheckedChange={(on) => save.mutate({ target: t, cells: [[h, c]], on })} aria-label={`${name} for ${harnessLabel(h)} on ${t.name}`} />
                            {c.inherited && <span className="text-xs text-muted-foreground">{c.effect === 'exclude' ? 'overrides profile' : 'via profile'}</span>}
                          </span>
                        ) : (
                          <span className="text-xs text-muted-foreground">not installed</span>
                        )}
                      </TableCell>
                    )
                  })}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </section>
  )
}
