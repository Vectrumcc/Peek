import { useState, type FormEvent } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

export function CredentialsForm({
  submitLabel,
  newPassword,
  setupCode,
  onSubmit,
}: {
  submitLabel: string
  newPassword?: boolean
  /** Shows the first-run setup code field. */
  setupCode?: boolean
  onSubmit: (username: string, password: string, setupCode: string) => Promise<void>
}) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await onSubmit(username.trim(), password, code.trim())
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Something went wrong')
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="space-y-4">
      <div className="space-y-1.5">
        <Label htmlFor="username">Username</Label>
        <Input id="username" autoComplete="username" autoFocus required value={username} onChange={(e) => setUsername(e.target.value)} />
      </div>
      <div className="space-y-1.5">
        <Label htmlFor="password">Password</Label>
        <Input
          id="password"
          type="password"
          autoComplete={newPassword ? 'new-password' : 'current-password'}
          minLength={newPassword ? 8 : undefined}
          required
          value={password}
          onChange={(e) => setPassword(e.target.value)}
        />
        {newPassword && <p className="text-xs text-muted-foreground">At least 8 characters.</p>}
      </div>
      {setupCode && (
        <div className="space-y-1.5">
          <Label htmlFor="setup-code">Setup code</Label>
          <Input
            id="setup-code"
            autoComplete="off"
            spellCheck={false}
            required
            placeholder="XXXX-XXXX"
            maxLength={9}
            className="font-mono uppercase tracking-widest"
            value={code}
            onChange={(e) => setCode(e.target.value.toUpperCase())}
          />
          <p className="text-xs text-muted-foreground">Printed in the server log: <code className="font-mono">docker compose logs aihead</code></p>
        </div>
      )}
      {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
      <Button type="submit" className="w-full" disabled={busy}>{submitLabel}</Button>
    </form>
  )
}
