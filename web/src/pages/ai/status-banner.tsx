import { useQuery } from '@tanstack/react-query'
import { TriangleAlertIcon } from 'lucide-react'
import { api } from '@/lib/api'
import type { AiStatus } from '@/lib/types'

export const statusKey = ['ai', 'status'] as const

export function useAiStatus() {
  return useQuery({ queryKey: statusKey, queryFn: () => api.get<AiStatus>('/api/ai/status'), refetchInterval: 15_000 })
}

/** Sidecar state above the tabs; renders nothing while it is healthy. */
export function StatusBanner() {
  const status = useAiStatus()
  const s = status.data
  if (!s) return null
  let message: string | null = null
  if (!s.configured) message = 'AI proxy not configured — set AIHEAD_CLIPROXY_URL or use the compose file'
  else if (!s.healthy) message = `CLIProxyAPI isn't responding: ${s.error || 'no answer'}`
  else if (/management key/i.test(s.error)) message = s.error
  if (!message) return null
  return (
    <div role="alert" className="mb-4 flex gap-2 rounded-md border border-warning/40 bg-warning/10 p-3 text-sm">
      <TriangleAlertIcon className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
      <p>{message}</p>
    </div>
  )
}
