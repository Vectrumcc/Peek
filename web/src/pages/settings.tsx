import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { EmptyState } from '@/components/empty-state'
import { PageHeader } from '@/components/page-header'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { api } from '@/lib/api'
import type { Settings } from '@/lib/types'

const MIN_POLL = 5
const MAX_POLL = 1440

function HubSettings({ s }: { s: Settings }) {
  const qc = useQueryClient()
  const [url, setUrl] = useState(s.publicUrl)
  const [poll, setPoll] = useState(String(s.gitPollMinutes))
  useEffect(() => { setUrl(s.publicUrl); setPoll(String(s.gitPollMinutes)) }, [s.publicUrl, s.gitPollMinutes])
  const pollN = Number.parseInt(poll, 10)
  const pollOk = Number.isInteger(pollN) && pollN >= MIN_POLL && pollN <= MAX_POLL
  const dirty = url.trim() !== s.publicUrl || pollN !== s.gitPollMinutes

  const save = useMutation({
    mutationFn: () => api.put<Settings>('/api/settings', { publicUrl: url.trim(), gitPollMinutes: pollN }),
    onSuccess: (data) => {
      qc.setQueryData(['settings'], data)
      qc.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success('Saved settings')
    },
    onError: (e) => toast.error(`Couldn't save settings: ${e.message}`),
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (pollOk) save.mutate()
  }
  return (
    <form onSubmit={submit} className="space-y-4">
      <div className="space-y-1.5">
        <Label htmlFor="public-url">Public URL</Label>
        <Input id="public-url" className="font-mono text-xs" value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://hub.example.com" />
        <p className="text-xs text-muted-foreground">
          The address devices and tools use to reach this hub. It goes into the install command and the config snippets. Leave empty to use the address of the current request.
        </p>
        <p className="text-xs">Currently in use: <span className="font-mono">{s.effectivePublicUrl}</span></p>
      </div>
      <div className="space-y-1.5">
        <Label htmlFor="git-poll">Git skill check interval (minutes)</Label>
        <Input id="git-poll" type="number" min={MIN_POLL} max={MAX_POLL} className="w-32" value={poll} onChange={(e) => setPoll(e.target.value)} aria-invalid={!pollOk} />
        <p className={pollOk ? 'text-xs text-muted-foreground' : 'text-xs text-destructive'}>How often skills imported from git are checked for new commits. {MIN_POLL} to {MAX_POLL}.</p>
      </div>
      <Button type="submit" disabled={!dirty || !pollOk || save.isPending}>{save.isPending ? 'Saving...' : 'Save'}</Button>
    </form>
  )
}

function PasswordForm() {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const mismatch = confirm !== '' && confirm !== next
  const change = useMutation({
    mutationFn: () => api.post('/api/auth/password', { currentPassword: current, newPassword: next }),
    onSuccess: () => {
      toast.success('Changed password')
      setCurrent(''); setNext(''); setConfirm('')
    },
    onError: (e) => toast.error(`Couldn't change password: ${e.message}`),
  })
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (!mismatch) change.mutate()
  }
  return (
    <form onSubmit={submit} className="space-y-4">
      <div className="space-y-1.5">
        <Label htmlFor="pw-current">Current password</Label>
        <Input id="pw-current" type="password" autoComplete="current-password" required value={current} onChange={(e) => setCurrent(e.target.value)} />
      </div>
      <div className="space-y-1.5">
        <Label htmlFor="pw-new">New password</Label>
        <Input id="pw-new" type="password" autoComplete="new-password" minLength={8} required value={next} onChange={(e) => setNext(e.target.value)} />
        <p className="text-xs text-muted-foreground">At least 8 characters. Your other sessions are signed out.</p>
      </div>
      <div className="space-y-1.5">
        <Label htmlFor="pw-confirm">Confirm new password</Label>
        <Input id="pw-confirm" type="password" autoComplete="new-password" required value={confirm} onChange={(e) => setConfirm(e.target.value)} aria-invalid={mismatch} />
        {mismatch && <p role="alert" className="text-xs text-destructive">Passwords don't match.</p>}
      </div>
      <Button type="submit" disabled={!current || next.length < 8 || mismatch || !confirm || change.isPending}>{change.isPending ? 'Changing...' : 'Change password'}</Button>
    </form>
  )
}

export default function SettingsPage() {
  const settings = useQuery({ queryKey: ['settings'], queryFn: () => api.get<Settings>('/api/settings') })
  return (
    <>
      <PageHeader title="Settings" description="Hub address, git polling and your account password." />
      <div className="max-w-xl space-y-10">
        <section className="space-y-4">
          <h2 className="text-sm font-medium">Hub</h2>
          {settings.isPending ? <Skeleton className="h-48 w-full" /> : settings.isError ? <EmptyState title="Couldn't load settings" description={settings.error.message} /> : <HubSettings s={settings.data} />}
        </section>
        <section className="space-y-4 border-t pt-8">
          <h2 className="text-sm font-medium">Change password</h2>
          <PasswordForm />
        </section>
      </div>
    </>
  )
}
