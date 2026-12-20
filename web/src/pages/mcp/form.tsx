import { useState, type FormEvent } from 'react'
import { fromRows, KeyValueEditor, toRows, type KVRow } from '@/components/key-value-editor'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import type { McpBody, McpMode, McpServer, McpTransport } from '@/lib/types'
import { cn } from '@/lib/utils'

export const MCP_NAME_RE = /^[a-z0-9][a-z0-9-]{0,47}$/

const MODES: { value: McpMode; title: string; help: string }[] = [
  { value: 'remote', title: 'Remote', help: 'Runs on the hub; devices and clients reach it through the aihead gateway.' },
  { value: 'local', title: 'Local', help: "Written into each device's harness config; runs on that machine. Use for filesystem/browser tools." },
]

function Choice<T extends string>({ name, value, current, onSelect, title, help }: { name: string; value: T; current: T; onSelect: (v: T) => void; title: string; help?: string }) {
  return (
    <label className={cn('flex cursor-pointer items-start gap-2.5 rounded-md border p-3 text-sm has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-ring', current === value && 'border-primary bg-accent')}>
      <input type="radio" name={name} value={value} checked={current === value} onChange={() => onSelect(value)} className="mt-1 accent-[var(--primary)]" />
      <span>
        <span className="font-medium">{title}</span>
        {help && <span className="block text-xs text-muted-foreground">{help}</span>}
      </span>
    </label>
  )
}

/** Create/edit form for an MCP server. Secrets (env/headers) come in masked and go back as-is to keep them. */
export function McpForm({ initial, submitLabel, pending, onSubmit }: { initial?: McpServer; submitLabel: string; pending: boolean; onSubmit: (b: McpBody) => void }) {
  const [name, setName] = useState(initial?.name ?? '')
  const [mode, setMode] = useState<McpMode>(initial?.mode ?? 'remote')
  const [transport, setTransport] = useState<McpTransport>(initial?.transport ?? 'stdio')
  const [command, setCommand] = useState(initial?.command ?? '')
  const [args, setArgs] = useState((initial?.args ?? []).join('\n'))
  const [url, setUrl] = useState(initial?.url ?? '')
  const [env, setEnv] = useState<KVRow[]>(toRows(initial?.env))
  const [headers, setHeaders] = useState<KVRow[]>(toRows(initial?.headers))
  const [touched, setTouched] = useState(false)

  const nameError = name === 'aihead' ? '"aihead" is reserved for the hub gateway' : !MCP_NAME_RE.test(name) ? 'Use 1-48 lowercase letters, digits and dashes, starting with a letter or digit.' : ''

  const submit = (e: FormEvent) => {
    e.preventDefault()
    setTouched(true)
    if (nameError) return
    const stdio = transport === 'stdio'
    onSubmit({
      name,
      mode,
      transport,
      command: stdio ? command.trim() : '',
      args: stdio ? args.split('\n').map((a) => a.trim()).filter(Boolean) : [],
      env: stdio ? fromRows(env) : {},
      url: stdio ? '' : url.trim(),
      headers: stdio ? {} : fromRows(headers),
    })
  }

  return (
    <form onSubmit={submit} className="space-y-4">
      <div className="space-y-1.5">
        <Label htmlFor="mcp-name">Name</Label>
        <Input id="mcp-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="github" className="font-mono" autoComplete="off" spellCheck={false} aria-invalid={touched && !!nameError} />
        <p className={cn('text-xs', touched && nameError ? 'text-destructive' : 'text-muted-foreground')}>{touched && nameError ? nameError : 'Lowercase slug. Gateway tools are named <name>__<tool>.'}</p>
      </div>
      <fieldset className="space-y-1.5">
        <legend className="text-sm font-medium">Where it runs</legend>
        <div className="grid gap-2 sm:grid-cols-2">
          {MODES.map((m) => (
            <Choice key={m.value} name="mcp-mode" value={m.value} current={mode} onSelect={setMode} title={m.title} help={m.help} />
          ))}
        </div>
      </fieldset>
      <fieldset className="space-y-1.5">
        <legend className="text-sm font-medium">Transport</legend>
        <div className="grid gap-2 sm:grid-cols-2">
          <Choice name="mcp-transport" value="stdio" current={transport} onSelect={setTransport} title="stdio" help="Launch a command." />
          <Choice name="mcp-transport" value="http" current={transport} onSelect={setTransport} title="http" help="Streamable HTTP endpoint." />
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
          <div className="space-y-1.5">
            <Label>Headers</Label>
            <KeyValueEditor rows={headers} onChange={setHeaders} keyLabel="Header" keyPlaceholder="Authorization" addLabel="Add header" />
          </div>
        </>
      )}
      <Button type="submit" disabled={pending}>
        {pending ? 'Saving...' : submitLabel}
      </Button>
    </form>
  )
}
