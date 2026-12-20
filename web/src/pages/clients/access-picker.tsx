import { ChevronRightIcon } from 'lucide-react'
import { Checkbox } from '@/components/ui/checkbox'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Switch } from '@/components/ui/switch'
import type { McpServer } from '@/lib/types'
import { cn } from '@/lib/utils'

/** mcpId -> tools disabled for this client. A key's presence means the client may use the server. */
export type Access = Record<string, string[]>

export const accessToBody = (a: Access) => Object.entries(a).map(([mcpId, disabledTools]) => ({ mcpId, disabledTools }))

/** Server checklist with expandable per-tool toggles. Only enabled remote servers can be newly granted. */
export function AccessPicker({ servers, value, onChange }: { servers: McpServer[]; value: Access; onChange: (a: Access) => void }) {
  if (servers.length === 0) return <p className="text-sm text-muted-foreground">No MCP servers yet. Add one first.</p>
  const toggleServer = (id: string, on: boolean) => {
    const next = { ...value }
    if (on) next[id] = []
    else delete next[id]
    onChange(next)
  }
  const toggleTool = (id: string, tool: string, on: boolean) => {
    const cur = new Set(value[id] ?? [])
    if (on) cur.delete(tool)
    else cur.add(tool)
    onChange({ ...value, [id]: [...cur] })
  }
  return (
    <ul className="divide-y rounded-lg border">
      {servers.map((s) => {
        const selected = s.id in value
        const eligible = s.mode === 'remote' && s.enabled
        const note = s.mode === 'local' ? 'Runs on devices; not available through the gateway.' : !s.enabled ? 'Disabled.' : ''
        const checkboxId = `access-${s.id}`
        return (
          <li key={s.id}>
            <Collapsible disabled={!selected || s.tools.length === 0}>
              <div className={cn('flex items-center gap-3 px-3 py-2.5', !eligible && !selected && 'opacity-60')}>
                <Checkbox id={checkboxId} checked={selected} disabled={!eligible && !selected} onCheckedChange={(v) => toggleServer(s.id, v === true)} />
                <label htmlFor={checkboxId} className="min-w-0 flex-1 text-sm">
                  <span className="font-mono font-medium">{s.name}</span>
                  <span className="block text-xs text-muted-foreground">
                    {note || `${s.tools.length} tool${s.tools.length === 1 ? '' : 's'}${selected && (value[s.id]?.length ?? 0) > 0 ? `, ${value[s.id].length} off` : ''}${s.tools.length === 0 ? ' (test the server to list tools)' : ''}`}
                  </span>
                </label>
                {selected && s.tools.length > 0 && (
                  <CollapsibleTrigger className="group flex items-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring">
                    Tools <ChevronRightIcon className="size-3.5 transition-transform group-data-[state=open]:rotate-90" aria-hidden />
                  </CollapsibleTrigger>
                )}
              </div>
              <CollapsibleContent>
                <ul className="space-y-1 border-t bg-muted/30 px-3 py-2">
                  {s.tools.map((t) => {
                    const serverOff = s.disabledTools.includes(t.name)
                    return (
                      <li key={t.name} className="flex items-center gap-3 py-1">
                        <Switch size="sm" checked={!serverOff && !(value[s.id] ?? []).includes(t.name)} disabled={serverOff} onCheckedChange={(v) => toggleTool(s.id, t.name, v)} aria-label={`Allow ${t.name}`} />
                        <span className="min-w-0 flex-1">
                          <span className="font-mono text-[13px]">{t.name}</span>
                          {serverOff && <span className="ml-2 text-xs text-muted-foreground">disabled on the server</span>}
                        </span>
                      </li>
                    )
                  })}
                </ul>
              </CollapsibleContent>
            </Collapsible>
          </li>
        )
      })}
    </ul>
  )
}
