import { useMutation, useQueryClient } from '@tanstack/react-query'
import { TriangleAlertIcon } from 'lucide-react'
import { useEffect } from 'react'
import { useSearchParams } from 'react-router'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyField } from '@/components/code-block'
import { StatusDot } from '@/components/status-dot'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { api } from '@/lib/api'
import type { McpServer } from '@/lib/types'

const STATUS = {
  connected: { status: 'ok', label: 'Connected' },
  needs_reauth: { status: 'warn', label: 'Sign-in needed' },
  disconnected: { status: 'idle', label: 'Not connected' },
} as const

const insecureOrigin = () => window.location.protocol === 'http:' && !['localhost', '127.0.0.1'].includes(window.location.hostname)

/** OAuth sign-in state of a remote MCP server, with Connect / Reconnect / Disconnect. */
export function OAuthCard({ server }: { server: McpServer }) {
  const qc = useQueryClient()
  const [params, setParams] = useSearchParams()
  const oauth = server.oauth
  const refresh = () => {
    qc.invalidateQueries({ queryKey: ['mcp', server.id] })
    qc.invalidateQueries({ queryKey: ['mcp'], exact: true })
  }

  // Outcome of the provider round trip, reported through the callback's redirect.
  useEffect(() => {
    const outcome = params.get('oauth')
    if (!outcome) return
    if (outcome === 'connected') toast.success('Signed in')
    else toast.error(params.get('message') || 'Sign-in failed')
    refresh()
    const next = new URLSearchParams(params)
    next.delete('oauth')
    next.delete('message')
    setParams(next, { replace: true })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const connect = useMutation({
    mutationFn: () => api.post<{ url: string; redirectUri: string }>(`/api/mcp/servers/${server.id}/oauth/start`),
    onSuccess: (r) => window.location.assign(r.url),
    onError: (e) => toast.error(`Couldn't start sign-in: ${e.message}`),
  })
  const disconnect = useMutation({
    mutationFn: () => api.del(`/api/mcp/servers/${server.id}/oauth`),
    onSuccess: () => {
      toast.success('Disconnected')
      refresh()
    },
    onError: (e) => toast.error(`Couldn't disconnect: ${e.message}`),
  })

  const state = oauth?.status ?? 'disconnected'
  const s = STATUS[state]
  const expires = oauth?.expiresAt ? new Date(oauth.expiresAt).toLocaleString() : null

  return (
    <section className="mb-8 max-w-xl space-y-3">
      <h2 className="text-sm font-semibold">OAuth sign-in</h2>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="space-y-0.5">
          <StatusDot status={s.status} label={s.label} />
          {state === 'connected' && expires && <p className="text-xs text-muted-foreground">Access token expires {expires}; it renews automatically.</p>}
        </div>
        <div className="flex gap-2">
          <Button size="sm" variant={state === 'connected' ? 'outline' : 'default'} disabled={connect.isPending || !server.enabled} onClick={() => connect.mutate()}>
            {connect.isPending ? 'Redirecting...' : state === 'disconnected' ? 'Connect' : 'Reconnect'}
          </Button>
          {state !== 'disconnected' && (
            <ConfirmDialog
              trigger={<Button size="sm" variant="outline" disabled={disconnect.isPending}>Disconnect</Button>}
              title={`Disconnect ${server.name}?`}
              confirmLabel="Disconnect"
              description="The stored sign-in is removed and the gateway stops serving this server until you connect again."
              onConfirm={() => disconnect.mutate()}
            />
          )}
        </div>
      </div>
      {oauth?.redirectUri && (
        <div className="space-y-1.5">
          <p className="text-xs text-muted-foreground">Register this address with the provider if it asks for a redirect URI.</p>
          <CopyField value={oauth.redirectUri} />
        </div>
      )}
      {insecureOrigin() && (
        <Alert>
          <TriangleAlertIcon />
          <AlertDescription>Many providers only accept sign-in return addresses on https:// or localhost. If sign-in fails, run the hub with the TLS profile (see README) or open the hub via localhost.</AlertDescription>
        </Alert>
      )}
    </section>
  )
}
