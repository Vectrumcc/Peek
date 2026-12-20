import { cn } from '@/lib/utils'

export type Status = 'ok' | 'warn' | 'error' | 'idle'

const colors: Record<Status, string> = {
  ok: 'bg-success',
  warn: 'bg-warning',
  error: 'bg-destructive',
  idle: 'bg-subtle',
}

/** 8px status dot with optional label. Colour is never the only signal: pass a label. */
export function StatusDot({ status, label, className }: { status: Status; label?: string; className?: string }) {
  return (
    <span className={cn('inline-flex items-center gap-1.5 text-sm', className)}>
      <span className={cn('size-2 rounded-full', colors[status])} aria-hidden />
      {label ? <span>{label}</span> : <span className="sr-only">{status}</span>}
    </span>
  )
}
