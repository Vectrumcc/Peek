import { useMutation, useQueryClient } from '@tanstack/react-query'
import { InfoIcon } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useSearchParams } from 'react-router'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyField } from '@/components/code-block'
import { StatusDot } from '@/components/status-dot'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { api } from '@/lib/api'
import type { McpServer } from '@/lib/types'

const STATUS = {
  connected: { status: 'ok', label: 'Connected' },
  needs_reauth: { status: 'warn', label: 'Sign-in needed' },
  disconnected: { status: 'idle', label: 'Not connected' },
} as const

const isLoopback = (host: string) => host === 'localhost' || host === '[::1]' || host.startsWith('127.')

/**
 * The hub gives providers a loopback return address when it is reached over plain http on a LAN address.
 * The browser can only load that address on the hub's own machine; from anywhere else the owner pastes it back.
 */
const loopbackReturn = (redirectUri: string | undefined) => {
  if (!redirectUri) return false
  try {
    return isLoopback(new URL(redirectUri).hostname) && !isLoopback(window.location.hostname)
  } catch {
    return false
  }
}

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

  const [waiting, setWaiting] = useState(false)
  const [pasted, setPasted] = useState('')
  const connect = useMutation({
    // tab: opened during the click (popup blockers refuse one opened after the request) when sign-in returns to loopback.
    mutationFn: (_tab: Window | null) => api.post<{ url: string; redirectUri: string }>(`/api/mcp/servers/${server.id}/oauth/start`),
    onSuccess: (r, tab) => {
      if (!loopbackReturn(r.redirectUri)) {
        tab?.close()
        return window.location.assign(r.url)
      }
      // Keep this page open for pasting the return address; sign in in the other tab.
      setWaiting(true)
      setPasted('')
      if (tab) {
        tab.opener = null
        tab.location.href = r.url
      } else {
        window.open(r.url, '_blank', 'noopener')
      }
    },
    onError: (e, tab) => {
      tab?.close()
      toast.error(`Couldn't start sign-in: ${e.message}`)
    },
  })
  const complete = useMutation({
    mutationFn: (u: string) => api.post<McpServer>(`/api/mcp/servers/${server.id}/oauth/complete`, { url: u }),
    onSuccess: () => {
      toast.success('Signed in')
      setWaiting(false)
      refresh()
    },
    onError: (e) => toast.error(`Sign-in failed: ${e.message}`),
  })
  const finish = (u: string) => {
    if (u.trim()) complete.mutate(u.trim())
  }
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
          <Button size="sm" variant={state === 'connected' ? 'outline' : 'default'} disabled={connect.isPending || !server.enabled} onClick={() => connect.mutate(loopbackReturn(oauth?.redirectUri) ? window.open('about:blank', '_blank') : null)}>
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
      {waiting && state !== 'connected' && (
        <form
          className="space-y-2 rounded-lg border p-3"
          onSubmit={(e) => {
            e.preventDefault()
            finish(pasted)
          }}
        >
          <Label htmlFor="oauth-return">Finish sign-in</Label>
          <p className="text-xs text-muted-foreground">
            Approve in the new tab. It then opens <span className="font-mono">{oauth?.redirectUri ?? 'a 127.0.0.1 address'}</span>. If this browser runs on the hub's machine, sign-in finishes there by itself. Otherwise that page won't load: copy its full address from the address bar and paste it here.
          </p>
          <div className="flex gap-2">
            <Input
              id="oauth-return"
              value={pasted}
              onChange={(e) => setPasted(e.target.value)}
              onPaste={(e) => {
                const t = e.clipboardData.getData('text').trim()
                if (!t) return
                e.preventDefault()
                setPasted(t)
                finish(t)
              }}
              placeholder="http://127.0.0.1:.../api/mcp/oauth/callback?code=...&state=..."
              className="font-mono text-[13px]"
              autoComplete="off"
              spellCheck={false}
            />
            <Button type="submit" size="sm" className="h-9" disabled={!pasted.trim() || complete.isPending}>
              {complete.isPending ? 'Finishing...' : 'Finish'}
            </Button>
          </div>
        </form>
      )}
      {!waiting && loopbackReturn(oauth?.redirectUri) && (
        <Alert>
          <InfoIcon />
          <AlertDescription>
            This hub is open over plain http, so providers return to a 127.0.0.1 address after sign-in. From another computer you'll paste that address back here. With the TLS profile (see README) sign-in returns to the hub directly.
          </AlertDescription>
        </Alert>
      )}
    </section>
  )
}
