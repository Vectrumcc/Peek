import { PlusIcon, XIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

export const MASK = '••••'

export interface KVRow {
  key: string
  value: string
}

export const toRows = (m: Record<string, string> | undefined): KVRow[] =>
  Object.entries(m ?? {}).map(([key, value]) => ({ key, value }))

/** Rows to a map; blank keys dropped. A value still equal to the mask tells the server to keep the stored secret. */
export const fromRows = (rows: KVRow[]): Record<string, string> => {
  const out: Record<string, string> = {}
  for (const r of rows) if (r.key.trim()) out[r.key.trim()] = r.value
  return out
}

/** Key/value rows for env vars and headers. Stored secrets show as the mask and are never revealed. */
export function KeyValueEditor({
  rows,
  onChange,
  keyLabel,
  keyPlaceholder,
  addLabel,
  valuePlaceholder = 'value',
  hint,
}: {
  rows: KVRow[]
  onChange: (rows: KVRow[]) => void
  keyLabel: string
  keyPlaceholder: string
  addLabel: string
  valuePlaceholder?: string
  /** Replaces the default note about stored secrets, for editors that don't hold secrets. */
  hint?: ReactNode
}) {
  const set = (i: number, patch: Partial<KVRow>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)))
  return (
    <div className="space-y-2">
      {rows.map((r, i) => (
        <div key={i} className="flex items-center gap-2">
          <Input
            value={r.key}
            // Renaming a masked row would send the mask under a new key, which has no stored secret: require re-entry.
            onChange={(e) => set(i, r.value === MASK ? { key: e.target.value, value: '' } : { key: e.target.value })}
            placeholder={keyPlaceholder}
            aria-label={`${keyLabel} name ${i + 1}`}
            className="w-2/5 font-mono text-[13px]"
            autoComplete="off"
            spellCheck={false}
          />
          <Input
            value={r.value}
            onChange={(e) => set(i, { value: e.target.value })}
            onFocus={(e) => r.value === MASK && e.currentTarget.select()}
            placeholder={valuePlaceholder}
            aria-label={`${keyLabel} value ${i + 1}`}
            className="flex-1 font-mono text-[13px]"
            autoComplete="off"
            spellCheck={false}
          />
          <Button type="button" variant="ghost" size="icon-sm" aria-label={`Remove ${r.key || keyLabel}`} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
            <XIcon />
          </Button>
        </div>
      ))}
      <Button type="button" variant="outline" size="sm" onClick={() => onChange([...rows, { key: '', value: '' }])}>
        <PlusIcon /> {addLabel}
      </Button>
      {hint !== undefined ? (
        hint && <p className="text-xs text-muted-foreground">{hint}</p>
      ) : (
        <p className="text-xs text-muted-foreground">
          Values are stored encrypted and never shown again; saved ones appear as <span className="font-mono">{MASK}</span>. Leave a masked value as is to keep it, type to replace it, remove the row to delete it.
        </p>
      )}
    </div>
  )
}
