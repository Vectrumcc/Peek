/** "3 min ago" style relative time from unix milliseconds. */
export function timeAgo(ms: number | null | undefined, now = Date.now()): string {
  if (!ms) return 'never'
  const s = Math.max(0, Math.round((now - ms) / 1000))
  if (s < 10) return 'just now'
  if (s < 60) return `${s}s ago`
  const m = Math.round(s / 60)
  if (m < 60) return `${m} min ago`
  const h = Math.round(m / 60)
  if (h < 48) return `${h} h ago`
  return `${Math.round(h / 24)} d ago`
}

export const HARNESS_LABELS: Record<string, string> = {
  'claude-code': 'Claude Code',
  codex: 'Codex',
  opencode: 'OpenCode',
}

export const formatDateTime = (ms: number) => new Date(ms).toLocaleString()

export const formatUsd = (n: number) => (n === 0 ? '$0' : n < 0.01 ? '<$0.01' : '$' + n.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 }))

/** 1234 -> "1.2k", 2500000 -> "2.5M". */
export function formatCompact(n: number): string {
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1).replace(/\.0$/, '') + 'M'
  if (n >= 1_000) return (n / 1_000).toFixed(1).replace(/\.0$/, '') + 'k'
  return String(n)
}

export const harnessLabel =(h: string) => HARNESS_LABELS[h] ?? h

/** "in 3 h" / "expired 2 d ago" from unix milliseconds. */
export function timeUntil(ms: number | null | undefined, now = Date.now()): string {
  if (!ms) return 'no expiry'
  if (ms <= now) return `expired ${timeAgo(ms, now)}`
  const m = Math.round((ms - now) / 60_000)
  if (m < 1) return 'in under a minute'
  if (m < 60) return `in ${m} min`
  const h = Math.round(m / 60)
  if (h < 48) return `in ${h} h`
  return `in ${Math.round(h / 24)} d`
}
