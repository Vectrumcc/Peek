import { useMutation, useQuery } from '@tanstack/react-query'
import { CheckCircle2Icon, XCircleIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { useTitle } from '@/hooks/use-title'
import { api, ApiError } from '@/lib/api'
import type { ApproveRequest, PendingDevice, Profile } from '@/lib/types'

const NO_PROFILE = '__none__'

function normalize(code: string) {
  return code.toUpperCase().replace(/[^A-Z0-9]/g, '').replace(/^(.{4})(.+)$/, '$1-$2')
}

function CodeEntry() {
  const navigate = useNavigate()
  const [code, setCode] = useState('')
  function submit(e: FormEvent) {
    e.preventDefault()
    if (code) navigate(`/activate?code=${encodeURIComponent(code)}`)
  }
  return (
    <>
      <h1 className="mb-1 text-xl font-semibold tracking-tight">Activate a device</h1>
      <p className="mb-5 text-sm text-muted-foreground">Enter the code shown by <code className="font-mono text-foreground">peek login</code> on the machine.</p>
      <form onSubmit={submit} className="space-y-4">
        <div className="space-y-1.5">
          <Label htmlFor="code">Device code</Label>
          <Input
            id="code"
            autoFocus
            autoComplete="off"
            spellCheck={false}
            placeholder="XXXX-XXXX"
            maxLength={9}
            className="font-mono text-base uppercase tracking-widest"
            value={code}
            onChange={(e) => setCode(normalize(e.target.value))}
          />
        </div>
        <Button type="submit" className="w-full" disabled={code.length < 9}>Continue</Button>
      </form>
    </>
  )
}

function Result({ ok, title, text }: { ok: boolean; title: string; text: string }) {
  const Icon = ok ? CheckCircle2Icon : XCircleIcon
  return (
    <div className="rounded-lg border p-6 text-center">
      <Icon className={ok ? 'mx-auto mb-3 size-6 text-success' : 'mx-auto mb-3 size-6 text-muted-foreground'} aria-hidden />
      <p className="font-medium" role="status">{title}</p>
      <p className="mt-1 text-sm text-muted-foreground">{text}</p>
    </div>
  )
}

/** After approving: waits for the CLI to pick it up, then leads on to the device's assignments. */
function Approved({ code, configured }: { code: string; /** The device already gets something, from a profile or an earlier login. */ configured: boolean }) {
  const q = useQuery({
    queryKey: ['approved-device', code],
    queryFn: () => api.get<PendingDevice>(`/api/device/pending/${encodeURIComponent(code)}`),
    refetchInterval: (query) => (query.state.data?.deviceId || query.state.data?.status === 'expired' ? false : 1500),
  })
  const id = q.data?.deviceId
  const expired = !id && q.data?.status === 'expired'
  if (expired) return <Result ok={false} title="The machine never connected" text="The CLI stopped waiting before it got the approval. Run peek login on it again." />
  return (
    <>
      <Result ok title="Device approved" text={id ? (configured ? 'It is connected and syncing.' : 'It is connected. Nothing is assigned to it yet.') : 'Waiting for the machine to connect...'} />
      {id && <Button asChild className="mt-4 w-full"><Link to={`/devices/${id}`}>{configured ? 'Open device' : 'Choose what it gets'}</Link></Button>}
    </>
  )
}

function Decision({ code }: { code: string }) {
  const pending = useQuery({ queryKey: ['pending-device', code], queryFn: () => api.get<PendingDevice>(`/api/device/pending/${encodeURIComponent(code)}`), retry: false })
  const profiles = useQuery({ queryKey: ['profiles'], queryFn: () => api.get<Profile[]>('/api/profiles') })
  const [name, setName] = useState<string | null>(null)
  const [profile, setProfile] = useState(NO_PROFILE)
  const [outcome, setOutcome] = useState<'approved' | 'denied' | null>(null)

  const approve = useMutation({
    mutationFn: (b: ApproveRequest) => api.post('/api/device/approve', b),
    onSuccess: () => setOutcome('approved'),
  })
  const deny = useMutation({
    mutationFn: () => api.post('/api/device/deny', { userCode: code }),
    onSuccess: () => setOutcome('denied'),
  })

  if (outcome === 'approved') return <Approved code={code} configured={profile !== NO_PROFILE || !!pending.data?.relinkDevice} />
  if (outcome === 'denied') return <Result ok={false} title="Device denied" text="The CLI was told the request was rejected." />

  if (pending.isPending) return <Skeleton className="h-64 w-full" />
  if (pending.isError) {
    const e = pending.error
    if (e instanceof ApiError && e.status === 404) {
      return (
        <>
          <Result ok={false} title="Code not found" text="No device is waiting with this code. Check it against your terminal, or run peek login again for a new one." />
          <Button variant="outline" className="mt-4 w-full" onClick={() => window.location.assign('/activate')}>Enter a different code</Button>
        </>
      )
    }
    const network = !(e instanceof ApiError)
    return (
      <>
        <Result
          ok={false}
          title={network ? "Couldn't reach the hub" : "Couldn't check the code"}
          text={network ? 'Check your connection and try again.' : e.message}
        />
        <Button variant="outline" className="mt-4 w-full" disabled={pending.isFetching} onClick={() => pending.refetch()}>Try again</Button>
      </>
    )
  }
  const p = pending.data
  if (p.status !== 'pending') {
    const used = {
      expired: ['Code expired', 'This code has expired. Run peek login again for a new one.'],
      approved: ['Code already used', 'This code was already approved. The device is connected or connecting.'],
      denied: ['Code already used', 'This code was already denied. Run peek login again to start over.'],
    }[p.status] ?? ['Code is no longer pending', `This code is ${p.status}. Run peek login again.`]
    return <Result ok={false} title={used[0]} text={used[1]} />
  }

  const deviceName = name ?? p.relinkDevice?.name ?? p.hostname
  const error = (approve.error ?? deny.error)?.message
  const busy = approve.isPending || deny.isPending

  return (
    <>
      <h1 className="mb-1 text-xl font-semibold tracking-tight">Approve this device?</h1>
      <p className="mb-5 text-sm text-muted-foreground">A machine is asking to join your hub with code <span className="font-mono text-foreground">{p.userCode}</span>.</p>
      {p.relinkDevice && (
        <p className="mb-4 rounded-md border border-primary/30 bg-primary/5 p-3 text-sm">
          This will reconnect the existing device <span className="font-medium">{p.relinkDevice.name}</span> (its assignments are kept).
        </p>
      )}
      <dl className="mb-5 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 rounded-md border bg-muted/50 p-3 text-sm">
        <dt className="text-muted-foreground">Hostname</dt>
        <dd className="font-mono">{p.hostname || 'unknown'}</dd>
        <dt className="text-muted-foreground">System</dt>
        <dd className="font-mono">{p.os}/{p.arch}</dd>
        <dt className="text-muted-foreground">Harnesses</dt>
        <dd className="font-mono">{p.harnesses.length ? p.harnesses.join(', ') : 'none detected'}</dd>
      </dl>
      <div className="space-y-4">
        <div className="space-y-1.5">
          <Label htmlFor="device-name">Device name</Label>
          <Input id="device-name" value={deviceName} onChange={(e) => setName(e.target.value)} />
        </div>
        {!p.relinkDevice && (
          <div className="space-y-1.5">
            <Label htmlFor="profile">Profile</Label>
            <Select value={profile} onValueChange={setProfile}>
              <SelectTrigger id="profile" className="w-full"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value={NO_PROFILE}>No profile</SelectItem>
                {profiles.data?.map((pr) => <SelectItem key={pr.id} value={pr.id}>{pr.name}</SelectItem>)}
              </SelectContent>
            </Select>
            <p className="text-xs text-muted-foreground">A profile is a reusable set of skills and MCP servers.</p>
          </div>
        )}
        {profiles.isError && <p role="alert" className="text-xs text-destructive">Couldn't load profiles ({profiles.error.message}). You can still approve without one.</p>}
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <div className="flex gap-2">
          <Button
            className="flex-1"
            disabled={busy || !deviceName.trim()}
            onClick={() => approve.mutate({ userCode: p.userCode, name: deviceName.trim(), profileId: profile === NO_PROFILE ? '' : profile })}
          >
            Approve
          </Button>
          <Button variant="outline" disabled={busy} onClick={() => deny.mutate()}>Deny</Button>
        </div>
      </div>
    </>
  )
}

export default function ActivatePage() {
  const [params] = useSearchParams()
  const code = params.get('code')
  useTitle('Activate a device')
  return code ? <Decision key={code} code={normalize(code)} /> : <CodeEntry />
}
