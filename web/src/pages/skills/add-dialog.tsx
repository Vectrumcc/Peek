import { useMutation, useQueryClient } from '@tanstack/react-query'
import { UploadIcon } from 'lucide-react'
import { useRef, useState, type DragEvent } from 'react'
import { useNavigate } from 'react-router'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { api } from '@/lib/api'
import type { GitImportResult, GitSkillFound, Skill } from '@/lib/types'
import { cn } from '@/lib/utils'

export const SKILL_NAME_RE = /^[a-z0-9][a-z0-9-]{0,63}$/

function UploadTab({ onCreated }: { onCreated: (s: Skill) => void }) {
  const [file, setFile] = useState<File | null>(null)
  const [over, setOver] = useState(false)
  const input = useRef<HTMLInputElement>(null)
  const upload = useMutation({
    mutationFn: (f: File) => {
      const form = new FormData()
      form.append('file', f)
      return api.upload<Skill>('/api/skills', form)
    },
    onSuccess: onCreated,
    onError: (e) => toast.error(`Upload failed: ${e.message}`),
  })
  const drop = (e: DragEvent) => {
    e.preventDefault()
    setOver(false)
    if (e.dataTransfer.files[0]) setFile(e.dataTransfer.files[0])
  }
  return (
    <div className="space-y-4">
      <div
        role="button"
        tabIndex={0}
        onClick={() => input.current?.click()}
        onKeyDown={(e) => (e.key === 'Enter' || e.key === ' ') && input.current?.click()}
        onDragOver={(e) => { e.preventDefault(); setOver(true) }}
        onDragLeave={() => setOver(false)}
        onDrop={drop}
        className={cn('flex cursor-pointer flex-col items-center gap-1 rounded-lg border border-dashed px-6 py-10 text-center text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring', over && 'border-primary bg-accent')}
      >
        <UploadIcon className="size-5 text-muted-foreground" aria-hidden />
        {file ? <span className="font-mono">{file.name}</span> : <span>Drop a .zip or .tar.gz here, or click to choose</span>}
        <span className="text-xs text-muted-foreground">SKILL.md at the archive root, up to 20 MiB</span>
        <input ref={input} type="file" accept=".zip,.tar.gz,.tgz,application/zip,application/gzip" className="hidden" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
      </div>
      <Button className="w-full" disabled={!file || upload.isPending} onClick={() => file && upload.mutate(file)}>
        {upload.isPending ? 'Uploading...' : 'Upload skill'}
      </Button>
    </div>
  )
}

function GitTab({ onDone }: { onDone: (created: Skill[]) => void }) {
  const [url, setUrl] = useState('')
  const [ref, setRef] = useState('')
  const [token, setToken] = useState('')
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const scan = useMutation({
    mutationFn: () => api.post<{ skills: GitSkillFound[] | null }>('/api/skills/git/scan', { url: url.trim(), ref: ref.trim(), token: token.trim() }),
    onSuccess: (r) => setPicked(new Set((r.skills ?? []).map((s) => s.path))),
    onError: (e) => toast.error(`Scan failed: ${e.message}`),
  })
  const found = scan.data?.skills ?? []
  const imp = useMutation({
    mutationFn: () => api.post<GitImportResult>('/api/skills/git/import', { url: url.trim(), ref: ref.trim(), token: token.trim(), paths: [...picked] }),
    onSuccess: (r) => {
      const created = r.created ?? []
      const skipped = r.skipped ?? []
      if (created.length) toast.success(`Imported ${created.length} skill${created.length === 1 ? '' : 's'}`)
      if (skipped.length) {
        toast.warning(`Skipped ${skipped.length}`, { description: skipped.map((s) => `${s.path}: ${s.reason}`).join('\n'), duration: 10_000, className: 'whitespace-pre-line' })
      }
      onDone(created)
    },
    onError: (e) => toast.error(`Import failed: ${e.message}`),
  })
  const toggle = (path: string) =>
    setPicked((p) => {
      const n = new Set(p)
      if (!n.delete(path)) n.add(path)
      return n
    })
  return (
    <div className="space-y-4">
      <form className="grid grid-cols-[1fr_8rem] gap-2" onSubmit={(e) => { e.preventDefault(); if (url.trim()) scan.mutate() }}>
        <div className="space-y-1.5">
          <Label htmlFor="git-url">Repository URL</Label>
          <Input id="git-url" value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://github.com/org/skills" className="font-mono" />
        </div>
        <div className="space-y-1.5">
          <Label htmlFor="git-ref">Ref</Label>
          <Input id="git-ref" value={ref} onChange={(e) => setRef(e.target.value)} placeholder="default" className="font-mono" />
        </div>
        <div className="col-span-2 space-y-1.5">
          <Label htmlFor="git-token">Access token (private repos)</Label>
          <Input id="git-token" type="password" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} placeholder="optional" className="font-mono" />
          <p className="text-xs text-muted-foreground">Stored encrypted on the hub and used only to clone. It never appears in the repository URL.</p>
        </div>
        <Button type="submit" variant="outline" className="col-span-2" disabled={!url.trim() || scan.isPending}>
          {scan.isPending ? 'Scanning...' : 'Scan'}
        </Button>
      </form>
      {scan.isSuccess &&
        (found.length === 0 ? (
          <p className="text-sm text-muted-foreground">No skills found: no folder with a SKILL.md.</p>
        ) : (
          <>
            <ul className="max-h-56 divide-y overflow-y-auto rounded-lg border">
              {found.map((s) => (
                <li key={s.path}>
                  <label className="flex cursor-pointer items-start gap-3 px-3 py-2">
                    <Checkbox className="mt-0.5" checked={picked.has(s.path)} onCheckedChange={() => toggle(s.path)} />
                    <span className="min-w-0">
                      <span className="block font-mono text-sm">{s.name}</span>
                      <span className="block truncate text-xs text-muted-foreground">{s.description || s.path}</span>
                    </span>
                  </label>
                </li>
              ))}
            </ul>
            <Button className="w-full" disabled={picked.size === 0 || imp.isPending} onClick={() => imp.mutate()}>
              {imp.isPending ? 'Importing...' : `Import ${picked.size} skill${picked.size === 1 ? '' : 's'}`}
            </Button>
          </>
        ))}
    </div>
  )
}

