import { useState, type FormEvent } from 'react'
import { CopyField } from '@/components/code-block'
import { fromRows, KeyValueEditor, MASK, toRows, type KVRow } from '@/components/key-value-editor'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import type { McpAuth, McpBody, McpMode, McpServer, McpTransport } from '@/lib/types'
import { cn } from '@/lib/utils'

export const MCP_NAME_RE = /^[a-z0-9][a-z0-9-]{0,47}$/

const MODES: { value: McpMode; title: string; help: string }[] = [
  { value: 'remote', title: 'On the hub', help: 'Devices and clients reach it through Peek.' },
  { value: 'local', title: 'On each device', help: 'For tools that need the machine itself, such as files or a browser.' },
]

function Choice<T extends string>({ name, value, current, onSelect, title, help }: { name: string; value: T; current: T; onSelect: (v: T) => void; title: string; help?: string }) {
  return (
    <label className="flex cursor-pointer items-start gap-2 text-sm">
      <input type="radio" name={name} value={value} checked={current === value} onChange={() => onSelect(value)} className="mt-1 accent-[var(--primary)]" />
      <span>
        {title}
        {help && <span className="block text-xs text-muted-foreground">{help}</span>}
      </span>
    </label>
  )
}

/** Create/edit form for an MCP server. Secrets (env/headers) come in masked and go back as-is to keep them. */
export function McpForm({ initial, draft, submitLabel, pending, onSubmit }: { initial?: McpServer; draft?: McpBody; submitLabel: string; pending: boolean; onSubmit: (b: McpBody) => void }) {
  const seed = initial ?? draft
  const [name, setName] = useState(seed?.name ?? '')
  const [mode, setMode] = useState<McpMode>(seed?.mode ?? 'remote')
  const [transport, setTransport] = useState<McpTransport>(seed?.transport ?? 'stdio')
  const [command, setCommand] = useState(seed?.command ?? '')
  const [args, setArgs] = useState((seed?.args ?? []).join('\n'))
  const [url, setUrl] = useState(seed?.url ?? '')
  const [env, setEnv] = useState<KVRow[]>(toRows(seed?.env))
  const [headers, setHeaders] = useState<KVRow[]>(toRows(seed?.headers))
  const [auth, setAuth] = useState<McpAuth>(seed?.auth ?? 'headers')
  const manual = initial?.oauth?.manualClient ?? false
  const [clientId, setClientId] = useState(manual ? (initial?.oauth?.clientId ?? '') : (draft?.oauthClientId ?? ''))
  const [clientSecret, setClientSecret] = useState(manual && initial?.oauth?.hasClientSecret ? MASK : '')
  const [scopes, setScopes] = useState(initial?.oauth?.scopes ?? '')
  const [touched, setTouched] = useState(false)
  // Most servers register a client by themselves, so these fields stay folded unless they are in use.
  const [ownClient] = useState(() => !!(clientId || scopes))

  // Changing a stored manual client ID drops its secret on save, so the masked secret no longer applies.
  const secretDropped = clientSecret === MASK && clientId.trim() !== (initial?.oauth?.clientId ?? '')

  const nameError = name === 'peek' ? '"peek" is reserved for the hub gateway' : !MCP_NAME_RE.test(name) ? 'Use 1-48 lowercase letters, digits and dashes, starting with a letter or digit.' : ''

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTouched(true)
    if (nameError) return
    const stdio = transport === 'stdio'
    const authKind: McpAuth = stdio || mode !== 'remote' ? 'headers' : auth
    const oauth = authKind === 'oauth'
    onSubmit({
      name,
      mode,
      transport,
      command: stdio ? command.trim() : '',
      args: stdio ? args.split('\n').map((a) => a.trim()).filter(Boolean) : [],
      env: stdio ? fromRows(env) : {},
      url: stdio ? '' : url.trim(),
      headers: stdio || authKind !== 'headers' ? {} : fromRows(headers),
      auth: authKind,
      ...(oauth && { oauthClientId: clientId.trim(), oauthClientSecret: !clientId.trim() || secretDropped ? '' : clientSecret, oauthScopes: scopes }),
    })
  }

  return (
    <form onSubmit={submit} className="space-y-4">
      <div className="space-y-1.5">
        <Label htmlFor="mcp-name">Name</Label>
        <Input id="mcp-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="github" className="font-mono" autoComplete="off" spellCheck={false} aria-invalid={touched && !!nameError} />
        <p className={cn('text-xs', touched && nameError ? 'text-destructive' : 'text-muted-foreground')}>{touched && nameError ? nameError : 'Lowercase letters, digits and dashes.'}</p>
      </div>
      <fieldset className="space-y-1.5">
        <legend className="text-sm font-medium">Where it runs</legend>
        <div className="space-y-1.5">
          {MODES.map((m) => (
            <Choice key={m.value} name="mcp-mode" value={m.value} current={mode} onSelect={setMode} title={m.title} help={m.help} />
          ))}
        </div>
      </fieldset>
      <fieldset className="space-y-1.5">
        <legend className="text-sm font-medium">Transport</legend>
        <div className="flex gap-6">
          <Choice name="mcp-transport" value="stdio" current={transport} onSelect={setTransport} title="Command (stdio)" />
          <Choice name="mcp-transport" value="http" current={transport} onSelect={setTransport} title="URL (http)" />
        </div>
      </fieldset>
      {transport === 'stdio' ? (
        <>
          <div className="space-y-1.5">
            <Label htmlFor="mcp-command">Command</Label>
            <Input id="mcp-command" required value={command} onChange={(e) => setCommand(e.target.value)} placeholder="npx" className="font-mono" autoComplete="off" spellCheck={false} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="mcp-args">Arguments</Label>
            <Textarea id="mcp-args" value={args} onChange={(e) => setArgs(e.target.value)} rows={3} placeholder={'-y\n@modelcontextprotocol/server-github'} className="font-mono text-[13px]" spellCheck={false} />
            <p className="text-xs text-muted-foreground">One argument per line.</p>
          </div>
          <div className="space-y-1.5">
            <Label>Environment variables</Label>
            <KeyValueEditor rows={env} onChange={setEnv} keyLabel="Variable" keyPlaceholder="GITHUB_TOKEN" addLabel="Add variable" />
          </div>
        </>
      ) : (
        <>
          <div className="space-y-1.5">
            <Label htmlFor="mcp-url">URL</Label>
            <Input id="mcp-url" required type="url" value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://example.com/mcp" className="font-mono" autoComplete="off" spellCheck={false} />
          </div>
          {mode === 'remote' && (
            <fieldset className="space-y-1.5">
              <legend className="text-sm font-medium">Authentication</legend>
              <div className="flex flex-wrap gap-x-6 gap-y-1.5">
                <Choice name="mcp-auth" value="none" current={auth} onSelect={setAuth} title="None" />
                <Choice name="mcp-auth" value="headers" current={auth} onSelect={setAuth} title="Headers or token" />
                <Choice name="mcp-auth" value="oauth" current={auth} onSelect={setAuth} title="OAuth sign-in" />
              </div>
            </fieldset>
          )}
          {(mode !== 'remote' || auth === 'headers') && (
            <div className="space-y-1.5">
              <Label>Headers</Label>
              <KeyValueEditor rows={headers} onChange={setHeaders} keyLabel="Header" keyPlaceholder="Authorization" addLabel="Add header" />
            </div>
          )}
          {mode === 'remote' && auth === 'oauth' && (
            <>
            {!initial && <p className="text-xs text-muted-foreground">You sign in on the server's page after adding it.</p>}
            <details open={ownClient}>
              <summary className="cursor-pointer text-sm">Use your own OAuth client</summary>
              <div className="mt-3 space-y-4">
              {initial?.oauth?.redirectUri && (
                <div className="space-y-1.5">
                  <p className="text-sm font-medium">Redirect URI to register with the provider</p>
                  <CopyField value={initial.oauth.redirectUri} />
                </div>
              )}
              <div className="space-y-1.5">
                <Label htmlFor="mcp-oauth-client-id">Client ID</Label>
                {initial?.oauth && !manual && initial.oauth.clientId && !clientId ? (
                  <p className="text-xs text-muted-foreground">Registered automatically as <span className="font-mono">{initial.oauth.clientId}</span>. Enter a client ID only to use your own.</p>
                ) : null}
                <Input id="mcp-oauth-client-id" value={clientId} onChange={(e) => setClientId(e.target.value)} placeholder="Optional" className="font-mono" autoComplete="off" spellCheck={false} />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="mcp-oauth-client-secret">Client secret</Label>
                <Input id="mcp-oauth-client-secret" type="password" value={secretDropped ? '' : clientSecret} onChange={(e) => setClientSecret(e.target.value)} placeholder="Optional" className="font-mono" autoComplete="new-password" disabled={!clientId.trim()} />
                <p className="text-xs text-muted-foreground">{secretDropped ? "The stored secret will be removed when you change the client ID. Enter the new client's secret." : clientSecret === MASK ? 'A secret is stored. Clear the field to remove it, or type a new one.' : 'Only for a client ID you entered.'}</p>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="mcp-oauth-scopes">Scopes</Label>
                <Input id="mcp-oauth-scopes" value={scopes} onChange={(e) => setScopes(e.target.value)} placeholder="Optional, space-separated" className="font-mono" autoComplete="off" spellCheck={false} />
              </div>
              </div>
            </details>
            </>
          )}
        </>
      )}
      <Button type="submit" disabled={pending}>
        {pending ? 'Saving...' : submitLabel}
      </Button>
    </form>
  )
}
