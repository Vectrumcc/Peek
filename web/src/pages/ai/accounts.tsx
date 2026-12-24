import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { CheckCircle2Icon, ExternalLinkIcon, PlusIcon, RefreshCwIcon, Trash2Icon, UserRoundIcon } from 'lucide-react'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { api } from '@/lib/api'
import { timeUntil } from '@/lib/format'
import type { AiAccount, AiLoginStart, AiLoginStatus, LoginProvider } from '@/lib/types'
import { statusKey } from './status-banner'

export const accountsKey = ['ai', 'accounts'] as const

const PROVIDER_LABELS: Record<string, string> = { claude: 'Claude', codex: 'Codex', antigravity: 'Antigravity' }
const LOGIN_PROVIDERS: LoginProvider[] = ['claude', 'codex', 'antigravity']
const providerLabel = (p: string) => PROVIDER_LABELS[p] ?? p

const POLL_MS = 2000
const POLL_LIMIT_MS = 120_000

type Phase = 'starting' | 'ready' | 'submitting' | 'polling' | 'ok' | 'error'

function LoginDialog({ provider, onClose }: { provider: LoginProvider; onClose: () => void }) {
  const qc = useQueryClient()
  const [phase, setPhase] = useState<Phase>('starting')
  const [login, setLogin] = useState<AiLoginStart | null>(null)
  const [address, setAddress] = useState('')
  const [error, setError] = useState('')
  const started = useRef(false)

  const refreshAll = () => {
    qc.invalidateQueries({ queryKey: accountsKey })
    qc.invalidateQueries({ queryKey: statusKey })
  }

  // Start once per mount; the guard survives React's dev double-invoke so only one sign-in is opened.
  useEffect(() => {
    if (started.current) return
    started.current = true
    api.post<AiLoginStart>('/api/ai/login', { provider })
      .then((l) => {
        setLogin(l)
        setPhase('ready')
      })
      .catch((e: Error) => {
        setError(e.message)
        setPhase('error')
      })
  }, [provider])

  // After the address is submitted and the sidecar says "wait", poll until it settles or two minutes pass.
  useEffect(() => {
    if (phase !== 'polling' || !login) return
    const t0 = Date.now()
    let stopped = false
    const tick = async () => {
      if (stopped) return
      if (Date.now() - t0 > POLL_LIMIT_MS) {
        setError('Timed out waiting for the sign-in to finish. Try again.')
        setPhase('error')
        return
      }
      try {
        const s = await api.get<AiLoginStatus>(`/api/ai/login/status?state=${encodeURIComponent(login.state)}`)
        if (stopped) return
        if (s.status === 'ok') {
          setPhase('ok')
          refreshAll()
          return
        }
        if (s.status === 'error') {
          setError(s.error || 'Sign-in failed')
          setPhase('error')
          return
        }
      } catch (e) {
        if (stopped) return
        setError((e as Error).message)
        setPhase('error')
        return
      }
      timer = setTimeout(tick, POLL_MS)
    }
    let timer = setTimeout(tick, POLL_MS)
    return () => {
      stopped = true
      clearTimeout(timer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [phase, login])

  const pending = phase === 'ready' || phase === 'submitting' || phase === 'polling'
  const close = () => {
    // A sign-in still waiting on the sidecar is cancelled so it doesn't linger.
    if (pending && login) api.del(`/api/ai/login/${encodeURIComponent(login.state)}`).catch(() => {})
    onClose()
  }

  const finish = useMutation({
    mutationFn: () => api.post<{ status: string }>('/api/ai/login/callback', { provider, state: login!.state, redirectUrl: address.trim() }),
    onMutate: () => setPhase('submitting'),
    onSuccess: (r) => {
      if (r.status === 'ok') {
        setPhase('ok')
        refreshAll()
      } else setPhase('polling')
    },
    onError: (e) => {
      // Bad address: stay on the form so it can be corrected.
      setError(e.message)
      setPhase('ready')
    },
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    setError('')
    if (address.trim()) finish.mutate()
  }

  return (
    <Dialog open onOpenChange={(o) => !o && close()}>
      <DialogContent keepOpen className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Add {providerLabel(provider)} account</DialogTitle>
          <DialogDescription>Sign in with your account, then hand the result back to the hub.</DialogDescription>
        </DialogHeader>
        {phase === 'starting' && <Skeleton className="h-24 w-full" />}
        {phase === 'ok' && (
          <div className="space-y-4">
            <p className="flex items-center gap-2 text-sm"><CheckCircle2Icon className="size-4 text-success" aria-hidden /> Signed in. The account is ready to use.</p>
            <Button onClick={onClose}>Done</Button>
          </div>
        )}
        {phase === 'error' && (
          <div className="space-y-4">
            <p role="alert" className="text-sm text-destructive">{error || 'Sign-in failed'}</p>
            <Button variant="outline" onClick={onClose}>Close</Button>
          </div>
        )}
        {(phase === 'ready' || phase === 'submitting' || phase === 'polling') && login && (
          <form onSubmit={submit} className="space-y-4">
            <div className="space-y-1.5">
              <p className="text-sm font-medium">1. Sign in</p>
              <Button type="button" variant="outline" onClick={() => window.open(login.url, '_blank', 'noopener,noreferrer')}>
                <ExternalLinkIcon /> Open sign-in page
              </Button>
            </div>
            <div className="space-y-1.5">
              <p className="text-sm font-medium">2. Paste the address</p>
              <p className="text-sm text-muted-foreground">
                After you sign in, your browser lands on a page that can't be reached (an address starting with http://localhost…). Copy that page's full address and paste it here.
              </p>
              <Label htmlFor="login-address" className="sr-only">Address</Label>
              <Input
                id="login-address" className="font-mono text-xs" value={address} onChange={(e) => setAddress(e.target.value)}
                placeholder="http://localhost:1455/auth/callback?code=…" autoComplete="off" spellCheck={false} disabled={phase !== 'ready'}
              />
              {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
            </div>
            <Button type="submit" disabled={!address.trim() || phase !== 'ready'}>
              {phase === 'ready' ? 'Finish' : 'Waiting for sign-in…'}
            </Button>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

function StatusBadge({ a }: { a: AiAccount }) {
  if (a.needsSignIn) return <Badge variant="destructive">Sign-in needed</Badge>
  if (a.disabled) return <Badge variant="secondary">Disabled</Badge>
  return <Badge variant="outline" className="font-normal">{a.status || 'active'}</Badge>
}

export default function AccountsTab() {
  const accounts = useQuery({ queryKey: accountsKey, queryFn: () => api.get<AiAccount[]>('/api/ai/accounts') })
  const qc = useQueryClient()
  const [adding, setAdding] = useState<LoginProvider | null>(null)
  const invalidate = () => {
    qc.invalidateQueries({ queryKey: accountsKey })
    qc.invalidateQueries({ queryKey: statusKey })
  }
  const toggle = useMutation({
    mutationFn: (a: AiAccount) => api.patch(`/api/ai/accounts/${encodeURIComponent(a.id)}`, { disabled: !a.disabled }),
    onSuccess: invalidate,
    onError: (e) => toast.error(`Couldn't update account: ${e.message}`),
  })
  const refresh = useMutation({
    mutationFn: (a: AiAccount) => api.post(`/api/ai/accounts/${encodeURIComponent(a.id)}/refresh`),
    onSuccess: () => {
      invalidate()
      toast.success('Refreshed account')
    },
    onError: (e) => toast.error(`Couldn't refresh account: ${e.message}`),
  })
  const remove = useMutation({
    mutationFn: (a: AiAccount) => api.del(`/api/ai/accounts/${encodeURIComponent(a.id)}`),
    onSuccess: () => {
      invalidate()
      toast.success('Removed account')
    },
    onError: (e) => toast.error(`Couldn't remove account: ${e.message}`),
  })

  const add = (
    <DropdownMenu>
      <DropdownMenuTrigger asChild><Button size="sm"><PlusIcon /> Add account</Button></DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {LOGIN_PROVIDERS.map((p) => <DropdownMenuItem key={p} onSelect={() => setAdding(p)}>{providerLabel(p)}</DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
  )

  return (
    <div className="space-y-4">
      {adding && <LoginDialog key={adding} provider={adding} onClose={() => setAdding(null)} />}
      {accounts.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : accounts.isError ? (
        <EmptyState title="Couldn't load accounts" description={accounts.error.message} />
      ) : accounts.data.length === 0 ? (
        <EmptyState icon={UserRoundIcon} title="No accounts yet" description="Sign in a Claude, Codex or Antigravity account to route requests through it." action={add} />
      ) : (
        <>
          <div className="flex justify-end">{add}</div>
          <div className="rounded-lg border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Provider</TableHead>
                  <TableHead>Account</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>Expires</TableHead>
                  <TableHead>Enabled</TableHead>
                  <TableHead className="w-24" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {accounts.data.map((a) => {
                  const name = a.email || a.label || a.id
                  return (
                    <TableRow key={a.id}>
                      <TableCell className="font-medium">{providerLabel(a.provider)}</TableCell>
                      <TableCell className="max-w-64 truncate text-sm" title={name}>{name}</TableCell>
                      <TableCell><StatusBadge a={a} /></TableCell>
                      <TableCell className="text-sm text-muted-foreground">{timeUntil(a.expiresAt)}</TableCell>
                      <TableCell><Switch checked={!a.disabled} onCheckedChange={() => toggle.mutate(a)} aria-label={`Enable ${name}`} /></TableCell>
                      <TableCell>
                        <div className="flex justify-end gap-1">
                          <Button variant="ghost" size="icon-sm" aria-label={`Refresh ${name}`} disabled={refresh.isPending} onClick={() => refresh.mutate(a)}><RefreshCwIcon /></Button>
                          <ConfirmDialog
                            trigger={<Button variant="ghost" size="icon-sm" aria-label={`Remove ${name}`}><Trash2Icon /></Button>}
                            title={`Remove ${name}?`}
                            description="Requests stop using this account. You can sign in again later."
                            confirmLabel="Remove"
                            onConfirm={() => remove.mutate(a)}
                          />
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        </>
      )}
    </div>
  )
}