function NewTab({ onCreated }: { onCreated: (s: Skill) => void }) {
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const valid = SKILL_NAME_RE.test(name)
  const create = useMutation({
    mutationFn: () => api.post<Skill>('/api/skills', { name, description: description.trim() }),
    onSuccess: onCreated,
    onError: (e) => toast.error(`Couldn't create skill: ${e.message}`),
  })
  return (
    <form className="space-y-4" onSubmit={(e) => { e.preventDefault(); if (valid) create.mutate() }}>
      <div className="space-y-1.5">
        <Label htmlFor="skill-name">Name</Label>
        <Input id="skill-name" value={name} onChange={(e) => setName(e.target.value)} className="font-mono" placeholder="my-skill" autoComplete="off" aria-invalid={name !== '' && !valid} />
        <p className={cn('text-xs', name && !valid ? 'text-destructive' : 'text-muted-foreground')}>
          Lowercase letters, digits and dashes, starting with a letter or digit, up to 64 characters.
        </p>
      </div>
      <div className="space-y-1.5">
        <Label htmlFor="skill-desc">Description</Label>
        <Input id="skill-desc" value={description} onChange={(e) => setDescription(e.target.value)} placeholder="When the agent should use this skill" />
      </div>
      <Button type="submit" className="w-full" disabled={!valid || create.isPending}>
        {create.isPending ? 'Creating...' : 'Create skill'}
      </Button>
    </form>
  )
}

/** Add-skill dialog: upload an archive, import from git, or start from a template. */
export function AddSkillDialog({ trigger }: { trigger: React.ReactNode }) {
  const [open, setOpen] = useState(false)
  const qc = useQueryClient()
  const navigate = useNavigate()
  const finish = (created: Skill[]) => {
    qc.invalidateQueries({ queryKey: ['skills'] })
    setOpen(false)
    if (created.length === 1) navigate(`/skills/${created[0].id}`)
  }
  const one = (s: Skill) => {
    toast.success(`Created ${s.name}`)
    finish([s])
  }
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>{trigger}</DialogTrigger>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Add skill</DialogTitle>
          <DialogDescription>Skills are folders with a SKILL.md that agents load on demand.</DialogDescription>
        </DialogHeader>
        <Tabs defaultValue="upload">
          <TabsList className="w-full">
            <TabsTrigger value="upload">Upload</TabsTrigger>
            <TabsTrigger value="git">Git</TabsTrigger>
            <TabsTrigger value="new">New</TabsTrigger>
          </TabsList>
          <TabsContent value="upload" className="pt-3"><UploadTab onCreated={one} /></TabsContent>
          <TabsContent value="git" className="pt-3"><GitTab onDone={finish} /></TabsContent>
          <TabsContent value="new" className="pt-3"><NewTab onCreated={one} /></TabsContent>
        </Tabs>
      </DialogContent>
    </Dialog>
  )
}
